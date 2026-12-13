package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mhersson/contextmatrix/internal/board"
	"github.com/mhersson/contextmatrix/internal/gitops"
	"github.com/mhersson/contextmatrix/internal/metrics"
	"github.com/mhersson/contextmatrix/internal/storage"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

// failingCommitter is a gitops.Committer that always returns errFailing
// so tests can exercise the rollback path without needing to corrupt a
// real git repo.
type failingCommitter struct {
	mu    sync.Mutex
	calls int
	err   error
}

func (f *failingCommitter) CommitFile(_ context.Context, _, _ string) error {
	return f.record()
}

func (f *failingCommitter) CommitFiles(_ context.Context, _ []string, _ string) error {
	return f.record()
}

func (f *failingCommitter) CommitFilesShell(_ context.Context, _ []string, _ string) error {
	return f.record()
}

func (f *failingCommitter) CommitAll(_ context.Context, _ string) error {
	return f.record()
}

func (f *failingCommitter) ReloadRepo(_ context.Context) error {
	return nil
}

func (f *failingCommitter) record() error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls++

	return f.err
}

// cancelOnCommitCommitter delegates to a failingCommitter but calls cancel
// before each record. This reproduces the exact ordering where the request
// context is cancelled after the store write but before the rollback store
// write. It implements Committer explicitly (rather than embedding) so the
// cancel hook fires on every commit attempt.
type cancelOnCommitCommitter struct {
	inner  failingCommitter
	cancel context.CancelFunc
}

func (c *cancelOnCommitCommitter) CommitFile(_ context.Context, _, _ string) error {
	c.cancel()

	return c.inner.record()
}

func (c *cancelOnCommitCommitter) CommitFiles(_ context.Context, _ []string, _ string) error {
	c.cancel()

	return c.inner.record()
}

func (c *cancelOnCommitCommitter) CommitFilesShell(_ context.Context, _ []string, _ string) error {
	c.cancel()

	return c.inner.record()
}

func (c *cancelOnCommitCommitter) CommitAll(_ context.Context, _ string) error {
	c.cancel()

	return c.inner.record()
}

func (c *cancelOnCommitCommitter) ReloadRepo(_ context.Context) error {
	return nil
}

// TestApplyCardMutation_RollbackOnCommitFailure_CancelledContext verifies
// that when the request context is cancelled *after* the store write has
// landed but *before* the rollback store write, the rollback succeeds on
// a cancel-detached context and does not increment RollbackFailuresTotal.
func TestApplyCardMutation_RollbackOnCommitFailure_CancelledContext(t *testing.T) {
	svc, _, cleanup := setupTest(t)
	defer cleanup()

	ctx := context.Background()

	card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
		Title:    "Cancel Rollback Target",
		Type:     "task",
		Priority: "medium",
		Body:     "pre-mutation body",
	})
	require.NoError(t, err)

	preTitle := card.Title
	preBody := card.Body
	preState := card.State

	// Capture baseline before the mutation so we can assert
	// RollbackFailuresTotal did not increment.
	baseCount := testutil.ToFloat64(metrics.RollbackFailuresTotal)

	// Create a cancellable context and a committer that cancels it when
	// record() is called (inside processJob, after the pre-execute
	// ctx.Err() check has already passed).
	cancelCtx, cancel := context.WithCancel(context.Background())
	sentinel := errors.New("commit boom")

	committer := &cancelOnCommitCommitter{
		inner:  failingCommitter{err: sentinel},
		cancel: cancel,
	}
	failQueue := gitops.NewCommitQueueWithCommitter(committer, 0)

	t.Cleanup(func() { _ = failQueue.Close(context.Background()) })

	svc.repos[0].Queue = failQueue

	newTitle := "Should Not Stick"
	newBody := "Should not persist"

	_, err = svc.PatchCard(cancelCtx, "test-project", card.ID, PatchCardInput{
		Title:           &newTitle,
		Body:            &newBody,
		ImmediateCommit: true,
	})
	require.Error(t, err, "commit failure must propagate to caller")

	// The returned error must be the simple "git commit:" form, not the
	// "rollback failed, state inconsistent" form.
	assert.Contains(t, err.Error(), "git commit",
		"error must reference git commit")
	assert.NotContains(t, err.Error(), "rollback failed, state inconsistent",
		"error must not indicate an inconsistent state")

	// RollbackFailuresTotal must NOT have incremented: the rollback
	// succeeded on the detached context.
	gotCount := testutil.ToFloat64(metrics.RollbackFailuresTotal)
	assert.InDelta(t, baseCount, gotCount, 0.0001,
		"RollbackFailuresTotal should not increment (base=%f, got=%f)", baseCount, gotCount)

	// Card in the service cache must be rolled back to pre-mutation state.
	reloaded, err := svc.GetCard(ctx, "test-project", card.ID)
	require.NoError(t, err)
	assert.Equal(t, preTitle, reloaded.Title, "cached title should be rolled back")
	assert.Equal(t, preBody, reloaded.Body, "cached body should be rolled back")
	assert.Equal(t, preState, reloaded.State, "cached state should be unchanged")

	// Card on disk must also be rolled back. Open a fresh store to bypass
	// the cache.
	fresh, err := storage.NewFilesystemStore(svc.Repos()[0].Dir)
	require.NoError(t, err)

	onDisk, err := fresh.GetCard(ctx, "test-project", card.ID)
	require.NoError(t, err)
	assert.Equal(t, preTitle, onDisk.Title, "on-disk title must match pre-mutation snapshot")
	assert.Equal(t, preState, onDisk.State, "on-disk state must match pre-mutation snapshot")

	// Confirm the committer was actually exercised.
	committer.inner.mu.Lock()
	calls := committer.inner.calls
	committer.inner.mu.Unlock()
	assert.Positive(t, calls, "committer should have been called at least once")
}

