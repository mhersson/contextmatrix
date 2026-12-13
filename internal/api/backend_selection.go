package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	protocol "github.com/mhersson/contextmatrix-protocol"
	"github.com/mhersson/contextmatrix-protocol/selection"

	"github.com/mhersson/contextmatrix/internal/board"
	"github.com/mhersson/contextmatrix/internal/config"
	"github.com/mhersson/contextmatrix/internal/ctxlog"
	"github.com/mhersson/contextmatrix/internal/llmchannel"
	"github.com/mhersson/contextmatrix/internal/modelcatalog"
	"github.com/mhersson/contextmatrix/internal/modelrows"
	"github.com/mhersson/contextmatrix/internal/opstore/sqlite"
)

// The agent hands the selection to its container as one environment string,
// "CMX_SELECTION=" plus the JSON; Linux caps one string at 131,072 bytes,
// its terminating NUL included.
const (
	selectionEnvPrefix   = "CMX_SELECTION="
	maxSelectionEnvBytes = 131_072
)

// selectionTooLargeError is a selection that would not fit the agent's
// environment string. Size counts the whole string.
type selectionTooLargeError struct{ size int }

func (e *selectionTooLargeError) Error() string {
	return fmt.Sprintf("the selection takes %d bytes; the limit is %d", e.size, maxSelectionEnvBytes)
}

// modelRowsReader is the lenient read a run's rows come from. Implemented by
// opstore/sqlite.Store.
type modelRowsReader interface {
	ReadableModelRows(ctx context.Context, project string) (modelrows.Scope, []sqlite.UnreadableModelRow, error)
}

// modelChoice is what a fresh agent run is given to pick and reach a model,
// and the LLM channel mode its endpoint belongs to.
type modelChoice struct {
	model     string
	selection *protocol.SelectionContext
	endpoint  *protocol.LLMEndpoint
	mode      llmchannel.Mode
}

// chooseModel resolves the model choice on the agent's effective LLM channel:
// the channel default, the selection on that channel and the endpoint. The
// card's pins join selection.models. A selection the agent could not hand its
// container is a *selectionTooLargeError.
func (h *backendHandlers) chooseModel(ctx context.Context, project string, card *board.Card) (modelChoice, error) {
	var choice modelChoice

	choice.endpoint, choice.mode = h.llmChannel.EndpointFor(config.BackendNameAgent,
		h.llmChannel.Effective(config.BackendNameAgent))

	choice.model = h.backendCfg.DefaultModel
	if choice.mode == llmchannel.ModeClaudeCode {
		choice.model = h.claudeCodeDefaultModel
	}

	rows := h.runRows(ctx, project, modelrows.Channel(choice.mode))

	sel := &protocol.SelectionContext{Rows: wireRows(rows)}
	sel.Models = h.selectionModels(ctx, choice.mode, pickableModels(rows, choice.model, card))

	if choice.mode == llmchannel.ModeEndpoint {
		sel.Blacklist = h.endpointBlacklist(ctx, project, card.ID)
	}

	body, err := json.Marshal(sel)
	if err != nil {
		return modelChoice{}, fmt.Errorf("encode model selection: %w", err)
	}

	if size := len(selectionEnvPrefix) + len(body) + 1; size > maxSelectionEnvBytes {
		return modelChoice{}, &selectionTooLargeError{size: size}
	}

	choice.selection = sel

	return choice, nil
}

// runRows resolves the rows a run on channel carries: per role the project's
// row, else the global row. A row CM cannot read, or a scope it cannot read at
// all, leaves each role it could have supplied on the channel default instead
// of failing the run; each is logged.
func (h *backendHandlers) runRows(ctx context.Context, project string, channel modelrows.Channel) modelrows.ChannelRows {
	if h.modelRows == nil {
		return modelrows.ChannelRows{}
	}

	log := ctxlog.Logger(ctx)

	projectRows, unreadable, err := h.modelRows.ReadableModelRows(ctx, project)
	if err != nil {
		log.Error("failed to read the project's model rows; every role runs the channel default",
			"project", project, "channel", channel, "error", err)

		return modelrows.ChannelRows{}
	}

	// A role whose project row is unreadable must not fall through to the
	// global row: the operator overrode that row for this project.
	shadowed := logUnreadableRows(ctx, project, "project", channel, unreadable)

	globalRows, unreadable, err := h.modelRows.ReadableModelRows(ctx, "")
	if err != nil {
		log.Error("failed to read the global model rows; roles without a project row run the channel default",
			"project", project, "channel", channel, "error", err)
	} else {
		logUnreadableRows(ctx, project, "global", channel, unreadable)
	}

	rows := modelrows.Resolve(projectRows, globalRows, channel)
	for _, role := range shadowed {
		delete(rows, role)
	}

	return rows
}

