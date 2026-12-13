// Package service provides the CardService orchestration layer.
// It coordinates storage, git operations, lock management, event publishing,
// and state machine validation for all card mutations.
//
// The package is split across several files along domain axes:
//
//   - service.go           - CardService struct, constructor, lifecycle
//     accessors, TransitionTo and TransitionToAs orchestrator, HealthCheck.
//   - service_cards.go     - Card CRUD + applyCardMutation driver + helpers.
//   - service_projects.go  - Project CRUD + config accessors.
//   - service_locks.go     - Claim/Release/Heartbeat + stall detection.
//   - service_usage.go     - Token usage + cost aggregation/recalculation.
//   - service_worker.go    - Worker lifecycle (push, review attempts, status,
//     promote-to-autonomous).
//   - service_dashboard.go - GetDashboard.
//   - service_transitions.go - Parent auto-transitions + state-change side
//     effects shared between the card write path and TransitionTo.
//   - service_validation.go  - Dependency/reference validators.
//   - service_git.go         - enqueueCardCommit / awaitCommit /
//     flushDeferredCommit / cardPath.
package service

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mhersson/contextmatrix/internal/backend/sessionlog"
	"github.com/mhersson/contextmatrix/internal/board"
	"github.com/mhersson/contextmatrix/internal/clock"
	"github.com/mhersson/contextmatrix/internal/ctxlog"
	"github.com/mhersson/contextmatrix/internal/events"
	"github.com/mhersson/contextmatrix/internal/storage"
)

const (
	// maxReviewAttempts caps the review_attempts counter as defense-in-depth.
	maxReviewAttempts = board.MaxReviewAttempts

	// Field length limits to prevent abuse.
	maxTitleLen = 500
	maxBodyLen  = 512 * 1024 // 512 KB
	maxLabelLen = 100
	maxLabels   = 50
	// MaxDependsOn caps a card's depends_on list.
	MaxDependsOn  = 50
	maxAgentIDLen = 256
	maxLogMessage = 2000
	maxLogAction  = 200
	// maxAssigneeLen caps the informational assignee label. Usernames are
	// <=32 chars by regex; the extra headroom covers hand-edited YAML.
	maxAssigneeLen = 64
)