// TestApplyCardMutation_RollbackOnCommitFailure verifies that when the
// async commit fails, the card's state in the cache + disk is restored
// to the pre-mutation snapshot and the returned error references the
// commit failure.
func TestApplyCardMutation_RollbackOnCommitFailure(t *testing.T) {
	// Bootstrap the card with a working Manager first, then swap the
	// queue to the failing committer so only the mutation's commit fails.
	svc, _, cleanup := setupTest(t)
	defer cleanup()

	ctx := context.Background()

	card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
		Title:    "Original Title",
		Type:     "task",
		Priority: "medium",
		Body:     "Original body",
	})
	require.NoError(t, err)

	preState := card.State
	preTitle := card.Title
	preBody := card.Body

	// Now swap in the failing queue so the next mutation cannot commit.
	sentinel := errors.New("commit boom")

	failing := &failingCommitter{err: sentinel}
	failQueue := gitops.NewCommitQueueWithCommitter(failing, 0)

	t.Cleanup(func() { _ = failQueue.Close(context.Background()) })

	svc.repos[0].Queue = failQueue

	// Mutate the card via PatchCard (routes through applyCardMutation).
	newTitle := "Mutated Title"
	newBody := "Mutated body"
	immediate := true

	_, err = svc.PatchCard(ctx, "test-project", card.ID, PatchCardInput{
		Title:           &newTitle,
		Body:            &newBody,
		ImmediateCommit: immediate,
	})
	require.Error(t, err, "commit failure must propagate to caller")
	require.ErrorIs(t, err, sentinel, "returned error must wrap the commit error")
	assert.Contains(t, err.Error(), "git commit")

	// Card must now read as pre-mutation.
	reloaded, err := svc.GetCard(ctx, "test-project", card.ID)
	require.NoError(t, err)
	assert.Equal(t, preTitle, reloaded.Title, "title should be rolled back")
	assert.Equal(t, preBody, reloaded.Body, "body should be rolled back")
	assert.Equal(t, preState, reloaded.State, "state should be unchanged")

	// And the failing committer must have been exercised at least once.
	failing.mu.Lock()
	calls := failing.calls
	failing.mu.Unlock()
	assert.Positive(t, calls, "failing committer should have been called")
}

