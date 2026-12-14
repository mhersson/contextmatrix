package service

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/mhersson/contextmatrix/internal/board"
	"github.com/mhersson/contextmatrix/internal/modelcatalog"
	"github.com/mhersson/contextmatrix/internal/modelrows"
	"github.com/mhersson/contextmatrix/internal/storage"
)

func TestCreateCard_SkillsInheritance(t *testing.T) {
	t.Run("nil parent skills, nil subtask skills → nil", func(t *testing.T) {
		svc, _, cleanup := setupTest(t)
		defer cleanup()

		ctx := context.Background()

		parent, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
			Title: "parent", Type: "task", Priority: "low",
		})
		require.NoError(t, err)

		child, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
			Title: "child", Type: "task", Priority: "low", Parent: parent.ID,
		})
		require.NoError(t, err)
		assert.Nil(t, child.Skills, "nil parent + nil subtask should yield nil")
	})

	t.Run("populated parent skills, nil subtask skills → inherit", func(t *testing.T) {
		svc, _, cleanup := setupTest(t)
		defer cleanup()

		ctx := context.Background()

		skills := []string{"go-development"}
		parent, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
			Title: "parent", Type: "task", Priority: "low",
			Skills: &skills,
		})
		require.NoError(t, err)

		child, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
			Title: "child", Type: "task", Priority: "low", Parent: parent.ID,
		})
		require.NoError(t, err)
		require.NotNil(t, child.Skills)
		assert.Equal(t, []string{"go-development"}, *child.Skills)
	})

	t.Run("explicit empty subtask skills → preserved (not inherited)", func(t *testing.T) {
		svc, _, cleanup := setupTest(t)
		defer cleanup()

		ctx := context.Background()

		parentSkills := []string{"go-development"}
		parent, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
			Title: "parent", Type: "task", Priority: "low",
			Skills: &parentSkills,
		})
		require.NoError(t, err)

		empty := []string{}
		child, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
			Title: "child", Type: "task", Priority: "low", Parent: parent.ID,
			Skills: &empty,
		})
		require.NoError(t, err)
		require.NotNil(t, child.Skills)
		assert.Empty(t, *child.Skills, "explicit empty must be preserved")
	})

	t.Run("explicit subtask skills override parent", func(t *testing.T) {
		svc, _, cleanup := setupTest(t)
		defer cleanup()

		ctx := context.Background()

		parentSkills := []string{"go-development"}
		parent, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
			Title: "parent", Type: "task", Priority: "low",
			Skills: &parentSkills,
		})
		require.NoError(t, err)

		childSkills := []string{"typescript-react"}
		child, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
			Title: "child", Type: "task", Priority: "low", Parent: parent.ID,
			Skills: &childSkills,
		})
		require.NoError(t, err)
		require.NotNil(t, child.Skills)
		assert.Equal(t, []string{"typescript-react"}, *child.Skills)
	})
}

// TestListCardsPage_WalkAllPages seeds a project with 50 cards, walks the
// paginated listing with limit=10, and asserts the walk visits every card
// exactly once in ID-ascending order. Guards against off-by-one slicing and
// cursor-skip regressions.
func TestListCardsPage_WalkAllPages(t *testing.T) {
	svc, _, cleanup := setupTest(t)
	defer cleanup()

	ctx := context.Background()

	const total = 50

	for i := range total {
		_, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
			Title:    fmt.Sprintf("Card %d", i),
			Type:     "task",
			Priority: "medium",
		})
		require.NoError(t, err)
	}

	var (
		seen    []string
		cursor  string
		pageNum int
	)

	for {
		pageNum++
		require.LessOrEqual(t, pageNum, 100, "pagination exceeded reasonable page count")

		page, err := svc.ListCardsPage(ctx, "test-project", storage.CardFilter{}, PageOpts{
			Limit:  10,
			Cursor: cursor,
		})
		require.NoError(t, err)

		if pageNum == 1 {
			assert.True(t, page.HasTotal, "first page must include total")
			assert.Equal(t, total, page.Total)
		} else {
			assert.False(t, page.HasTotal, "subsequent pages must not include total")
		}

		for _, c := range page.Items {
			seen = append(seen, c.ID)
		}

		if page.NextCursor == "" {
			break
		}

		cursor = page.NextCursor
	}

	assert.Len(t, seen, total)

	// Ordering should be ID-ascending, stable across pages.
	sorted := slices.Clone(seen)
	slices.Sort(sorted)
	assert.Equal(t, sorted, seen, "paginated walk must be ID-ascending")
}

// TestListCardsPage_InvalidCursor verifies a non-base64url cursor returns
// ErrInvalidCursor so the handler can map it to 400.
func TestListCardsPage_InvalidCursor(t *testing.T) {
	svc, _, cleanup := setupTest(t)
	defer cleanup()

	ctx := context.Background()

	_, err := svc.ListCardsPage(ctx, "test-project", storage.CardFilter{}, PageOpts{
		Limit:  10,
		Cursor: "!!!not-base64url",
	})
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrInvalidCursor)
}

