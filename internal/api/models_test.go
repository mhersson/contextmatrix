package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mhersson/contextmatrix/internal/config"
	"github.com/mhersson/contextmatrix/internal/llmchannel"
	"github.com/mhersson/contextmatrix/internal/llmchannel/llmchanneltest"
	"github.com/mhersson/contextmatrix/internal/modelcatalog"
	"github.com/mhersson/contextmatrix/internal/opstore/sqlite"
)

// stubBlacklistErr is a blacklistReader whose read always fails - the
// best-effort contract must serve the picker list without flags.
type stubBlacklistErr struct {
	err error
}

func (s *stubBlacklistErr) BlacklistedSlugs(_ context.Context) ([]string, error) {
	return nil, s.err
}

func TestChatListModelsBlacklist(t *testing.T) {
	tests := []struct {
		name          string
		blacklist     blacklistReader
		wantFlaggedID string // "" when no entry should carry the flag
	}{
		{
			name:          "nil reader serves list without flags",
			blacklist:     nil,
			wantFlaggedID: "",
		},
		{
			name:          "blacklisted slug is flagged, others are not",
			blacklist:     &stubBlacklist{slugs: []string{"bad/model"}},
			wantFlaggedID: "bad/model",
		},
		{
			name:          "blacklist read error still serves the full list unflagged",
			blacklist:     &stubBlacklistErr{err: errors.New("ops.db unavailable")},
			wantFlaggedID: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := &chatHandlers{
				modelSource: "openrouter",
				blacklist:   tt.blacklist,
				llmChannel:  llmchanneltest.EndpointOnly(nil),
				models:      endpointList("bad/model", "good/model"),
			}

			req := httptest.NewRequest(http.MethodGet, "/api/chats/models", nil)
			w := httptest.NewRecorder()
			h.listModels(w, req)
			require.Equal(t, http.StatusOK, w.Code)

			var resp struct {
				Source string `json:"source"`
				Models []struct {
					ID          string          `json:"id"`
					Blacklisted json.RawMessage `json:"blacklisted"`
				} `json:"models"`
			}
			require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
			require.Len(t, resp.Models, 2)

			for _, m := range resp.Models {
				if m.ID == tt.wantFlaggedID {
					assert.JSONEq(t, "true", string(m.Blacklisted),
						"model %s must carry blacklisted: true", m.ID)
				} else {
					assert.Empty(t, string(m.Blacklisted),
						"model %s must omit the blacklisted key entirely (omitempty)", m.ID)
				}
			}
		})
	}
}

// stubModelLister serves a fixed endpoint list or error. Its Claude Code
// list is the real one, so only the endpoint side is faked; windows, when
// set, replace ContextWindow's answer by name.
type stubModelLister struct {
	models  []modelcatalog.Model
	err     error
	windows map[string]int
}

func (s *stubModelLister) Models(_ context.Context) ([]modelcatalog.Model, error) {
	return s.models, s.err
}

func (s *stubModelLister) ClaudeCodeModels(ctx context.Context, def string) []modelcatalog.Model {
	return (*modelcatalog.Builder)(nil).ClaudeCodeModels(ctx, def)
}

func (s *stubModelLister) ContextWindow(ctx context.Context, name string) int {
	if w, ok := s.windows[name]; ok {
		return w
	}

	return (*modelcatalog.Builder)(nil).ContextWindow(ctx, name)
}

type stubBlacklistEntries struct {
	entries []sqlite.BlacklistEntry
	err     error
}

func (s *stubBlacklistEntries) BlacklistEntries(_ context.Context) ([]sqlite.BlacklistEntry, error) {
	return s.entries, s.err
}

func getCatalogModels(t *testing.T, h *modelCatalogHandlers, query string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequest(http.MethodGet, "/api/models"+query, nil)
	w := httptest.NewRecorder()
	h.listModels(w, req)

	return w
}