// CardService orchestrates all card operations by coordinating
// storage, git, lock management, events, and validation.
//
// A CardService must be built through NewCardServiceRepos: the repo resolver
// (repoOf/repoNamed in service_repos.go) assumes at least one repository and
// indexes s.repos[0] unguarded, so a zero-value struct literal panics on the
// first read or write that resolves a repo.
type CardService struct {
	store          storage.Store
	bus            *events.Bus
	tokenCosts     map[string]ModelRate
	catalogRate    func(model string) (ModelRate, bool)        // optional catalog-backed fallback
	modelValidator func(ctx context.Context, slug string) bool // optional catalog-backed pin validation

	// repos are the boards repositories in config order; repoIndex maps a
	// name to its bundle. Every git, queue, directory, flag, runner, lease
	// and lock-manager read goes through repoOf or repoNamed.
	repos     []*BoardsRepo
	repoIndex map[string]*BoardsRepo

	// heartbeatTimeout is shared by every lock manager (validated at
	// construction).
	heartbeatTimeout time.Duration

	// writeMu serializes all card mutations (create, update, patch, delete,
	// claim, release, heartbeat, log). This prevents races like two agents
	// claiming the same card simultaneously. LockWrites / UnlockWrites expose
	// it for the gitsync layer to suspend mutations during pull+rebuild.
	writeMu sync.Mutex

	// deferredPaths tracks card file paths awaiting a deferred commit.
	// Key is card ID; value is the list of relative file paths modified.
	// Protected by writeMu (always held during card mutations).
	deferredPaths map[string][]string

	// telemetryMu guards phaseStarts and runStarts, the in-memory timers
	// behind the phase-duration and card-run Prometheus metrics. Separate
	// from writeMu: observations run after commits land, outside the write
	// lock. Both maps are keyed project/cardID and best-effort (lost on
	// restart - see service_telemetry.go).
	telemetryMu sync.Mutex
	phaseStarts map[string]phaseStart
	runStarts   map[string]time.Time

	validator *board.Validator

	// clk is the clock driving the timeout-checker ticker, adopted from the
	// lock managers; tests inject a fake clock through lock.NewManagerWithClock.
	clk clock.Clock

	// sessionManager is optional; when non-nil it is notified of worker lifecycle
	// transitions (running → Start, terminal → Stop) so the per-card SSE buffer
	// stays in sync with actual execution state.
	sessionManager *sessionlog.Manager

	// taskBackendName is the active task backend's name, used to attribute
	// backend-generated activity-log entries and boards-repo commits to the
	// backend that actually did the work. Empty defaults to "backend" via
	// backendAuthor() (no-backend / test-fixture case).
	taskBackendName string

	// stalledFn is called on each timeout-checker tick to process stalled cards.
	// Defaults to s.processStalled; overridable in tests to inject panics.
	stalledFn func(ctx context.Context) error

	// validateStalledCardFn validates the post-mutation card on the stall
	// path. Defaults to s.validator.ValidateCard(cfg, card); overridable in
	// tests to inject stricter card-level invariants (e.g. assigned_agent
	// must be empty when state==stalled).
	validateStalledCardFn func(cfg *board.ProjectConfig, card *board.Card) error

	// chatCostSummarizer is optional. When non-nil, GetDashboard calls
	// GetChatCostSummary and populates the chat-cost fields on the
	// DashboardData response. Wired via SetChatCostSummarizer after both the
	// CardService and chat.Manager have been constructed.
	//
	// Stored as atomic.Pointer so SetChatCostSummarizer (called once at startup)
	// and GetDashboard (called concurrently per HTTP request) do not race under
	// the Go memory model. The pointer-to-interface pattern avoids the
	// same-concrete-type restriction of atomic.Value.
	chatCostSummarizer atomic.Pointer[ChatCostSummarizer]

	// playbooks is optional; when non-nil card reads annotate InPlaybooks
	// from it and reopens are checked against its runs. Wired via
	// SetPlaybookLister once at startup, before serving.
	playbooks PlaybookLister

	// parkResets is optional; when non-nil it holds the usage-limit reset
	// times of parked cards. Wired via SetParkResetStore once at startup.
	parkResets ParkResetStore
	// sentinelMarks is optional; when non-nil it supplies the cards' Sentinel marks.
	sentinelMarks SentinelMarkSource

	// editSnapshots is optional; when non-nil a run's own writes keep its
	// launch snapshot current. Wired via SetEditSnapshotStore at startup.
	editSnapshots EditSnapshotStore

	// modelRowCleaner is optional; when non-nil a deleted project's model
	// rows go with it. Wired via SetModelRowCleaner at startup.
	modelRowCleaner ModelRowCleaner

	// Per-project caches
	mu      sync.RWMutex
	configs map[string]*board.ProjectConfig
}

// PlaybookLister is the slice of the playbook store card reads need to
// annotate playbook membership, and state changes need to refuse a reopen
// during a run. Implemented by storage.FilesystemPlaybookStore.
type PlaybookLister interface {
	List(ctx context.Context) ([]*board.Playbook, error)
}

// SetPlaybookLister wires the playbook store into card reads and state
// changes. Nil-safe: without a lister, InPlaybooks stays empty and no reopen
// is refused.
func (s *CardService) SetPlaybookLister(l PlaybookLister) {
	s.playbooks = l
}

// ParkResetStore keeps the reset time of the usage limit that parked a card.
// It is instance-local state, never card YAML.
type ParkResetStore interface {
	PutParkReset(ctx context.Context, project, cardID string, resetsAt time.Time) error
	ClearParkReset(ctx context.Context, project, cardID string) error
	ParkResets(ctx context.Context, project string) (map[string]board.ParkReset, error)
}

// SetParkResetStore wires the usage-limit reset store. Nil-safe: without one,
// no reset time is kept or shown.
func (s *CardService) SetParkResetStore(st ParkResetStore) {
	s.parkResets = st
}

// ModelRowCleaner drops a project's model rows, which are instance-local
// state in ops.db, never board YAML.
type ModelRowCleaner interface {
	DeleteProjectModelRows(ctx context.Context, project string) error
}

// SetModelRowCleaner wires the cleanup that follows a project delete.
// Nil-safe: without one, a delete leaves the project's model rows alone.
func (s *CardService) SetModelRowCleaner(c ModelRowCleaner) {
	s.modelRowCleaner = c
}

