package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mhersson/contextmatrix/internal/auth"
	"github.com/mhersson/contextmatrix/internal/authstore"
	"github.com/mhersson/contextmatrix/internal/config"
	"github.com/mhersson/contextmatrix/internal/modelcatalog"
	"github.com/mhersson/contextmatrix/internal/modelrows"
	"github.com/mhersson/contextmatrix/internal/opstore/sqlite"
)

// fakeModelRowsStore keeps the global scope and project scopes in memory and
// records every put.
type fakeModelRowsStore struct {
	scope          modelrows.Scope // global
	updated        sqlite.ModelRowsUpdated
	projects       map[string]modelrows.Scope
	projectUpdated map[string]sqlite.ModelRowsUpdated
	readErr        error
	writeErr       error
	puts           []modelRowsPut
	projectPuts    []projectModelRowsPut

	// channelPutStarted, when set, is signalled by a channel put, which then
	// waits on channelPutRelease before it writes.
	channelPutStarted chan struct{}
	channelPutRelease chan struct{}
}

type modelRowsPut struct {
	project string
	channel modelrows.Channel
	rows    modelrows.ChannelRows
	by      string
}

type projectModelRowsPut struct {
	project string
	scope   modelrows.Scope
	by      string
}

func cloneScope(scope modelrows.Scope) modelrows.Scope {
	out := modelrows.Scope{}
	for c, rows := range scope {
		out[c] = maps.Clone(rows)
	}

	return out
}

func (f *fakeModelRowsStore) ModelRows(_ context.Context, project string) (modelrows.Scope, sqlite.ModelRowsUpdated, error) {
	if f.readErr != nil {
		return nil, sqlite.ModelRowsUpdated{}, f.readErr
	}

	if project != "" {
		return cloneScope(f.projects[project]), f.projectUpdated[project], nil
	}

	return cloneScope(f.scope), f.updated, nil
}

func (f *fakeModelRowsStore) PutChannelModelRows(_ context.Context, project string, channel modelrows.Channel,
	rows modelrows.ChannelRows, by string,
) error {
	if f.channelPutStarted != nil {
		f.channelPutStarted <- struct{}{}

		<-f.channelPutRelease
	}

	if f.writeErr != nil {
		return f.writeErr
	}

	f.puts = append(f.puts, modelRowsPut{project: project, channel: channel, rows: rows, by: by})

	if f.scope == nil {
		f.scope = modelrows.Scope{}
	}

	f.scope[channel] = maps.Clone(rows)
	f.updated = sqlite.ModelRowsUpdated{At: time.Unix(1_700_000_000, 0).UTC(), By: by}

	return nil
}

func (f *fakeModelRowsStore) PutProjectModelRows(_ context.Context, project string, scope modelrows.Scope,
	by string,
) error {
	if f.writeErr != nil {
		return f.writeErr
	}

	f.projectPuts = append(f.projectPuts, projectModelRowsPut{project: project, scope: cloneScope(scope), by: by})

	if f.projects == nil {
		f.projects = map[string]modelrows.Scope{}
	}

	if f.projectUpdated == nil {
		f.projectUpdated = map[string]sqlite.ModelRowsUpdated{}
	}

	f.projects[project] = cloneScope(scope)
	f.projectUpdated[project] = sqlite.ModelRowsUpdated{At: time.Unix(1_700_000_100, 0).UTC(), By: by}

	return nil
}

// modelRowsAuth seeds an admin "root" and a non-admin "bob".
func modelRowsAuth(t *testing.T) *auth.Service {
	t.Helper()

	st, err := authstore.Open(filepath.Join(t.TempDir(), "auth.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })

	for _, u := range []struct {
		name    string
		isAdmin bool
	}{{"root", true}, {"bob", false}} {
		user, err := st.CreateUser(t.Context(), u.name, u.name, u.isAdmin, time.Now())
		require.NoError(t, err)

		hash, err := auth.HashPassword(u.name + " password1")
		require.NoError(t, err)
		require.NoError(t, st.SetPasswordHash(t.Context(), user.ID, hash, time.Now()))
	}

	return auth.NewService(st, time.Hour)
}

func newModelRowsServer(t *testing.T, cfg RouterConfig, multiMode bool) *httptest.Server {
	t.Helper()

	if multiMode {
		cfg.AuthService = modelRowsAuth(t)
		cfg.AuthMode = "multi"
	}

	server := httptest.NewServer(newTestRouter(cfg))
	t.Cleanup(server.Close)

	return server
}

func modelRowsRequest(t *testing.T, method, url, body string, cookie *http.Cookie) *http.Response {
	t.Helper()

	req, err := http.NewRequest(method, url, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("X-Requested-With", "contextmatrix")
	req.Header.Set("Content-Type", "application/json")

	if cookie != nil {
		req.AddCookie(cookie)
	}

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })

	return resp
}

func decodeModelRows(t *testing.T, resp *http.Response) modelRowsResponse {
	t.Helper()

	var got modelRowsResponse
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&got))

	return got
}

func TestModelRows_NoneModeOpen(t *testing.T) {
	store := &fakeModelRowsStore{}
	server := newModelRowsServer(t, RouterConfig{ModelRows: store}, false)

	resp := modelRowsRequest(t, http.MethodGet, server.URL+"/api/admin/model-rows", "", nil)
	assert.Equal(t, http.StatusOK, resp.StatusCode)

	resp = modelRowsRequest(t, http.MethodPut, server.URL+"/api/admin/model-rows/claude_code",
		`{"coder":{"models":["opus"]}}`, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode)

	got := decodeModelRows(t, resp)
	assert.Equal(t, []string{"opus"}, got.Rows[modelrows.ChannelClaudeCode][modelrows.RoleCoder].Models)
	assert.Equal(t, "human:web", got.UpdatedBy, "no session and no X-Agent-ID")
}

func TestModelRows_NotRegisteredWithoutStore(t *testing.T) {
	server := newModelRowsServer(t, RouterConfig{}, false)

	resp := modelRowsRequest(t, http.MethodGet, server.URL+"/api/admin/model-rows", "", nil)
	assert.Equal(t, http.StatusNotFound, resp.StatusCode)
}

func TestModelRows_MultiModeGate(t *testing.T) {
	store := &fakeModelRowsStore{}
	server := newModelRowsServer(t, RouterConfig{ModelRows: store}, true)

	bob := login(t, server, "bob", "bob password1")

	resp := modelRowsRequest(t, http.MethodGet, server.URL+"/api/admin/model-rows", "", bob)
	assert.Equal(t, http.StatusForbidden, resp.StatusCode)

	resp = modelRowsRequest(t, http.MethodPut, server.URL+"/api/admin/model-rows/claude_code",
		`{"coder":{"models":["opus"]}}`, bob)
	assert.Equal(t, http.StatusForbidden, resp.StatusCode)
	assert.Empty(t, store.puts, "the gate runs before the store is touched")

	root := login(t, server, "root", "root password1")

	resp = modelRowsRequest(t, http.MethodGet, server.URL+"/api/admin/model-rows", "", root)
	assert.Equal(t, http.StatusOK, resp.StatusCode)

	resp = modelRowsRequest(t, http.MethodPut, server.URL+"/api/admin/model-rows/claude_code",
		`{"coder":{"models":["opus"]}}`, root)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "human:root", decodeModelRows(t, resp).UpdatedBy)
	require.Len(t, store.puts, 1)
}

