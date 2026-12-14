package modelcatalog

import (
	"context"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestContextWindow_FallsBackForClaudeCodeIDs(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	var noCatalog *Builder

	served := NewBuilder(0)
	seedCatalog(t, served, map[string]orEntry{
		"z-ai/glm-5.2":     {ContextWindow: 131072},
		"claude-haiku-5-5": {ContextWindow: 200000},
	})

	tests := []struct {
		name  string
		b     *Builder
		model string
		want  int
	}{
		{"no catalog, catalog id", noCatalog, "claude-sonnet-5-5", 1_000_000},
		{"no catalog, anthropic slug", noCatalog, "anthropic/claude-opus-5.5", 0},
		{"no catalog, dotted bare name", noCatalog, "claude-sonnet-5.5", 0},
		{"no catalog, unknown model", noCatalog, "deepseek/deepseek-v4-flash", 0},
		{"served catalog lacks the id", served, "claude-sonnet-5-5", 1_000_000},
		{"served entry wins", served, "claude-haiku-5-5", 200000},
		{"served non-claude model", served, "z-ai/glm-5.2", 131072},
		{"well-formed id the catalog never lists", served, "claude-fable-5-5", 1_000_000},
		{"dotted anthropic slug is not an id", served, "anthropic/claude-opus-5.5", 0},
		{"no catalog, alias opus", noCatalog, "opus", 1_000_000},
		{"no catalog, alias sonnet", noCatalog, "sonnet", 1_000_000},
		{"served, alias haiku", served, "haiku", 1_000_000},
		{"served, alias fable", served, "fable", 1_000_000},
		{"capitalised alias", served, "Opus", 0},
		{"context suffix", noCatalog, "claude-opus-4-7[1m]", 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tt.want, tt.b.ContextWindow(ctx, tt.model))
		})
	}
}

// TestBuilder_ClaudeCodeModels: the four aliases in order, then the default
// when it is not one of them; a model the gateway lists takes its window,
// every other one the default Claude Code window; nothing is priced.
func TestBuilder_ClaudeCodeModels(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	var noCatalog *Builder

	served := NewBuilder(0)
	seedCatalog(t, served, map[string]orEntry{
		"claude-haiku-5-5": {ContextWindow: 200000, Tools: true},
		"claude-fable-5-5": {Tools: true},
	})

	aliases := []Model{
		{ID: "opus", ContextWindow: 1_000_000},
		{ID: "sonnet", ContextWindow: 1_000_000},
		{ID: "haiku", ContextWindow: 1_000_000},
		{ID: "fable", ContextWindow: 1_000_000},
	}

	tests := []struct {
		name         string
		b            *Builder
		defaultModel string
		want         []Model
	}{
		{"alias default is not repeated", served, "sonnet", aliases},
		{"canonical default is appended", served, "claude-opus-5-5", append(slices.Clone(aliases), Model{ID: "claude-opus-5-5", ContextWindow: 1_000_000})},
		{"no default", served, "", aliases},
		{"gateway window wins", served, "claude-haiku-5-5", append(slices.Clone(aliases), Model{ID: "claude-haiku-5-5", ContextWindow: 200000})},
		{"gateway entry without a window", served, "claude-fable-5-5", append(slices.Clone(aliases), Model{ID: "claude-fable-5-5", ContextWindow: 1_000_000})},
		{"nil receiver", noCatalog, "claude-opus-5-5", append(slices.Clone(aliases), Model{ID: "claude-opus-5-5", ContextWindow: 1_000_000})},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tt.want, tt.b.ClaudeCodeModels(ctx, tt.defaultModel))
		})
	}
}