// SentinelMarkSource gives the Sentinel mark of each of cards, which belong to
// project, that has one. It must not list cards: the service lists them while enriching.
type SentinelMarkSource interface {
	SentinelMarks(ctx context.Context, project string, cards []*board.Card) (map[string]board.SentinelMark, error)
}

// SetSentinelMarks wires the Sentinel mark source. Nil-safe: without one, no
// card carries a mark.
func (s *CardService) SetSentinelMarks(src SentinelMarkSource) {
	s.sentinelMarks = src
}

// enrichSentinelMarks sets Sentinel on the cards that have a mark.
// Best-effort: the mark is presentation, so a failure leaves the cards unmarked.
func (s *CardService) enrichSentinelMarks(ctx context.Context, project string, cards ...*board.Card) {
	if s.sentinelMarks == nil || len(cards) == 0 {
		return
	}

	marks, err := s.sentinelMarks.SentinelMarks(ctx, project, cards)
	if err != nil {
		ctxlog.Logger(ctx).Warn("sentinel mark enrichment skipped", "project", project, "error", err)

		return
	}

	for _, c := range cards {
		if m, ok := marks[c.ID]; ok {
			c.Sentinel = &m
		}
	}
}

// EditSnapshotStore keeps a card's launch snapshot current with its worker's own writes.
type EditSnapshotStore interface {
	RefreshEditSnapshot(ctx context.Context, project, cardID string, snap board.EditSnapshot) error
}

// SetEditSnapshotStore wires the launch snapshot store. Nil-safe: without
// one, worker writes leave no snapshot trace.
func (s *CardService) SetEditSnapshotStore(st EditSnapshotStore) {
	s.editSnapshots = st
}

// refreshEditSnapshot records card as the launch snapshot after a write by
// its non-human claim holder. Best-effort: a stale snapshot only makes the
// card read as edited.
func (s *CardService) refreshEditSnapshot(ctx context.Context, card *board.Card) {
	if s.editSnapshots == nil {
		return
	}

	if err := s.editSnapshots.RefreshEditSnapshot(ctx, card.Project, card.ID, board.TakeEditSnapshot(card)); err != nil {
		slog.Warn("refresh edit snapshot", "project", card.Project, "card", card.ID, "error", err)
	}
}

// enrichParkResets sets ParkResetsAt on the parked cards of one project with
// a single store lookup. Best-effort: a failure leaves the field empty.
func (s *CardService) enrichParkResets(ctx context.Context, project string, cards ...*board.Card) {
	if s.parkResets == nil {
		return
	}

	var parked bool

	for _, c := range cards {
		if c.WorkerStatus == "parked" {
			parked = true

			break
		}
	}

	if !parked {
		return
	}

	resets, err := s.parkResets.ParkResets(ctx, project)
	if err != nil {
		ctxlog.Logger(ctx).Warn("park reset enrichment skipped", "project", project, "error", err)

		return
	}

	for _, c := range cards {
		if r, ok := resets[c.ID]; ok && c.WorkerStatus == "parked" && !c.CreatedAfter(r.RecordedAt) {
			c.ParkResetsAt = &r.ResetsAt
		}
	}
}

// SetChatCostSummarizer wires a ChatCostSummarizer into the service. Nil-safe:
// passing nil disables the chat-cost branch in GetDashboard. Safe to call
// concurrently with GetDashboard - the value is stored atomically.
func (s *CardService) SetChatCostSummarizer(cs ChatCostSummarizer) {
	if cs == nil {
		s.chatCostSummarizer.Store(nil)
	} else {
		s.chatCostSummarizer.Store(&cs)
	}
}

// chatCostSummarizerOrNil returns the current ChatCostSummarizer, or nil if
// none has been set. It dereferences the atomic pointer so callers receive a
// plain interface value without exposing the pointer-to-interface indirection.
func (s *CardService) chatCostSummarizerOrNil() ChatCostSummarizer {
	p := s.chatCostSummarizer.Load()
	if p == nil {
		return nil
	}

	return *p
}

// SetSessionManager registers the session manager used for worker lifecycle
// hooks.  Must be called before the server starts accepting requests.
// Passing nil disables lifecycle notifications.
func (s *CardService) SetSessionManager(m *sessionlog.Manager) {
	s.sessionManager = m
}