// Stored global rows for the validation table: a stored blacklisted entry
// on the endpoint coder row, and a Claude Code orchestrator row.
func validationStore() *fakeModelRowsStore {
	return &fakeModelRowsStore{scope: modelrows.Scope{
		modelrows.ChannelEndpoint: {
			modelrows.RoleCoder:    {Models: []string{"a/stored", "bad/stored"}},
			modelrows.RoleReviewer: {Models: []string{"a/reviewer"}},
		},
		modelrows.ChannelClaudeCode: {
			modelrows.RoleOrchestrator: {Models: []string{"opus"}, Effort: "high"},
		},
	}}
}

func validationLister() *stubModelLister {
	return &stubModelLister{models: []modelcatalog.Model{
		{ID: "a/one"}, {ID: "a/two"}, {ID: "a/stored"}, {ID: "bad/new"},
	}}
}

func validationBlacklist() *stubBlacklistEntries {
	return &stubBlacklistEntries{entries: []sqlite.BlacklistEntry{
		{Slug: "bad/stored", Reason: "loops on tool calls"},
		{Slug: "bad/new", Reason: "parse failures"},
		{Slug: "opus", Reason: "an endpoint slug that matches an alias"},
	}}
}

func TestModelRows_PutValidation(t *testing.T) {
	overfull := make([]string, modelrows.MaxRowEntries+1)
	for i := range overfull {
		overfull[i] = fmt.Sprintf("%q", fmt.Sprintf("claude-m%d", i))
	}

	tooLong := "claude-" + strings.Repeat("a", modelrows.MaxEntryBytes)

	tests := []struct {
		name    string
		channel string
		body    string
		lister  modelLister
		// wantRows is the channel's put on success; nil expects a 422 whose
		// details contain each of wantDetails.
		wantRows    modelrows.ChannelRows
		wantDetails []string
	}{
		{
			name:    "an empty row removes the role",
			channel: "endpoint",
			body:    `{"coder":{"models":[]},"reviewer":{"models":["a/reviewer"]}}`,
			wantRows: modelrows.ChannelRows{
				modelrows.RoleReviewer: {Models: []string{"a/reviewer"}},
			},
		},
		{
			name:    "a missing role removes the role",
			channel: "endpoint",
			body:    `{"coder":{"models":["a/stored"]}}`,
			wantRows: modelrows.ChannelRows{
				modelrows.RoleCoder: {Models: []string{"a/stored"}},
			},
		},
		{
			name:        "duplicate entry",
			channel:     "endpoint",
			body:        `{"coder":{"models":["a/one","a/one"]}}`,
			wantDetails: []string{"coder", "a/one"},
		},
		{
			name:        "effort on the endpoint channel",
			channel:     "endpoint",
			body:        `{"reviewer":{"models":["a/reviewer"],"effort":"high"}}`,
			wantDetails: []string{"reviewer"},
		},
		{
			name:        "effort outside the allowed list",
			channel:     "claude_code",
			body:        `{"coder":{"models":["sonnet"],"effort":"extreme"}}`,
			wantDetails: []string{"coder", "extreme"},
		},
		{
			name:        "two models in the claude_code orchestrator row",
			channel:     "claude_code",
			body:        `{"orchestrator":{"models":["opus","sonnet"]}}`,
			wantDetails: []string{"orchestrator"},
		},
		{
			name:        "typed ID outside the Claude Code form",
			channel:     "claude_code",
			body:        `{"coder":{"models":["sonnet","claude-opus-4-7[1m]"]}}`,
			wantDetails: []string{"coder", "claude-opus-4-7[1m]"},
		},
		{
			name:    "typed ID stored in the form Claude Code runs",
			channel: "claude_code",
			body:    `{"coder":{"models":["claude-sonnet-5.5"],"effort":"max"}}`,
			wantRows: modelrows.ChannelRows{
				modelrows.RoleCoder: {Models: []string{"claude-sonnet-5-5"}, Effort: "max"},
			},
		},
		{
			name:    "the blacklist and the endpoint list do not apply to claude_code",
			channel: "claude_code",
			body:    `{"orchestrator":{"models":["opus"]},"reviewer":{"models":["haiku"]}}`,
			lister:  &stubModelLister{err: errors.New("gateway down")},
			wantRows: modelrows.ChannelRows{
				modelrows.RoleOrchestrator: {Models: []string{"opus"}},
				modelrows.RoleReviewer:     {Models: []string{"haiku"}},
			},
		},
		{
			name:        "new blacklisted endpoint model",
			channel:     "endpoint",
			body:        `{"coder":{"models":["a/stored","bad/new"]}}`,
			wantDetails: []string{"coder", "bad/new", "parse failures"},
		},
		{
			name:    "stored blacklisted model kept on a reorder",
			channel: "endpoint",
			body:    `{"coder":{"models":["bad/stored","a/stored","a/one"]}}`,
			wantRows: modelrows.ChannelRows{
				modelrows.RoleCoder: {Models: []string{"bad/stored", "a/stored", "a/one"}},
			},
		},
		{
			name:        "an entry stored for another role is new to this one",
			channel:     "endpoint",
			body:        `{"reviewer":{"models":["a/reviewer","bad/stored"]}}`,
			wantDetails: []string{"reviewer", "bad/stored"},
		},
		{
			name:    "entries are compared after normalising",
			channel: "endpoint",
			body:    `{"coder":{"models":["  bad/stored  "]}}`,
			wantRows: modelrows.ChannelRows{
				modelrows.RoleCoder: {Models: []string{"bad/stored"}},
			},
		},
		{
			name:        "new model the endpoint does not serve",
			channel:     "endpoint",
			body:        `{"coder":{"models":["a/stored","x/unserved"]}}`,
			wantDetails: []string{"coder", "x/unserved"},
		},
		{
			name:    "list down: a reorder of stored entries saves",
			channel: "endpoint",
			body:    `{"coder":{"models":["bad/stored","a/stored"]}}`,
			lister:  &stubModelLister{err: errors.New("gateway down")},
			wantRows: modelrows.ChannelRows{
				modelrows.RoleCoder: {Models: []string{"bad/stored", "a/stored"}},
			},
		},
		{
			name:        "list down: a new entry is refused",
			channel:     "endpoint",
			body:        `{"coder":{"models":["a/stored","a/one"]}}`,
			lister:      &stubModelLister{err: errors.New("gateway down")},
			wantDetails: []string{"coder", "a/one"},
		},
		{
			name:        "no catalog: a new entry is refused",
			channel:     "endpoint",
			body:        `{"coder":{"models":["a/one"]}}`,
			lister:      (*modelcatalog.Builder)(nil),
			wantDetails: []string{"coder", "a/one"},
		},
		{
			name:        "unknown role key",
			channel:     "endpoint",
			body:        `{"planner":{"models":["a/one"]}}`,
			wantDetails: []string{"planner"},
		},
		{
			name:        "a row over the entry cap",
			channel:     "claude_code",
			body:        `{"reviewer":{"models":[` + strings.Join(overfull, ",") + `]}}`,
			wantDetails: []string{"reviewer"},
		},
		{
			name:        "an entry over the length cap",
			channel:     "claude_code",
			body:        `{"coder":{"models":["sonnet","` + tooLong + `"]}}`,
			wantDetails: []string{"coder", tooLong},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lister := tt.lister
			if lister == nil {
				lister = validationLister()
			}

			store := validationStore()
			server := newModelRowsServer(t, RouterConfig{
				ModelRows: store, ModelLister: lister, ModelBlacklistEntries: validationBlacklist(),
			}, false)

			resp := modelRowsRequest(t, http.MethodPut, server.URL+"/api/admin/model-rows/"+tt.channel, tt.body, nil)

			if tt.wantRows == nil {
				require.Equal(t, http.StatusUnprocessableEntity, resp.StatusCode)

				apiErr := decodeAPIError(t, resp)
				assert.Equal(t, ErrCodeValidationError, apiErr.Code)

				for _, want := range tt.wantDetails {
					assert.Contains(t, apiErr.Details, want)
				}

				assert.Empty(t, store.puts, "nothing is stored")

				return
			}

			require.Equal(t, http.StatusOK, resp.StatusCode)
			require.Len(t, store.puts, 1)
			assert.Empty(t, store.puts[0].project, "global scope")
			assert.Equal(t, modelrows.Channel(tt.channel), store.puts[0].channel)
			assert.Equal(t, tt.wantRows, store.puts[0].rows)

			got := decodeModelRows(t, resp)
			assert.Equal(t, tt.wantRows, got.Rows[modelrows.Channel(tt.channel)], "the response is the GET body")
		})
	}
}