// TestListCardsPage_EmptyProject covers the zero-card case: Items is empty,
// NextCursor is empty, and Total is populated on the first (and only) page.
func TestListCardsPage_EmptyProject(t *testing.T) {
	svc, _, cleanup := setupTest(t)
	defer cleanup()

	ctx := context.Background()

	page, err := svc.ListCardsPage(ctx, "test-project", storage.CardFilter{}, PageOpts{Limit: 10})
	require.NoError(t, err)

	assert.Empty(t, page.Items)
	assert.Empty(t, page.NextCursor)
	assert.True(t, page.HasTotal)
	assert.Equal(t, 0, page.Total)
}

// TestListCardsPage_CursorEncoding confirms the emitted NextCursor decodes
// back to the last-seen card ID - clients must treat it as opaque but the
// server contract is documented base64url(lastID).
func TestListCardsPage_CursorEncoding(t *testing.T) {
	svc, _, cleanup := setupTest(t)
	defer cleanup()

	ctx := context.Background()

	for i := range 3 {
		_, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
			Title:    fmt.Sprintf("Card %d", i),
			Type:     "task",
			Priority: "medium",
		})
		require.NoError(t, err)
	}

	page, err := svc.ListCardsPage(ctx, "test-project", storage.CardFilter{}, PageOpts{Limit: 1})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.NotEmpty(t, page.NextCursor)

	decoded, err := base64.RawURLEncoding.DecodeString(page.NextCursor)
	require.NoError(t, err)
	assert.Equal(t, page.Items[0].ID, string(decoded))
}

// TestListCardsPage_FilterDoesNotAffectTotal confirms Total reflects the
// un-filtered project size. This lets clients show "showing X of Y" while a
// filter is active.
func TestListCardsPage_FilterDoesNotAffectTotal(t *testing.T) {
	svc, _, cleanup := setupTest(t)
	defer cleanup()

	ctx := context.Background()

	// 2 tasks + 1 bug = 3 total.
	for i := range 2 {
		_, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
			Title:    fmt.Sprintf("Task %d", i),
			Type:     "task",
			Priority: "medium",
		})
		require.NoError(t, err)
	}

	_, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
		Title:    "Bug",
		Type:     "bug",
		Priority: "medium",
	})
	require.NoError(t, err)

	// Filter down to bugs only; total should still report 3.
	page, err := svc.ListCardsPage(ctx, "test-project", storage.CardFilter{Type: "bug"}, PageOpts{Limit: 10})
	require.NoError(t, err)

	assert.Len(t, page.Items, 1)
	assert.True(t, page.HasTotal)
	assert.Equal(t, 3, page.Total, "Total must reflect un-filtered project size")
}

func TestCreateCard_RejectsBadSkillNames(t *testing.T) {
	cases := []struct {
		name  string
		input []string
	}{
		{"path traversal", []string{"../etc/passwd"}},
		{"uppercase", []string{"Go-Development"}},
		{"space", []string{"go development"}},
		{"leading dash", []string{"-go-development"}},
		{"leading dot", []string{".secret"}},
		{"slash", []string{"a/b"}},
		{"empty string", []string{""}},
		{"dotdot", []string{".."}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			svc, _, cleanup := setupTest(t)
			defer cleanup()

			skills := c.input
			_, err := svc.CreateCard(context.Background(), "test-project", CreateCardInput{
				Title:    "t",
				Type:     "task",
				Priority: "low",
				Skills:   &skills,
			})
			require.Error(t, err)
			assert.Contains(t, err.Error(), "invalid skill name")
		})
	}
}

func TestCreateCard_AcceptsValidSkillNames(t *testing.T) {
	svc, _, cleanup := setupTest(t)
	defer cleanup()

	skills := []string{"go-development", "documentation", "v1.0", "code_review"}
	card, err := svc.CreateCard(context.Background(), "test-project", CreateCardInput{
		Title:    "t",
		Type:     "task",
		Priority: "low",
		Skills:   &skills,
	})
	require.NoError(t, err)
	require.NotNil(t, card.Skills)
	assert.Equal(t, skills, *card.Skills)
}

func TestPatchCard_RejectsBadSkillNames(t *testing.T) {
	svc, _, cleanup := setupTest(t)
	defer cleanup()

	ctx := context.Background()

	// Create a card.
	card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
		Title:    "test",
		Type:     "task",
		Priority: "low",
	})
	require.NoError(t, err)

	// Try to patch with invalid skill names.
	badSkills := []string{"Uppercase"}
	_, err = svc.PatchCard(ctx, "test-project", card.ID, PatchCardInput{
		Skills: &badSkills,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid skill name")
}

func TestPatchCard_AcceptsValidSkillNames(t *testing.T) {
	svc, _, cleanup := setupTest(t)
	defer cleanup()

	ctx := context.Background()

	// Create a card without skills.
	card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
		Title:    "test",
		Type:     "task",
		Priority: "low",
	})
	require.NoError(t, err)

	// Patch with valid skills.
	skills := []string{"go-development", "code-review"}
	updated, err := svc.PatchCard(ctx, "test-project", card.ID, PatchCardInput{
		Skills: &skills,
	})
	require.NoError(t, err)
	require.NotNil(t, updated.Skills)
	assert.Equal(t, skills, *updated.Skills)
}

