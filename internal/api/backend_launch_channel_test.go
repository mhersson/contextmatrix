package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	protocol "github.com/mhersson/contextmatrix-protocol"
	"github.com/mhersson/contextmatrix/internal/backend"
	"github.com/mhersson/contextmatrix/internal/board"
	"github.com/mhersson/contextmatrix/internal/config"
	"github.com/mhersson/contextmatrix/internal/events"
	"github.com/mhersson/contextmatrix/internal/llmchannel"
	"github.com/mhersson/contextmatrix/internal/llmchannel/llmchanneltest"
	"github.com/mhersson/contextmatrix/internal/modelcatalog"
	"github.com/mhersson/contextmatrix/internal/modelrows"
	opsqlite "github.com/mhersson/contextmatrix/internal/opstore/sqlite"
	"github.com/mhersson/contextmatrix/internal/sentinel/state"
	"github.com/mhersson/contextmatrix/internal/service"
	"github.com/mhersson/contextmatrix/internal/sqliteutil"
	"github.com/mhersson/contextmatrix/internal/storage"
)

func gatewayEndpoint() *protocol.LLMEndpoint {
	return &protocol.LLMEndpoint{Type: config.LLMEndpointTypeOpenAI, BaseURL: "https://gw.example/v1", APIKey: "k"}
}

// channelLaunchHandlers wires a launch handler to a real holder and ops store.
func channelLaunchHandlers(t *testing.T, mode llmchannel.Mode, supported []string) (*backendHandlers, *service.CardService, *captureBackend, *opsqlite.Store) {
	t.Helper()

	h, svc, cb, ops, _ := channelLaunchHandlersStore(t, mode, supported)

	return h, svc, cb, ops
}

// channelLaunchHandlersStore is channelLaunchHandlers plus the card store.
func channelLaunchHandlersStore(t *testing.T, mode llmchannel.Mode, supported []string) (*backendHandlers, *service.CardService, *captureBackend, *opsqlite.Store, storage.Store) {
	t.Helper()

	svc, _, store := testSetupWithRemoteExecutionStore(t, boardConfigRemoteExec)

	ops, err := opsqlite.Open(filepath.Join(t.TempDir(), "ops.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = ops.Close() })

	holder, err := llmchannel.New(context.Background(), llmchannel.Config{
		Endpoint:     gatewayEndpoint(),
		OAuthToken:   "tok",
		Supported:    supported,
		DefaultModel: "claude-sonnet-5-5",
	}, llmchanneltest.Store{}, events.NewBus())
	require.NoError(t, err)
	require.NoError(t, holder.Set(context.Background(), mode, "human:test"))

	cb := newCaptureBackend(t)
	h := newLaunchHandlers(t, svc, cb)
	h.backendCfg.DefaultModel = "openrouter/some-model"
	h.claudeCodeDefaultModel = "claude-sonnet-5-5"
	h.llmChannel = holder
	h.cardRuns = ops
	h.modelRows = ops
	h.models = &stubModelLister{models: []modelcatalog.Model{
		{ID: "openrouter/some-model", ContextWindow: 200_000},
		{ID: "z-ai/glm-5.2", ContextWindow: 128_000, Priced: true, Price: modelcatalog.ModelPrice{Prompt: 1e-6, Completion: 2e-6}},
	}}

	return h, svc, cb, ops, store
}

func createRunnable(t *testing.T, svc *service.CardService, in service.CreateCardInput) *board.Card {
	t.Helper()

	in.Title, in.Type, in.Priority = "run me", "task", "medium"
	card, err := svc.CreateCard(context.Background(), "test-project", in)
	require.NoError(t, err)

	return card
}

func TestLaunch_ClaudeCodeMode(t *testing.T) {
	h, svc, cb, ops := channelLaunchHandlers(t, llmchannel.ModeClaudeCode, []string{config.BackendNameAgent})
	card := createRunnable(t, svc, service.CreateCardInput{})

	_, err := h.launch(context.Background(), "test-project", card.ID, launchOptions{})
	require.NoError(t, err)

	p := cb.lastTrigger(t)
	require.NotNil(t, p.LLMEndpoint)
	assert.Equal(t, protocol.LLMEndpointTypeClaudeCode, p.LLMEndpoint.Type)
	assert.Equal(t, "tok", p.LLMEndpoint.OAuthToken)
	assert.Empty(t, p.LLMEndpoint.BaseURL)
	assert.Empty(t, p.LLMEndpoint.APIKey)
	assert.Equal(t, "claude-sonnet-5-5", p.Model)

	require.NotNil(t, p.Selection)
	assert.Equal(t, &protocol.ModelRows{}, p.Selection.Rows)
	assert.Equal(t, []protocol.ModelInfo{{Slug: "claude-sonnet-5-5", ContextWindow: 1_000_000}}, p.Selection.Models)

	runs, err := ops.OpenCardRuns(context.Background())
	require.NoError(t, err)
	require.Len(t, runs, 1)
	assert.Equal(t, "claude_code", runs[0].Mode)
	assert.Equal(t, card.ID, runs[0].CardID)
}

func TestLaunch_BlacklistOnlyOnTheEndpoint(t *testing.T) {
	blacklisted := []string{"anthropic/claude-haiku-5.5", "z-ai/glm-5.2", "anthropic/claude-opus-5.5", "opus"}

	tests := []struct {
		name string
		mode llmchannel.Mode
		want []string
	}{
		{"claude_code sends none", llmchannel.ModeClaudeCode, nil},
		{"endpoint ships slugs as stored", llmchannel.ModeEndpoint, blacklisted},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, svc, cb, _ := channelLaunchHandlers(t, tt.mode, []string{config.BackendNameAgent})
			h.blacklist = &stubBlacklist{slugs: blacklisted}
			card := createRunnable(t, svc, service.CreateCardInput{})

			_, err := h.launch(context.Background(), "test-project", card.ID, launchOptions{})
			require.NoError(t, err)

			p := cb.lastTrigger(t)
			require.NotNil(t, p.Selection)
			assert.Equal(t, tt.want, p.Selection.Blacklist)
		})
	}
}