func TestModelRows_PutUnknownChannel(t *testing.T) {
	store := validationStore()
	server := newModelRowsServer(t, RouterConfig{ModelRows: store}, false)

	resp := modelRowsRequest(t, http.MethodPut, server.URL+"/api/admin/model-rows/openrouter",
		`{"coder":{"models":["a/one"]}}`, nil)
	require.Equal(t, http.StatusNotFound, resp.StatusCode)
	assert.Equal(t, ErrCodeChannelNotFound, decodeAPIError(t, resp).Code)
	assert.Empty(t, store.puts)
}

func TestModelRows_PutBlacklistReadFailure(t *testing.T) {
	store := validationStore()
	server := newModelRowsServer(t, RouterConfig{
		ModelRows:             store,
		ModelLister:           validationLister(),
		ModelBlacklistEntries: &stubBlacklistEntries{err: errors.New("ops.db unavailable")},
	}, false)

	resp := modelRowsRequest(t, http.MethodPut, server.URL+"/api/admin/model-rows/endpoint",
		`{"coder":{"models":["a/one"]}}`, nil)
	assert.Equal(t, http.StatusInternalServerError, resp.StatusCode)
	assert.Empty(t, store.puts, "a failed blacklist read never accepts")
}

func TestModelRows_PutStoredEntriesWithBlacklistDown(t *testing.T) {
	store := validationStore()
	server := newModelRowsServer(t, RouterConfig{
		ModelRows:             store,
		ModelLister:           validationLister(),
		ModelBlacklistEntries: &stubBlacklistEntries{err: errors.New("ops.db unavailable")},
	}, false)

	resp := modelRowsRequest(t, http.MethodPut, server.URL+"/api/admin/model-rows/endpoint",
		`{"coder":{"models":["bad/stored","a/stored"]}}`, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, "a reorder of stored entries needs no blacklist read")
	require.Len(t, store.puts, 1)
	assert.Equal(t, modelrows.ChannelRows{
		modelrows.RoleCoder: {Models: []string{"bad/stored", "a/stored"}},
	}, store.puts[0].rows)
}

func TestModelRows_StoreFailures(t *testing.T) {
	t.Run("read fails on GET", func(t *testing.T) {
		server := newModelRowsServer(t, RouterConfig{
			ModelRows: &fakeModelRowsStore{readErr: errors.New("ops.db unavailable")},
		}, false)

		resp := modelRowsRequest(t, http.MethodGet, server.URL+"/api/admin/model-rows", "", nil)
		assert.Equal(t, http.StatusInternalServerError, resp.StatusCode)
	})

	t.Run("read fails on PUT", func(t *testing.T) {
		store := &fakeModelRowsStore{readErr: errors.New("ops.db unavailable")}
		server := newModelRowsServer(t, RouterConfig{ModelRows: store}, false)

		resp := modelRowsRequest(t, http.MethodPut, server.URL+"/api/admin/model-rows/claude_code",
			`{"coder":{"models":["opus"]}}`, nil)
		assert.Equal(t, http.StatusInternalServerError, resp.StatusCode)
		assert.Empty(t, store.puts)
	})

	t.Run("write fails", func(t *testing.T) {
		store := &fakeModelRowsStore{writeErr: errors.New("disk full")}
		server := newModelRowsServer(t, RouterConfig{ModelRows: store}, false)

		resp := modelRowsRequest(t, http.MethodPut, server.URL+"/api/admin/model-rows/claude_code",
			`{"coder":{"models":["opus"]}}`, nil)
		assert.Equal(t, http.StatusInternalServerError, resp.StatusCode)
		assert.Empty(t, store.puts)
	})
}

