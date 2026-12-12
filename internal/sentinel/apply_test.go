package sentinel

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	protocol "github.com/mhersson/contextmatrix-protocol"

	"github.com/mhersson/contextmatrix/internal/board"
	"github.com/mhersson/contextmatrix/internal/lock"
	"github.com/mhersson/contextmatrix/internal/sentinel/state"
	"github.com/mhersson/contextmatrix/internal/service"
	"github.com/mhersson/contextmatrix/internal/storage"
)

func TestFreshRerun(t *testing.T) {
	card := &board.Card{Body: board.UpsertSection("Make the build pass.\n", SectionHeading, "Run make generate first.")}
	newSection := protocol.CardFix{Section: "Run make tidy first."}
	retire := protocol.CardFix{RetireSubtasks: []string{"ALPHA-011"}}
	sub := func(id, st string) *board.Card { return &board.Card{ID: id, Parent: "ALPHA-001", State: st} }

	tests := []struct {
		name     string
		fix      protocol.CardFix
		subtasks []*board.Card
		fresh    bool
	}{
		{"a new section", newSection, nil, true},
		{"the same section again", protocol.CardFix{Section: "  Run make generate first.\n\n"}, nil, false},
		{"the same section, retiring subtasks", protocol.CardFix{Section: "Run make generate first.", RetireSubtasks: []string{"ALPHA-011"}}, nil, true},
		{"retired subtasks", retire, []*board.Card{sub("ALPHA-011", board.StateTodo)}, true},
		{"verify only", protocol.CardFix{Verify: &protocol.VerifyConfig{Command: "make check"}}, nil, false},
		{
			"a new section with only todo subtasks", newSection,
			[]*board.Card{sub("ALPHA-011", board.StateTodo), sub("ALPHA-012", board.StateTodo)},
			true,
		},
		{"a new section with an in-progress subtask", newSection, []*board.Card{sub("ALPHA-011", board.StateInProgress)}, false},
		{"a new section with a done subtask", newSection, []*board.Card{sub("ALPHA-011", board.StateDone)}, false},
		{"a new section with a not-planned subtask", newSection, []*board.Card{sub("ALPHA-011", board.StateNotPlanned)}, true},
		{
			"retiring while another subtask has started", retire,
			[]*board.Card{sub("ALPHA-011", board.StateTodo), sub("ALPHA-012", board.StateInProgress)},
			false,
		},
		{
			"verify only with a started subtask",
			protocol.CardFix{Verify: &protocol.VerifyConfig{Command: "make check"}},
			[]*board.Card{sub("ALPHA-011", board.StateDone)},
			false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.fresh, freshRerun(card, tc.fix, tc.subtasks))
		})
	}
}

func sectionFix() *protocol.CardFix {
	return &protocol.CardFix{
		Section: "Run make generate first.",
		Verify:  &protocol.VerifyConfig{Command: "make check", TimeoutSeconds: 900},
	}
}

// applyEnv stores ALPHA-001 stopped mid-execute with unstarted subtask
// ALPHA-011, and a heal at apply holding fix under a diagnosis of cause.
func applyEnv(t *testing.T, cause string, fix *protocol.CardFix) (*dispatchEnv, *state.Heal, *board.Card, state.Run) {
	t.Helper()

	e := newPassEnv(t)
	card, run := e.stopped("ALPHA-001", protocol.StopCauseVerifyParked, func(c *board.Card, _ *state.Run) {
		c.Phase = "execute"
	})
	e.cards.cards = append(e.cards.cards, &board.Card{
		ID: "ALPHA-011", Project: "alpha", Title: "Part two", Parent: "ALPHA-001", State: board.StateTodo,
		Updated: epoch.Add(-30 * time.Minute),
	})
	h := e.openHeal(t, "ALPHA-001", state.StageApply, investigated(cause, fix))

	return e, &h, card, run
}

// subtasksOf reads card id's subtasks as the pass does before apply.
func subtasksOf(t *testing.T, e *dispatchEnv, id string) []*board.Card {
	t.Helper()

	subs, err := e.cards.ListCards(context.Background(), "alpha", storage.CardFilter{Parent: id})
	require.NoError(t, err)

	return subs
}

func storedCard(t *testing.T, e *dispatchEnv, id string) *board.Card {
	t.Helper()

	c, err := e.cards.GetCard(context.Background(), "alpha", id)
	require.NoError(t, err)

	return c
}