// TestApplyCardMutation_RollbackOnCommitFailure_DiskConsistent asserts
// the rollback writes back to disk, not just to the in-memory cache.
func TestApplyCardMutation_RollbackOnCommitFailure_DiskConsistent(t *testing.T) {
	svc, _, cleanup := setupTest(t)
	defer cleanup()

	ctx := context.Background()

	card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
		Title:    "Original Title",
		Type:     "task",
		Priority: "medium",
	})
	require.NoError(t, err)

	preTitle := card.Title

	sentinel := errors.New("commit boom")

	failing := &failingCommitter{err: sentinel}
	failQueue := gitops.NewCommitQueueWithCommitter(failing, 0)

	t.Cleanup(func() { _ = failQueue.Close(context.Background()) })

	svc.repos[0].Queue = failQueue

	newTitle := "Mutated Title"
	_, err = svc.PatchCard(ctx, "test-project", card.ID, PatchCardInput{
		Title:           &newTitle,
		ImmediateCommit: true,
	})
	require.Error(t, err)

	// Re-open the filesystem store from scratch so we verify disk
	// content rather than any cached state.
	fresh, err := storage.NewFilesystemStore(svc.Repos()[0].Dir)
	require.NoError(t, err)

	onDisk, err := fresh.GetCard(ctx, "test-project", card.ID)
	require.NoError(t, err)
	assert.Equal(t, preTitle, onDisk.Title, "on-disk title must match pre-mutation snapshot")
}

// TestAddLogEntry_RollbackOnCommitFailure verifies AddLogEntry rolls back
// the appended activity entry when the commit fails.
func TestAddLogEntry_RollbackOnCommitFailure(t *testing.T) {
	svc, _, cleanup := setupTest(t)
	defer cleanup()

	ctx := context.Background()

	card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
		Title:    "Log Target",
		Type:     "task",
		Priority: "medium",
	})
	require.NoError(t, err)

	preLog := append([]board.ActivityEntry(nil), card.ActivityLog...)

	sentinel := errors.New("commit boom")
	failing := &failingCommitter{err: sentinel}
	failQueue := gitops.NewCommitQueueWithCommitter(failing, 0)

	t.Cleanup(func() { _ = failQueue.Close(context.Background()) })

	svc.repos[0].Queue = failQueue

	_, err = svc.AddLogEntry(ctx, "test-project", card.ID, board.ActivityEntry{
		Agent:   "human:alice",
		Action:  "commented",
		Message: "this should not stick",
	})
	require.Error(t, err)
	require.ErrorIs(t, err, sentinel)

	reloaded, err := svc.GetCard(ctx, "test-project", card.ID)
	require.NoError(t, err)
	assert.Len(t, reloaded.ActivityLog, len(preLog),
		"activity log should be rolled back to pre-mutation length")
}