func TestModelRows_GetDefaultsAndChannels(t *testing.T) {
	agentEndpoint := ModelRowsConfig{
		EndpointType: config.LLMEndpointTypeOpenRouter, EndpointDefaultModel: "z-ai/glm-5.2",
		ClaudeCodeBackends: []string{}, ClaudeCodeDefaultModel: "claude-sonnet-5-5",
	}

	tests := []struct {
		name         string
		cfg          ModelRowsConfig
		wantChannels []modelrows.Channel
		wantDefaults modelRowsDefaults
	}{
		{
			name:         "endpoint only",
			cfg:          agentEndpoint,
			wantChannels: []modelrows.Channel{modelrows.ChannelEndpoint},
			wantDefaults: modelRowsDefaults{
				Endpoint:   modelRowsEndpointDefaults{Model: "z-ai/glm-5.2"},
				ClaudeCode: modelRowsClaudeCodeDefaults{Model: "claude-sonnet-5-5"},
			},
		},
		{
			name: "claude code only",
			cfg: ModelRowsConfig{
				ClaudeCodeBackends:     []string{config.BackendNameChat, config.BackendNameAgent},
				ClaudeCodeDefaultModel: "opus", ClaudeCodeEffort: "high",
			},
			wantChannels: []modelrows.Channel{modelrows.ChannelClaudeCode},
			wantDefaults: modelRowsDefaults{
				ClaudeCode: modelRowsClaudeCodeDefaults{Model: "opus", Effort: "high"},
			},
		},
		{
			name: "both channels",
			cfg: ModelRowsConfig{
				EndpointType: config.LLMEndpointTypeOpenAI, EndpointDefaultModel: "gpt-6",
				ClaudeCodeBackends:     []string{config.BackendNameAgent},
				ClaudeCodeDefaultModel: "claude-sonnet-5-5", ClaudeCodeEffort: "medium",
			},
			wantChannels: []modelrows.Channel{modelrows.ChannelEndpoint, modelrows.ChannelClaudeCode},
			wantDefaults: modelRowsDefaults{
				Endpoint:   modelRowsEndpointDefaults{Model: "gpt-6"},
				ClaudeCode: modelRowsClaudeCodeDefaults{Model: "claude-sonnet-5-5", Effort: "medium"},
			},
		},
		{
			name: "claude code configured for other backends only",
			cfg: ModelRowsConfig{
				ClaudeCodeBackends: []string{config.BackendNameChat}, ClaudeCodeDefaultModel: "opus",
			},
			wantChannels: []modelrows.Channel{},
			wantDefaults: modelRowsDefaults{ClaudeCode: modelRowsClaudeCodeDefaults{Model: "opus"}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := newModelRowsServer(t, RouterConfig{
				ModelRows: &fakeModelRowsStore{}, ModelRowsConfig: tt.cfg,
			}, false)

			resp := modelRowsRequest(t, http.MethodGet, server.URL+"/api/admin/model-rows", "", nil)
			require.Equal(t, http.StatusOK, resp.StatusCode)

			var raw map[string]json.RawMessage
			require.NoError(t, json.NewDecoder(resp.Body).Decode(&raw))

			assert.JSONEq(t, `{"endpoint":{},"claude_code":{}}`, string(raw["rows"]), "both channels, empty")
			assert.NotContains(t, raw, "updated_at", "no rows, no write time")
			assert.NotContains(t, raw, "updated_by")

			var channels []modelrows.Channel
			require.NoError(t, json.Unmarshal(raw["channels"], &channels))
			assert.Equal(t, tt.wantChannels, channels)

			var defaults modelRowsDefaults
			require.NoError(t, json.Unmarshal(raw["defaults"], &defaults))
			assert.Equal(t, tt.wantDefaults, defaults)

			// Empty defaults are sent, not omitted.
			var defaultKeys map[string]map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(raw["defaults"], &defaultKeys))
			assert.Contains(t, defaultKeys["endpoint"], "model")
			assert.Contains(t, defaultKeys["claude_code"], "effort")
		})
	}
}

func TestModelRows_GetUpdatedAfterPut(t *testing.T) {
	store := &fakeModelRowsStore{}
	server := newModelRowsServer(t, RouterConfig{ModelRows: store}, false)

	req, err := http.NewRequest(http.MethodPut, server.URL+"/api/admin/model-rows/claude_code",
		strings.NewReader(`{"orchestrator":{"models":["fable"],"effort":"xhigh"}}`))
	require.NoError(t, err)
	req.Header.Set("X-Requested-With", "contextmatrix")
	req.Header.Set("X-Agent-ID", "human:alice")

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)

	defer closeBody(t, resp.Body)

	require.Equal(t, http.StatusOK, resp.StatusCode)

	resp = modelRowsRequest(t, http.MethodGet, server.URL+"/api/admin/model-rows", "", nil)
	require.Equal(t, http.StatusOK, resp.StatusCode)

	got := decodeModelRows(t, resp)
	assert.Equal(t, "human:alice", got.UpdatedBy)
	assert.Equal(t, "2023-11-14T22:13:20Z", got.UpdatedAt)
	assert.Equal(t, modelrows.Row{Models: []string{"fable"}, Effort: "xhigh"},
		got.Rows[modelrows.ChannelClaudeCode][modelrows.RoleOrchestrator])
	assert.Empty(t, got.Rows[modelrows.ChannelEndpoint])
}

func TestModelRows_SQLiteEndToEnd(t *testing.T) {
	ops, err := sqlite.Open(filepath.Join(t.TempDir(), "ops.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = ops.Close() })

	require.NoError(t, ops.PutProjectModelRows(t.Context(), "alpha", modelrows.Scope{
		modelrows.ChannelEndpoint: {modelrows.RoleCoder: {Models: []string{"a/project"}}},
	}, "human:bob"))

	lister := &stubModelLister{models: []modelcatalog.Model{{ID: "a/one"}, {ID: "a/two"}, {ID: "bad/model"}}}
	server := newModelRowsServer(t, RouterConfig{
		ModelRows: ops, ModelLister: lister, ModelBlacklistEntries: ops, Blacklist: ops,
		ModelRowsConfig: ModelRowsConfig{EndpointType: config.LLMEndpointTypeOpenRouter},
	}, false)

	resp := modelRowsRequest(t, http.MethodPut, server.URL+"/api/admin/model-rows/endpoint",
		`{"coder":{"models":["a/one","bad/model"]},"reviewer":{"models":["a/two"]}}`, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode)

	resp = modelRowsRequest(t, http.MethodPut, server.URL+"/api/admin/model-rows/claude_code",
		`{"orchestrator":{"models":["claude-opus-5.1"],"effort":"high"}}`, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode)

	// Blacklisted after it was added: a reorder keeps it, a new blacklisted
	// entry is refused and leaves the stored rows alone.
	_, err = ops.InsertBlacklistEntry(t.Context(), "bad/model", "loops", "operator")
	require.NoError(t, err)

	resp = modelRowsRequest(t, http.MethodPut, server.URL+"/api/admin/model-rows/endpoint",
		`{"coder":{"models":["bad/model","a/one"]}}`, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode)

	resp = modelRowsRequest(t, http.MethodPut, server.URL+"/api/admin/model-rows/endpoint",
		`{"coder":{"models":["bad/model","a/one"]},"reviewer":{"models":["bad/model"]}}`, nil)
	require.Equal(t, http.StatusUnprocessableEntity, resp.StatusCode)

	resp = modelRowsRequest(t, http.MethodGet, server.URL+"/api/admin/model-rows", "", nil)
	require.Equal(t, http.StatusOK, resp.StatusCode)

	got := decodeModelRows(t, resp)
	assert.Equal(t, modelrows.Scope{
		modelrows.ChannelEndpoint: {
			modelrows.RoleCoder: {Models: []string{"bad/model", "a/one"}},
		},
		modelrows.ChannelClaudeCode: {
			modelrows.RoleOrchestrator: {Models: []string{"claude-opus-5-1"}, Effort: "high"},
		},
	}, got.Rows)
	assert.Equal(t, []modelrows.Channel{modelrows.ChannelEndpoint}, got.Channels)
	assert.Equal(t, "human:web", got.UpdatedBy)
	assert.NotEmpty(t, got.UpdatedAt)

	project, _, err := ops.ModelRows(t.Context(), "alpha")
	require.NoError(t, err)
	assert.Equal(t, []string{"a/project"}, project[modelrows.ChannelEndpoint][modelrows.RoleCoder].Models,
		"a global put never touches a project's rows")
}

// rowsProject is the project testSetup creates.
const rowsProject = "test-project"

func projectModelRowsURL(server *httptest.Server, project string) string {
	return server.URL + "/api/projects/" + project + "/model-rows"
}

func decodeProjectModelRows(t *testing.T, resp *http.Response) projectModelRowsResponse {
	t.Helper()

	var got projectModelRowsResponse
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&got))

	return got
}