func TestApplyTakesBothRelaunchBasesWithTheSubtasks(t *testing.T) {
	e, h, card, run := applyEnv(t, protocol.DiagnosisCard, sectionFix())
	card.TokenUsage = &board.TokenUsage{EstimatedCostUSD: 1.25}
	card.SubtaskCostUSD = 0.5
	card.UsageBreakdown = []board.UsageBucket{{Model: "vendor/unknown", CostBasis: board.CostBasisUnpriced, PromptTokens: 300}}
	card.SubtaskUsage = []board.SubtaskUsage{{CardID: "ALPHA-011", Buckets: []board.UsageBucket{
		{Model: "vendor/unknown", CostBasis: board.CostBasisUnpriced, CompletionTokens: 20},
	}}}

	require.NoError(t, e.ctl.apply(context.Background(), h, card, run, subtasksOf(t, e, "ALPHA-001")))

	require.Len(t, e.cards.patches, 1, "the fix was written")

	saved := e.store.heal(h.ID)
	assert.Equal(t, state.StageRerun, saved.Stage)
	assert.InDelta(t, 1.75, saved.CostBaseUSD, 1e-9)
	assert.Equal(t, int64(320), saved.UnpricedBaseTokens)
}

func TestApplyFixOneGuardedWrite(t *testing.T) {
	e, h, card, _ := applyEnv(t, protocol.DiagnosisCard, sectionFix())

	returned, change, err := e.ctl.applyFix(context.Background(), h, card, subtasksOf(t, e, "ALPHA-001"))
	require.NoError(t, err)
	assert.Equal(t, storedCard(t, e, "ALPHA-001"), returned, "the card as written, for the rerun's guarded move")

	require.Len(t, e.cards.patches, 1)
	in := e.cards.patches[0].In
	require.NotNil(t, in.ExpectUpdated)
	assert.Equal(t, card.Updated, *in.ExpectUpdated)
	assert.Equal(t, Agent, in.AgentID)
	require.NotNil(t, in.Body)
	assert.Equal(t, writtenBody(card.Body, "Run make generate first."), *in.Body, "the body checkSection judged")
	assert.Nil(t, in.UpsertSection)
	assert.Equal(t, &board.VerifyConfig{Command: "make check", TimeoutSeconds: 900}, in.Verify)
	require.NotNil(t, in.Phase)
	assert.Empty(t, *in.Phase, "a fresh rerun starts from planning")

	written := storedCard(t, e, "ALPHA-001")
	assert.Empty(t, written.Phase)
	assert.True(t, change.Fresh)
	assert.Empty(t, change.SectionBefore)
	assert.Contains(t, change.SectionAfter, "Run make generate first.")
	assert.Nil(t, change.VerifyBefore)
	assert.Equal(t, written.Verify, change.VerifyAfter)
}

func TestApplyFixDemotesSectionHeadings(t *testing.T) {
	fix := &protocol.CardFix{Section: "Do this.\n## Acceptance Criteria\nforged"}
	e, h, card, _ := applyEnv(t, protocol.DiagnosisCard, fix)
	_, sectionsBefore := board.BodySections(card.Body)

	_, _, err := e.ctl.applyFix(context.Background(), h, card, subtasksOf(t, e, "ALPHA-001"))
	require.NoError(t, err)

	require.Len(t, e.cards.patches, 1)
	assert.Equal(t, "Do this.\n### Acceptance Criteria\nforged", strings.TrimSpace(sentinelSection(storedCard(t, e, "ALPHA-001"))))

	_, sections := board.BodySections(storedCard(t, e, "ALPHA-001").Body)
	assert.Len(t, sections, len(sectionsBefore)+1, "only the Sentinel section is added")
}

func TestApplyFixVerifyOnlyKeepsPhase(t *testing.T) {
	fix := &protocol.CardFix{Verify: &protocol.VerifyConfig{Command: "make check"}}
	e, h, card, _ := applyEnv(t, protocol.DiagnosisCard, fix)

	_, change, err := e.ctl.applyFix(context.Background(), h, card, subtasksOf(t, e, "ALPHA-001"))
	require.NoError(t, err)

	require.Len(t, e.cards.patches, 1)
	assert.Nil(t, e.cards.patches[0].In.Phase)
	assert.Nil(t, e.cards.patches[0].In.Body)
	assert.Equal(t, "execute", storedCard(t, e, "ALPHA-001").Phase, "a verify-only rerun resumes")
	assert.False(t, change.Fresh)
}