// TestParentAutoTransition_FailedCommitIncrementsCounter verifies that a
// parent auto-transition that cannot commit increments the
// ParentAutoTransitionErrors counter. The child's own mutation must
// still succeed - auto-transitions are best-effort and their failure
// is surfaced via the metric, not the caller's error.
func TestParentAutoTransition_FailedCommitIncrementsCounter(t *testing.T) {
	svc, _, cleanup := setupTest(t)
	defer cleanup()

	ctx := context.Background()

	// Parent in "todo".
	parent, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
		Title:    "Parent",
		Type:     "task",
		Priority: "medium",
	})
	require.NoError(t, err)

	// Child subtask that will transition to in_progress and trigger the
	// parent auto-transition.
	child, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
		Title:    "Child",
		Type:     "task",
		Priority: "medium",
		Parent:   parent.ID,
	})
	require.NoError(t, err)

	// Claim the child so it can go in_progress.
	_, err = svc.ClaimCard(ctx, "test-project", child.ID, "agent-1")
	require.NoError(t, err)

	// Swap in a fresh metric so other tests' increments do not pollute
	// this count. Reset by grabbing the baseline value.
	base := testutil.ToFloat64(metrics.ParentAutoTransitionErrors)

	// Prime a failing queue. The child's own PatchCard will fail to
	// commit; rollback restores the card, and the parent auto-transition
	// then runs. To isolate "parent commit failure counted by metric",
	// install the failing queue AFTER the child transitions, via a
	// different pathway: transition the child via TransitionTo so its
	// commit uses the sync path (no rollback), then trigger the parent
	// transition via maybeTransitionParent with a failing queue.
	//
	// Simplest: use transitionParentDirect's call site through
	// PatchCard-on-child-to-in_progress. But with a failing queue, the
	// child commit also fails + rolls back, and the parent never
	// transitions. To get the metric bump we need the child commit to
	// succeed and only the parent commit to fail.
	//
	// Workaround: wrap a committer that fails ONLY on messages that
	// contain "auto-transitioned". The child's commit message is
	// "updated", the parent's is "auto-transitioned to in_progress".
	selective := &selectiveFailingCommitter{
		pattern: "auto-transitioned",
		err:     errors.New("parent commit boom"),
		inner:   newRealCommitter(svc.Repos()[0].Git),
	}
	selQueue := gitops.NewCommitQueueWithCommitter(selective, 0)

	t.Cleanup(func() { _ = selQueue.Close(context.Background()) })

	svc.repos[0].Queue = selQueue

	inProgress := "in_progress"
	_, err = svc.PatchCard(ctx, "test-project", child.ID, PatchCardInput{
		State:           &inProgress,
		ImmediateCommit: true,
		AgentID:         "agent-1",
	})
	require.NoError(t, err, "child transition must succeed; only parent commit fails")

	// Parent auto-transition runs under writeMu before PatchCard
	// returns, so by the time we reach here the metric has been
	// incremented.
	got := testutil.ToFloat64(metrics.ParentAutoTransitionErrors)
	assert.InDelta(t, 1.0, got-base, 0.0001,
		"ParentAutoTransitionErrors should have incremented by 1 (base=%f, got=%f)", base, got)
}

// selectiveFailingCommitter forwards to inner but returns err for any
// commit whose message contains pattern. Used to simulate "only parent
// auto-transition commits fail" in TestParentAutoTransition_FailedCommitIncrementsCounter.
type selectiveFailingCommitter struct {
	pattern string
	err     error
	inner   gitops.Committer
}

func (s *selectiveFailingCommitter) CommitFile(ctx context.Context, path, message string) error {
	if contains(message, s.pattern) {
		return s.err
	}

	return s.inner.CommitFile(ctx, path, message)
}

func (s *selectiveFailingCommitter) CommitFiles(ctx context.Context, paths []string, message string) error {
	if contains(message, s.pattern) {
		return s.err
	}

	return s.inner.CommitFiles(ctx, paths, message)
}

func (s *selectiveFailingCommitter) CommitFilesShell(ctx context.Context, paths []string, message string) error {
	if contains(message, s.pattern) {
		return s.err
	}

	return s.inner.CommitFilesShell(ctx, paths, message)
}

func (s *selectiveFailingCommitter) CommitAll(ctx context.Context, message string) error {
	if contains(message, s.pattern) {
		return s.err
	}

	return s.inner.CommitAll(ctx, message)
}

func (s *selectiveFailingCommitter) ReloadRepo(ctx context.Context) error {
	return s.inner.ReloadRepo(ctx)
}

func contains(s, substr string) bool {
	return strings.Contains(s, substr)
}

// realCommitter wraps a *gitops.Manager to satisfy the Committer interface.
type realCommitter struct {
	mgr *gitops.Manager
}

func newRealCommitter(mgr *gitops.Manager) *realCommitter { return &realCommitter{mgr: mgr} }

func (r *realCommitter) CommitFile(ctx context.Context, path, message string) error {
	return r.mgr.CommitFile(ctx, path, message)
}

func (r *realCommitter) CommitFiles(ctx context.Context, paths []string, message string) error {
	return r.mgr.CommitFiles(ctx, paths, message)
}

func (r *realCommitter) CommitFilesShell(ctx context.Context, paths []string, message string) error {
	return r.mgr.CommitFilesShell(ctx, paths, message)
}

