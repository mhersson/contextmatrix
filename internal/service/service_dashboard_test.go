package service

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	protocol "github.com/mhersson/contextmatrix-protocol"
	"github.com/mhersson/contextmatrix/internal/board"
	"github.com/mhersson/contextmatrix/internal/clock"
	"github.com/mhersson/contextmatrix/internal/events"
	"github.com/mhersson/contextmatrix/internal/githubauth"
	"github.com/mhersson/contextmatrix/internal/gitops"
	"github.com/mhersson/contextmatrix/internal/lock"
	"github.com/mhersson/contextmatrix/internal/storage"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetDashboard_ShippedWindowCounts(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 5, 17, 12, 0, 0, 0, time.UTC)

	svc, project, cleanup := setupDashboardServiceAt(t, now)
	t.Cleanup(cleanup)

	// 3 cards shipped in last 7d, 5 shipped in the prior 7d (8-14d ago).
	backdateDone(ctx, t, svc, project, "a1", now.Add(-2*24*time.Hour))
	backdateDone(ctx, t, svc, project, "a2", now.Add(-5*24*time.Hour))
	backdateDone(ctx, t, svc, project, "a3", now.Add(-6*24*time.Hour))

	for i := 4; i <= 8; i++ {
		backdateDone(ctx, t, svc, project, fmt.Sprintf("b%d", i), now.Add(-9*24*time.Hour))
	}

	data, err := svc.GetDashboard(ctx, project)
	require.NoError(t, err)
	assert.Equal(t, 3, data.CardsCompletedLast7d)
	assert.Equal(t, 5, data.CardsCompletedPrior7d)
}

func TestGetDashboard_InFlightSparkline_FromStateChanged(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 5, 17, 12, 0, 0, 0, time.UTC)

	svc, project, cleanup := setupDashboardServiceAt(t, now)
	t.Cleanup(cleanup)

	// Card A: created 6 days ago, transitioned to in_progress 5 days ago,
	// still in_progress today. Should count for in_flight on days -5..0.
	cardA, err := svc.CreateCard(ctx, project, CreateCardInput{
		Title: "active long", Type: "task", Priority: "medium",
	})
	require.NoError(t, err)

	refreshA, err := svc.GetCard(ctx, project, cardA.ID)
	require.NoError(t, err)

	refreshA.Created = now.Add(-6 * 24 * time.Hour)
	refreshA.State = board.StateInProgress
	refreshA.Updated = now.Add(-5 * 24 * time.Hour)
	refreshA.ActivityLog = []board.ActivityEntry{
		{
			Agent:     "human:test",
			Timestamp: now.Add(-5 * 24 * time.Hour),
			Action:    board.StateChangedAction,
			Message:   "todo -> in_progress",
		},
	}
	require.NoError(t, svc.store.UpdateCard(ctx, project, refreshA))

	// Card B: created 3 days ago, transitioned to in_progress 2 days ago,
	// then to done 1 day ago. Should count for in_flight only on day -2.
	cardB, err := svc.CreateCard(ctx, project, CreateCardInput{
		Title: "shipped quick", Type: "task", Priority: "medium",
	})
	require.NoError(t, err)

	refreshB, err := svc.GetCard(ctx, project, cardB.ID)
	require.NoError(t, err)

	refreshB.Created = now.Add(-3 * 24 * time.Hour)
	refreshB.State = board.StateDone
	refreshB.Updated = now.Add(-1 * 24 * time.Hour)
	refreshB.ActivityLog = []board.ActivityEntry{
		{
			Agent:     "human:test",
			Timestamp: now.Add(-2 * 24 * time.Hour),
			Action:    board.StateChangedAction,
			Message:   "todo -> in_progress",
		},
		{
			Agent:     "human:test",
			Timestamp: now.Add(-1 * 24 * time.Hour),
			Action:    board.StateChangedAction,
			Message:   "in_progress -> done",
		},
	}
	require.NoError(t, svc.store.UpdateCard(ctx, project, refreshB))

	data, err := svc.GetDashboard(ctx, project)
	require.NoError(t, err)

	// Sample indexes: 0 = day-7, ..., 7 = today.
	// Card A was in_progress on days -5..0 (indexes 2..7).
	// Card B was in_progress only on day -2 (index 5).
	for i := 0; i <= 1; i++ {
		assert.Equal(t, 0, data.MetricSeries.InFlight[i], "in_flight[%d]", i)
	}

	for i := 2; i <= 4; i++ {
		assert.Equal(t, 1, data.MetricSeries.InFlight[i], "in_flight[%d]", i)
	}

	assert.Equal(t, 2, data.MetricSeries.InFlight[5], "in_flight[5] (both cards in_progress)")

	for i := 6; i <= 7; i++ {
		assert.Equal(t, 1, data.MetricSeries.InFlight[i], "in_flight[%d]", i)
	}
}

func TestGetDashboard_ShippedSparkline(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 5, 17, 12, 0, 0, 0, time.UTC)

	svc, project, cleanup := setupDashboardServiceAt(t, now)
	t.Cleanup(cleanup)

	// Place 1 card on day-2 (i.e. 2 days ago) and 2 cards on today.
	// Using 11:00 keeps the timestamps inside the day buckets regardless
	// of small drift from now (12:00).
	backdateDone(ctx, t, svc, project, "old", now.Add(-2*24*time.Hour).Add(-1*time.Hour))
	backdateDone(ctx, t, svc, project, "today-a", now.Add(-1*time.Hour))
	backdateDone(ctx, t, svc, project, "today-b", now.Add(-30*time.Minute))

	data, err := svc.GetDashboard(ctx, project)
	require.NoError(t, err)

	require.Len(t, data.MetricSeries.Shipped, MetricSeriesDays)
	// today is the last slot
	assert.Equal(t, 2, data.MetricSeries.Shipped[MetricSeriesDays-1])
	// 2 days ago is the third-to-last slot
	assert.Equal(t, 1, data.MetricSeries.Shipped[MetricSeriesDays-3])
}

// setupDashboardServiceAt creates a CardService with a FakeClock pinned to
// now, plus a single test project. The returned cleanup closes the commit queue.
func setupDashboardServiceAt(t *testing.T, now time.Time) (*CardService, string, func()) {
	t.Helper()

	tmpDir := t.TempDir()
	boardsDir := filepath.Join(tmpDir, "boards")
	require.NoError(t, os.MkdirAll(boardsDir, 0o755))

	project := "dash-project"
	projectDir := filepath.Join(boardsDir, project)
	require.NoError(t, os.MkdirAll(filepath.Join(projectDir, "tasks"), 0o755))

	cfg := &board.ProjectConfig{
		Name:       project,
		Prefix:     "D",
		NextID:     1,
		States:     []string{board.StateTodo, board.StateInProgress, board.StateDone, board.StateStalled, board.StateNotPlanned},
		Types:      []string{"task"},
		Priorities: []string{"low", "medium", "high"},
		Transitions: map[string][]string{
			board.StateTodo:       {board.StateInProgress, board.StateNotPlanned},
			board.StateInProgress: {board.StateDone, board.StateTodo, board.StateStalled},
			board.StateDone:       {board.StateTodo},
			board.StateStalled:    {board.StateTodo, board.StateInProgress},
			board.StateNotPlanned: {board.StateTodo},
		},
	}
	require.NoError(t, board.SaveProjectConfig(projectDir, cfg))

	store, err := storage.NewFilesystemStore(boardsDir)
	require.NoError(t, err)

	p, err := githubauth.NewPATProvider("test-token")
	require.NoError(t, err)

	gitMgr, err := gitops.NewManager(boardsDir, "", "test", p)
	require.NoError(t, err)

	fake := clock.Fake(now)
	bus := events.NewBus()
	lockMgr := lock.NewManagerWithClock(store, 30*time.Minute, fake)

	commitQueue := gitops.NewCommitQueue(gitMgr, 0)
	svc := newTestCardService(t, store, bus, nil, &BoardsRepo{
		Git:           gitMgr,
		Dir:           boardsDir,
		GitAutoCommit: true,
		Lock:          lockMgr,
		Queue:         commitQueue,
	})

	cleanup := func() {
		_ = commitQueue.Close(context.Background())
	}

	return svc, project, cleanup
}