func TestProjectModelRows_NoneModeOpen(t *testing.T) {
	svc, _, _ := testSetup(t)
	store := &fakeModelRowsStore{}
	server := newModelRowsServer(t, RouterConfig{Service: svc, ModelRows: store}, false)

	resp := modelRowsRequest(t, http.MethodGet, projectModelRowsURL(server, rowsProject), "", nil)
	assert.Equal(t, http.StatusOK, resp.StatusCode)

	resp = modelRowsRequest(t, http.MethodPut, projectModelRowsURL(server, rowsProject),
		`{"claude_code":{"coder":{"models":["opus"]}}}`, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode)

	got := decodeProjectModelRows(t, resp)
	assert.Equal(t, []string{"opus"}, got.Project[modelrows.ChannelClaudeCode][modelrows.RoleCoder].Models)
	assert.Equal(t, "human:web", got.UpdatedBy)

	require.Len(t, store.projectPuts, 1)
	assert.Equal(t, rowsProject, store.projectPuts[0].project)
	assert.Empty(t, store.puts, "the global rows are not written")
}

func TestProjectModelRows_MultiModeGate(t *testing.T) {
	svc, _, _ := testSetup(t)
	store := &fakeModelRowsStore{}
	server := newModelRowsServer(t, RouterConfig{Service: svc, ModelRows: store}, true)

	resp := modelRowsRequest(t, http.MethodGet, projectModelRowsURL(server, rowsProject), "", nil)
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "reads need a session")

	bob := login(t, server, "bob", "bob password1")

	resp = modelRowsRequest(t, http.MethodGet, projectModelRowsURL(server, rowsProject), "", bob)
	assert.Equal(t, http.StatusOK, resp.StatusCode, "any session reads")

	resp = modelRowsRequest(t, http.MethodPut, projectModelRowsURL(server, rowsProject),
		`{"claude_code":{"coder":{"models":["opus"]}}}`, bob)
	assert.Equal(t, http.StatusForbidden, resp.StatusCode)
	assert.Empty(t, store.projectPuts, "the gate runs before the store is touched")
	assert.Empty(t, store.puts)

	root := login(t, server, "root", "root password1")

	resp = modelRowsRequest(t, http.MethodPut, projectModelRowsURL(server, rowsProject),
		`{"claude_code":{"coder":{"models":["opus"]}}}`, root)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "human:root", decodeProjectModelRows(t, resp).UpdatedBy)
	require.Len(t, store.projectPuts, 1)
}

func TestProjectModelRows_UnknownProject(t *testing.T) {
	svc, _, _ := testSetup(t)
	store := &fakeModelRowsStore{}
	server := newModelRowsServer(t, RouterConfig{Service: svc, ModelRows: store}, false)

	resp := modelRowsRequest(t, http.MethodGet, projectModelRowsURL(server, "nope"), "", nil)
	require.Equal(t, http.StatusNotFound, resp.StatusCode)
	assert.Equal(t, ErrCodeProjectNotFound, decodeAPIError(t, resp).Code)

	resp = modelRowsRequest(t, http.MethodPut, projectModelRowsURL(server, "nope"),
		`{"claude_code":{"coder":{"models":["opus"]}}}`, nil)
	require.Equal(t, http.StatusNotFound, resp.StatusCode)
	assert.Equal(t, ErrCodeProjectNotFound, decodeAPIError(t, resp).Code)
	assert.Empty(t, store.projectPuts)
}

// projectValidationStore holds global rows on both channels and rowsProject's
// own endpoint reviewer and claude_code coder rows. Of the endpoint entries
// only a/stored is on validationLister's list; bad/stored, bad/reviewer and
// bad/project are blacklisted.
func projectValidationStore() *fakeModelRowsStore {
	return &fakeModelRowsStore{
		scope: modelrows.Scope{
			modelrows.ChannelEndpoint: {
				modelrows.RoleCoder:    {Models: []string{"a/stored", "bad/stored", "x/retired"}},
				modelrows.RoleReviewer: {Models: []string{"a/reviewer", "bad/reviewer"}},
			},
			modelrows.ChannelClaudeCode: {
				modelrows.RoleOrchestrator: {Models: []string{"opus"}, Effort: "high"},
			},
		},
		projects: map[string]modelrows.Scope{
			rowsProject: {
				modelrows.ChannelEndpoint: {
					modelrows.RoleReviewer: {Models: []string{"a/project", "bad/project"}},
				},
				modelrows.ChannelClaudeCode: {
					modelrows.RoleCoder: {Models: []string{"sonnet"}},
				},
			},
		},
	}
}

func projectValidationBlacklist() *stubBlacklistEntries {
	bl := validationBlacklist()
	bl.entries = append(bl.entries,
		sqlite.BlacklistEntry{Slug: "bad/project", Reason: "drops tool results"},
		sqlite.BlacklistEntry{Slug: "bad/reviewer", Reason: "times out"},
	)

	return bl
}