// TestModelCatalogDefaultFollowsTheAgentChannel: without ?channel the body is
// the list of the channel the agent runs on, the endpoint's when the agent
// has no Claude Code channel.
func TestModelCatalogDefaultFollowsTheAgentChannel(t *testing.T) {
	entries := &stubBlacklistEntries{entries: []sqlite.BlacklistEntry{{Slug: "vendor/model-a", Reason: "no tool calls"}}}
	listed := &stubModelLister{models: []modelcatalog.Model{
		{ID: "vendor/model-a", ContextWindow: 200000, Priced: true},
		{ID: "vendor/model-b", ContextWindow: 128000},
	}}

	tests := []struct {
		name        string
		llmChannel  LLMChannelResolver
		lister      modelLister
		wantChannel string
	}{
		{"no channel resolver", nil, listed, "endpoint"},
		{"endpoint-only channel", llmchanneltest.EndpointOnly(nil), listed, "endpoint"},
		{"endpoint mode", chatChannel(t, llmchannel.ModeEndpoint, config.BackendNameAgent), listed, "endpoint"},
		{"claude_code with the agent on it", chatChannel(t, llmchannel.ModeClaudeCode, config.BackendNameAgent), listed, "claude_code"},
		{"claude_code without the agent", chatChannel(t, llmchannel.ModeClaudeCode, config.BackendNameChat), listed, "endpoint"},
		{"no Builder", nil, nil, "endpoint"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := &modelCatalogHandlers{
				source: "endpoint", lister: tt.lister, entries: entries,
				claudeCodeDefault: "claude-opus-5-5", llmChannel: tt.llmChannel,
			}

			got := getCatalogModels(t, h, "")
			require.Equal(t, http.StatusOK, got.Code)

			want := getCatalogModels(t, h, "?channel="+tt.wantChannel)
			require.Equal(t, http.StatusOK, want.Code)
			assert.JSONEq(t, want.Body.String(), got.Body.String())

			var body channelModelsResponse
			require.NoError(t, json.Unmarshal(got.Body.Bytes(), &body))
			assert.Equal(t, tt.wantChannel, body.Channel)
		})
	}
}

// TestRouter_ModelsFollowTheAgentChannel: NewRouter hands GET /api/models the
// LLM channel it picks the default list by.
func TestRouter_ModelsFollowTheAgentChannel(t *testing.T) {
	h := newTestRouter(RouterConfig{
		LLMChannel:             chatChannel(t, llmchannel.ModeClaudeCode, config.BackendNameAgent),
		ModelLister:            endpointList("vendor/model-a"),
		ModelListSource:        "openrouter",
		ClaudeCodeDefaultModel: "claude-opus-5-5",
	})

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/models", nil))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var body channelModelsResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, "claude_code", body.Channel)

	ids := make([]string, len(body.Models))
	for i, m := range body.Models {
		ids[i] = m.ID
	}

	assert.Equal(t, []string{"opus", "sonnet", "haiku", "fable", "claude-opus-5-5"}, ids)
}