// backdateDone creates a card, transitions it to done, then rewrites its
// Updated timestamp to at via direct storage update.
func backdateDone(ctx context.Context, t *testing.T, svc *CardService, project, title string, at time.Time) {
	t.Helper()

	card, err := svc.CreateCard(ctx, project, CreateCardInput{
		Title: title, Type: "task", Priority: "medium",
	})
	require.NoError(t, err)

	inProgress := board.StateInProgress
	_, err = svc.PatchCard(ctx, project, card.ID, PatchCardInput{State: &inProgress})
	require.NoError(t, err)

	done := board.StateDone
	_, err = svc.PatchCard(ctx, project, card.ID, PatchCardInput{State: &done})
	require.NoError(t, err)

	refreshed, err := svc.GetCard(ctx, project, card.ID)
	require.NoError(t, err)

	refreshed.Updated = at
	require.NoError(t, svc.store.UpdateCard(ctx, project, refreshed))
}

// createCardWithUsage creates a card and writes a TokenUsage block to it via
// direct storage update. The plan-given signature uses agent_id and a
// SaveCard method; the real service exposes CreateCard(ctx, project, input)
// and the storage interface uses UpdateCard for in-place writes.
func createCardWithUsage(
	ctx context.Context, t *testing.T, svc *CardService, project, idHint, model string,
	promptTokens, completionTokens int64, costUSD float64,
) string {
	t.Helper()

	card, err := svc.CreateCard(ctx, project, CreateCardInput{
		Title:    "test card " + idHint,
		Type:     "task",
		Priority: "medium",
	})
	require.NoError(t, err)

	refreshed, err := svc.GetCard(ctx, project, card.ID)
	require.NoError(t, err)

	refreshed.TokenUsage = &board.TokenUsage{
		Model:            model,
		PromptTokens:     promptTokens,
		CompletionTokens: completionTokens,
		EstimatedCostUSD: costUSD,
	}
	require.NoError(t, svc.store.UpdateCard(ctx, project, refreshed))

	return card.ID
}

func TestGetDashboard_ModelCosts_BucketsByModel(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 5, 18, 12, 0, 0, 0, time.UTC)
	svc, project, cleanup := setupDashboardServiceAt(t, now)
	t.Cleanup(cleanup)

	// Two cards on opus, one on haiku, one with no model (-> "unknown").
	createCardWithUsage(ctx, t, svc, project, "opus-1", "claude-opus-4-7", 100, 50, 1.50)
	createCardWithUsage(ctx, t, svc, project, "opus-2", "claude-opus-4-7", 200, 60, 2.00)
	createCardWithUsage(ctx, t, svc, project, "hai-1", "claude-haiku-4-5", 50, 30, 0.10)
	createCardWithUsage(ctx, t, svc, project, "untagged", "", 10, 5, 0.05)

	data, err := svc.GetDashboard(ctx, project)
	require.NoError(t, err)

	byModel := map[string]ModelCost{}
	for _, mc := range data.ModelCosts30d {
		byModel[mc.Model] = mc
	}

	opus, ok := byModel["claude-opus-4-7"]
	require.True(t, ok, "expected opus row")
	assert.Equal(t, int64(300), opus.PromptTokens)
	assert.Equal(t, int64(110), opus.CompletionTokens)
	assert.InDelta(t, 3.50, opus.EstimatedCostUSD, 1e-9)
	assert.Equal(t, 2, opus.CardCount)

	haiku, ok := byModel["claude-haiku-4-5"]
	require.True(t, ok, "expected haiku row")
	assert.Equal(t, 1, haiku.CardCount)
	assert.InDelta(t, 0.10, haiku.EstimatedCostUSD, 1e-9)

	unknown, ok := byModel["unknown"]
	require.True(t, ok, "expected unknown bucket for untagged card")
	assert.Equal(t, 1, unknown.CardCount)
	assert.InDelta(t, 0.05, unknown.EstimatedCostUSD, 1e-9)
}

// TestGetDashboard_Costs30dWindow verifies ModelCosts30d / CardCosts30d
// restrict the rollups to cards updated inside the last-30d window (the same
// boundary as TotalCostUSDLast30d).
func TestGetDashboard_Costs30dWindow(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 5, 18, 12, 0, 0, 0, time.UTC)
	svc, project, cleanup := setupDashboardServiceAt(t, now)
	t.Cleanup(cleanup)

	recentID := createCardWithUsage(ctx, t, svc, project, "recent", "claude-opus-4-7", 100, 50, 1.50)
	oldID := createCardWithUsage(ctx, t, svc, project, "old", "claude-haiku-4-5", 200, 60, 2.00)
	// Boundary cards pin the exact window edge: edge-in sits ON windowStart
	// (inclusive), edge-out one second before it (excluded). Any drift
	// between costWindowStart and the KPI window flips one of them.
	edgeInID := createCardWithUsage(ctx, t, svc, project, "edge-in", "claude-sonnet-4-6", 30, 10, 0.75)
	edgeOutID := createCardWithUsage(ctx, t, svc, project, "edge-out", "claude-haiku-4-5", 30, 10, 0.50)

	windowStart := costWindowStart(now, time.UTC)

	backdate := func(id string, updated time.Time) {
		card, err := svc.GetCard(ctx, project, id)
		require.NoError(t, err)

		card.Updated = updated
		require.NoError(t, svc.store.UpdateCard(ctx, project, card))
	}
	backdate(recentID, now.Add(-5*24*time.Hour))
	backdate(oldID, now.Add(-40*24*time.Hour))
	backdate(edgeInID, windowStart)
	backdate(edgeOutID, windowStart.Add(-time.Second))

	data, err := svc.GetDashboard(ctx, project)
	require.NoError(t, err)

	// 30d slices keep the in-window cards only: recent and edge-in.
	in30d := map[string]float64{}
	for _, cc := range data.CardCosts30d {
		in30d[cc.CardID] = cc.EstimatedCostUSD
	}

	require.Len(t, in30d, 2, "30d card rollup keeps exactly the in-window cards")
	assert.InDelta(t, 1.50, in30d[recentID], 1e-9)
	assert.InDelta(t, 0.75, in30d[edgeInID], 1e-9, "Updated == windowStart is inside the window")
	assert.NotContains(t, in30d, edgeOutID, "one second before windowStart is outside")
	assert.NotContains(t, in30d, oldID)

	models30d := map[string]float64{}
	for _, mc := range data.ModelCosts30d {
		models30d[mc.Model] = mc.EstimatedCostUSD
	}

	require.Len(t, models30d, 2, "30d model rollup keeps only in-window models")
	assert.InDelta(t, 1.50, models30d["claude-opus-4-7"], 1e-9)
	assert.InDelta(t, 0.75, models30d["claude-sonnet-4-6"], 1e-9)

	// Window sums agree with the KPI figure.
	var sum30d float64
	for _, cc := range data.CardCosts30d {
		sum30d += cc.EstimatedCostUSD
	}

	assert.InDelta(t, data.TotalCostUSDLast30d, sum30d, 1e-9,
		"30d card rollup must sum to the last-30d KPI total")
}

// TestGetDashboard_Costs30dWindow_SubtaskFoldsIntoParent verifies that a
// subtask updated inside the window still folds its spend into the parent's
// CardCosts30d row even when the parent itself was last updated outside it.
func TestGetDashboard_Costs30dWindow_SubtaskFoldsIntoParent(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 5, 18, 12, 0, 0, 0, time.UTC)
	svc, project, cleanup := setupDashboardServiceAt(t, now)
	t.Cleanup(cleanup)

	parentID := createCardWithUsage(ctx, t, svc, project, "parent", "claude-opus-4-7", 100, 50, 1.00)
	subID := createCardWithUsage(ctx, t, svc, project, "sub", "claude-opus-4-7", 40, 20, 0.25)

	parent, err := svc.GetCard(ctx, project, parentID)
	require.NoError(t, err)

	parent.Updated = now.Add(-40 * 24 * time.Hour)
	require.NoError(t, svc.store.UpdateCard(ctx, project, parent))

	sub, err := svc.GetCard(ctx, project, subID)
	require.NoError(t, err)

	sub.Parent = parentID
	sub.Updated = now.Add(-2 * 24 * time.Hour)
	require.NoError(t, svc.store.UpdateCard(ctx, project, sub))

	data, err := svc.GetDashboard(ctx, project)
	require.NoError(t, err)

	require.Len(t, data.CardCosts30d, 1, "only the subtask's spend is in the window")
	assert.Equal(t, parentID, data.CardCosts30d[0].CardID,
		"in-window subtask spend folds into the parent row")
	assert.InDelta(t, 0.25, data.CardCosts30d[0].EstimatedCostUSD, 1e-9,
		"parent's own out-of-window spend stays excluded")
}