func TestPatchCard_TypeChange(t *testing.T) {
	svc, _, cleanup := setupTest(t)
	defer cleanup()

	ctx := context.Background()

	t.Run("changes type to allowed value", func(t *testing.T) {
		card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
			Title:    "switch type",
			Type:     "task",
			Priority: "low",
		})
		require.NoError(t, err)

		newType := "feature"
		updated, err := svc.PatchCard(ctx, "test-project", card.ID, PatchCardInput{
			Type: &newType,
		})
		require.NoError(t, err)
		assert.Equal(t, "feature", updated.Type)
	})

	t.Run("rejects setting type to subtask directly", func(t *testing.T) {
		card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
			Title:    "no manual subtask",
			Type:     "task",
			Priority: "low",
		})
		require.NoError(t, err)

		newType := "subtask"
		_, err = svc.PatchCard(ctx, "test-project", card.ID, PatchCardInput{
			Type: &newType,
		})
		require.Error(t, err)
		assert.ErrorIs(t, err, board.ErrInvalidType)
	})

	t.Run("rejects type not in project's allowed list", func(t *testing.T) {
		card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
			Title:    "unknown type",
			Type:     "task",
			Priority: "low",
		})
		require.NoError(t, err)

		newType := "epic"
		_, err = svc.PatchCard(ctx, "test-project", card.ID, PatchCardInput{
			Type: &newType,
		})
		require.Error(t, err)
		assert.ErrorIs(t, err, board.ErrInvalidType)
	})

	t.Run("rejects changing type on a subtask card", func(t *testing.T) {
		parent, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
			Title:    "parent",
			Type:     "task",
			Priority: "low",
		})
		require.NoError(t, err)

		subtask, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
			Title:    "child",
			Type:     "task",
			Priority: "low",
			Parent:   parent.ID,
		})
		require.NoError(t, err)
		require.Equal(t, board.SubtaskType, subtask.Type)

		newType := "feature"
		_, err = svc.PatchCard(ctx, "test-project", subtask.ID, PatchCardInput{
			Type: &newType,
		})
		require.Error(t, err)
		assert.ErrorIs(t, err, board.ErrInvalidType)
	})
}

func TestPatchCard_PhaseValidation(t *testing.T) {
	svc, _, cleanup := setupTest(t)
	defer cleanup()

	ctx := context.Background()

	card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
		Title:    "phase test",
		Type:     "task",
		Priority: "low",
	})
	require.NoError(t, err)

	bad := "shipping"
	_, err = svc.PatchCard(ctx, "test-project", card.ID, PatchCardInput{Phase: &bad})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid phase")

	good := "plan"
	got, err := svc.PatchCard(ctx, "test-project", card.ID, PatchCardInput{Phase: &good})
	require.NoError(t, err)
	assert.Equal(t, "plan", got.Phase)

	empty := ""
	got, err = svc.PatchCard(ctx, "test-project", card.ID, PatchCardInput{Phase: &empty})
	require.NoError(t, err)
	assert.Empty(t, got.Phase)
}

func TestPatchCard_ModelPins(t *testing.T) {
	svc, _, cleanup := setupTest(t)
	defer cleanup()

	ctx := context.Background()

	card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
		Title:    "model pin test",
		Type:     "task",
		Priority: "low",
	})
	require.NoError(t, err)

	// Set all three pins.
	orch := "anthropic/claude-opus-4"
	coder := "anthropic/claude-sonnet-4-5"
	reviewer := "openai/gpt-4o"

	got, err := svc.PatchCard(ctx, "test-project", card.ID, PatchCardInput{
		ModelOrchestrator: &orch,
		ModelCoder:        &coder,
		ModelReviewer:     &reviewer,
	})
	require.NoError(t, err)
	assert.Equal(t, orch, got.ModelOrchestrator)
	assert.Equal(t, coder, got.ModelCoder)
	assert.Equal(t, reviewer, got.ModelReviewer)

	// Clear one pin with empty string (*string semantics: "" = clear, nil = untouched).
	clearCoder := ""
	got, err = svc.PatchCard(ctx, "test-project", card.ID, PatchCardInput{
		ModelCoder: &clearCoder,
	})
	require.NoError(t, err)
	assert.Equal(t, orch, got.ModelOrchestrator, "orchestrator pin untouched")
	assert.Empty(t, got.ModelCoder, "coder pin cleared")
	assert.Equal(t, reviewer, got.ModelReviewer, "reviewer pin untouched")

	// nil leaves existing value alone.
	got, err = svc.PatchCard(ctx, "test-project", card.ID, PatchCardInput{
		ModelOrchestrator: nil,
	})
	require.NoError(t, err)
	assert.Equal(t, orch, got.ModelOrchestrator, "nil = untouched")
}