func TestLaunch_ClaudeCodeTriggerCarriesEffort(t *testing.T) {
	for _, effort := range []string{"", "max"} {
		t.Run("effort "+effort, func(t *testing.T) {
			h, svc, cb, _ := channelLaunchHandlers(t, llmchannel.ModeClaudeCode, []string{config.BackendNameAgent})

			holder, err := llmchannel.New(context.Background(), llmchannel.Config{
				Endpoint:     gatewayEndpoint(),
				OAuthToken:   "tok",
				Supported:    []string{config.BackendNameAgent},
				DefaultModel: "claude-sonnet-5-5",
				Effort:       effort,
			}, llmchanneltest.Store{}, events.NewBus())
			require.NoError(t, err)
			require.NoError(t, holder.Set(context.Background(), llmchannel.ModeClaudeCode, "human:test"))
			h.llmChannel = holder

			card := createRunnable(t, svc, service.CreateCardInput{})
			_, err = h.launch(context.Background(), "test-project", card.ID, launchOptions{})
			require.NoError(t, err)

			p := cb.lastTrigger(t)
			require.NotNil(t, p.LLMEndpoint)
			assert.Equal(t, protocol.LLMEndpointTypeClaudeCode, p.LLMEndpoint.Type)
			assert.Equal(t, effort, p.LLMEndpoint.Effort)
		})
	}
}