// TestGetDashboard_ModelCosts_SameModelTwoBucketsCountsCardOnce verifies that a
// card with two breakdown buckets on the SAME model (different agents) counts
// once in ModelCost.CardCount - matching the legacy once-per-card semantics -
// while tokens and cost still sum across both buckets.
func TestGetDashboard_ModelCosts_SameModelTwoBucketsCountsCardOnce(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 6, 12, 12, 0, 0, 0, time.UTC)
	svc, project, cleanup := setupDashboardServiceAt(t, now)
	t.Cleanup(cleanup)

	card, err := svc.CreateCard(ctx, project, CreateCardInput{
		Title: "two agents one model", Type: "task", Priority: "medium",
	})
	require.NoError(t, err)

	refreshed, err := svc.GetCard(ctx, project, card.ID)
	require.NoError(t, err)

	refreshed.TokenUsage = &board.TokenUsage{
		Model:            "claude-sonnet-4-6",
		PromptTokens:     300,
		CompletionTokens: 150,
		EstimatedCostUSD: 0.30,
	}
	refreshed.UsageBreakdown = []board.UsageBucket{
		{
			Agent:            "cmx-agent-a",
			Model:            "claude-sonnet-4-6",
			PromptTokens:     100,
			CompletionTokens: 50,
			CostUSD:          0.10,
			CostSource:       "estimated",
		},
		{
			Agent:            "cmx-agent-b",
			Model:            "claude-sonnet-4-6",
			PromptTokens:     200,
			CompletionTokens: 100,
			CostUSD:          0.20,
			CostSource:       "estimated",
		},
	}
	require.NoError(t, svc.store.UpdateCard(ctx, project, refreshed))

	data, err := svc.GetDashboard(ctx, project)
	require.NoError(t, err)

	byModel := map[string]ModelCost{}
	for _, mc := range data.ModelCosts30d {
		byModel[mc.Model] = mc
	}

	sonnet, ok := byModel["claude-sonnet-4-6"]
	require.True(t, ok, "expected sonnet row")
	assert.Equal(t, 1, sonnet.CardCount, "one card must count once even with two buckets on the model")
	assert.Equal(t, int64(300), sonnet.PromptTokens)
	assert.Equal(t, int64(150), sonnet.CompletionTokens)
	assert.InDelta(t, 0.30, sonnet.EstimatedCostUSD, 1e-9)
}

func TestGetDashboard_ParentOnlyCounters(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 5, 18, 12, 0, 0, 0, time.UTC)
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())

	svc, project, cleanup := setupDashboardServiceAt(t, now)
	t.Cleanup(cleanup)

	// Parent1: in_progress (no parent).
	parent1, err := svc.CreateCard(ctx, project, CreateCardInput{
		Title: "parent1", Type: "task", Priority: "medium",
	})
	require.NoError(t, err)

	p1 := board.StateInProgress
	_, err = svc.PatchCard(ctx, project, parent1.ID, PatchCardInput{State: &p1})
	require.NoError(t, err)

	// Parent2: done, updated 3 days ago (counts in CardsCompletedLast7d*).
	parent2, err := svc.CreateCard(ctx, project, CreateCardInput{
		Title: "parent2", Type: "task", Priority: "medium",
	})
	require.NoError(t, err)

	p2ip := board.StateInProgress
	_, err = svc.PatchCard(ctx, project, parent2.ID, PatchCardInput{State: &p2ip})
	require.NoError(t, err)

	p2done := board.StateDone
	_, err = svc.PatchCard(ctx, project, parent2.ID, PatchCardInput{State: &p2done})
	require.NoError(t, err)

	p2card, err := svc.GetCard(ctx, project, parent2.ID)
	require.NoError(t, err)

	p2card.Updated = now.Add(-3 * 24 * time.Hour)
	require.NoError(t, svc.store.UpdateCard(ctx, project, p2card))

	// Subtask1: in_progress (has parent = parent1).
	sub1, err := svc.CreateCard(ctx, project, CreateCardInput{
		Title: "subtask1", Type: "task", Priority: "medium",
	})
	require.NoError(t, err)

	s1ip := board.StateInProgress
	_, err = svc.PatchCard(ctx, project, sub1.ID, PatchCardInput{State: &s1ip})
	require.NoError(t, err)

	s1card, err := svc.GetCard(ctx, project, sub1.ID)
	require.NoError(t, err)

	s1card.Parent = parent1.ID
	require.NoError(t, svc.store.UpdateCard(ctx, project, s1card))

	// Subtask2: stalled (has parent = parent1).
	sub2, err := svc.CreateCard(ctx, project, CreateCardInput{
		Title: "subtask2", Type: "task", Priority: "medium",
	})
	require.NoError(t, err)

	s2ip := board.StateInProgress
	_, err = svc.PatchCard(ctx, project, sub2.ID, PatchCardInput{State: &s2ip})
	require.NoError(t, err)

	// Set parent via direct storage update before transitioning to stalled,
	// so the parent field is in place. The state transition itself goes through
	// PatchCard (in_progress → stalled is in the test project's transitions).
	s2card, err := svc.GetCard(ctx, project, sub2.ID)
	require.NoError(t, err)

	s2card.Parent = parent1.ID
	require.NoError(t, svc.store.UpdateCard(ctx, project, s2card))

	s2stalled := board.StateStalled
	_, err = svc.PatchCard(ctx, project, sub2.ID, PatchCardInput{State: &s2stalled})
	require.NoError(t, err)

	// Subtask3: done today (has parent = parent1, Updated = today).
	sub3, err := svc.CreateCard(ctx, project, CreateCardInput{
		Title: "subtask3-today", Type: "task", Priority: "medium",
	})
	require.NoError(t, err)

	s3ip := board.StateInProgress
	_, err = svc.PatchCard(ctx, project, sub3.ID, PatchCardInput{State: &s3ip})
	require.NoError(t, err)

	s3done := board.StateDone
	_, err = svc.PatchCard(ctx, project, sub3.ID, PatchCardInput{State: &s3done})
	require.NoError(t, err)

	s3card, err := svc.GetCard(ctx, project, sub3.ID)
	require.NoError(t, err)

	s3card.Parent = parent1.ID
	s3card.Updated = todayStart.Add(1 * time.Hour) // today
	require.NoError(t, svc.store.UpdateCard(ctx, project, s3card))

	// Subtask4: done 10 days ago (has parent = parent2; counts in CardsCompletedPrior7d but NOT *Parents).
	sub4, err := svc.CreateCard(ctx, project, CreateCardInput{
		Title: "subtask4-old", Type: "task", Priority: "medium",
	})
	require.NoError(t, err)

	s4ip := board.StateInProgress
	_, err = svc.PatchCard(ctx, project, sub4.ID, PatchCardInput{State: &s4ip})
	require.NoError(t, err)

	s4done := board.StateDone
	_, err = svc.PatchCard(ctx, project, sub4.ID, PatchCardInput{State: &s4done})
	require.NoError(t, err)

	s4card, err := svc.GetCard(ctx, project, sub4.ID)
	require.NoError(t, err)

	s4card.Parent = parent2.ID
	s4card.Updated = now.Add(-10 * 24 * time.Hour)
	require.NoError(t, svc.store.UpdateCard(ctx, project, s4card))

	data, err := svc.GetDashboard(ctx, project)
	require.NoError(t, err)

	// StateCounts includes all cards; StateCountsParents only top-level cards.
	assert.Equal(t, 2, data.StateCounts[board.StateInProgress], "in_progress total")
	assert.Equal(t, 1, data.StateCountsParents[board.StateInProgress], "in_progress parents only")
	assert.Equal(t, 1, data.StateCounts[board.StateStalled], "stalled total")
	assert.Equal(t, 0, data.StateCountsParents[board.StateStalled], "stalled parents only")
	assert.Equal(t, 3, data.StateCounts[board.StateDone], "done total")
	assert.Equal(t, 1, data.StateCountsParents[board.StateDone], "done parents only")

	// Completed counters.
	assert.Equal(t, 1, data.CardsCompletedToday, "completed today total (sub3)")
	assert.Equal(t, 0, data.CardsCompletedTodayParents, "completed today parents (sub3 is a subtask)")
	assert.Equal(t, 2, data.CardsCompletedLast7d, "completed last7d total (sub3 + parent2)")
	assert.Equal(t, 1, data.CardsCompletedLast7dParents, "completed last7d parents (parent2)")
	assert.Equal(t, 1, data.CardsCompletedPrior7d, "completed prior7d total (sub4)")
	assert.Equal(t, 0, data.CardsCompletedPrior7dParents, "completed prior7d parents (sub4 is a subtask)")

	// Sparkline: last slot (index MetricSeriesDays-1) is today.
	lastIdx := MetricSeriesDays - 1
	assert.Equal(t, 2, data.MetricSeries.InFlight[lastIdx], "in_flight today (parent1 + sub1)")
	assert.Equal(t, 1, data.MetricSeries.InFlightParents[lastIdx], "in_flight_parents today (parent1 only)")
	assert.Equal(t, 1, data.MetricSeries.Stalled[lastIdx], "stalled today (sub2)")
	assert.Equal(t, 0, data.MetricSeries.StalledParents[lastIdx], "stalled_parents today (sub2 is subtask)")
	assert.Equal(t, 1, data.MetricSeries.Shipped[lastIdx], "shipped today (sub3)")
	assert.Equal(t, 0, data.MetricSeries.ShippedParents[lastIdx], "shipped_parents today (sub3 is subtask)")
	// ActiveAgents unchanged.
	assert.GreaterOrEqual(t, data.MetricSeries.ActiveAgents[lastIdx], 0)
}