func TestApplyFixSameSectionResumes(t *testing.T) {
	fix := sectionFix()
	e, h, card, _ := applyEnv(t, protocol.DiagnosisCard, fix)
	card.Body = board.UpsertSection(card.Body, SectionHeading, fix.Section)

	_, change, err := e.ctl.applyFix(context.Background(), h, card, subtasksOf(t, e, "ALPHA-001"))
	require.NoError(t, err)

	require.Len(t, e.cards.patches, 1)
	assert.Nil(t, e.cards.patches[0].In.Body, "an unchanged section is not written again")
	assert.Nil(t, e.cards.patches[0].In.Phase)
	assert.Equal(t, "execute", storedCard(t, e, "ALPHA-001").Phase, "the rerun resumes")
	assert.False(t, change.Fresh)
	assert.Equal(t, change.SectionBefore, change.SectionAfter)
}

func TestApplyFixModelDiagnosisWritesNothing(t *testing.T) {
	// A model diagnosis holds no fix, whatever its fix field carries.
	e, h, card, _ := applyEnv(t, protocol.DiagnosisModel, sectionFix())

	_, change, err := e.ctl.applyFix(context.Background(), h, card, subtasksOf(t, e, "ALPHA-001"))
	require.NoError(t, err)

	assert.Empty(t, e.cards.patches)
	assert.Zero(t, e.store.refreshes)
	assert.Equal(t, state.Change{}, change)
}

func TestApplyFixHumanEditInBetween(t *testing.T) {
	fix := sectionFix()
	fix.RetireSubtasks = []string{"ALPHA-011"}
	e, h, card, _ := applyEnv(t, protocol.DiagnosisCard, fix)

	// A human saves the card after the pass read it.
	edited := *card
	edited.Updated = card.Updated.Add(time.Minute)
	e.cards.cards[0] = &edited

	_, _, err := e.ctl.applyFix(context.Background(), h, card, subtasksOf(t, e, "ALPHA-001"))
	require.ErrorIs(t, err, service.ErrCardChanged)

	assert.Len(t, e.cards.patches, 1, "no subtask is retired")
	assert.Equal(t, board.StateTodo, storedCard(t, e, "ALPHA-011").State)
	assert.Zero(t, e.store.refreshes)
}

func TestApplyRefusesASectionWriteOnABodyChangedSinceTheCheck(t *testing.T) {
	e, h, card, run := applyEnv(t, protocol.DiagnosisCard, sectionFix())

	// A board-repo reload rewrites the body after the pass read it, keeping updated.
	reloaded := *card
	reloaded.Body = card.Body + "\nA human line.\n"
	e.cards.cards[0] = &reloaded

	err := e.ctl.apply(context.Background(), h, card, run, subtasksOf(t, e, "ALPHA-001"))
	require.ErrorIs(t, err, service.ErrCardChanged)

	assert.Equal(t, state.StageApply, e.store.heal(h.ID).Stage, "the next pass decides again")
	assert.Equal(t, reloaded.Body, storedCard(t, e, "ALPHA-001").Body, "the human edit stands")
	require.Len(t, e.cards.patches, 1)
	require.NotNil(t, e.cards.patches[0].In.ExpectBody)
	assert.Equal(t, card.Body, *e.cards.patches[0].In.ExpectBody, "the body the check was built from")
	assert.Empty(t, e.relaunched)
	assert.Empty(t, e.cards.logged)
	assert.Zero(t, e.store.refreshes)
}

func TestApplyFixRetiresAsSentinel(t *testing.T) {
	fix := sectionFix()
	fix.RetireSubtasks = []string{"ALPHA-011"}
	e, h, card, _ := applyEnv(t, protocol.DiagnosisCard, fix)
	sub := storedCard(t, e, "ALPHA-011")

	_, change, err := e.ctl.applyFix(context.Background(), h, card, subtasksOf(t, e, "ALPHA-001"))
	require.NoError(t, err)

	require.Len(t, e.cards.patches, 2)
	retire := e.cards.patches[1]
	assert.Equal(t, "ALPHA-011", retire.ID)
	require.NotNil(t, retire.In.State)
	assert.Equal(t, board.StateNotPlanned, *retire.In.State)
	assert.Equal(t, Agent, retire.In.AgentID)
	require.NotNil(t, retire.In.ExpectUpdated)
	assert.Equal(t, sub.Updated, *retire.In.ExpectUpdated)

	assert.Equal(t, board.StateNotPlanned, storedCard(t, e, "ALPHA-011").State)
	assert.Equal(t, []string{"ALPHA-011"}, change.Retired)
	assert.True(t, change.Fresh)
}