func TestCreateCard_ModelPins(t *testing.T) {
	svc, _, cleanup := setupTest(t)
	defer cleanup()

	ctx := context.Background()

	card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
		Title:             "model pin create test",
		Type:              "task",
		Priority:          "low",
		ModelOrchestrator: "anthropic/claude-opus-4",
		ModelCoder:        "anthropic/claude-sonnet-4-5",
		ModelReviewer:     "openai/gpt-4o",
	})
	require.NoError(t, err)
	assert.Equal(t, "anthropic/claude-opus-4", card.ModelOrchestrator)
	assert.Equal(t, "anthropic/claude-sonnet-4-5", card.ModelCoder)
	assert.Equal(t, "openai/gpt-4o", card.ModelReviewer)

	// Pins persist to disk, not just the returned struct.
	reloaded, err := svc.GetCard(ctx, "test-project", card.ID)
	require.NoError(t, err)
	assert.Equal(t, "anthropic/claude-opus-4", reloaded.ModelOrchestrator)
	assert.Equal(t, "anthropic/claude-sonnet-4-5", reloaded.ModelCoder)
	assert.Equal(t, "openai/gpt-4o", reloaded.ModelReviewer)
}

// stubPinModels is the endpoint list card pins are checked against.
type stubPinModels struct {
	ids []string
	err error
}

func (s *stubPinModels) Models(context.Context) ([]modelcatalog.Model, error) {
	if s.err != nil {
		return nil, s.err
	}

	out := make([]modelcatalog.Model, len(s.ids))
	for i, id := range s.ids {
		out[i] = modelcatalog.Model{ID: id}
	}

	return out, nil
}

func TestModelPinValidation(t *testing.T) {
	svc, _, cleanup := setupTest(t)
	defer cleanup()

	ctx := context.Background()
	list := &stubPinModels{ids: []string{"anthropic/claude-sonnet-4.5", "anthropic/claude-sonnet-5.5"}}

	svc.SetModelLister(list)

	t.Run("pin forms", func(t *testing.T) {
		tests := []struct {
			name  string
			pin   string
			valid bool
		}{
			{"listed endpoint slug", "anthropic/claude-sonnet-4.5", true},
			{"listed slug of a Claude model, kept as typed", "anthropic/claude-sonnet-5.5", true},
			{"unlisted endpoint slug", "anthropic/claude-sonet-4.5", false},
			{"alias", "opus", true},
			{"alias fable", "fable", true},
			{"canonical Claude Code ID", "claude-sonnet-5-5", true},
			{"canonical Claude Code ID outside the list", "claude-haiku-5-5", true},
			{"non-canonical Claude Code ID", "claude-sonnet-5.5", false},
			{"capitalised alias", "Opus", false},
			{"slugged alias", "anthropic/opus", false},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
					Title: tt.name, Type: "task", Priority: "medium", ModelCoder: tt.pin,
				})
				if !tt.valid {
					assert.ErrorIs(t, err, ErrInvalidModelPin)

					return
				}

				require.NoError(t, err)
				assert.Equal(t, tt.pin, card.ModelCoder, "a pin is stored as typed")
			})
		}
	})

	t.Run("patch rejects changed-to-unknown pin", func(t *testing.T) {
		card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
			Title: "t3", Type: "task", Priority: "medium",
		})
		require.NoError(t, err)

		bad := "vendor/none"
		_, err = svc.PatchCard(ctx, "test-project", card.ID, PatchCardInput{ModelReviewer: &bad})
		require.ErrorIs(t, err, ErrInvalidModelPin)

		alias := "haiku"
		updated, err := svc.PatchCard(ctx, "test-project", card.ID, PatchCardInput{ModelReviewer: &alias})
		require.NoError(t, err)
		assert.Equal(t, "haiku", updated.ModelReviewer)
	})

	t.Run("unchanged legacy pin passes patch", func(t *testing.T) {
		// Simulate a pre-validation pin: allow it during create, then shrink
		// the list so it would fail if re-validated.
		list.ids = append(list.ids, "legacy/old-model")
		card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
			Title: "t4", Type: "task", Priority: "medium",
			ModelOrchestrator: "legacy/old-model",
		})
		require.NoError(t, err)

		list.ids = list.ids[:len(list.ids)-1]

		// A patch carrying the same pin value must NOT be rejected.
		updated, err := svc.PatchCard(ctx, "test-project", card.ID, PatchCardInput{
			Title:             new("t4 renamed"),
			ModelOrchestrator: new("legacy/old-model"),
		})
		require.NoError(t, err)
		assert.Equal(t, "legacy/old-model", updated.ModelOrchestrator)
	})

	t.Run("clearing a pin always passes", func(t *testing.T) {
		card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
			Title: "t5", Type: "task", Priority: "medium",
			ModelCoder: "anthropic/claude-sonnet-4.5",
		})
		require.NoError(t, err)

		empty := ""
		_, err = svc.PatchCard(ctx, "test-project", card.ID, PatchCardInput{ModelCoder: &empty})
		require.NoError(t, err)
	})

	// An outage or an install without a catalog never blocks a card edit.
	t.Run("anything passes while there is no list", func(t *testing.T) {
		tests := []struct {
			name   string
			lister ModelLister
		}{
			{"empty list", &stubPinModels{}},
			{"list cannot be loaded", &stubPinModels{err: errors.New("gateway down")}},
			{"nil Builder", (*modelcatalog.Builder)(nil)},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				svc.SetModelLister(tt.lister)
				t.Cleanup(func() { svc.SetModelLister(list) })

				for _, pin := range []string{"anything/goes", "claude-sonnet-5.5", "opus"} {
					card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
						Title: "t6", Type: "task", Priority: "medium", ModelCoder: pin,
					})
					require.NoError(t, err, pin)
					assert.Equal(t, pin, card.ModelCoder)
				}
			})
		}
	})

	t.Run("pin over the entry cap", func(t *testing.T) {
		atCap := "claude-" + strings.Repeat("a", modelrows.MaxEntryBytes-len("claude-"))
		overCap := atCap + "a"

		for _, lister := range []ModelLister{list, nil} {
			svc.SetModelLister(lister)
			t.Cleanup(func() { svc.SetModelLister(list) })

			_, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
				Title: "t8", Type: "task", Priority: "medium", ModelCoder: overCap,
			})
			require.ErrorIs(t, err, ErrFieldTooLong)

			card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
				Title: "t8", Type: "task", Priority: "medium", ModelCoder: atCap,
			})
			require.NoError(t, err)

			_, err = svc.PatchCard(ctx, "test-project", card.ID, PatchCardInput{ModelReviewer: &overCap})
			require.ErrorIs(t, err, ErrFieldTooLong)
		}
	})

	t.Run("stored pin over the entry cap does not block other updates", func(t *testing.T) {
		long := "claude-" + strings.Repeat("a", modelrows.MaxEntryBytes)

		card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
			Title: "t9", Type: "task", Priority: "medium",
		})
		require.NoError(t, err)

		stored, err := svc.store.GetCard(ctx, "test-project", card.ID)
		require.NoError(t, err)

		stored.ModelCoder = long
		require.NoError(t, svc.store.UpdateCard(ctx, "test-project", stored))

		updated, err := svc.PatchCard(ctx, "test-project", card.ID, PatchCardInput{
			Title:      new("t9 renamed"),
			ModelCoder: &long,
		})
		require.NoError(t, err)
		assert.Equal(t, "t9 renamed", updated.Title)
		assert.Equal(t, long, updated.ModelCoder)
	})

	t.Run("nil lister skips the list and form checks", func(t *testing.T) {
		svc.SetModelLister(nil)
		_, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
			Title: "t7", Type: "task", Priority: "medium",
			ModelCoder: "anything/goes",
		})
		require.NoError(t, err)
	})
}