// TestGetDashboard_CostSeries30d_5dAgo verifies a card updated 5 days ago
// contributes to Last30d and lands at series30d index 24 (29 - 5).
func TestGetDashboard_CostSeries30d_5dAgo(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 5, 18, 12, 0, 0, 0, time.UTC)

	svc, project, cleanup := setupDashboardServiceAt(t, now)
	t.Cleanup(cleanup)

	cardID := createCardWithUsage(ctx, t, svc, project, "recent", "claude-sonnet-4-6", 100, 50, 1.50)

	refreshed, err := svc.GetCard(ctx, project, cardID)
	require.NoError(t, err)

	refreshed.Updated = now.Add(-5 * 24 * time.Hour)
	require.NoError(t, svc.store.UpdateCard(ctx, project, refreshed))

	data, err := svc.GetDashboard(ctx, project)
	require.NoError(t, err)

	assert.InDelta(t, 1.50, data.TotalCostUSDLast30d, 1e-9, "should contribute to last30d")
	assert.InDelta(t, 0.0, data.TotalCostUSDPrior30d, 1e-9, "should not contribute to prior30d")
	require.Len(t, data.CostSeries30d, 30, "series must be 30 elements")
	assert.InDelta(t, 1.50, data.CostSeries30d[24], 1e-9, "index 24 = 29-5 days ago")
	// All other buckets must be zero.
	for i, v := range data.CostSeries30d {
		if i != 24 {
			assert.InDelta(t, 0.0, v, 1e-9, "bucket %d should be zero", i)
		}
	}
}

// TestGetDashboard_CostSeries30d_35dAgo verifies a card updated 35 days ago
// contributes only to Prior30d.
func TestGetDashboard_CostSeries30d_35dAgo(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 5, 18, 12, 0, 0, 0, time.UTC)

	svc, project, cleanup := setupDashboardServiceAt(t, now)
	t.Cleanup(cleanup)

	cardID := createCardWithUsage(ctx, t, svc, project, "prior", "claude-sonnet-4-6", 100, 50, 2.00)

	refreshed, err := svc.GetCard(ctx, project, cardID)
	require.NoError(t, err)

	refreshed.Updated = now.Add(-35 * 24 * time.Hour)
	require.NoError(t, svc.store.UpdateCard(ctx, project, refreshed))

	data, err := svc.GetDashboard(ctx, project)
	require.NoError(t, err)

	assert.InDelta(t, 0.0, data.TotalCostUSDLast30d, 1e-9, "should not be in last30d")
	assert.InDelta(t, 2.00, data.TotalCostUSDPrior30d, 1e-9, "should be in prior30d")
	require.Len(t, data.CostSeries30d, 30)

	for i, v := range data.CostSeries30d {
		assert.InDelta(t, 0.0, v, 1e-9, "series bucket %d should be zero for 35d-old card", i)
	}
}

// TestGetDashboard_CostSeries30d_65dAgo verifies a card updated 65 days ago
// is excluded from all three accumulators.
func TestGetDashboard_CostSeries30d_65dAgo(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 5, 18, 12, 0, 0, 0, time.UTC)

	svc, project, cleanup := setupDashboardServiceAt(t, now)
	t.Cleanup(cleanup)

	cardID := createCardWithUsage(ctx, t, svc, project, "old", "claude-sonnet-4-6", 100, 50, 3.00)

	refreshed, err := svc.GetCard(ctx, project, cardID)
	require.NoError(t, err)

	refreshed.Updated = now.Add(-65 * 24 * time.Hour)
	require.NoError(t, svc.store.UpdateCard(ctx, project, refreshed))

	data, err := svc.GetDashboard(ctx, project)
	require.NoError(t, err)

	assert.InDelta(t, 0.0, data.TotalCostUSDLast30d, 1e-9)
	assert.InDelta(t, 0.0, data.TotalCostUSDPrior30d, 1e-9)
	require.Len(t, data.CostSeries30d, 30)

	for i, v := range data.CostSeries30d {
		assert.InDelta(t, 0.0, v, 1e-9, "bucket %d should be zero for 65d-old card", i)
	}
}

// TestGetDashboard_CostSeries30d_NilTokenUsage verifies cards with nil
// TokenUsage are entirely ignored.
func TestGetDashboard_CostSeries30d_NilTokenUsage(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 5, 18, 12, 0, 0, 0, time.UTC)

	svc, project, cleanup := setupDashboardServiceAt(t, now)
	t.Cleanup(cleanup)

	// Create a card without usage (nil TokenUsage by default).
	_, err := svc.CreateCard(ctx, project, CreateCardInput{
		Title: "no usage card", Type: "task", Priority: "medium",
	})
	require.NoError(t, err)

	data, err := svc.GetDashboard(ctx, project)
	require.NoError(t, err)

	assert.InDelta(t, 0.0, data.TotalCostUSDLast30d, 1e-9)
	assert.InDelta(t, 0.0, data.TotalCostUSDPrior30d, 1e-9)
	require.Len(t, data.CostSeries30d, 30)

	for _, v := range data.CostSeries30d {
		assert.InDelta(t, 0.0, v, 1e-9)
	}
}

// TestGetDashboard_CostSeries30d_SeriesBoundary verifies a card updated
// exactly at dayStarts[0] (oldest bucket start) lands at series[0].
func TestGetDashboard_CostSeries30d_SeriesBoundary(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 5, 18, 12, 0, 0, 0, time.UTC)

	svc, project, cleanup := setupDashboardServiceAt(t, now)
	t.Cleanup(cleanup)

	// dayStarts[0] = todayStart - 29*24h
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	dayStart0 := todayStart.Add(-29 * 24 * time.Hour)

	cardID := createCardWithUsage(ctx, t, svc, project, "boundary", "claude-sonnet-4-6", 100, 50, 0.75)

	refreshed, err := svc.GetCard(ctx, project, cardID)
	require.NoError(t, err)

	refreshed.Updated = dayStart0 // exactly at the start of the oldest bucket
	require.NoError(t, svc.store.UpdateCard(ctx, project, refreshed))

	data, err := svc.GetDashboard(ctx, project)
	require.NoError(t, err)

	require.Len(t, data.CostSeries30d, 30)
	assert.InDelta(t, 0.75, data.CostSeries30d[0], 1e-9, "card at dayStarts[0] must land at index 0")
	assert.InDelta(t, 0.75, data.TotalCostUSDLast30d, 1e-9, "should be in last30d")
	assert.InDelta(t, 0.0, data.TotalCostUSDPrior30d, 1e-9, "should not be in prior30d")
}