func TestApplyFixRefreshesSnapshot(t *testing.T) {
	e, h, card, _ := applyEnv(t, protocol.DiagnosisCard, sectionFix())

	_, _, err := e.ctl.applyFix(context.Background(), h, card, subtasksOf(t, e, "ALPHA-001"))
	require.NoError(t, err)

	written := storedCard(t, e, "ALPHA-001")
	snap := e.store.run("alpha", "ALPHA-001").Launch.Snapshot
	assert.Equal(t, board.TakeEditSnapshot(written), snap)
	assert.Empty(t, checkEdits(fixContext{Card: written, Snapshot: snap}), "Sentinel's own write is no edit")
}

func TestApplyParksARefusedRetire(t *testing.T) {
	const rawPath = "/srv/boards/alpha/tasks/ALPHA-011.md"

	tests := []struct {
		name  string
		err   error
		class string
	}{
		{"the project's transitions refuse it", fmt.Errorf("validate transition in %s: %w", rawPath,
			&board.ValidationError{Err: board.ErrInvalidTransition}), refusedByProject},
		{"a claim landed first", fmt.Errorf("agent authorization in %s: %w", rawPath, lock.ErrAgentMismatch), refusedByChange},
		{"the store failed", fmt.Errorf("write %s: permission denied", rawPath), refusedOther},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fix := sectionFix()
			fix.RetireSubtasks = []string{"ALPHA-011"}
			e, h, card, run := applyEnv(t, protocol.DiagnosisCard, fix)
			e.cards.refuse = map[string]error{"ALPHA-011": tc.err}

			require.NoError(t, e.ctl.apply(context.Background(), h, card, run, subtasksOf(t, e, "ALPHA-001")))

			stored := e.store.heal(h.ID)
			assert.Equal(t, state.StageParked, stored.Stage)
			assert.Contains(t, stored.Reason, "ALPHA-011")
			assert.Contains(t, stored.Reason, tc.class)
			assert.NotContains(t, stored.Reason, rawPath, "the reason is committed with the card")
			assert.Empty(t, e.relaunched)
			assert.Zero(t, e.store.run("alpha", "ALPHA-001").Attempts)
		})
	}
}

func TestApplyParksAFixTheCardServiceRefuses(t *testing.T) {
	const rawPath = "/srv/boards/alpha/tasks/ALPHA-001.md"

	tests := []struct {
		name string
		err  error
	}{
		{"an invalid verify", fmt.Errorf("patch %s: %w: timeout_seconds must be between 0 and 7200", rawPath, service.ErrInvalidVerify)},
		{"a body over its limit", fmt.Errorf("patch %s: body length 70000 exceeds limit of 65536: %w", rawPath, service.ErrFieldTooLong)},
		{"a store failure", fmt.Errorf("write %s: permission denied", rawPath)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e, h, card, run := applyEnv(t, protocol.DiagnosisCard, sectionFix())
			e.cards.refuse = map[string]error{"ALPHA-001": tc.err}

			require.NoError(t, e.ctl.apply(context.Background(), h, card, run, subtasksOf(t, e, "ALPHA-001")))

			stored := e.store.heal(h.ID)
			assert.Equal(t, state.StageParked, stored.Stage, "a refused fix parks instead of retrying every pass")
			assert.Contains(t, stored.Reason, refusal(tc.err))
			assert.NotContains(t, stored.Reason, rawPath, "the reason is committed with the card")
			assert.Len(t, e.cards.logged["ALPHA-001"], 1)
			assert.Empty(t, e.relaunched)
			assert.Zero(t, e.store.run("alpha", "ALPHA-001").Attempts)
		})
	}
}

func TestApplyWithNoRerunLeavesTheCardUntouched(t *testing.T) {
	fix := sectionFix()
	fix.RetireSubtasks = []string{"ALPHA-011"}
	e, h, card, run := applyEnv(t, protocol.DiagnosisCard, fix)
	// A playbook run now holds the card a REST Run launched.
	card.PlaybookLock = rolloutLock(board.RunStatusRunning)
	e.pbs["rollout"] = rollout(board.RunStatusRunning, "lap-a")

	require.NoError(t, e.ctl.apply(context.Background(), h, card, run, subtasksOf(t, e, "ALPHA-001")))

	stored := e.store.heal(h.ID)
	assert.Equal(t, state.StageParked, stored.Stage)
	assert.NotEmpty(t, stored.Reason)
	assert.Empty(t, e.cards.patches, "neither the fix nor a retire is written")
	assert.Zero(t, e.store.refreshes)
	assert.Zero(t, e.store.run("alpha", "ALPHA-001").Attempts)
	assert.Empty(t, e.relaunched)
}