func TestProjectModelRows_PutValidation(t *testing.T) {
	listDown := &stubModelLister{err: errors.New("gateway down")}

	tests := []struct {
		name   string
		body   string
		lister modelLister
		// wantScope is the project's put on success; nil expects a 422 whose
		// details contain each of wantDetails.
		wantScope   modelrows.Scope
		wantDetails []string
	}{
		{
			name: "no project row: a copy of the global row with a blacklisted entry saves",
			body: `{"endpoint":{"coder":{"models":["a/stored","bad/stored"]}}}`,
			wantScope: modelrows.Scope{modelrows.ChannelEndpoint: {
				modelrows.RoleCoder: {Models: []string{"a/stored", "bad/stored"}},
			}},
		},
		{
			name: "no project row: a copy of the global row with an entry the gateway no longer serves saves",
			body: `{"endpoint":{"coder":{"models":["x/retired","a/stored"]}}}`,
			wantScope: modelrows.Scope{modelrows.ChannelEndpoint: {
				modelrows.RoleCoder: {Models: []string{"x/retired", "a/stored"}},
			}},
		},
		{
			name:        "no project row: a new blacklisted entry is refused",
			body:        `{"endpoint":{"coder":{"models":["a/stored","bad/new"]}}}`,
			wantDetails: []string{"endpoint", "coder", "bad/new", "parse failures"},
		},
		{
			name:        "no project row: a new unserved entry is refused",
			body:        `{"endpoint":{"coder":{"models":["a/stored","x/unserved"]}}}`,
			wantDetails: []string{"endpoint", "coder", "x/unserved"},
		},
		{
			name:        "no row anywhere: a blacklisted model the global row holds for another role is refused",
			body:        `{"endpoint":{"orchestrator":{"models":["bad/stored"]}}}`,
			wantDetails: []string{"endpoint", "orchestrator", "bad/stored", "loops on tool calls"},
		},
		{
			name: "project row: a copy of the global row with a blacklisted and an unserved entry saves",
			body: `{"endpoint":{"reviewer":{"models":["a/reviewer","bad/reviewer"]}}}`,
			wantScope: modelrows.Scope{modelrows.ChannelEndpoint: {
				modelrows.RoleReviewer: {Models: []string{"a/reviewer", "bad/reviewer"}},
			}},
		},
		{
			name: "project row: its own entries and the global row's together save",
			body: `{"endpoint":{"reviewer":{"models":["bad/reviewer","a/project","a/reviewer","bad/project"]}}}`,
			wantScope: modelrows.Scope{modelrows.ChannelEndpoint: {
				modelrows.RoleReviewer: {Models: []string{"bad/reviewer", "a/project", "a/reviewer", "bad/project"}},
			}},
		},
		{
			name: "project row: its stored blacklisted entry is kept on a reorder",
			body: `{"endpoint":{"reviewer":{"models":["bad/project","a/project"]}}}`,
			wantScope: modelrows.Scope{modelrows.ChannelEndpoint: {
				modelrows.RoleReviewer: {Models: []string{"bad/project", "a/project"}},
			}},
		},
		{
			name: "project row: a new served entry saves",
			body: `{"endpoint":{"reviewer":{"models":["a/project","a/one"]}}}`,
			wantScope: modelrows.Scope{modelrows.ChannelEndpoint: {
				modelrows.RoleReviewer: {Models: []string{"a/project", "a/one"}},
			}},
		},
		{
			name:        "project row: a blacklisted entry in neither row is refused",
			body:        `{"endpoint":{"reviewer":{"models":["a/reviewer","bad/new"]}}}`,
			wantDetails: []string{"endpoint", "reviewer", "bad/new", "parse failures"},
		},
		{
			name:        "project row: an unserved entry in neither row is refused",
			body:        `{"endpoint":{"reviewer":{"models":["a/reviewer","x/unserved"]}}}`,
			wantDetails: []string{"endpoint", "reviewer", "x/unserved"},
		},
		{
			name:        "project row: a blacklisted entry the global row holds for another role is refused",
			body:        `{"endpoint":{"reviewer":{"models":["a/project","bad/stored"]}}}`,
			wantDetails: []string{"endpoint", "reviewer", "bad/stored", "loops on tool calls"},
		},
		{
			name:   "list down, no project row: a copy of the global row saves",
			body:   `{"endpoint":{"coder":{"models":["bad/stored","x/retired"]}}}`,
			lister: listDown,
			wantScope: modelrows.Scope{modelrows.ChannelEndpoint: {
				modelrows.RoleCoder: {Models: []string{"bad/stored", "x/retired"}},
			}},
		},
		{
			name:   "list down, project row: a copy of the global row saves",
			body:   `{"endpoint":{"reviewer":{"models":["a/reviewer","bad/reviewer"]}}}`,
			lister: listDown,
			wantScope: modelrows.Scope{modelrows.ChannelEndpoint: {
				modelrows.RoleReviewer: {Models: []string{"a/reviewer", "bad/reviewer"}},
			}},
		},
		{
			name:   "list down, project row: a reorder of its row saves",
			body:   `{"endpoint":{"reviewer":{"models":["bad/project","a/project"]}}}`,
			lister: listDown,
			wantScope: modelrows.Scope{modelrows.ChannelEndpoint: {
				modelrows.RoleReviewer: {Models: []string{"bad/project", "a/project"}},
			}},
		},
		{
			name:   "list down, project row: a removal from its row saves",
			body:   `{"endpoint":{"reviewer":{"models":["bad/project"]}}}`,
			lister: listDown,
			wantScope: modelrows.Scope{modelrows.ChannelEndpoint: {
				modelrows.RoleReviewer: {Models: []string{"bad/project"}},
			}},
		},
		{
			name:        "list down, project row: a new entry is refused",
			body:        `{"endpoint":{"reviewer":{"models":["a/project","a/one"]}}}`,
			lister:      listDown,
			wantDetails: []string{"endpoint", "reviewer", "a/one"},
		},
		{
			name: "both channels save in one put",
			body: `{"endpoint":{"reviewer":{"models":["a/project"]}},
				"claude_code":{"orchestrator":{"models":["claude-opus-5.5"],"effort":"max"},"coder":{"models":["sonnet","haiku"]}}}`,
			wantScope: modelrows.Scope{
				modelrows.ChannelEndpoint: {modelrows.RoleReviewer: {Models: []string{"a/project"}}},
				modelrows.ChannelClaudeCode: {
					modelrows.RoleOrchestrator: {Models: []string{"claude-opus-5-5"}, Effort: "max"},
					modelrows.RoleCoder:        {Models: []string{"sonnet", "haiku"}},
				},
			},
		},
		{
			name:      "empty rows and absent channels leave no project rows",
			body:      `{"endpoint":{"coder":{"models":[]}},"claude_code":null}`,
			wantScope: modelrows.Scope{},
		},
		{
			name:   "the blacklist and the endpoint list do not apply to claude_code",
			body:   `{"claude_code":{"orchestrator":{"models":["opus"]}}}`,
			lister: listDown,
			wantScope: modelrows.Scope{modelrows.ChannelClaudeCode: {
				modelrows.RoleOrchestrator: {Models: []string{"opus"}},
			}},
		},
		{
			name:        "duplicate entry",
			body:        `{"claude_code":{"coder":{"models":["sonnet","sonnet"]}}}`,
			wantDetails: []string{"claude_code", "coder", "sonnet"},
		},
		{
			name:        "effort on the endpoint channel",
			body:        `{"endpoint":{"reviewer":{"models":["a/project"],"effort":"high"}}}`,
			wantDetails: []string{"endpoint", "reviewer"},
		},
		{
			name:        "effort outside the allowed list",
			body:        `{"claude_code":{"coder":{"models":["sonnet"],"effort":"extreme"}}}`,
			wantDetails: []string{"claude_code", "coder", "extreme"},
		},
		{
			name:        "two models in the claude_code orchestrator row",
			body:        `{"claude_code":{"orchestrator":{"models":["opus","sonnet"]}}}`,
			wantDetails: []string{"claude_code", "orchestrator"},
		},
		{
			name: "a rejected channel stores neither",
			body: `{"endpoint":{"coder":{"models":["a/one"]}},
				"claude_code":{"coder":{"models":["claude-opus-4-7[1m]"]}}}`,
			wantDetails: []string{"claude_code", "coder", "claude-opus-4-7[1m]"},
		},
		{
			name:        "unknown channel key",
			body:        `{"endpoint":{"coder":{"models":["a/one"]}},"openrouter":{"coder":{"models":["a/one"]}}}`,
			wantDetails: []string{"openrouter"},
		},
		{
			name:        "unknown role key",
			body:        `{"claude_code":{"planner":{"models":["opus"]}}}`,
			wantDetails: []string{"claude_code", "planner"},
		},
	}

	svc, _, _ := testSetup(t)

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lister := tt.lister
			if lister == nil {
				lister = validationLister()
			}

			store := projectValidationStore()
			server := newModelRowsServer(t, RouterConfig{
				Service: svc, ModelRows: store, ModelLister: lister,
				ModelBlacklistEntries: projectValidationBlacklist(),
			}, false)

			resp := modelRowsRequest(t, http.MethodPut, projectModelRowsURL(server, rowsProject), tt.body, nil)

			if tt.wantScope == nil {
				require.Equal(t, http.StatusUnprocessableEntity, resp.StatusCode)

				apiErr := decodeAPIError(t, resp)
				assert.Equal(t, ErrCodeValidationError, apiErr.Code)

				for _, want := range tt.wantDetails {
					assert.Contains(t, apiErr.Details, want)
				}

				assert.Empty(t, store.projectPuts, "nothing is stored")
				assert.Empty(t, store.puts)

				return
			}

			require.Equal(t, http.StatusOK, resp.StatusCode)
			require.Len(t, store.projectPuts, 1)
			assert.Equal(t, rowsProject, store.projectPuts[0].project)
			assert.Equal(t, tt.wantScope, store.projectPuts[0].scope)
			assert.Empty(t, store.puts, "the global rows are not written")

			got := decodeProjectModelRows(t, resp)
			assert.Equal(t, byChannel(tt.wantScope), got.Project, "the response is the GET body")
			assert.Equal(t, byChannel(projectValidationStore().scope), got.Global)
		})
	}
}