// TestPatchCardUpsertSection verifies the UpsertSection field on
// PatchCardInput: replace-or-append semantics via board.UpsertSection,
// mutual exclusivity with Body, heading validation, and the combined-length
// cap enforced once the current body is in hand.
func TestPatchCardUpsertSection(t *testing.T) {
	ctx := context.Background()

	const initialBody = "intro\n\n## Plan\n\nold\n"

	// newUpsertTestCard creates a card with the given body and claims it as
	// "agent-1", matching the PatchCard AgentID ownership checks exercised below.
	newUpsertTestCard := func(t *testing.T, body string) (*CardService, *board.Card) {
		t.Helper()

		svc, _, cleanup := setupTest(t)
		t.Cleanup(cleanup)

		card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
			Title: "upsert section test", Type: "task", Priority: "medium",
			Body: body,
		})
		require.NoError(t, err)

		_, err = svc.ClaimCard(ctx, "test-project", card.ID, "agent-1")
		require.NoError(t, err)

		return svc, card
	}

	t.Run("upsert new section appends", func(t *testing.T) {
		svc, card := newUpsertTestCard(t, initialBody)

		got, err := svc.PatchCard(ctx, "test-project", card.ID, PatchCardInput{
			AgentID:       "agent-1",
			UpsertSection: &SectionPatch{Heading: "Review Findings (Round 1)", Content: "- f1"},
		})
		require.NoError(t, err)
		assert.True(t, strings.HasSuffix(got.Body, "## Review Findings (Round 1)\n\n- f1\n"),
			"body should end with the new section, got %q", got.Body)
		assert.Contains(t, got.Body, "## Plan\n\nold", "existing human text must be untouched")
	})

	t.Run("upsert existing heading replaces in place", func(t *testing.T) {
		svc, card := newUpsertTestCard(t, initialBody)

		got, err := svc.PatchCard(ctx, "test-project", card.ID, PatchCardInput{
			AgentID:       "agent-1",
			UpsertSection: &SectionPatch{Heading: "Plan", Content: "new"},
		})
		require.NoError(t, err)
		assert.Contains(t, got.Body, "## Plan\n\nnew\n")
		assert.NotContains(t, got.Body, "old")
	})

	t.Run("body and upsert_section are mutually exclusive", func(t *testing.T) {
		svc, card := newUpsertTestCard(t, initialBody)

		newBody := "replacement"
		_, err := svc.PatchCard(ctx, "test-project", card.ID, PatchCardInput{
			AgentID:       "agent-1",
			Body:          &newBody,
			UpsertSection: &SectionPatch{Heading: "Plan", Content: "new"},
		})
		require.Error(t, err)
		assert.ErrorContains(t, err, "mutually exclusive")
	})

	t.Run("heading containing a newline is rejected", func(t *testing.T) {
		svc, card := newUpsertTestCard(t, initialBody)

		_, err := svc.PatchCard(ctx, "test-project", card.ID, PatchCardInput{
			AgentID:       "agent-1",
			UpsertSection: &SectionPatch{Heading: "Plan\nInjected", Content: "new"},
		})
		require.Error(t, err)
		assert.ErrorIs(t, err, ErrInvalidSectionPatch)
	})

	t.Run("empty or whitespace-only heading is rejected", func(t *testing.T) {
		svc, card := newUpsertTestCard(t, initialBody)

		_, err := svc.PatchCard(ctx, "test-project", card.ID, PatchCardInput{
			AgentID:       "agent-1",
			UpsertSection: &SectionPatch{Heading: "   ", Content: "new"},
		})
		require.Error(t, err)
		assert.ErrorIs(t, err, ErrInvalidSectionPatch)
	})

	t.Run("'#'-prefixed heading is rejected", func(t *testing.T) {
		svc, card := newUpsertTestCard(t, initialBody)

		_, err := svc.PatchCard(ctx, "test-project", card.ID, PatchCardInput{
			AgentID:       "agent-1",
			UpsertSection: &SectionPatch{Heading: "## Plan", Content: "new"},
		})
		require.Error(t, err)
		assert.ErrorIs(t, err, ErrInvalidSectionPatch)
	})

	t.Run("combined length over the body cap is rejected", func(t *testing.T) {
		big := strings.Repeat("a", maxBodyLen-100)
		svc, card := newUpsertTestCard(t, big)

		_, err := svc.PatchCard(ctx, "test-project", card.ID, PatchCardInput{
			AgentID:       "agent-1",
			UpsertSection: &SectionPatch{Heading: "Overflow", Content: strings.Repeat("b", 1000)},
		})
		require.Error(t, err)
		assert.ErrorIs(t, err, ErrFieldTooLong)
	})
}