// logUnreadableRows logs each unreadable row on channel and returns their roles.
func logUnreadableRows(ctx context.Context, project, scope string, channel modelrows.Channel,
	unreadable []sqlite.UnreadableModelRow,
) []modelrows.Role {
	var roles []modelrows.Role

	for _, u := range unreadable {
		if u.Channel != channel {
			continue
		}

		ctxlog.Logger(ctx).Error("unreadable model row; the role runs the channel default",
			"project", project, "scope", scope, "channel", channel, "role", u.Role, "error", u.Err)

		roles = append(roles, u.Role)
	}

	return roles
}

// wireRows is rows on the wire; never nil, so no row encodes as "rows":{}.
func wireRows(rows modelrows.ChannelRows) *protocol.ModelRows {
	wire := func(r modelrows.Row) protocol.ModelRow { return protocol.ModelRow{Models: r.Models, Effort: r.Effort} }

	return &protocol.ModelRows{
		Orchestrator: wire(rows[modelrows.RoleOrchestrator]),
		Coder:        wire(rows[modelrows.RoleCoder]),
		Reviewer:     wire(rows[modelrows.RoleReviewer]),
	}
}

// pickableModels is every model a run can pick, each once: the rows' entries,
// the channel default and the card's three pins.
func pickableModels(rows modelrows.ChannelRows, model string, card *board.Card) []string {
	var out []string

	add := func(m string) {
		if m != "" && !slices.Contains(out, m) {
			out = append(out, m)
		}
	}

	for _, role := range modelrows.Roles() {
		for _, m := range rows[role].Models {
			add(m)
		}
	}

	add(model)
	add(card.ModelOrchestrator)
	add(card.ModelCoder)
	add(card.ModelReviewer)

	return out
}

// selectionModels is the selection.models entry of each model in slugs the
// channel serves, sorted by slug. Endpoint: from the gateway's tool-capable
// list, none when the list cannot be loaded. Claude Code: every alias or ID
// selection.ClaudeCodeModelID accepts, keyed by its output, with no price.
func (h *backendHandlers) selectionModels(ctx context.Context, mode llmchannel.Mode, slugs []string) []protocol.ModelInfo {
	lister := h.models
	if lister == nil {
		lister = (*modelcatalog.Builder)(nil)
	}

	var out []protocol.ModelInfo

	if mode == llmchannel.ModeClaudeCode {
		for _, s := range slugs {
			id, ok := selection.ClaudeCodeModelID(s)
			if !ok || slices.ContainsFunc(out, func(m protocol.ModelInfo) bool { return m.Slug == id }) {
				continue
			}

			window := lister.ContextWindow(ctx, id)
			if window <= 0 {
				window = modelcatalog.DefaultClaudeCodeWindow
			}

			out = append(out, protocol.ModelInfo{Slug: id, ContextWindow: window})
		}
	} else {
		served, err := lister.Models(ctx)
		if err != nil {
			if !errors.Is(err, modelcatalog.ErrNoCatalog) {
				ctxlog.Logger(ctx).Warn("failed to load the model list; the run carries no models", "error", err)
			}

			return nil
		}

		byID := make(map[string]modelcatalog.Model, len(served))
		for _, m := range served {
			byID[m.ID] = m
		}

		for _, s := range slugs {
			m, ok := byID[s]
			if !ok {
				continue
			}

			info := protocol.ModelInfo{Slug: s, ContextWindow: m.ContextWindow}
			if m.Priced {
				info.PromptPricePerTok, info.CompletionPricePerTok = m.Price.Prompt, m.Price.Completion
			}

			out = append(out, info)
		}
	}

	slices.SortFunc(out, func(a, b protocol.ModelInfo) int { return strings.Compare(a.Slug, b.Slug) })

	return out
}

// endpointBlacklist reads the blacklist best-effort: a failed read is logged
// and the run proceeds without it.
func (h *backendHandlers) endpointBlacklist(ctx context.Context, project, id string) []string {
	if h.blacklist == nil {
		return nil
	}

	slugs, err := h.blacklist.BlacklistedSlugs(ctx)
	if err != nil {
		ctxlog.Logger(ctx).Warn("failed to read model blacklist; proceeding without it",
			"card_id", id, "project", project, "error", err)

		return nil
	}

	return slugs
}
