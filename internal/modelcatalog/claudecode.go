package modelcatalog

import (
	"context"
	"slices"

	"github.com/mhersson/contextmatrix-protocol/selection"
)

// DefaultClaudeCodeWindow is the window of a Claude Code ID the served catalog
// does not size.
const DefaultClaudeCodeWindow = 1_000_000

// claudeCodeContextWindow is the window of a Claude Code alias or well-formed
// ID, 0 for any other name. Only exact IDs match: a window lookup resolves no
// names.
func claudeCodeContextWindow(name string) int {
	if id, ok := selection.ClaudeCodeModelID(name); ok && id == name {
		return DefaultClaudeCodeWindow
	}

	return 0
}

// ClaudeCodeModels is the Claude Code channel's model list: the aliases in
// selection.ClaudeCodeAliases order, then defaultModel when it is set and not
// an alias. A window comes from ContextWindow, the default Claude Code window
// when that has none. No entry is priced. A nil receiver still yields the list.
func (b *Builder) ClaudeCodeModels(ctx context.Context, defaultModel string) []Model {
	ids := selection.ClaudeCodeAliases()
	if defaultModel != "" && !slices.Contains(ids, defaultModel) {
		ids = append(ids, defaultModel)
	}

	out := make([]Model, len(ids))

	for i, id := range ids {
		window := b.ContextWindow(ctx, id)
		if window <= 0 {
			window = claudeCodeContextWindow(id)
		}

		out[i] = Model{ID: id, ContextWindow: window}
	}

	return out
}