// SetTaskBackendName records the active task backend's name so backend-
// generated audit-trail entries are attributed to it. Must be called before
// the server starts accepting requests. Empty / never-called defaults to
// "backend" (see backendAuthor).
func (s *CardService) SetTaskBackendName(name string) {
	s.taskBackendName = name
}

// backendAuthor returns the author label for backend-generated activity-log
// entries and commits: the active task backend's name, or the neutral
// "backend" when unset (the no-backend / test-fixture case).
func (s *CardService) backendAuthor() string {
	if s.taskBackendName == "" {
		return "backend"
	}

	return s.taskBackendName
}

// ClearCaches resets the per-project config cache. Called after a git pull
// that may have changed project files.
func (s *CardService) ClearCaches() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.configs = make(map[string]*board.ProjectConfig)
}

// OwnsClaim reports whether agentID holds card's claim as seen from this
// instance. On a private repo the agent ID alone decides. Every ownership
// check goes through it.
func (s *CardService) OwnsClaim(card *board.Card, agentID string) bool {
	return card.ClaimHeldBy(agentID, s.instanceFor(card.Project))
}

// ClaimedElsewhere reports whether another instance granted card's claim.
// Always false for a card in a private repo.
func (s *CardService) ClaimedElsewhere(card *board.Card) bool {
	return card.ClaimedElsewhere(s.instanceFor(card.Project))
}

// overlayLiveness replaces each card's file heartbeat with the live beat of
// its repo's lock manager when that is newer. Every read path calls it so
// the UI, the health tool and the dashboard see the same liveness the stall
// checker does. A no-op for cards in a private repo: no live beat is ever
// recorded there, so the file value is already authoritative.
func (s *CardService) overlayLiveness(cards ...*board.Card) {
	for _, c := range cards {
		r := s.repoOf(c.Project)
		if r.sharedClaims() {
			c.LastHeartbeat = r.Lock.LastBeat(c)
		}
	}
}

// LockWrites acquires the write mutex, preventing all card mutations, and
// quiesces the named repo's commit queue. Exposed for the gitsync layer,
// which must suspend writes across the repository operation it is about to
// run on that repo: a rebase on a private one, a merge on a shared one.
// Only that repo's queue is touched; a sync cycle of one repo never waits
// on another repo's commits.
//
// How much is waited out depends on the repo:
//
//   - Shared: the drain is total. Every queued commit of the repo runs
//     before this returns, because the merge that follows has to see a
//     fully committed tree. Best-effort within a 30 s budget - on expiry
//     this logs and returns anyway, so a caller that needs certainty checks
//     IsClean rather than trusting the return.
//   - Otherwise: only the commits already executing are waited out.
//     Buffered ones stay queued and run after UnlockWrites, which is
//     sufficient for a rebase.
//
// Ordering constraint owed to the caller: a caller that also locks
// PlaybookService must take PlaybookService.LockWrites first. A playbook
// mutation awaits its own commit while holding the playbook lock; if that
// job lands in a queue this method has already paused, the playbook lock
// is held until UnlockWrites, which the caller only reaches after acquiring
// it. Empty repo means the first configured one.
func (s *CardService) LockWrites(repo string) {
	s.writeMu.Lock()

	r, err := s.repoNamed(repo)
	if err != nil {
		slog.Warn("lock writes: unknown boards repo, no commit queue quiesced", "repo", repo)

		return
	}

	if r.Queue == nil {
		return
	}

	// The lock is already held so no card write can enqueue a fresh job
	// while we wait; the budget bounds a wedged commit.
	drainCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if r.Shared {
		if err := r.Queue.Drain(drainCtx); err != nil {
			slog.Warn("lock writes: commit queue drain incomplete", "repo", r.Name, "error", err)
		}

		return
	}

	r.Queue.Pause()
	// Best-effort drain: give in-flight commits a short window to finish
	// so the subsequent shell rebase/push does not collide on .git/index.lock.
	_ = r.Queue.AwaitIdle(drainCtx)
}