// TestGetDashboard_CostHasEstimates_RecentEstimatedCard_BothTrue verifies that
// a single estimated card updated within the last 30 days marks both the
// all-time flag and the new 30d-scoped flag.
func TestGetDashboard_CostHasEstimates_RecentEstimatedCard_BothTrue(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 8, 15, 12, 0, 0, 0, time.UTC)

	svc, project, cleanup := setupDashboardServiceAt(t, now)
	t.Cleanup(cleanup)

	// Legacy TokenUsage with no breakdown is rate-table-estimated by
	// costHasEstimates's fallback rule; Updated defaults to card creation
	// time (now), which is inside the last-30d window.
	createCardWithUsage(ctx, t, svc, project, "recent-est", "model-a", 100, 50, 1.00)

	data, err := svc.GetDashboard(ctx, project)
	require.NoError(t, err)

	assert.True(t, data.TotalCostHasEstimates, "all-time flag must be true")
	assert.True(t, data.TotalCostHasEstimatesLast30d, "30d flag must be true for a recent estimated card")
}

// TestGetDashboard_CostHasEstimatesLast30d_FalseWhenEstimateOutsideWindow
// verifies the 30d-scoped flag is independent of the all-time flag: an
// estimated card outside the last-30d window must not mark a 30d total whose
// only in-window spend is actual.
func TestGetDashboard_CostHasEstimatesLast30d_FalseWhenEstimateOutsideWindow(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 8, 15, 12, 0, 0, 0, time.UTC)

	svc, project, cleanup := setupDashboardServiceAt(t, now)
	t.Cleanup(cleanup)

	// Estimated card, updated 35 days ago - outside the last-30d window,
	// still inside the prior-30d window.
	oldID := createCardWithUsage(ctx, t, svc, project, "old-est", "model-a", 100, 50, 2.00)

	oldCard, err := svc.GetCard(ctx, project, oldID)
	require.NoError(t, err)

	oldCard.Updated = now.Add(-35 * 24 * time.Hour)
	require.NoError(t, svc.store.UpdateCard(ctx, project, oldCard))

	// Recent all-actual card - keeps 30d cost non-zero without contributing
	// an estimate.
	recent, err := svc.CreateCard(ctx, project, CreateCardInput{
		Title: "recent actual", Type: "task", Priority: "medium",
	})
	require.NoError(t, err)

	recentCard, err := svc.GetCard(ctx, project, recent.ID)
	require.NoError(t, err)

	recentCard.TokenUsage = &board.TokenUsage{Model: "model-b", PromptTokens: 10, CompletionTokens: 5, EstimatedCostUSD: 0.50}
	recentCard.UsageBreakdown = []board.UsageBucket{
		{Agent: "cmx-agent-recent", Model: "model-b", PromptTokens: 10, CompletionTokens: 5, CostUSD: 0.50, CostSource: "actual"},
	}
	require.NoError(t, svc.store.UpdateCard(ctx, project, recentCard))

	data, err := svc.GetDashboard(ctx, project)
	require.NoError(t, err)

	assert.True(t, data.TotalCostHasEstimates, "all-time flag must still be true because of the old estimated card")
	assert.False(t, data.TotalCostHasEstimatesLast30d, "30d flag must be false: the only in-window card is actual")
	assert.Greater(t, data.TotalCostUSDLast30d, 0.0, "30d cost must be non-zero from the recent actual card")
}

// newDashboardCard creates a card, a subtask of parent when parent is set.
func newDashboardCard(ctx context.Context, t *testing.T, svc *CardService, project, title, parent string) string {
	t.Helper()

	card, err := svc.CreateCard(ctx, project, CreateCardInput{
		Title: title, Type: "task", Priority: "medium", Parent: parent,
	})
	require.NoError(t, err)

	return card.ID
}

// setCardBuckets stores buckets as the card's usage, with TokenUsage equal to
// their sum, and stamps Updated when updated is non-zero.
func setCardBuckets(
	ctx context.Context, t *testing.T, svc *CardService, project, id string, updated time.Time, buckets ...board.UsageBucket,
) {
	t.Helper()

	c, err := svc.GetCard(ctx, project, id)
	require.NoError(t, err)

	usage := &board.TokenUsage{}
	for _, b := range buckets {
		usage.PromptTokens += b.PromptTokens
		usage.CompletionTokens += b.CompletionTokens
		usage.CacheReadTokens += b.CacheReadTokens
		usage.CacheCreationTokens += b.CacheCreationTokens
		usage.EstimatedCostUSD += b.CostUSD
	}

	c.TokenUsage = usage
	c.UsageBreakdown = buckets

	if !updated.IsZero() {
		c.Updated = updated
	}

	require.NoError(t, svc.store.UpdateCard(ctx, project, c))
}

func unpricedBucket(model string, prompt, completion int64) board.UsageBucket {
	return board.UsageBucket{
		Agent: "a", Model: model, PromptTokens: prompt, CompletionTokens: completion,
		CostSource: board.CostSourceNone, CostBasis: board.CostBasisUnpriced,
	}
}

func actualBucket(model string, prompt, completion int64, cost float64) board.UsageBucket {
	return board.UsageBucket{
		Agent: "a", Model: model, PromptTokens: prompt, CompletionTokens: completion,
		CostUSD: cost, CostSource: board.CostSourceActual,
	}
}

func TestCostHasUnpriced(t *testing.T) {
	tests := []struct {
		name string
		card board.Card
		want bool
	}{
		{
			name: "unpriced bucket with tokens",
			card: board.Card{UsageBreakdown: []board.UsageBucket{unpricedBucket("m", 10, 5)}},
			want: true,
		},
		{
			name: "unpriced bucket with only cache tokens",
			card: board.Card{UsageBreakdown: []board.UsageBucket{{
				Model: "m", CacheReadTokens: 7, CostSource: board.CostSourceNone, CostBasis: board.CostBasisUnpriced,
			}}},
			want: true,
		},
		{
			name: "unpriced bucket beside a priced one",
			card: board.Card{UsageBreakdown: []board.UsageBucket{actualBucket("m", 10, 5, 1), unpricedBucket("m", 3, 1)}},
			want: true,
		},
		{
			name: "zero-token unpriced bucket left by a merge",
			card: board.Card{UsageBreakdown: []board.UsageBucket{actualBucket("m", 10, 5, 1), unpricedBucket("m", 0, 0)}},
			want: false,
		},
		{
			name: "unpriced bucket that carries a cost",
			card: board.Card{UsageBreakdown: []board.UsageBucket{{
				Model: "m", PromptTokens: 10, CostUSD: 0.5, CostSource: board.CostSourceEstimated, CostBasis: board.CostBasisUnpriced,
			}}},
			want: false,
		},
		{
			name: "subscription bucket without a figure",
			card: board.Card{UsageBreakdown: []board.UsageBucket{{
				Model: "m", PromptTokens: 10, CostSource: board.CostSourceNone, CostBasis: protocol.CostBasisSubscription,
			}}},
			want: false,
		},
		{
			name: "legacy usage with no breakdown and no cost",
			card: board.Card{TokenUsage: &board.TokenUsage{PromptTokens: 10, CompletionTokens: 5}},
			want: false,
		},
		{
			name: "no usage",
			card: board.Card{},
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, costHasUnpriced(&tt.card))
		})
	}
}

func TestGetDashboard_CostHasUnpriced_RecentUnpricedCard_BothTrue(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 8, 15, 12, 0, 0, 0, time.UTC)

	svc, project, cleanup := setupDashboardServiceAt(t, now)
	t.Cleanup(cleanup)

	id := newDashboardCard(ctx, t, svc, project, "recent unpriced", "")
	setCardBuckets(ctx, t, svc, project, id, time.Time{}, unpricedBucket("model-a", 100, 50))

	data, err := svc.GetDashboard(ctx, project)
	require.NoError(t, err)

	assert.True(t, data.TotalCostHasUnpriced, "all-time flag must be true")
	assert.True(t, data.TotalCostHasUnpricedLast30d, "30d flag must be true for a recent unpriced card")
	assert.False(t, data.TotalCostHasEstimates, "unpriced usage is not an estimate")
}