func TestLaunch_ClaudeCodeModelIsTheClaudeCodeDefault(t *testing.T) {
	tests := []struct {
		name            string
		agentDefault    string
		claudeCodeModel string
	}{
		{"an endpoint default with a Claude Code form is not mapped", "anthropic/claude-3-opus", "claude-sonnet-5-5"},
		{"an alias agent default is not used", "opus", "claude-sonnet-5-5"},
		{"a non-Claude default", "z-ai/glm-5.2", "claude-sonnet-5-5"},
		{"an alias Claude Code default goes verbatim", "z-ai/glm-5.2", "opus"},
		{"no agent default", "", "fable"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, svc, cb, _ := channelLaunchHandlers(t, llmchannel.ModeClaudeCode, []string{config.BackendNameAgent})
			h.backendCfg.DefaultModel = tt.agentDefault
			h.claudeCodeDefaultModel = tt.claudeCodeModel
			card := createRunnable(t, svc, service.CreateCardInput{})

			_, err := h.launch(context.Background(), "test-project", card.ID, launchOptions{})
			require.NoError(t, err)

			p := cb.lastTrigger(t)
			assert.Equal(t, tt.claudeCodeModel, p.Model)
			assert.Equal(t, []protocol.ModelInfo{{Slug: tt.claudeCodeModel, ContextWindow: 1_000_000}}, p.Selection.Models,
				"only the channel default is pickable")
		})
	}
}

func TestLaunch_EndpointModeSendsTheAgentDefault(t *testing.T) {
	for _, def := range []string{"openrouter/some-model", ""} {
		t.Run("default "+def, func(t *testing.T) {
			h, svc, cb, ops := channelLaunchHandlers(t, llmchannel.ModeEndpoint, []string{config.BackendNameAgent})
			h.backendCfg.DefaultModel = def
			card := createRunnable(t, svc, service.CreateCardInput{})

			_, err := h.launch(context.Background(), "test-project", card.ID, launchOptions{})
			require.NoError(t, err)

			p := cb.lastTrigger(t)
			assert.Equal(t, gatewayEndpoint(), p.LLMEndpoint)
			assert.Equal(t, def, p.Model)
			require.NotNil(t, p.Selection)
			assert.Equal(t, &protocol.ModelRows{}, p.Selection.Rows)

			if def == "" {
				assert.Empty(t, p.Selection.Models)
			} else {
				assert.Equal(t, []protocol.ModelInfo{{Slug: def, ContextWindow: 200_000}}, p.Selection.Models)
			}

			runs, err := ops.OpenCardRuns(context.Background())
			require.NoError(t, err)
			require.Len(t, runs, 1)
			assert.Equal(t, "endpoint", runs[0].Mode)
		})
	}
}

// The run carries its channel's rows only, the project's row over the global
// one per role, as stored.
func TestLaunch_RowsFollowTheChannel(t *testing.T) {
	tests := []struct {
		name string
		mode llmchannel.Mode
		want *protocol.ModelRows
	}{
		{"endpoint", llmchannel.ModeEndpoint, &protocol.ModelRows{
			Orchestrator: protocol.ModelRow{Models: []string{"g/orchestrator"}},
			Coder:        protocol.ModelRow{Models: []string{"p/coder", "z-ai/glm-5.2"}},
		}},
		{"claude_code", llmchannel.ModeClaudeCode, &protocol.ModelRows{
			Reviewer: protocol.ModelRow{Models: []string{"opus", "claude-fable-5-2"}, Effort: "high"},
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, svc, cb, ops := channelLaunchHandlers(t, tt.mode, []string{config.BackendNameAgent})
			ctx := context.Background()

			require.NoError(t, ops.PutChannelModelRows(ctx, "", modelrows.ChannelEndpoint, modelrows.ChannelRows{
				modelrows.RoleOrchestrator: {Models: []string{"g/orchestrator"}},
				modelrows.RoleCoder:        {Models: []string{"g/coder"}},
			}, "human:test"))
			require.NoError(t, ops.PutChannelModelRows(ctx, "", modelrows.ChannelClaudeCode, modelrows.ChannelRows{
				modelrows.RoleReviewer: {Models: []string{"sonnet"}},
			}, "human:test"))
			require.NoError(t, ops.PutProjectModelRows(ctx, "test-project", modelrows.Scope{
				modelrows.ChannelEndpoint: {modelrows.RoleCoder: {Models: []string{"p/coder", "z-ai/glm-5.2"}}},
				modelrows.ChannelClaudeCode: {
					modelrows.RoleReviewer: {Models: []string{"opus", "claude-fable-5-2"}, Effort: "high"},
				},
			}, "human:test"))
			require.NoError(t, ops.PutProjectModelRows(ctx, "other-project", modelrows.Scope{
				modelrows.ChannelEndpoint: {modelrows.RoleOrchestrator: {Models: []string{"x/other"}}},
			}, "human:test"))

			card := createRunnable(t, svc, service.CreateCardInput{})
			_, err := h.launch(ctx, "test-project", card.ID, launchOptions{})
			require.NoError(t, err)

			assert.Equal(t, tt.want, cb.lastTrigger(t).Selection.Rows)
		})
	}
}