func TestProjectModelRows_GetSideBySide(t *testing.T) {
	svc, _, _ := testSetup(t)
	store := &fakeModelRowsStore{
		scope: modelrows.Scope{modelrows.ChannelClaudeCode: {
			modelrows.RoleOrchestrator: {Models: []string{"opus"}, Effort: "high"},
		}},
		updated: sqlite.ModelRowsUpdated{At: time.Unix(1_700_000_000, 0).UTC(), By: "human:alice"},
	}
	server := newModelRowsServer(t, RouterConfig{
		Service: svc, ModelRows: store,
		ModelRowsConfig: ModelRowsConfig{
			EndpointType: config.LLMEndpointTypeOpenRouter, EndpointDefaultModel: "z-ai/glm-5.2",
			ClaudeCodeBackends:     []string{config.BackendNameAgent},
			ClaudeCodeDefaultModel: "claude-sonnet-5-5", ClaudeCodeEffort: "medium",
		},
	}, false)

	resp := modelRowsRequest(t, http.MethodGet, projectModelRowsURL(server, rowsProject), "", nil)
	require.Equal(t, http.StatusOK, resp.StatusCode)

	var raw map[string]json.RawMessage
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&raw))

	assert.JSONEq(t, `{"endpoint":{},"claude_code":{}}`, string(raw["project"]), "both channels, empty")
	assert.JSONEq(t, `{"endpoint":{},"claude_code":{"orchestrator":{"models":["opus"],"effort":"high"}}}`,
		string(raw["global"]))
	assert.JSONEq(t, `["endpoint","claude_code"]`, string(raw["channels"]))
	assert.JSONEq(t, `{"endpoint":{"model":"z-ai/glm-5.2"},"claude_code":{"model":"claude-sonnet-5-5","effort":"medium"}}`,
		string(raw["defaults"]))
	assert.NotContains(t, raw, "updated_at", "the global write time is not the project's")
	assert.NotContains(t, raw, "updated_by")

	store.projects = map[string]modelrows.Scope{rowsProject: {
		modelrows.ChannelEndpoint: {modelrows.RoleCoder: {Models: []string{"a/one"}}},
	}}
	store.projectUpdated = map[string]sqlite.ModelRowsUpdated{
		rowsProject: {At: time.Unix(1_700_000_100, 0).UTC(), By: "human:bob"},
	}

	resp = modelRowsRequest(t, http.MethodGet, projectModelRowsURL(server, rowsProject), "", nil)
	require.Equal(t, http.StatusOK, resp.StatusCode)

	got := decodeProjectModelRows(t, resp)
	assert.Equal(t, modelrows.Scope{
		modelrows.ChannelEndpoint:   {modelrows.RoleCoder: {Models: []string{"a/one"}}},
		modelrows.ChannelClaudeCode: {},
	}, got.Project)
	assert.Equal(t, []string{"opus"}, got.Global[modelrows.ChannelClaudeCode][modelrows.RoleOrchestrator].Models)
	assert.Equal(t, "human:bob", got.UpdatedBy)
	assert.Equal(t, "2023-11-14T22:15:00Z", got.UpdatedAt)
}

func TestProjectModelRows_StoreFailures(t *testing.T) {
	svc, _, _ := testSetup(t)

	t.Run("read fails on GET", func(t *testing.T) {
		server := newModelRowsServer(t, RouterConfig{
			Service: svc, ModelRows: &fakeModelRowsStore{readErr: errors.New("ops.db unavailable")},
		}, false)

		resp := modelRowsRequest(t, http.MethodGet, projectModelRowsURL(server, rowsProject), "", nil)
		assert.Equal(t, http.StatusInternalServerError, resp.StatusCode)
	})

	t.Run("read fails on PUT", func(t *testing.T) {
		store := &fakeModelRowsStore{readErr: errors.New("ops.db unavailable")}
		server := newModelRowsServer(t, RouterConfig{Service: svc, ModelRows: store}, false)

		resp := modelRowsRequest(t, http.MethodPut, projectModelRowsURL(server, rowsProject),
			`{"claude_code":{"coder":{"models":["opus"]}}}`, nil)
		assert.Equal(t, http.StatusInternalServerError, resp.StatusCode)
		assert.Empty(t, store.projectPuts)
	})

	t.Run("blacklist read fails on a new endpoint entry", func(t *testing.T) {
		store := projectValidationStore()
		server := newModelRowsServer(t, RouterConfig{
			Service: svc, ModelRows: store, ModelLister: validationLister(),
			ModelBlacklistEntries: &stubBlacklistEntries{err: errors.New("ops.db unavailable")},
		}, false)

		resp := modelRowsRequest(t, http.MethodPut, projectModelRowsURL(server, rowsProject),
			`{"endpoint":{"coder":{"models":["a/one"]}}}`, nil)
		assert.Equal(t, http.StatusInternalServerError, resp.StatusCode)
		assert.Empty(t, store.projectPuts)
	})

	t.Run("write fails", func(t *testing.T) {
		store := &fakeModelRowsStore{writeErr: errors.New("disk full")}
		server := newModelRowsServer(t, RouterConfig{Service: svc, ModelRows: store}, false)

		resp := modelRowsRequest(t, http.MethodPut, projectModelRowsURL(server, rowsProject),
			`{"claude_code":{"coder":{"models":["opus"]}}}`, nil)
		assert.Equal(t, http.StatusInternalServerError, resp.StatusCode)
	})
}