// UnlockWrites resumes the named repo's commit queue and releases the write
// mutex. Paired with LockWrites; the resume happens before the release so
// no fresh write finds the queue paused.
func (s *CardService) UnlockWrites(repo string) {
	if r, err := s.repoNamed(repo); err == nil && r.Queue != nil {
		r.Queue.Resume()
	}

	s.writeMu.Unlock()
}

func (s *CardService) HeartbeatTimeout() time.Duration {
	return s.heartbeatTimeout
}

// Now returns the current time from the service's injected clock. Diagnostics
// (e.g. the check_agent_health MCP tool) use this to share the single monotonic
// reading the stall subsystem reads, instead of calling time.Now() directly.
func (s *CardService) Now() time.Time {
	return s.clk.Now()
}

// Clock exposes the service's time source. Callers that schedule their own
// timers against card timing (the blocking await_subtasks wait, which also
// refreshes claim heartbeats) must share this clock: running them on a
// different one reintroduces exactly the drift NewCardServiceRepos avoids by
// adopting the lock managers' clock.
func (s *CardService) Clock() clock.Clock {
	return s.clk
}

// TransitionTo walks the shortest path of state transitions to reach targetState.
// Each step validates, persists, commits, and publishes an event. Validation,
// the in-memory mutation, the store write, and the commit enqueue all happen
// under writeMu; writeMu is then released before the commit is awaited so a
// slow commit cannot block other concurrent writers. Per-project commit
// ordering is preserved by the commit queue's per-project worker.
// Returns the card in its final state, or an error if any step fails.
func (s *CardService) TransitionTo(ctx context.Context, project, cardID, targetState string) (*board.Card, error) {
	return s.transitionTo(ctx, project, cardID, targetState, "", nil)
}

// TransitionToAs walks the same path as TransitionTo under agentID, and only
// while the card's updated time still equals expectUpdated: a write since the
// caller read the card refuses it with ErrCardChanged.
func (s *CardService) TransitionToAs(
	ctx context.Context, project, cardID, targetState, agentID string, expectUpdated time.Time,
) (*board.Card, error) {
	return s.transitionTo(ctx, project, cardID, targetState, agentID, &expectUpdated)
}

// transitionTo walks to targetState under agentID, "" meaning system, guarded
// on expectUpdated when it is set.
func (s *CardService) transitionTo(
	ctx context.Context, project, cardID, targetState, agentID string, expectUpdated *time.Time,
) (*board.Card, error) {
	cardID = strings.ToUpper(cardID)

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	card, err := s.store.GetCard(ctx, project, cardID)
	if err != nil {
		return nil, fmt.Errorf("get card: %w", err)
	}

	if expectUpdated != nil && !card.Updated.Equal(*expectUpdated) {
		return nil, ErrCardChanged
	}

	if card.State == targetState {
		s.enrichDependenciesMet(ctx, card)

		return card, nil
	}

	cfg, err := s.getConfig(ctx, project)
	if err != nil {
		return nil, fmt.Errorf("get project config: %w", err)
	}

	path, err := s.validator.FindShortestPath(cfg, card.State, targetState)
	if err != nil {
		return nil, fmt.Errorf("find transition path: %w", err)
	}

	for _, state := range path {
		card, err = s.transitionStep(ctx, project, cardID, state, agentID, cfg)
		if err != nil {
			return nil, err
		}
	}

	s.maybeTransitionParent(ctx, card)
	s.enrichDependenciesMet(ctx, card)

	return card, nil
}