// corruptModelRow writes a row the puts never write straight into ops.db.
func corruptModelRow(t *testing.T, dbPath, project, channel, role, models string) {
	t.Helper()

	db, err := sqliteutil.Open(dbPath)
	require.NoError(t, err)

	defer func() { _ = db.Close() }()

	_, err = db.ExecContext(context.Background(),
		`INSERT INTO model_rows (project, channel, role, models, updated_at) VALUES (?, ?, ?, ?, 1)`,
		project, channel, role, models)
	require.NoError(t, err)
}

// A row CM cannot read leaves its role on the channel default; the scope's
// other rows still resolve, an unreadable project row does not fall through
// to the global row, and an unreadable row on the other channel changes
// nothing.
func TestLaunch_UnreadableRowRunsTheChannelDefault(t *testing.T) {
	type corrupt struct{ project, channel, role string }

	tests := []struct {
		name            string
		global, project modelrows.ChannelRows
		corrupt         []corrupt
		want            *protocol.ModelRows
	}{
		{
			name: "a role with only an unreadable global row is omitted",
			global: modelrows.ChannelRows{
				modelrows.RoleCoder:    {Models: []string{"g/coder"}},
				modelrows.RoleReviewer: {Models: []string{"g/reviewer"}},
			},
			project: modelrows.ChannelRows{modelrows.RoleReviewer: {Models: []string{"p/reviewer"}}},
			corrupt: []corrupt{
				{"test-project", "endpoint", "coder"},
				{"", "endpoint", "orchestrator"},
				{"test-project", "claude_code", "orchestrator"},
			},
			want: &protocol.ModelRows{Reviewer: protocol.ModelRow{Models: []string{"p/reviewer"}}},
		},
		{
			name: "good global rows survive a bad one beside them and a bad row on the other channel",
			global: modelrows.ChannelRows{
				modelrows.RoleOrchestrator: {Models: []string{"g/orch"}},
				modelrows.RoleCoder:        {Models: []string{"g/coder"}},
			},
			project: modelrows.ChannelRows{modelrows.RoleReviewer: {Models: []string{"p/reviewer"}}},
			corrupt: []corrupt{
				{"", "endpoint", "reviewer"},
				{"test-project", "endpoint", "coder"},
				{"test-project", "claude_code", "orchestrator"},
			},
			want: &protocol.ModelRows{
				Orchestrator: protocol.ModelRow{Models: []string{"g/orch"}},
				Reviewer:     protocol.ModelRow{Models: []string{"p/reviewer"}},
			},
		},
	}

	for _, tt := range tests {
		for _, models := range []string{"not json", "[]"} {
			t.Run(tt.name+" "+models, func(t *testing.T) {
				h, svc, cb, _ := channelLaunchHandlers(t, llmchannel.ModeEndpoint, []string{config.BackendNameAgent})
				ctx := context.Background()

				dbPath := filepath.Join(t.TempDir(), "ops.db")
				ops, err := opsqlite.Open(dbPath)
				require.NoError(t, err)
				t.Cleanup(func() { _ = ops.Close() })

				h.modelRows = ops

				require.NoError(t, ops.PutChannelModelRows(ctx, "", modelrows.ChannelEndpoint, tt.global, "human:test"))
				require.NoError(t, ops.PutProjectModelRows(ctx, "test-project",
					modelrows.Scope{modelrows.ChannelEndpoint: tt.project}, "human:test"))

				for _, c := range tt.corrupt {
					corruptModelRow(t, dbPath, c.project, c.channel, c.role, models)
				}

				card := createRunnable(t, svc, service.CreateCardInput{})
				_, err = h.launch(ctx, "test-project", card.ID, launchOptions{})
				require.NoError(t, err)

				assert.Equal(t, tt.want, cb.lastTrigger(t).Selection.Rows)
			})
		}
	}
}