// withFrontmatterKey inserts line as the first frontmatter key of a
// serialized card.
func withFrontmatterKey(t *testing.T, card []byte, line string) []byte {
	t.Helper()

	rest, ok := bytes.CutPrefix(card, []byte("---\n"))
	require.True(t, ok, "serialized card must open with a frontmatter delimiter")

	return slices.Concat([]byte("---\n"+line+"\n"), rest)
}

// frontmatterKeys decodes the YAML frontmatter of a card file into a map, so
// a test can see every key the file holds, known to board.Card or not.
func frontmatterKeys(t *testing.T, data []byte) map[string]any {
	t.Helper()

	rest, ok := bytes.CutPrefix(data, []byte("---\n"))
	require.True(t, ok)

	fm, _, ok := bytes.Cut(rest, []byte("\n---"))
	require.True(t, ok)

	var keys map[string]any
	require.NoError(t, yaml.Unmarshal(fm, &keys))

	return keys
}

// TestPatchCard_RewriteDropsStoredMaxCapability: a card file holding
// max_capability (a shared-board peer may still write it) loads, and the next
// write of the card leaves the key out.
func TestPatchCard_RewriteDropsStoredMaxCapability(t *testing.T) {
	var cardPath string

	svc, _, cleanup := setupSeededTest(t, func(projectDir string) {
		created := time.Date(2026, 3, 30, 10, 0, 0, 0, time.UTC)
		data, err := board.SerializeCard(&board.Card{
			ID: "TEST-001", Title: "Stored card", Project: "test-project", Type: "task",
			State: "todo", Priority: "medium", Autonomous: true, Created: created, Updated: created,
		})
		require.NoError(t, err)

		cardPath = filepath.Join(projectDir, "tasks", "TEST-001.md")
		require.NoError(t, os.WriteFile(cardPath, withFrontmatterKey(t, data, "max_capability: true"), 0o644))
	})
	defer cleanup()

	ctx := context.Background()

	card, err := svc.GetCard(ctx, "test-project", "TEST-001")
	require.NoError(t, err)
	assert.True(t, card.Autonomous)

	title := "Renamed"
	_, err = svc.PatchCard(ctx, "test-project", "TEST-001", PatchCardInput{Title: &title})
	require.NoError(t, err)

	data, err := os.ReadFile(cardPath)
	require.NoError(t, err)

	keys := frontmatterKeys(t, data)
	assert.Equal(t, "Renamed", keys["title"])
	assert.Equal(t, true, keys["autonomous"])
	assert.NotContains(t, keys, "max_capability")
}