func (r *realCommitter) CommitAll(ctx context.Context, message string) error {
	return r.mgr.CommitAll(ctx, message)
}

func (r *realCommitter) ReloadRepo(ctx context.Context) error {
	return r.mgr.ReloadRepo(ctx)
}

// TestUpdateProject_RollbackOnCommitFailure verifies that when the git
// commit for an UpdateProject write fails, the store (cache + disk) is
// restored to the pre-update config so cache, disk, and git stay in sync.
func TestUpdateProject_RollbackOnCommitFailure(t *testing.T) {
	svc, _, cleanup := setupTest(t)
	defer cleanup()

	ctx := context.Background()

	// Capture baseline config from the store before any mutation.
	pre, err := svc.GetProject(ctx, "test-project")
	require.NoError(t, err)

	preStates := append([]string(nil), pre.States...)
	preTypes := append([]string(nil), pre.Types...)
	preRepo := pre.Repo

	// Swap in a failing queue so the next project commit fails.
	sentinel := errors.New("commit boom")
	failing := &failingCommitter{err: sentinel}
	failQueue := gitops.NewCommitQueueWithCommitter(failing, 0)

	t.Cleanup(func() { _ = failQueue.Close(context.Background()) })

	svc.repos[0].Queue = failQueue

	// Attempt an update that SHOULD fail and rollback.
	input := UpdateProjectInput{
		Repo:       "git@example.com:mutated.git",
		States:     []string{"todo", "in_progress", "review", "done", "stalled", "not_planned"},
		Types:      []string{"task", "bug", "feature", "chore"},
		Priorities: []string{"low", "medium", "high"},
		Transitions: map[string][]string{
			"todo":        {"in_progress"},
			"in_progress": {"review", "todo"},
			"review":      {"done", "in_progress"},
			"done":        {"todo"},
			"stalled":     {"todo", "in_progress"},
			"not_planned": {"todo"},
		},
	}

	_, err = svc.UpdateProject(ctx, "test-project", input)
	require.Error(t, err, "commit failure must propagate to caller")
	require.ErrorIs(t, err, sentinel)
	assert.Contains(t, err.Error(), "git commit")

	// Cache + disk must read as pre-update.
	reloaded, err := svc.GetProject(ctx, "test-project")
	require.NoError(t, err)
	assert.Equal(t, preStates, reloaded.States, "states should be rolled back")
	assert.Equal(t, preTypes, reloaded.Types, "types should be rolled back")
	assert.Equal(t, preRepo, reloaded.Repo, "repo should be rolled back")

	// On-disk config must match the rolled-back state. Open a fresh store
	// so we bypass any cache and read straight from disk.
	fresh, err := storage.NewFilesystemStore(svc.Repos()[0].Dir)
	require.NoError(t, err)

	onDisk, err := fresh.GetProject(ctx, "test-project")
	require.NoError(t, err)
	assert.Equal(t, preStates, onDisk.States, "on-disk states must match pre-update snapshot")
	assert.Equal(t, preTypes, onDisk.Types, "on-disk types must match pre-update snapshot")
	assert.Equal(t, preRepo, onDisk.Repo, "on-disk repo must match pre-update snapshot")

	// Confirm the failing committer was actually invoked.
	failing.mu.Lock()
	calls := failing.calls
	failing.mu.Unlock()
	assert.Positive(t, calls, "failing committer should have been called")
}