func TestModelCatalogEndpointChannel(t *testing.T) {
	models := []modelcatalog.Model{
		{ID: "vendor/free", ContextWindow: 128000, Priced: true},
		{ID: "vendor/priced", ContextWindow: 200000, Priced: true, Price: modelcatalog.ModelPrice{Prompt: 0.000003, Completion: 0.000015}},
		{ID: "vendor/unpriced", ContextWindow: 64000},
	}

	tests := []struct {
		name    string
		entries blacklistEntriesReader
		want    string
	}{
		{
			name: "prices, priced and blacklist flags",
			entries: &stubBlacklistEntries{entries: []sqlite.BlacklistEntry{
				{Slug: "vendor/priced", Reason: "no tool calls"},
				{Slug: "vendor/not-served", Reason: "gone"},
			}},
			want: `{"source":"endpoint","channel":"endpoint","available":true,"models":[
				{"id":"vendor/free","max_tokens":128000,"prompt_price_per_tok":0,"completion_price_per_tok":0,"priced":true},
				{"id":"vendor/priced","max_tokens":200000,"prompt_price_per_tok":0.000003,"completion_price_per_tok":0.000015,"priced":true,
				 "blacklisted":true,"blacklist_reason":"no tool calls"},
				{"id":"vendor/unpriced","max_tokens":64000,"prompt_price_per_tok":0,"completion_price_per_tok":0,"priced":false}]}`,
		},
		{
			name:    "blacklist read failure serves the list without flags",
			entries: &stubBlacklistEntries{err: errors.New("ops.db unavailable")},
			want: `{"source":"endpoint","channel":"endpoint","available":true,"models":[
				{"id":"vendor/free","max_tokens":128000,"prompt_price_per_tok":0,"completion_price_per_tok":0,"priced":true},
				{"id":"vendor/priced","max_tokens":200000,"prompt_price_per_tok":0.000003,"completion_price_per_tok":0.000015,"priced":true},
				{"id":"vendor/unpriced","max_tokens":64000,"prompt_price_per_tok":0,"completion_price_per_tok":0,"priced":false}]}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := &modelCatalogHandlers{source: "endpoint", lister: &stubModelLister{models: models}, entries: tt.entries}

			w := getCatalogModels(t, h, "?channel=endpoint")
			require.Equal(t, http.StatusOK, w.Code)
			assert.JSONEq(t, tt.want, w.Body.String())
		})
	}
}

func TestModelCatalogEndpointChannelEmptyList(t *testing.T) {
	h := &modelCatalogHandlers{source: "openrouter", lister: &stubModelLister{models: []modelcatalog.Model{}}}

	w := getCatalogModels(t, h, "?channel=endpoint")
	require.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{"source":"openrouter","channel":"endpoint","available":true,"models":[]}`, w.Body.String())
}

func TestModelCatalogEndpointChannelUnavailable(t *testing.T) {
	tests := []struct {
		name   string
		source string
		lister modelLister
		want   string
	}{
		{
			name:   "list cannot be loaded",
			source: "endpoint",
			lister: &stubModelLister{err: errors.New("endpoint unexpected status 502")},
			want:   `{"source":"endpoint","channel":"endpoint","available":false,"error":"endpoint unexpected status 502","models":[]}`,
		},
		{
			name: "no Builder",
			want: `{"source":"none","channel":"endpoint","available":false,"error":"` + modelcatalog.ErrNoCatalog.Error() + `","models":[]}`,
		},
		{
			name:   "nil Builder in the interface",
			lister: (*modelcatalog.Builder)(nil),
			want:   `{"source":"none","channel":"endpoint","available":false,"error":"` + modelcatalog.ErrNoCatalog.Error() + `","models":[]}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := &modelCatalogHandlers{
				source: tt.source, lister: tt.lister,
				entries: &stubBlacklistEntries{entries: []sqlite.BlacklistEntry{{Slug: "x", Reason: "r"}}},
			}

			w := getCatalogModels(t, h, "?channel=endpoint")
			require.Equal(t, http.StatusOK, w.Code)
			assert.JSONEq(t, tt.want, w.Body.String())
		})
	}
}

// TestModelCatalogClaudeCodeChannel: the aliases and the default, each with
// its kind, no prices, and no blacklist flags even for a blacklisted alias.
func TestModelCatalogClaudeCodeChannel(t *testing.T) {
	const want = `{"source":"claude_code","channel":"claude_code","available":true,"models":[
		{"id":"opus","max_tokens":1000000,"prompt_price_per_tok":0,"completion_price_per_tok":0,"priced":false,"kind":"alias"},
		{"id":"sonnet","max_tokens":1000000,"prompt_price_per_tok":0,"completion_price_per_tok":0,"priced":false,"kind":"alias"},
		{"id":"haiku","max_tokens":1000000,"prompt_price_per_tok":0,"completion_price_per_tok":0,"priced":false,"kind":"alias"},
		{"id":"fable","max_tokens":1000000,"prompt_price_per_tok":0,"completion_price_per_tok":0,"priced":false,"kind":"alias"},
		{"id":"claude-opus-5-5","max_tokens":1000000,"prompt_price_per_tok":0,"completion_price_per_tok":0,"priced":false,"kind":"exact"}]}`

	tests := []struct {
		name   string
		lister modelLister
	}{
		{"no Builder", nil},
		{"nil Builder in the interface", (*modelcatalog.Builder)(nil)},
		{"endpoint list down", &stubModelLister{err: errors.New("down")}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := &modelCatalogHandlers{
				source: "endpoint", lister: tt.lister, claudeCodeDefault: "claude-opus-5-5",
				entries: &stubBlacklistEntries{entries: []sqlite.BlacklistEntry{
					{Slug: "opus", Reason: "r"}, {Slug: "claude-opus-5-5", Reason: "r"},
				}},
			}

			w := getCatalogModels(t, h, "?channel=claude_code")
			require.Equal(t, http.StatusOK, w.Code)
			assert.JSONEq(t, want, w.Body.String())
		})
	}
}

func TestModelCatalogBadChannel(t *testing.T) {
	for _, channel := range []string{"openrouter", "Endpoint", "claude-code"} {
		t.Run(channel, func(t *testing.T) {
			h := &modelCatalogHandlers{source: "endpoint", lister: &stubModelLister{}}

			w := getCatalogModels(t, h, "?channel="+channel)
			require.Equal(t, http.StatusBadRequest, w.Code)

			var apiErr APIError
			require.NoError(t, json.NewDecoder(w.Body).Decode(&apiErr))
			assert.Equal(t, ErrCodeBadRequest, apiErr.Code)
		})
	}
}