func TestGetDashboard_CostHasUnpricedLast30d_FalseWhenUnpricedOutsideWindow(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 8, 15, 12, 0, 0, 0, time.UTC)

	svc, project, cleanup := setupDashboardServiceAt(t, now)
	t.Cleanup(cleanup)

	oldID := newDashboardCard(ctx, t, svc, project, "old unpriced", "")
	setCardBuckets(ctx, t, svc, project, oldID, now.Add(-35*24*time.Hour), unpricedBucket("model-a", 100, 50))

	recentID := newDashboardCard(ctx, t, svc, project, "recent actual", "")
	setCardBuckets(ctx, t, svc, project, recentID, time.Time{}, actualBucket("model-b", 10, 5, 0.50))

	data, err := svc.GetDashboard(ctx, project)
	require.NoError(t, err)

	assert.True(t, data.TotalCostHasUnpriced, "all-time flag must still be true because of the old unpriced card")
	assert.False(t, data.TotalCostHasUnpricedLast30d, "30d flag must be false: the only in-window card is priced")
}

func TestGetDashboard_CostHasUnpriced_ModelRows(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 8, 15, 12, 0, 0, 0, time.UTC)

	svc, project, cleanup := setupDashboardServiceAt(t, now)
	t.Cleanup(cleanup)

	id := newDashboardCard(ctx, t, svc, project, "mixed", "")
	setCardBuckets(ctx, t, svc, project, id, time.Time{},
		actualBucket("priced", 10, 5, 1.00),
		unpricedBucket("no-price", 100, 40),
		actualBucket("partly", 20, 10, 0.25),
		unpricedBucket("partly", 30, 15),
		board.UsageBucket{Model: "cache-only", CacheReadTokens: 500, CostSource: board.CostSourceNone, CostBasis: board.CostBasisUnpriced},
	)

	data, err := svc.GetDashboard(ctx, project)
	require.NoError(t, err)

	models := map[string]ModelCost{}
	for _, mc := range data.ModelCosts30d {
		models[mc.Model] = mc
	}

	assert.False(t, models["priced"].HasUnpriced, "a priced model on a card with unpriced usage is not flagged")

	noPrice, ok := models["no-price"]
	require.True(t, ok, "the rollup keeps listing a model whose usage has no price")
	assert.True(t, noPrice.HasUnpriced)
	assert.Equal(t, int64(100), noPrice.PromptTokens)
	assert.Equal(t, int64(40), noPrice.CompletionTokens)
	assert.Zero(t, noPrice.EstimatedCostUSD)
	assert.Equal(t, 1, noPrice.CardCount)

	partly := models["partly"]
	assert.True(t, partly.HasUnpriced)
	assert.Equal(t, int64(50), partly.PromptTokens)
	assert.InDelta(t, 0.25, partly.EstimatedCostUSD, 1e-9)

	cacheOnly, ok := models["cache-only"]
	require.True(t, ok, "an unpriced bucket holding only cache tokens still lists its model")
	assert.True(t, cacheOnly.HasUnpriced)
}

func TestGetDashboard_CostHasUnpriced_CardRowFoldsSubtask(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 8, 15, 12, 0, 0, 0, time.UTC)

	svc, project, cleanup := setupDashboardServiceAt(t, now)
	t.Cleanup(cleanup)

	parentID := newDashboardCard(ctx, t, svc, project, "parent", "")
	setCardBuckets(ctx, t, svc, project, parentID, time.Time{}, actualBucket("model-a", 10, 5, 1.00))

	subID := newDashboardCard(ctx, t, svc, project, "subtask", parentID)
	setCardBuckets(ctx, t, svc, project, subID, time.Time{}, unpricedBucket("model-b", 30, 10))

	otherID := newDashboardCard(ctx, t, svc, project, "other", "")
	setCardBuckets(ctx, t, svc, project, otherID, time.Time{}, actualBucket("model-a", 10, 5, 0.50))

	data, err := svc.GetDashboard(ctx, project)
	require.NoError(t, err)

	cards := map[string]CardCost{}
	for _, cc := range data.CardCosts30d {
		cards[cc.CardID] = cc
	}

	assert.NotContains(t, cards, subID, "the subtask folds into its parent's row")
	assert.True(t, cards[parentID].HasUnpriced, "an unpriced subtask flags the parent's row")
	assert.False(t, cards[otherID].HasUnpriced)
	assert.True(t, data.TotalCostHasUnpriced)
}

func TestGetDashboard_CostHasUnpriced_IgnoresZeroTokenBucketAndLegacyUsage(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 8, 15, 12, 0, 0, 0, time.UTC)

	svc, project, cleanup := setupDashboardServiceAt(t, now)
	t.Cleanup(cleanup)

	mergedID := newDashboardCard(ctx, t, svc, project, "merge leftover", "")
	setCardBuckets(ctx, t, svc, project, mergedID, time.Time{},
		actualBucket("model-a", 10, 5, 1.00),
		unpricedBucket("model-a", 0, 0),
	)

	// Legacy usage with no breakdown and no cost.
	createCardWithUsage(ctx, t, svc, project, "legacy", "model-b", 100, 50, 0)

	data, err := svc.GetDashboard(ctx, project)
	require.NoError(t, err)

	assert.False(t, data.TotalCostHasUnpriced)
	assert.False(t, data.TotalCostHasUnpricedLast30d)

	for _, mc := range data.ModelCosts30d {
		assert.False(t, mc.HasUnpriced, "model %s", mc.Model)
	}

	for _, cc := range data.CardCosts30d {
		assert.False(t, cc.HasUnpriced, "card %s", cc.CardID)
	}
}

func TestExtractStateChanges_IgnoresNonStateChanged(t *testing.T) {
	card := &board.Card{
		State: board.StateTodo,
		ActivityLog: []board.ActivityEntry{
			{Action: "claimed", Message: "by alice"},
			{Action: "released", Message: "stalled"},
			{Action: "progress", Message: "step 1"},
		},
	}
	changes, baseline := extractStateChanges(card)

	assert.Nil(t, changes)
	assert.Empty(t, baseline)
}

func TestExtractStateChanges_SortsAscendingAndSetsBaseline(t *testing.T) {
	t0 := time.Date(2026, 5, 17, 10, 0, 0, 0, time.UTC)
	card := &board.Card{
		State: board.StateReview,
		ActivityLog: []board.ActivityEntry{
			// Out-of-order entries to verify sort.
			{Action: board.StateChangedAction, Timestamp: t0.Add(2 * time.Hour), Message: "in_progress -> review"},
			{Action: board.StateChangedAction, Timestamp: t0, Message: "todo -> in_progress"},
			{Action: board.StateChangedAction, Timestamp: t0.Add(time.Hour), Message: "in_progress -> stalled"},
		},
	}
	changes, baseline := extractStateChanges(card)

	require.Len(t, changes, 3)
	assert.Equal(t, "todo", baseline)
	// Sorted ascending.
	assert.True(t, changes[0].ts.Equal(t0))
	assert.True(t, changes[1].ts.Equal(t0.Add(time.Hour)))
	assert.True(t, changes[2].ts.Equal(t0.Add(2*time.Hour)))
	assert.Equal(t, "in_progress", changes[0].to)
	assert.Equal(t, "stalled", changes[1].to)
	assert.Equal(t, "review", changes[2].to)
}

func TestExtractStateChanges_SkipsMalformedMessages(t *testing.T) {
	card := &board.Card{
		ActivityLog: []board.ActivityEntry{
			{Action: board.StateChangedAction, Message: "no arrow here"},
			{Action: board.StateChangedAction, Message: "todo -> in_progress"},
		},
	}
	changes, baseline := extractStateChanges(card)

	require.Len(t, changes, 1)
	assert.Equal(t, "todo", baseline)
}

func TestStateAtTimeFromChanges_NoEntriesFallsBackToCardState(t *testing.T) {
	card := &board.Card{State: board.StateInProgress}

	got := stateAtTimeFromChanges(card, nil, "", time.Now())

	assert.Equal(t, board.StateInProgress, got)
}

func TestStateAtTimeFromChanges_ReturnsBaselineWhenQueryBeforeAllEntries(t *testing.T) {
	t0 := time.Date(2026, 5, 17, 10, 0, 0, 0, time.UTC)
	changes := []stateChange{
		{ts: t0, from: "todo", to: "in_progress"},
		{ts: t0.Add(time.Hour), from: "in_progress", to: "done"},
	}

	got := stateAtTimeFromChanges(&board.Card{}, changes, "todo", t0.Add(-time.Hour))

	assert.Equal(t, "todo", got)
}