// TestUpdateProject_RollbackRestoresPOC pins that the pre-update snapshot
// (copyProjectConfig) carries poc, so a failed commit leaves the flag as it was.
func TestUpdateProject_RollbackRestoresPOC(t *testing.T) {
	svc, _, cleanup := setupTest(t)
	defer cleanup()

	ctx := context.Background()

	sentinel := errors.New("commit boom")
	failing := &failingCommitter{err: sentinel}
	failQueue := gitops.NewCommitQueueWithCommitter(failing, 0)

	t.Cleanup(func() { _ = failQueue.Close(context.Background()) })

	svc.repos[0].Queue = failQueue

	_, err := svc.UpdateProject(ctx, "test-project", pocBaseInput(new(true)))
	require.ErrorIs(t, err, sentinel)

	cached, err := svc.GetProject(ctx, "test-project")
	require.NoError(t, err)
	assert.False(t, cached.POC, "a failed commit must roll poc back in the cache")

	fresh, err := storage.NewFilesystemStore(svc.Repos()[0].Dir)
	require.NoError(t, err)

	onDisk, err := fresh.GetProject(ctx, "test-project")
	require.NoError(t, err)
	assert.False(t, onDisk.POC, "a failed commit must roll poc back on disk")
}

// TestUpdateProject_RollbackRestoresKnowledge pins that the pre-update snapshot
// carries the knowledge fields, so a failed commit leaves them as they were.
func TestUpdateProject_RollbackRestoresKnowledge(t *testing.T) {
	svc, _, cleanup := setupTest(t)
	defer cleanup()

	ctx := context.Background()

	sentinel := errors.New("commit boom")
	failing := &failingCommitter{err: sentinel}
	failQueue := gitops.NewCommitQueueWithCommitter(failing, 0)

	t.Cleanup(func() { _ = failQueue.Close(context.Background()) })

	svc.repos[0].Queue = failQueue

	_, err := svc.UpdateProject(ctx, "test-project", knowledgeInput(new("intent"), new("payments")))
	require.ErrorIs(t, err, sentinel)

	cached, err := svc.GetProject(ctx, "test-project")
	require.NoError(t, err)
	assert.Empty(t, cached.KnowledgeProvider)
	assert.Empty(t, cached.KnowledgeScope)

	fresh, err := storage.NewFilesystemStore(svc.Repos()[0].Dir)
	require.NoError(t, err)

	onDisk, err := fresh.GetProject(ctx, "test-project")
	require.NoError(t, err)
	assert.Empty(t, onDisk.KnowledgeProvider)
	assert.Empty(t, onDisk.KnowledgeScope)
}

// TestUpdateProject_HappyPathNoRollback sanity-checks that a successful
// UpdateProject commit does not trip the rollback path.
func TestUpdateProject_HappyPathNoRollback(t *testing.T) {
	svc, _, cleanup := setupTest(t)
	defer cleanup()

	ctx := context.Background()

	input := UpdateProjectInput{
		Repo:       "git@example.com:updated.git",
		States:     []string{"todo", "in_progress", "done", "stalled", "not_planned"},
		Types:      []string{"task", "bug", "feature", "chore"},
		Priorities: []string{"low", "medium", "high"},
		Transitions: map[string][]string{
			"todo":        {"in_progress"},
			"in_progress": {"done", "todo"},
			"done":        {"todo"},
			"stalled":     {"todo", "in_progress"},
			"not_planned": {"todo"},
		},
	}

	cfg, err := svc.UpdateProject(ctx, "test-project", input)
	require.NoError(t, err)
	assert.Contains(t, cfg.Types, "chore")
	assert.Equal(t, "git@example.com:updated.git", cfg.Repo)

	// On-disk must reflect the update.
	fresh, err := storage.NewFilesystemStore(svc.Repos()[0].Dir)
	require.NoError(t, err)

	onDisk, err := fresh.GetProject(ctx, "test-project")
	require.NoError(t, err)
	assert.Contains(t, onDisk.Types, "chore")
	assert.Equal(t, "git@example.com:updated.git", onDisk.Repo)
}

