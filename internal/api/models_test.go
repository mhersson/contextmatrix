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

	"github.com/mhersson/contextmatrix/internal/llmchannel/llmchanneltest"
	"github.com/mhersson/contextmatrix/internal/modelcatalog"
	"github.com/mhersson/contextmatrix/internal/opstore/sqlite"
)

func TestModelCatalogEndpoint(t *testing.T) {
	h := &modelCatalogHandlers{
		source: "openrouter",
		served: func(_ context.Context) []ServedModelView {
			return []ServedModelView{{ID: "anthropic/claude-sonnet-4.5", ContextWindow: 200000}}
		},
	}

	req := httptest.NewRequest(http.MethodGet, "/api/models", nil)
	w := httptest.NewRecorder()
	h.listModels(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var resp struct {
		Source string `json:"source"`
		Models []struct {
			ID        string `json:"id"`
			MaxTokens int64  `json:"max_tokens"`
		} `json:"models"`
	}
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	assert.Equal(t, "openrouter", resp.Source)
	require.Len(t, resp.Models, 1)
	assert.Equal(t, "anthropic/claude-sonnet-4.5", resp.Models[0].ID)
	assert.Equal(t, int64(200000), resp.Models[0].MaxTokens)
}

func TestModelCatalogEndpointNoBuilder(t *testing.T) {
	h := &modelCatalogHandlers{}

	req := httptest.NewRequest(http.MethodGet, "/api/models", nil)
	w := httptest.NewRecorder()
	h.listModels(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	body := w.Body.String()
	assert.Contains(t, body, `"models":[]`) // [] not null

	var resp struct {
		Source string            `json:"source"`
		Models []json.RawMessage `json:"models"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &resp))
	assert.Equal(t, "none", resp.Source)
	assert.Empty(t, resp.Models)
}

// stubBlacklistErr is a blacklistReader whose read always fails - the
// best-effort contract must serve the picker list without flags.
type stubBlacklistErr struct {
	err error
}

func (s *stubBlacklistErr) BlacklistedSlugs(_ context.Context) ([]string, error) {
	return nil, s.err
}

func TestModelCatalogEndpointBlacklist(t *testing.T) {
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
			h := &modelCatalogHandlers{
				source:    "openrouter",
				blacklist: tt.blacklist,
				served: func(_ context.Context) []ServedModelView {
					return []ServedModelView{
						{ID: "bad/model", ContextWindow: 100000},
						{ID: "good/model", ContextWindow: 200000},
					}
				},
			}

			req := httptest.NewRequest(http.MethodGet, "/api/models", nil)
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
				openRouter: true,
				blacklist:  tt.blacklist,
				llmChannel: llmchanneltest.EndpointOnly(nil),
				servedModels: func(_ context.Context) []chatModelEntry {
					return []chatModelEntry{
						{ID: "bad/model", Label: "Bad", MaxTokens: 100000},
						{ID: "good/model", Label: "Good", MaxTokens: 200000},
					}
				},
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

// TestModelCatalogDefaultResponseIgnoresChannelWiring: without ?channel the
// body keeps its shape even when the channel lists are wired.
func TestModelCatalogDefaultResponseIgnoresChannelWiring(t *testing.T) {
	h := &modelCatalogHandlers{
		source: "endpoint",
		served: func(_ context.Context) []ServedModelView {
			return []ServedModelView{{ID: "vendor/model-a", ContextWindow: 200000}}
		},
		lister:  &stubModelLister{models: []modelcatalog.Model{{ID: "vendor/other", Priced: true}}},
		entries: &stubBlacklistEntries{entries: []sqlite.BlacklistEntry{{Slug: "vendor/model-a", Reason: "r"}}},
	}

	w := getCatalogModels(t, h, "")
	require.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{"source":"endpoint","models":[{"id":"vendor/model-a","max_tokens":200000}]}`, w.Body.String())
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