// TestCreatePatchCard_DependsOnLimit verifies that create and PATCH both
// reject a depends_on list over MaxDependsOn with the same error the Labels
// count limit produces (ErrFieldTooLong), before any card mutation is
// applied.
func TestCreatePatchCard_DependsOnLimit(t *testing.T) {
	overLimit := make([]string, MaxDependsOn+1)
	for i := range overLimit {
		overLimit[i] = fmt.Sprintf("TEST-%d", i+1)
	}

	t.Run("create", func(t *testing.T) {
		svc, _, cleanup := setupTest(t)
		defer cleanup()

		_, err := svc.CreateCard(context.Background(), "test-project", CreateCardInput{
			Title:     "t",
			Type:      "task",
			Priority:  "low",
			DependsOn: overLimit,
		})
		require.Error(t, err)
		assert.ErrorIs(t, err, ErrFieldTooLong)
	})

	t.Run("patch", func(t *testing.T) {
		svc, _, cleanup := setupTest(t)
		defer cleanup()

		ctx := context.Background()

		card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
			Title:    "t",
			Type:     "task",
			Priority: "low",
		})
		require.NoError(t, err)

		_, err = svc.PatchCard(ctx, "test-project", card.ID, PatchCardInput{
			DependsOn: overLimit,
		})
		require.Error(t, err)
		assert.ErrorIs(t, err, ErrFieldTooLong)
	})
}

// TestDeleteCard_DependentsGuard: deleting a card an open card depends on
// would block that dependent for good, so it is refused. A terminal dependent
// keeps a harmless dangling reference and stays editable.
func TestDeleteCard_DependentsGuard(t *testing.T) {
	tests := []struct {
		dependentState string
		refused        bool
	}{
		{board.StateTodo, true},
		{board.StateDone, false},
		{board.StateNotPlanned, false},
	}

	for _, tt := range tests {
		t.Run(tt.dependentState, func(t *testing.T) {
			svc, _, cleanup := setupTest(t)
			defer cleanup()

			ctx := context.Background()

			dep, err := svc.CreateCard(ctx, "test-project", CreateCardInput{Title: "dependency", Type: "task", Priority: "medium"})
			require.NoError(t, err)

			dependent, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
				Title: "dependent", Type: "task", Priority: "medium", DependsOn: []string{dep.ID},
			})
			require.NoError(t, err)

			if tt.dependentState == board.StateDone {
				_, err = svc.TransitionTo(ctx, "test-project", dep.ID, board.StateDone)
				require.NoError(t, err)
			}

			if tt.dependentState != board.StateTodo {
				_, err = svc.TransitionTo(ctx, "test-project", dependent.ID, tt.dependentState)
				require.NoError(t, err)
			}

			err = svc.DeleteCard(ctx, "test-project", dep.ID)

			if tt.refused {
				var ve *board.ValidationError
				require.ErrorAs(t, err, &ve)
				require.ErrorIs(t, err, board.ErrInvalidType)

				_, getErr := svc.GetCard(ctx, "test-project", dep.ID)
				require.NoError(t, getErr, "the refused delete keeps the card")

				return
			}

			require.NoError(t, err)

			patched, err := svc.PatchCard(ctx, "test-project", dependent.ID, PatchCardInput{Body: new("edited")})
			require.NoError(t, err, "a dependent whose dependency was deleted stays editable")
			assert.Equal(t, "edited", patched.Body)
		})
	}
}

// TestDeleteCard_RefusesWhileAWorkerIsLive: deleting an unfinished card whose
// worker is queued or running orphans the worker, since Stop finds workers by
// card. A finished card's worker is being reaped, so its delete goes through.
func TestDeleteCard_RefusesWhileAWorkerIsLive(t *testing.T) {
	tests := []struct {
		state   string
		status  string
		refused bool
	}{
		{board.StateTodo, "", false},
		{board.StateTodo, "failed", false},
		{board.StateTodo, "killed", false},
		{board.StateTodo, "parked", false},
		{board.StateTodo, "queued", true},
		{board.StateTodo, "running", true},
		{board.StateDone, "running", false},
		{board.StateNotPlanned, "queued", false},
	}

	for _, tt := range tests {
		t.Run(tt.state+" worker "+cmp.Or(tt.status, "idle"), func(t *testing.T) {
			svc, _, cleanup := setupTest(t)
			defer cleanup()

			ctx := context.Background()

			card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{Title: "delete target", Type: "task", Priority: "medium"})
			require.NoError(t, err)

			if tt.status != "" {
				_, err = svc.UpdateWorkerStatus(ctx, "test-project", card.ID, tt.status, "seed")
				require.NoError(t, err)
			}

			if tt.state != board.StateTodo {
				moved, err := svc.TransitionTo(ctx, "test-project", card.ID, tt.state)
				require.NoError(t, err)
				require.Equal(t, tt.status, moved.WorkerStatus, "the transition keeps the worker status")
			}

			err = svc.DeleteCard(ctx, "test-project", card.ID)
			if tt.refused {
				require.ErrorIs(t, err, ErrWorkerActive)

				_, getErr := svc.GetCard(ctx, "test-project", card.ID)
				require.NoError(t, getErr, "the refused delete keeps the card")

				return
			}

			require.NoError(t, err)
		})
	}
}