// TestDeleteProject_RollbackOnCommitFailure verifies that when the git
// commit for a DeleteProject write fails, the project directory and the
// store index are restored so cache, disk, and git stay consistent.
func TestDeleteProject_RollbackOnCommitFailure(t *testing.T) {
	svc, _, cleanup := setupTest(t)
	defer cleanup()

	ctx := context.Background()

	// Create a template file so the snapshot-and-restore path exercises
	// more than just .board.yaml.
	tmplDir := filepath.Join(svc.Repos()[0].Dir, "test-project", "templates")
	require.NoError(t, os.MkdirAll(tmplDir, 0o755))

	tmplPath := filepath.Join(tmplDir, "task.md")
	tmplContents := []byte("# Template body\nFrom rollback test\n")
	require.NoError(t, os.WriteFile(tmplPath, tmplContents, 0o644))

	// Baseline on-disk config to compare against after rollback.
	preCfg, err := svc.GetProject(ctx, "test-project")
	require.NoError(t, err)

	// Swap in a failing queue.
	sentinel := errors.New("commit boom")
	failing := &failingCommitter{err: sentinel}
	failQueue := gitops.NewCommitQueueWithCommitter(failing, 0)

	t.Cleanup(func() { _ = failQueue.Close(context.Background()) })

	svc.repos[0].Queue = failQueue

	cleaner := &recordingRowCleaner{}
	svc.SetModelRowCleaner(cleaner)

	err = svc.DeleteProject(ctx, "test-project")
	require.Error(t, err, "commit failure must propagate to caller")
	require.ErrorIs(t, err, sentinel)
	assert.Contains(t, err.Error(), "git commit")
	assert.Empty(t, cleaner.deleted(), "a rolled-back delete keeps the model rows")

	// Project should still be retrievable from the service (cache restored).
	reloaded, err := svc.GetProject(ctx, "test-project")
	require.NoError(t, err, "project should still exist after failed delete")
	assert.Equal(t, preCfg.Name, reloaded.Name)
	assert.Equal(t, preCfg.Prefix, reloaded.Prefix)
	assert.Equal(t, preCfg.States, reloaded.States)

	// On-disk .board.yaml must be back.
	boardPath := filepath.Join(svc.Repos()[0].Dir, "test-project", ".board.yaml")

	info, err := os.Stat(boardPath)
	require.NoError(t, err, ".board.yaml should be restored on disk")
	assert.False(t, info.IsDir())

	// Template file must be back with the same contents.
	restoredTmpl, err := os.ReadFile(tmplPath)
	require.NoError(t, err, "template file should be restored on disk")
	assert.Equal(t, tmplContents, restoredTmpl, "template contents must match pre-delete snapshot")

	// A fresh store opened on the same dir must still see the project
	// (confirms on-disk layout is a valid project).
	fresh, err := storage.NewFilesystemStore(svc.Repos()[0].Dir)
	require.NoError(t, err)

	onDisk, err := fresh.GetProject(ctx, "test-project")
	require.NoError(t, err)
	assert.Equal(t, preCfg.Name, onDisk.Name)

	// Failing committer must have been exercised.
	failing.mu.Lock()
	calls := failing.calls
	failing.mu.Unlock()
	assert.Positive(t, calls, "failing committer should have been called")
}

// TestDeleteProject_HappyPathNoRollback sanity-checks that a successful
// DeleteProject commit does not leak snapshot state back to disk.
func TestDeleteProject_HappyPathNoRollback(t *testing.T) {
	svc, boardsDir := setupEmptyTest(t)
	ctx := context.Background()

	// Wire a real commit queue so the DeleteProject routes through it on
	// the happy path (matching production setup).
	gitMgr := svc.Repos()[0].Git
	queue := gitops.NewCommitQueue(gitMgr, 0)

	t.Cleanup(func() { _ = queue.Close(context.Background()) })

	svc.repos[0].Queue = queue

	// Create a project. CreateProject auto-commits via CommitAll directly
	// (not through the queue) - this is fine for test setup.
	input := validCreateProjectInput()
	_, err := svc.CreateProject(ctx, input)
	require.NoError(t, err)

	// Delete it. Should commit cleanly.
	err = svc.DeleteProject(ctx, "my-project")
	require.NoError(t, err)

	// On-disk project dir must be gone.
	_, statErr := os.Stat(filepath.Join(boardsDir, "my-project"))
	assert.True(t, os.IsNotExist(statErr), "project directory must be removed")

	// Service layer must not find the project anymore.
	_, err = svc.GetProject(ctx, "my-project")
	assert.ErrorIs(t, err, storage.ErrProjectNotFound)
}