// transitionStep performs one lock/release/await cycle in the multi-step
// transition path. It must be called with writeMu held, and it returns with
// writeMu held. The card is always reloaded at the start so concurrent writes
// that landed during a previous step's commit await are not clobbered.
func (s *CardService) transitionStep(
	ctx context.Context,
	project, cardID, state, agentID string,
	cfg *board.ProjectConfig,
) (*board.Card, error) {
	// Always reload under writeMu so concurrent writes that landed while
	// writeMu was released for the previous step's commit await are not
	// silently clobbered by a stale in-memory copy.
	card, err := s.store.GetCard(ctx, project, cardID)
	if err != nil {
		return nil, fmt.Errorf("get card: %w", err)
	}

	if err := s.fenced(card); err != nil {
		return nil, fmt.Errorf("transition card: %w", err)
	}

	oldState := card.State

	if err := s.validator.ValidateTransition(cfg, oldState, state); err != nil {
		return nil, fmt.Errorf("validate transition: %w", err)
	}

	if err := s.refuseReopenDuringRun(ctx, card, oldState, state); err != nil {
		return nil, err
	}

	if state == board.StateInProgress {
		met, blockers := s.checkDependencies(ctx, project, card.DependsOn)
		if !met {
			return nil, dependencyError(state, blockers)
		}
	}

	// Snapshot the pre-step card for rollback on commit failure.
	// Earlier successful steps in the path are left committed (they
	// have their own git records); only the failing step rolls back.
	stepSnapshot, err := s.store.GetCard(ctx, project, cardID)
	if err != nil {
		return nil, fmt.Errorf("get card snapshot: %w", err)
	}

	card.State = state
	card.Updated = s.clk.Now()

	appendStateChangeLog(card, oldState, state, agentID, card.Updated)

	// State-change invariants: see applyTerminalInvariants.
	s.applyTerminalInvariants(project, card, oldState)

	if err := s.validator.ValidateCard(cfg, card); err != nil {
		return nil, fmt.Errorf("validate card: %w", err)
	}

	if err := s.store.UpdateCard(ctx, project, card); err != nil {
		return nil, fmt.Errorf("update card: %w", err)
	}

	// Enqueue under writeMu so the per-project worker preserves order
	// with any other write that is racing for the same project.
	commitDone, notify := s.enqueueCardCommitFor(ctx, stepSnapshot, project, cardID, agentID, "transitioned to "+state)

	// Flush deferred commits on not_planned/review under writeMu so
	// the shared deferredPaths map stays serialized; the flush itself
	// is enqueued through the queue so its execution is ordered after
	// the main commit by the per-project worker.
	s.applyStateChangeSideEffects(ctx, card, true)

	// Release writeMu before awaiting so a slow commit does not stall
	// other writers. Per-project worker ordering still guarantees the
	// commit lands in enqueue order.
	s.writeMu.Unlock()

	if err := s.awaitCommit(s.repoOf(project), commitDone, notify); err != nil {
		s.writeMu.Lock()
		rollbackErr := s.rollbackCardOnCommitFailure(ctx, project, stepSnapshot, err)

		return nil, rollbackErr
	}

	// System-driven paths pass no agent. Tag the SSE event with "system"
	// then, so consumers that filter by agent (e.g. NowRail) don't drop
	// these silently - and the displayed agent matches the stamp
	// appendStateChangeLog writes into the activity log.
	s.bus.Publish(events.Event{
		Type:      events.CardStateChanged,
		Project:   project,
		CardID:    cardID,
		Agent:     cmp.Or(agentID, "system"),
		Timestamp: card.Updated,
		Data: map[string]any{
			"old_state": oldState,
			"new_state": state,
		},
	})

	// Re-acquire writeMu for the next iteration (or the post-loop
	// parent auto-transition + dependency enrichment, both of which
	// need writeMu held).
	s.writeMu.Lock()

	return card, nil
}

// CheckResult holds the outcome of a single health check.
type CheckResult struct {
	Name string
	OK   bool
	Err  error
}

// HealthCheck runs a set of dependency checks and returns one CheckResult per check.
// All checks are always run regardless of individual failures.
func (s *CardService) HealthCheck(ctx context.Context) []CheckResult {
	results := make([]CheckResult, 0, 2+len(s.repos))

	// Check 1: store - list projects to verify the filesystem store is accessible.
	_, err := s.store.ListProjects(ctx)
	results = append(results, CheckResult{
		Name: "store",
		OK:   err == nil,
		Err:  err,
	})

	// Check 2: git - one per boards repo. The first keeps the plain "git"
	// name so a single-repo instance reports exactly what it did before.
	for i, r := range s.repos {
		name := "git"
		if i > 0 {
			name = "git:" + r.Name
		}

		var gitErr error
		if r.Git == nil {
			gitErr = fmt.Errorf("git manager not configured")
		} else {
			gitErr = r.Git.CheckReadable()
		}

		results = append(results, CheckResult{Name: name, OK: gitErr == nil, Err: gitErr})
	}

	// Check 3: session_log - always ok; nil means no task backend (healthy),
	// non-nil means it is operational.
	results = append(results, CheckResult{
		Name: "session_log",
		OK:   true,
	})

	return results
}
