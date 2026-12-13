package api

import (
	"context"
	"net/http"
	"slices"

	"github.com/mhersson/contextmatrix-protocol/selection"

	"github.com/mhersson/contextmatrix/internal/config"
	"github.com/mhersson/contextmatrix/internal/ctxlog"
	"github.com/mhersson/contextmatrix/internal/llmchannel"
	"github.com/mhersson/contextmatrix/internal/modelcatalog"
	"github.com/mhersson/contextmatrix/internal/opstore/sqlite"
)

// modelLister is the per-channel model list behind GET /api/models, the chat
// and blueprint pickers and a run's selection.models. Implemented by
// *modelcatalog.Builder, whose methods are nil-receiver safe.
type modelLister interface {
	Models(ctx context.Context) ([]modelcatalog.Model, error)
	ClaudeCodeModels(ctx context.Context, defaultModel string) []modelcatalog.Model
	ContextWindow(ctx context.Context, name string) int
}

// blacklistEntriesReader reads the blacklist with reasons. Implemented by
// opstore/sqlite.Store.
type blacklistEntriesReader interface {
	BlacklistEntries(ctx context.Context) ([]sqlite.BlacklistEntry, error)
}

// orNoCatalog returns l, or for a nil l a nil *modelcatalog.Builder, whose
// methods answer as a deployment without a catalog.
func orNoCatalog(l modelLister) modelLister {
	if l == nil {
		return (*modelcatalog.Builder)(nil)
	}

	return l
}

// modelCatalogHandlers serves GET /api/models - the pin-picker model source.
// Pins are an agent-backend concern, so this list must be reachable in every
// chat-mode combination (including config-mode or disabled chat), which is why
// it is separate from GET /api/chats/models.
type modelCatalogHandlers struct {
	// source labels the endpoint channel's list: "openrouter" or "endpoint";
	// "" when no catalog is wired.
	source string
	// lister, entries and claudeCodeDefault serve the channel lists. A nil
	// lister is a nil *modelcatalog.Builder.
	lister            modelLister
	entries           blacklistEntriesReader
	claudeCodeDefault string
	// llmChannel picks the list served without ?channel: the agent's
	// effective channel. nil serves the endpoint channel.
	llmChannel LLMChannelResolver
}

// blacklistedSet does a best-effort blacklist read for the picker payloads.
// A nil reader or a read failure yields nil (no flags) - the pickers must
// never fail or lose models because the blacklist is unavailable; a failure
// is logged so the silent miss is traceable.
func blacklistedSet(ctx context.Context, reader blacklistReader) map[string]bool {
	if reader == nil {
		return nil
	}

	slugs, err := reader.BlacklistedSlugs(ctx)
	if err != nil {
		ctxlog.Logger(ctx).Warn("failed to read model blacklist; serving picker without flags",
			"error", err)

		return nil
	}

	set := make(map[string]bool, len(slugs))
	for _, s := range slugs {
		set[s] = true
	}

	return set
}

// channelModelEntry is one entry of a ?channel list. Kind is alias or exact
// on the claude_code channel and absent on the endpoint channel.
type channelModelEntry struct {
	ID                    string  `json:"id"`
	MaxTokens             int64   `json:"max_tokens"`
	PromptPricePerTok     float64 `json:"prompt_price_per_tok"`
	CompletionPricePerTok float64 `json:"completion_price_per_tok"`
	Priced                bool    `json:"priced"`
	Blacklisted           bool    `json:"blacklisted,omitempty"`
	BlacklistReason       string  `json:"blacklist_reason,omitempty"`
	Kind                  string  `json:"kind,omitempty"`
}

// channelModelsResponse is the GET /api/models?channel body. Error is set
// only when Available is false.
type channelModelsResponse struct {
	Source    string              `json:"source"`
	Channel   string              `json:"channel"`
	Available bool                `json:"available"`
	Error     string              `json:"error,omitempty"`
	Models    []channelModelEntry `json:"models"`
}

// blacklistReasons is blacklistedSet with each slug's reason, best-effort
// the same way.
func blacklistReasons(ctx context.Context, reader blacklistEntriesReader) map[string]string {
	if reader == nil {
		return nil
	}

	entries, err := reader.BlacklistEntries(ctx)
	if err != nil {
		ctxlog.Logger(ctx).Warn("failed to read model blacklist; serving model list without flags",
			"error", err)

		return nil
	}

	reasons := make(map[string]string, len(entries))
	for _, e := range entries {
		reasons[e.Slug] = e.Reason
	}

	return reasons
}

// listModels serves ?channel's list, or without it the list of the channel
// the agent runs on.
func (h *modelCatalogHandlers) listModels(w http.ResponseWriter, r *http.Request) {
	channel := r.URL.Query().Get("channel")
	if channel == "" {
		channel = string(llmchannel.ModeEndpoint)
		if h.llmChannel != nil && h.llmChannel.Effective(config.BackendNameAgent) == llmchannel.ModeClaudeCode {
			channel = string(llmchannel.ModeClaudeCode)
		}
	}

	h.listChannelModels(w, r, channel)
}

func (h *modelCatalogHandlers) listChannelModels(w http.ResponseWriter, r *http.Request, channel string) {
	lister := orNoCatalog(h.lister)
	ctx := r.Context()

	switch llmchannel.Mode(channel) {
	case llmchannel.ModeEndpoint:
		source := h.source
		if source == "" {
			source = "none"
		}

		resp := channelModelsResponse{Source: source, Channel: channel, Models: []channelModelEntry{}}

		models, err := lister.Models(ctx)
		if err != nil {
			resp.Error = err.Error()
			writeJSON(w, http.StatusOK, resp)

			return
		}

		reasons := blacklistReasons(ctx, h.entries)

		resp.Available = true

		for _, m := range models {
			reason, blacklisted := reasons[m.ID]

			resp.Models = append(resp.Models, channelModelEntry{
				ID:                    m.ID,
				MaxTokens:             int64(m.ContextWindow),
				PromptPricePerTok:     m.Price.Prompt,
				CompletionPricePerTok: m.Price.Completion,
				Priced:                m.Priced,
				Blacklisted:           blacklisted,
				BlacklistReason:       reason,
			})
		}

		writeJSON(w, http.StatusOK, resp)

	case llmchannel.ModeClaudeCode:
		aliases := selection.ClaudeCodeAliases()
		resp := channelModelsResponse{
			Source: string(llmchannel.ModeClaudeCode), Channel: channel, Available: true, Models: []channelModelEntry{},
		}

		// The blacklist holds endpoint slugs, so no Claude Code entry is flagged.
		for _, m := range lister.ClaudeCodeModels(ctx, h.claudeCodeDefault) {
			kind := "exact"
			if slices.Contains(aliases, m.ID) {
				kind = "alias"
			}

			resp.Models = append(resp.Models, channelModelEntry{
				ID: m.ID, MaxTokens: int64(m.ContextWindow), Kind: kind,
			})
		}

		writeJSON(w, http.StatusOK, resp)

	default:
		writeError(w, http.StatusBadRequest, ErrCodeBadRequest, "invalid channel", channel)
	}
}