// A project put judges "already stored" against the global rows a concurrent
// global put leaves, not the ones it replaces.
func TestProjectModelRows_PutWaitsForGlobalPut(t *testing.T) {
	svc, _, _ := testSetup(t)
	store := &fakeModelRowsStore{
		scope: modelrows.Scope{modelrows.ChannelEndpoint: {
			modelrows.RoleCoder: {Models: []string{"x/retired"}},
		}},
		channelPutStarted: make(chan struct{}),
		channelPutRelease: make(chan struct{}),
	}
	server := newModelRowsServer(t, RouterConfig{
		Service: svc, ModelRows: store, ModelLister: validationLister(),
	}, false)

	put := func(url, body string, status chan<- int) {
		req, err := http.NewRequest(http.MethodPut, url, strings.NewReader(body))
		if err != nil {
			status <- 0

			return
		}

		req.Header.Set("X-Requested-With", "contextmatrix")

		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			status <- 0

			return
		}

		_ = resp.Body.Close()
		status <- resp.StatusCode
	}

	globalStatus := make(chan int, 1)

	go put(server.URL+"/api/admin/model-rows/endpoint", `{}`, globalStatus)

	select {
	case <-store.channelPutStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("the global put never reached its write")
	}

	projectStatus := make(chan int, 1)

	go put(projectModelRowsURL(server, rowsProject), `{"endpoint":{"coder":{"models":["x/retired"]}}}`, projectStatus)

	// Give a project put that skipped the lock time to read the old global row.
	time.Sleep(100 * time.Millisecond)
	close(store.channelPutRelease)

	assert.Equal(t, http.StatusOK, <-globalStatus)
	assert.Equal(t, http.StatusUnprocessableEntity, <-projectStatus,
		"x/retired left the global row, so it is a new entry the gateway does not serve")
	assert.Empty(t, store.projectPuts)
}

func TestProjectModelRows_SQLiteEndToEnd(t *testing.T) {
	svc, _, _ := testSetup(t)

	ops, err := sqlite.Open(filepath.Join(t.TempDir(), "ops.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = ops.Close() })

	ctx := t.Context()
	globalEndpoint := modelrows.ChannelRows{modelrows.RoleCoder: {Models: []string{"a/global", "bad/global"}}}
	globalClaudeCode := modelrows.ChannelRows{
		modelrows.RoleOrchestrator: {Models: []string{"opus"}, Effort: "high"},
	}
	other := modelrows.Scope{modelrows.ChannelEndpoint: {modelrows.RoleCoder: {Models: []string{"a/other"}}}}

	require.NoError(t, ops.PutChannelModelRows(ctx, "", modelrows.ChannelEndpoint, globalEndpoint, "human:alice"))
	require.NoError(t, ops.PutChannelModelRows(ctx, "", modelrows.ChannelClaudeCode, globalClaudeCode, "human:alice"))
	require.NoError(t, ops.PutProjectModelRows(ctx, rowsProject, modelrows.Scope{
		modelrows.ChannelEndpoint:   {modelrows.RoleReviewer: {Models: []string{"a/project"}}},
		modelrows.ChannelClaudeCode: {modelrows.RoleCoder: {Models: []string{"sonnet"}}},
	}, "human:bob"))
	require.NoError(t, ops.PutProjectModelRows(ctx, "other", other, "human:bob"))

	_, err = ops.InsertBlacklistEntry(ctx, "bad/global", "loops", "operator")
	require.NoError(t, err)

	lister := &stubModelLister{models: []modelcatalog.Model{{ID: "a/one"}, {ID: "a/global"}, {ID: "bad/global"}}}
	server := newModelRowsServer(t, RouterConfig{
		Service: svc, ModelRows: ops, ModelLister: lister, ModelBlacklistEntries: ops,
		ModelRowsConfig: ModelRowsConfig{EndpointType: config.LLMEndpointTypeOpenRouter},
	}, false)

	resp := modelRowsRequest(t, http.MethodGet, projectModelRowsURL(server, rowsProject), "", nil)
	require.Equal(t, http.StatusOK, resp.StatusCode)

	got := decodeProjectModelRows(t, resp)
	assert.Equal(t, modelrows.Scope{
		modelrows.ChannelEndpoint:   {modelrows.RoleReviewer: {Models: []string{"a/project"}}},
		modelrows.ChannelClaudeCode: {modelrows.RoleCoder: {Models: []string{"sonnet"}}},
	}, got.Project)
	assert.Equal(t, modelrows.Scope{
		modelrows.ChannelEndpoint:   globalEndpoint,
		modelrows.ChannelClaudeCode: globalClaudeCode,
	}, got.Global)
	assert.Equal(t, []modelrows.Channel{modelrows.ChannelEndpoint}, got.Channels)
	assert.Equal(t, "human:bob", got.UpdatedBy)

	// Only the endpoint channel is sent: its coder override starts from a copy
	// of the global row, which holds a blacklisted model.
	req, err := http.NewRequest(http.MethodPut, projectModelRowsURL(server, rowsProject),
		strings.NewReader(`{"endpoint":{"coder":{"models":["bad/global","a/global","a/one"]}}}`))
	require.NoError(t, err)
	req.Header.Set("X-Requested-With", "contextmatrix")
	req.Header.Set("X-Agent-ID", "human:carol")

	putResp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)

	defer closeBody(t, putResp.Body)

	require.Equal(t, http.StatusOK, putResp.StatusCode)

	wantProject := modelrows.Scope{modelrows.ChannelEndpoint: {
		modelrows.RoleCoder: {Models: []string{"bad/global", "a/global", "a/one"}},
	}}

	got = decodeProjectModelRows(t, putResp)
	assert.Equal(t, byChannel(wantProject), got.Project)
	assert.Equal(t, "human:carol", got.UpdatedBy)

	project, _, err := ops.ModelRows(ctx, rowsProject)
	require.NoError(t, err)
	assert.Equal(t, wantProject, project, "the claude_code rows and the endpoint reviewer row are gone")

	global, globalUpdated, err := ops.ModelRows(ctx, "")
	require.NoError(t, err)
	assert.Equal(t, modelrows.Scope{
		modelrows.ChannelEndpoint:   globalEndpoint,
		modelrows.ChannelClaudeCode: globalClaudeCode,
	}, global)
	assert.Equal(t, "human:alice", globalUpdated.By)

	otherRows, _, err := ops.ModelRows(ctx, "other")
	require.NoError(t, err)
	assert.Equal(t, other, otherRows)
}