func TestStateAtTimeFromChanges_ReturnsLatestAtOrBeforeT(t *testing.T) {
	t0 := time.Date(2026, 5, 17, 10, 0, 0, 0, time.UTC)
	changes := []stateChange{
		{ts: t0, from: "todo", to: "in_progress"},
		{ts: t0.Add(time.Hour), from: "in_progress", to: "stalled"},
		{ts: t0.Add(2 * time.Hour), from: "stalled", to: "in_progress"},
	}

	// Exactly at second entry -> that entry.
	assert.Equal(t, "stalled", stateAtTimeFromChanges(&board.Card{}, changes, "todo", t0.Add(time.Hour)))
	// Between second and third -> still stalled.
	assert.Equal(t, "stalled", stateAtTimeFromChanges(&board.Card{}, changes, "todo", t0.Add(90*time.Minute)))
	// At/after third -> in_progress.
	assert.Equal(t, "in_progress", stateAtTimeFromChanges(&board.Card{}, changes, "todo", t0.Add(2*time.Hour)))
	// Far past -> last entry.
	assert.Equal(t, "in_progress", stateAtTimeFromChanges(&board.Card{}, changes, "todo", t0.Add(24*time.Hour)))
}

// stubChatCostSummarizer is a test double that returns fixed values.
type stubChatCostSummarizer struct {
	last30d     float64
	prior30d    float64
	subLast30d  float64
	series30d   []float64
	hasUnpriced bool
	err         error
	calls       int
}

func (s *stubChatCostSummarizer) GetChatCostSummary(_ context.Context) (ChatCostSummary, error) {
	s.calls++

	return ChatCostSummary{
		Last30d:             s.last30d,
		Prior30d:            s.prior30d,
		SubscriptionLast30d: s.subLast30d,
		Series30d:           s.series30d,
		HasUnpriced:         s.hasUnpriced,
	}, s.err
}

func TestGetDashboard_ChatCostSummarizer_PopulatesFields(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 5, 22, 12, 0, 0, 0, time.UTC)

	svc, project, cleanup := setupDashboardServiceAt(t, now)
	t.Cleanup(cleanup)

	stub := &stubChatCostSummarizer{
		last30d:     12.50,
		prior30d:    8.00,
		series30d:   make([]float64, 30),
		hasUnpriced: true,
	}
	stub.series30d[29] = 12.50

	svc.SetChatCostSummarizer(stub)

	data, err := svc.GetDashboard(ctx, project)
	require.NoError(t, err)

	assert.InDelta(t, 12.50, data.ChatCostUSDLast30d, 1e-9, "ChatCostUSDLast30d should match stub")
	assert.InDelta(t, 8.00, data.ChatCostUSDPrior30d, 1e-9, "ChatCostUSDPrior30d should match stub")
	require.Len(t, data.ChatCostSeries30d, 30)
	assert.InDelta(t, 12.50, data.ChatCostSeries30d[29], 1e-9, "ChatCostSeries30d[29] should match stub")
	assert.True(t, data.ChatCostHasUnpricedLast30d, "the summary's unpriced flag reaches the dashboard")
	assert.Equal(t, 1, stub.calls, "GetChatCostSummary must be called exactly once")
}

func TestGetDashboard_ChatCostSummarizer_ErrorFallsBackToZero(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 5, 22, 12, 0, 0, 0, time.UTC)

	svc, project, cleanup := setupDashboardServiceAt(t, now)
	t.Cleanup(cleanup)

	stub := &stubChatCostSummarizer{
		last30d:     3,
		prior30d:    2,
		subLast30d:  1,
		series30d:   make([]float64, 30),
		hasUnpriced: true,
		err:         fmt.Errorf("injected chat cost error"),
	}
	svc.SetChatCostSummarizer(stub)

	// GetDashboard must succeed despite the summarizer error.
	data, err := svc.GetDashboard(ctx, project)
	require.NoError(t, err, "GetDashboard must not propagate chat cost error")

	// Chat cost fields must be zero.
	assert.InDelta(t, 0.0, data.ChatCostUSDLast30d, 1e-9, "ChatCostUSDLast30d must be zero on error")
	assert.InDelta(t, 0.0, data.ChatCostUSDPrior30d, 1e-9, "ChatCostUSDPrior30d must be zero on error")
	assert.Zero(t, data.ChatSubscriptionCostUSD)
	assert.Nil(t, data.ChatCostSeries30d, "ChatCostSeries30d must be nil on error")
	assert.False(t, data.ChatCostHasUnpricedLast30d)
}

func TestGetDashboard_NilChatCostSummarizer_ReturnsZero(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 5, 22, 12, 0, 0, 0, time.UTC)

	svc, project, cleanup := setupDashboardServiceAt(t, now)
	t.Cleanup(cleanup)

	// No SetChatCostSummarizer call - chatCostSummarizer is nil.
	data, err := svc.GetDashboard(ctx, project)
	require.NoError(t, err)

	assert.InDelta(t, 0.0, data.ChatCostUSDLast30d, 1e-9)
	assert.InDelta(t, 0.0, data.ChatCostUSDPrior30d, 1e-9)
	assert.Nil(t, data.ChatCostSeries30d)
}

// concurrentSafeSummarizer is a minimal ChatCostSummarizer that is safe for
// concurrent use. It returns fixed zero values and has no mutable fields -
// used only to exercise the atomic load/store path without a racy counter.
type concurrentSafeSummarizer struct {
	last30d   float64
	prior30d  float64
	series30d []float64
}

func (c *concurrentSafeSummarizer) GetChatCostSummary(_ context.Context) (ChatCostSummary, error) {
	// Return copies so callers cannot race on the backing array.
	return ChatCostSummary{Last30d: c.last30d, Prior30d: c.prior30d, Series30d: append([]float64(nil), c.series30d...)}, nil
}

// TestSetChatCostSummarizer_ConcurrentReadWrite exercises SetChatCostSummarizer
// and GetDashboard concurrently to confirm there is no data race under -race.
// The test does not assert specific values - correctness is secondary to the
// absence of a race-detector report.
func TestSetChatCostSummarizer_ConcurrentReadWrite(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 5, 22, 12, 0, 0, 0, time.UTC)

	svc, project, cleanup := setupDashboardServiceAt(t, now)
	t.Cleanup(cleanup)

	// Use a concurrency-safe stub so the race detector reports only real
	// production-code races, not test-double counter increments.
	stub := &concurrentSafeSummarizer{
		last30d:   5.00,
		prior30d:  3.00,
		series30d: make([]float64, 30),
	}

	const goroutines = 20

	ready := make(chan struct{})
	done := make(chan struct{})

	// Writers: repeatedly call SetChatCostSummarizer.
	for range goroutines / 2 {
		go func() {
			<-ready

			for {
				select {
				case <-done:
					return
				default:
					svc.SetChatCostSummarizer(stub)
				}
			}
		}()
	}

	// Readers: repeatedly call GetDashboard.
	for range goroutines / 2 {
		go func() {
			<-ready

			for {
				select {
				case <-done:
					return
				default:
					_, _ = svc.GetDashboard(ctx, project)
				}
			}
		}()
	}

	close(ready)
	time.Sleep(50 * time.Millisecond)
	close(done)
}

// TestSetChatCostSummarizer_NilDisablesBranch confirms that storing nil via
// SetChatCostSummarizer restores the zero-value fallback behaviour.
func TestSetChatCostSummarizer_NilDisablesBranch(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 5, 22, 12, 0, 0, 0, time.UTC)

	svc, project, cleanup := setupDashboardServiceAt(t, now)
	t.Cleanup(cleanup)

	stub := &stubChatCostSummarizer{last30d: 9.99, prior30d: 4.44, series30d: make([]float64, 30)}
	svc.SetChatCostSummarizer(stub)

	// First call - summarizer is active.
	data, err := svc.GetDashboard(ctx, project)
	require.NoError(t, err)
	assert.InDelta(t, 9.99, data.ChatCostUSDLast30d, 1e-9, "summarizer active: should see stub value")

	// Now disable by passing nil.
	svc.SetChatCostSummarizer(nil)

	data, err = svc.GetDashboard(ctx, project)
	require.NoError(t, err)
	assert.InDelta(t, 0.0, data.ChatCostUSDLast30d, 1e-9, "summarizer nil: should fall back to zero")
	assert.Nil(t, data.ChatCostSeries30d, "summarizer nil: ChatCostSeries30d must be nil")
}