// failingRowsReader fails the read of one scope and serves rows for the rest.
type failingRowsReader struct {
	failScope string
	scopes    map[string]modelrows.Scope
}

func (f failingRowsReader) ReadableModelRows(_ context.Context, project string) (modelrows.Scope, []opsqlite.UnreadableModelRow, error) {
	if project == f.failScope {
		return nil, nil, errors.New("ops.db unavailable")
	}

	return f.scopes[project], nil, nil
}

func TestLaunch_UnreadableScopeRunsTheChannelDefault(t *testing.T) {
	scopes := map[string]modelrows.Scope{
		"": {modelrows.ChannelEndpoint: {
			modelrows.RoleCoder:    {Models: []string{"g/coder"}},
			modelrows.RoleReviewer: {Models: []string{"g/reviewer"}},
		}},
		"test-project": {modelrows.ChannelEndpoint: {modelrows.RoleReviewer: {Models: []string{"p/reviewer"}}}},
	}

	tests := []struct {
		name      string
		failScope string
		want      *protocol.ModelRows
	}{
		{"project read fails: every role", "test-project", &protocol.ModelRows{}},
		{"global read fails: the roles the project does not supply", "", &protocol.ModelRows{
			Reviewer: protocol.ModelRow{Models: []string{"p/reviewer"}},
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, svc, cb, _ := channelLaunchHandlers(t, llmchannel.ModeEndpoint, []string{config.BackendNameAgent})
			h.modelRows = failingRowsReader{failScope: tt.failScope, scopes: scopes}
			card := createRunnable(t, svc, service.CreateCardInput{})

			_, err := h.launch(context.Background(), "test-project", card.ID, launchOptions{})
			require.NoError(t, err)

			assert.Equal(t, tt.want, cb.lastTrigger(t).Selection.Rows)
		})
	}
}

// A selection that would not fit the agent's container environment string is
// refused before the card is queued, and nothing is sent.
func TestLaunch_OversizedSelectionIsRefused(t *testing.T) {
	longSlugs := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf("vendor/%04d-%s", i, strings.Repeat("m", 200))
		}

		return out
	}

	tests := []struct {
		name  string
		mode  llmchannel.Mode
		setup func(t *testing.T, h *backendHandlers, store storage.Store, card *board.Card)
	}{
		{"an oversized blacklist on the endpoint", llmchannel.ModeEndpoint, func(_ *testing.T, h *backendHandlers, _ storage.Store, _ *board.Card) {
			h.blacklist = &stubBlacklist{slugs: longSlugs(700)}
		}},
		// Save refuses a pin this long, so it is written to the card file
		// directly, as an edit outside the API would.
		{"an oversized pin on claude_code", llmchannel.ModeClaudeCode, func(t *testing.T, _ *backendHandlers, store storage.Store, card *board.Card) {
			stored, err := store.GetCard(context.Background(), "test-project", card.ID)
			require.NoError(t, err)

			stored.ModelCoder = "claude-" + strings.Repeat("a", maxSelectionEnvBytes)
			require.NoError(t, store.UpdateCard(context.Background(), "test-project", stored))
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, svc, cb, ops, store := channelLaunchHandlersStore(t, tt.mode, []string{config.BackendNameAgent})
			card := createRunnable(t, svc, service.CreateCardInput{})

			tt.setup(t, h, store, card)

			_, err := h.launch(context.Background(), "test-project", card.ID, launchOptions{})

			lf, ok := errors.AsType[*launchFailure](err)
			require.True(t, ok, "a typed refusal, got %v", err)
			assert.Equal(t, http.StatusUnprocessableEntity, lf.status)
			assert.Equal(t, ErrCodeValidationError, lf.code)

			after, err := svc.GetCard(context.Background(), "test-project", card.ID)
			require.NoError(t, err)
			assert.Empty(t, after.WorkerStatus, "the card is never queued")

			cb.mu.Lock()
			assert.Empty(t, cb.triggers, "nothing is sent")
			cb.mu.Unlock()

			runs, err := ops.OpenCardRuns(context.Background())
			require.NoError(t, err)
			assert.Empty(t, runs)
		})
	}
}