func TestAddLogEntry_ReservedActions(t *testing.T) {
	ctx := context.Background()

	for _, action := range []string{board.ClaimedAction, board.ReleasedAction, board.StateChangedAction, board.MergeAction} {
		t.Run(action, func(t *testing.T) {
			svc, _, cleanup := setupTest(t)
			defer cleanup()

			card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
				Title: "t", Type: "task", Priority: "low",
			})
			require.NoError(t, err)

			before := len(card.ActivityLog)

			_, err = svc.AddLogEntry(ctx, "test-project", card.ID, board.ActivityEntry{Agent: "human:alice", Action: action, Message: "forged"})
			require.ErrorIs(t, err, ErrReservedLogAction)

			got, err := svc.GetCard(ctx, "test-project", card.ID)
			require.NoError(t, err)
			assert.Len(t, got.ActivityLog, before)
		})
	}

	t.Run("ordinary action accepted", func(t *testing.T) {
		svc, _, cleanup := setupTest(t)
		defer cleanup()

		card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
			Title: "t", Type: "task", Priority: "low",
		})
		require.NoError(t, err)

		got, err := svc.AddLogEntry(ctx, "test-project", card.ID, board.ActivityEntry{Agent: "human:alice", Action: "note", Message: "ok"})
		require.NoError(t, err)
		assert.Equal(t, "note", got.ActivityLog[len(got.ActivityLog)-1].Action)
	})
}

func TestPatchCardExpectUpdated(t *testing.T) {
	svc, _, cleanup := setupTest(t)
	defer cleanup()

	ctx := context.Background()

	created, err := svc.CreateCard(ctx, "test-project", CreateCardInput{Title: "orig", Type: "task", Priority: "low"})
	require.NoError(t, err)

	// A card read back from disk, as Sentinel reads it.
	read, err := svc.GetCard(ctx, "test-project", created.ID)
	require.NoError(t, err)

	stale := read.Updated
	newTitle := "sentinel"

	_, err = svc.PatchCard(ctx, "test-project", created.ID, PatchCardInput{Title: &newTitle, ExpectUpdated: &stale})
	require.NoError(t, err)

	// A write in between makes the held timestamp stale.
	humanTitle := "human"
	_, err = svc.PatchCard(ctx, "test-project", created.ID, PatchCardInput{Title: &humanTitle})
	require.NoError(t, err)

	lateTitle := "late"
	_, err = svc.PatchCard(ctx, "test-project", created.ID, PatchCardInput{Title: &lateTitle, ExpectUpdated: &stale})
	require.ErrorIs(t, err, ErrCardChanged)

	got, err := svc.GetCard(ctx, "test-project", created.ID)
	require.NoError(t, err)
	assert.Equal(t, "human", got.Title)
}

func TestPatchCardExpectBody(t *testing.T) {
	tests := []struct {
		name    string
		reload  bool // a board-repo reload rewrites the body, keeping Updated
		wantErr error
	}{
		{"the body as read writes", false, nil},
		{"a body changed under the same updated refuses", true, ErrCardChanged},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, _, cleanup := setupTest(t)
			defer cleanup()

			ctx := context.Background()

			created, err := svc.CreateCard(ctx, "test-project", CreateCardInput{Title: "orig", Type: "task", Priority: "low", Body: "as read\n"})
			require.NoError(t, err)

			read, err := svc.GetCard(ctx, "test-project", created.ID)
			require.NoError(t, err)

			if tt.reload {
				stored, err := svc.store.GetCard(ctx, "test-project", created.ID)
				require.NoError(t, err)

				stored.Body = "as reloaded\n"
				require.NoError(t, svc.store.UpdateCard(ctx, "test-project", stored))
			}

			before, err := svc.GetCard(ctx, "test-project", created.ID)
			require.NoError(t, err)
			require.True(t, before.Updated.Equal(read.Updated))

			written := "as written\n"
			_, err = svc.PatchCard(ctx, "test-project", created.ID, PatchCardInput{
				Body: &written, ExpectUpdated: &read.Updated, ExpectBody: &read.Body,
			})

			got, getErr := svc.GetCard(ctx, "test-project", created.ID)
			require.NoError(t, getErr)

			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				assert.Equal(t, before.Body, got.Body, "the card is left as the reload wrote it")
				assert.True(t, got.Updated.Equal(read.Updated))

				return
			}

			require.NoError(t, err)
			assert.Equal(t, written, got.Body)
		})
	}
}

func TestTransitionToAs(t *testing.T) {
	svc, _, cleanup := setupTest(t)
	defer cleanup()

	ctx := context.Background()

	card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{Title: "t", Type: "task", Priority: "medium"})
	require.NoError(t, err)

	started, err := svc.TransitionTo(ctx, "test-project", card.ID, board.StateInProgress)
	require.NoError(t, err)

	_, err = svc.TransitionToAs(ctx, "test-project", card.ID, board.StateTodo, "system:sentinel", card.Updated)
	require.ErrorIs(t, err, ErrCardChanged, "a write since the caller read the card wins")

	unmoved, err := svc.GetCard(ctx, "test-project", card.ID)
	require.NoError(t, err)
	assert.Equal(t, board.StateInProgress, unmoved.State)

	moved, err := svc.TransitionToAs(ctx, "test-project", card.ID, board.StateTodo, "system:sentinel", started.Updated)
	require.NoError(t, err)
	assert.Equal(t, board.StateTodo, moved.State)

	last := moved.ActivityLog[len(moved.ActivityLog)-1]
	assert.Equal(t, board.StateChangedAction, last.Action)
	assert.Equal(t, "system:sentinel", last.Agent)
}