func TestStateAtTimeFromChanges_IdenticalTimestampPicksLastInsertedDeterministically(t *testing.T) {
	t0 := time.Date(2026, 5, 17, 10, 0, 0, 0, time.UTC)
	// Two changes at the same timestamp - extractStateChanges uses stable
	// sort so insertion order is preserved. After sort, both remain in
	// their original relative order, and sort.Search picks the index where
	// changes[i].ts > t, so the entry just before that index - the LAST
	// of the two - wins. Verify the result is deterministic across runs.
	card := &board.Card{
		ActivityLog: []board.ActivityEntry{
			{Action: board.StateChangedAction, Timestamp: t0, Message: "todo -> in_progress"},
			{Action: board.StateChangedAction, Timestamp: t0, Message: "in_progress -> review"},
		},
	}

	changes, baseline := extractStateChanges(card)
	require.Len(t, changes, 2)
	assert.Equal(t, "todo", baseline)

	got := stateAtTimeFromChanges(card, changes, baseline, t0.Add(time.Minute))
	// Both entries are at-or-before t; the later-inserted one wins.
	assert.Equal(t, "review", got)
}

func TestGetDashboard_CardCosts_FoldsSubtasksIntoParent(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	svc, project, cleanup := setupDashboardServiceAt(t, now)
	t.Cleanup(cleanup)

	parentID := createCardWithUsage(ctx, t, svc, project, "parent", "model-a", 1000, 200, 0.50)
	createSubtaskWithUsage(ctx, t, svc, project, parentID, "s1", "model-b", 100, 20, 0.30)
	createSubtaskWithUsage(ctx, t, svc, project, parentID, "s2", "model-b", 50, 10, 0.20)

	data, err := svc.GetDashboard(ctx, project)
	require.NoError(t, err)

	require.Len(t, data.CardCosts30d, 1, "subtask rows must fold into the parent row")
	row := data.CardCosts30d[0]
	assert.Equal(t, parentID, row.CardID)
	assert.Equal(t, int64(1150), row.PromptTokens)
	assert.Equal(t, int64(230), row.CompletionTokens)
	assert.InDelta(t, 1.00, row.EstimatedCostUSD, 1e-9)

	// The fold reshapes rows only - the grand total still counts each card once.
	assert.InDelta(t, 1.00, data.TotalCostUSD, 1e-9)
}

func TestGetDashboard_CardCosts_ParentRowCreatedOnDemand(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	svc, project, cleanup := setupDashboardServiceAt(t, now)
	t.Cleanup(cleanup)

	// Parent has no usage of its own; all spend sits on the subtask.
	parent, err := svc.CreateCard(ctx, project, CreateCardInput{
		Title: "usage-free parent", Type: "task", Priority: "medium",
	})
	require.NoError(t, err)
	createSubtaskWithUsage(ctx, t, svc, project, parent.ID, "s1", "model-b", 100, 20, 0.30)

	data, err := svc.GetDashboard(ctx, project)
	require.NoError(t, err)

	require.Len(t, data.CardCosts30d, 1)
	row := data.CardCosts30d[0]
	assert.Equal(t, parent.ID, row.CardID)
	assert.Equal(t, "usage-free parent", row.CardTitle)
	assert.InDelta(t, 0.30, row.EstimatedCostUSD, 1e-9)
}

func TestGetDashboard_CardCosts_OrphanSubtaskKeepsRow(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	svc, project, cleanup := setupDashboardServiceAt(t, now)
	t.Cleanup(cleanup)

	// A subtask whose parent is not among the project's cards keeps its own
	// row so no spend disappears. Create the subtask, then overwrite its parent
	// field via the store to simulate a missing parent.
	orphan, err := svc.CreateCard(ctx, project, CreateCardInput{
		Title: "orphan", Type: "task", Priority: "medium",
	})
	require.NoError(t, err)

	refreshed, err := svc.GetCard(ctx, project, orphan.ID)
	require.NoError(t, err)

	// Overwrite with non-existent parent and add usage.
	refreshed.Parent = "GONE-999"
	refreshed.TokenUsage = &board.TokenUsage{
		Model: "model-b", PromptTokens: 10, CompletionTokens: 5, EstimatedCostUSD: 0.05,
	}
	require.NoError(t, svc.store.UpdateCard(ctx, project, refreshed))

	data, err := svc.GetDashboard(ctx, project)
	require.NoError(t, err)

	require.Len(t, data.CardCosts30d, 1)
	assert.Equal(t, orphan.ID, data.CardCosts30d[0].CardID)
	assert.InDelta(t, 0.05, data.CardCosts30d[0].EstimatedCostUSD, 1e-9)
}

func TestDashboard_SubscriptionSplit(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 6, 12, 12, 0, 0, 0, time.UTC)
	svc, project, cleanup := setupDashboardServiceAt(t, now)
	t.Cleanup(cleanup)

	setUsage := func(id string, total float64, buckets []board.UsageBucket) {
		t.Helper()

		c, err := svc.GetCard(ctx, project, id)
		require.NoError(t, err)

		c.TokenUsage = &board.TokenUsage{Model: "m1", EstimatedCostUSD: total}
		c.UsageBreakdown = buckets
		require.NoError(t, svc.store.UpdateCard(ctx, project, c))
	}

	mixed, err := svc.CreateCard(ctx, project, CreateCardInput{Title: "mixed", Type: "task", Priority: "medium"})
	require.NoError(t, err)

	metered, err := svc.CreateCard(ctx, project, CreateCardInput{Title: "metered", Type: "task", Priority: "medium"})
	require.NoError(t, err)

	sub, err := svc.CreateCard(ctx, project, CreateCardInput{
		Title: "subtask", Type: "task", Priority: "medium", Parent: mixed.ID,
	})
	require.NoError(t, err)

	setUsage(mixed.ID, 5, []board.UsageBucket{
		{Agent: "a", Model: "m1", PromptTokens: 10, CostUSD: 2, CostSource: "actual"},
		{Agent: "a", Model: "m1", PromptTokens: 10, CostUSD: 3, CostSource: "estimated", CostBasis: protocol.CostBasisSubscription},
	})
	setUsage(metered.ID, 4, []board.UsageBucket{
		{Agent: "a", Model: "m2", PromptTokens: 10, CostUSD: 4, CostSource: "actual"},
	})
	setUsage(sub.ID, 1.5, []board.UsageBucket{
		{Agent: "a", Model: "m1", PromptTokens: 10, CostUSD: 1.5, CostSource: "estimated", CostBasis: protocol.CostBasisSubscription},
	})

	svc.SetChatCostSummarizer(&stubChatCostSummarizer{last30d: 6, subLast30d: 2.5, series30d: make([]float64, 30)})

	data, err := svc.GetDashboard(ctx, project)
	require.NoError(t, err)

	assert.InDelta(t, 10.5, data.TotalCostUSD, 1e-9, "totals keep counting all usage")
	assert.InDelta(t, 4.5, data.TotalSubscriptionCostUSD, 1e-9)
	assert.InDelta(t, 2.5, data.ChatSubscriptionCostUSD, 1e-9)

	cards := map[string]CardCost{}
	for _, cc := range data.CardCosts30d {
		cards[cc.CardID] = cc
	}

	assert.InDelta(t, 6.5, cards[mixed.ID].EstimatedCostUSD, 1e-9)
	assert.InDelta(t, 4.5, cards[mixed.ID].SubscriptionCostUSD, 1e-9, "subtask folds into the parent exactly once")
	assert.InDelta(t, 0, cards[metered.ID].SubscriptionCostUSD, 1e-9)
	assert.NotContains(t, cards, sub.ID)

	models := map[string]ModelCost{}
	for _, mc := range data.ModelCosts30d {
		models[mc.Model] = mc
	}

	assert.True(t, models["m1"].Subscription)
	assert.InDelta(t, 6.5, models["m1"].EstimatedCostUSD, 1e-9)
	assert.False(t, models["m2"].Subscription)
}