// The limit counts the whole environment string: the CMX_SELECTION= prefix,
// the JSON and the terminating NUL. Exactly 131,072 bytes is sent; one more is
// refused.
func TestLaunch_SelectionSizeLimitBoundary(t *testing.T) {
	h, svc, cb, _ := channelLaunchHandlers(t, llmchannel.ModeEndpoint, []string{config.BackendNameAgent})
	ctx := context.Background()
	card := createRunnable(t, svc, service.CreateCardInput{})

	h.blacklist = &stubBlacklist{slugs: []string{""}}
	empty, err := h.chooseModel(ctx, "test-project", card)
	require.NoError(t, err)

	body, err := json.Marshal(empty.selection)
	require.NoError(t, err)

	fill := 131_072 - (len("CMX_SELECTION=") + len(body) + 1)

	h.blacklist = &stubBlacklist{slugs: []string{strings.Repeat("b", fill+1)}}
	_, err = h.launch(ctx, "test-project", card.ID, launchOptions{})

	lf, ok := errors.AsType[*launchFailure](err)
	require.True(t, ok, "one byte over is refused, got %v", err)
	assert.Equal(t, http.StatusUnprocessableEntity, lf.status)

	h.blacklist = &stubBlacklist{slugs: []string{strings.Repeat("b", fill)}}
	_, err = h.launch(ctx, "test-project", card.ID, launchOptions{})
	require.NoError(t, err, "exactly the limit is sent")

	sent := cb.lastTrigger(t).Selection.Blacklist
	require.Len(t, sent, 1)
	assert.Len(t, sent[0], fill)
}

func TestLaunch_AgentUnsupported(t *testing.T) {
	h, svc, cb, ops := channelLaunchHandlers(t, llmchannel.ModeClaudeCode, []string{config.BackendNameChat})
	card := createRunnable(t, svc, service.CreateCardInput{})

	_, err := h.launch(context.Background(), "test-project", card.ID, launchOptions{})
	require.NoError(t, err)

	p := cb.lastTrigger(t)
	assert.Equal(t, gatewayEndpoint(), p.LLMEndpoint)
	assert.Equal(t, "openrouter/some-model", p.Model)

	runs, err := ops.OpenCardRuns(context.Background())
	require.NoError(t, err)
	require.Len(t, runs, 1)
	assert.Equal(t, "endpoint", runs[0].Mode)
}

func TestLaunch_WebhookFailureClosesRun(t *testing.T) {
	h, svc, _, ops := channelLaunchHandlers(t, llmchannel.ModeClaudeCode, []string{config.BackendNameAgent})
	card := createRunnable(t, svc, service.CreateCardInput{})

	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(dead.Close)

	h.backend = backend.NewClient(dead.URL, "aaaabbbbccccddddeeeeffffgggghhhhiiiijjjj")

	_, err := h.launch(context.Background(), "test-project", card.ID, launchOptions{})
	require.Error(t, err)

	runs, err := ops.OpenCardRuns(context.Background())
	require.NoError(t, err)
	assert.Empty(t, runs)
}

type failingRuns struct{}

func (failingRuns) OpenCardRun(context.Context, string, string, string, time.Time, state.LaunchFacts) error {
	return errors.New("disk full")
}

func (failingRuns) RecordRunStatus(context.Context, string, string, string, string, string, time.Time) error {
	return errors.New("disk full")
}

func (failingRuns) MarkHumanStop(context.Context, string, string) error {
	return errors.New("disk full")
}

func TestLaunch_RunRowFailureDoesNotFailLaunch(t *testing.T) {
	h, svc, _, _ := channelLaunchHandlers(t, llmchannel.ModeClaudeCode, []string{config.BackendNameAgent})
	h.cardRuns = failingRuns{}
	card := createRunnable(t, svc, service.CreateCardInput{})

	_, err := h.launch(context.Background(), "test-project", card.ID, launchOptions{})
	require.NoError(t, err)
}
