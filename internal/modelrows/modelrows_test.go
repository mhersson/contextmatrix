package modelrows_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mhersson/contextmatrix/internal/config"
	"github.com/mhersson/contextmatrix/internal/llmchannel"
	"github.com/mhersson/contextmatrix/internal/modelrows"
)

const (
	endpoint   = modelrows.ChannelEndpoint
	claudeCode = modelrows.ChannelClaudeCode
)

func TestChannelsMatchTheLLMChannelModes(t *testing.T) {
	assert.Equal(t, []modelrows.Channel{endpoint, claudeCode}, modelrows.Channels())
	assert.Equal(t, string(llmchannel.ModeEndpoint), string(endpoint))
	assert.Equal(t, string(llmchannel.ModeClaudeCode), string(claudeCode))
}

func TestRolesOrder(t *testing.T) {
	assert.Equal(t, []modelrows.Role{
		modelrows.RoleOrchestrator, modelrows.RoleCoder, modelrows.RoleReviewer,
	}, modelrows.Roles())
}

func TestParseChannel(t *testing.T) {
	for _, c := range modelrows.Channels() {
		got, err := modelrows.ParseChannel(string(c))
		require.NoError(t, err)
		assert.Equal(t, c, got)
	}

	for _, in := range []string{"", "Endpoint", "claude-code", "openrouter", " endpoint"} {
		_, err := modelrows.ParseChannel(in)
		assert.ErrorIs(t, err, modelrows.ErrUnknownChannel, "%q", in)
	}
}

func TestParseRole(t *testing.T) {
	for _, r := range modelrows.Roles() {
		got, err := modelrows.ParseRole(string(r))
		require.NoError(t, err)
		assert.Equal(t, r, got)
	}

	for _, in := range []string{"", "Coder", "judge", "planner", "reviewer "} {
		_, err := modelrows.ParseRole(in)
		assert.ErrorIs(t, err, modelrows.ErrUnknownRole, "%q", in)
	}
}

// numberedModels is n distinct endpoint slugs, which are also valid Claude
// Code IDs.
func numberedModels(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("claude-m%d", i)
	}

	return out
}

// slugOfLength is an endpoint slug of n bytes.
func slugOfLength(n int) string { return "v/" + strings.Repeat("m", n-2) }

func TestNormalize(t *testing.T) {
	coder := modelrows.RoleCoder
	orch := modelrows.RoleOrchestrator

	type normalizeCase struct {
		name    string
		channel modelrows.Channel
		role    modelrows.Role
		in      modelrows.Row
		want    modelrows.Row
		// wantErr set: a *RowError naming the role and errEntry is expected.
		wantErr  bool
		errEntry string
	}

	tests := []normalizeCase{
		{
			name: "claude code alias kept", channel: claudeCode, role: coder,
			in: modelrows.Row{Models: []string{"opus"}}, want: modelrows.Row{Models: []string{"opus"}},
		},
		{
			name: "claude code dotted ID canonicalised", channel: claudeCode, role: coder,
			in:   modelrows.Row{Models: []string{"claude-sonnet-5.5"}},
			want: modelrows.Row{Models: []string{"claude-sonnet-5-5"}},
		},
		{
			name: "claude code gateway slug with variant canonicalised", channel: claudeCode, role: coder,
			in:   modelrows.Row{Models: []string{"anthropic/claude-opus-5.5:thinking"}},
			want: modelrows.Row{Models: []string{"claude-opus-5-5"}},
		},
		{
			name: "claude code keeps order across aliases and IDs", channel: claudeCode, role: modelrows.RoleReviewer,
			in:   modelrows.Row{Models: []string{"sonnet", "claude-haiku-5-1", "fable"}},
			want: modelrows.Row{Models: []string{"sonnet", "claude-haiku-5-1", "fable"}},
		},
		{
			name: "claude code bare prefix rejected", channel: claudeCode, role: coder,
			in: modelrows.Row{Models: []string{"opus", "claude-"}}, wantErr: true, errEntry: "claude-",
		},
		{
			name: "claude code capitalised alias rejected", channel: claudeCode, role: coder,
			in: modelrows.Row{Models: []string{"Opus"}}, wantErr: true, errEntry: "Opus",
		},
		{
			name: "claude code prefixed alias rejected", channel: claudeCode, role: coder,
			in: modelrows.Row{Models: []string{"anthropic/opus"}}, wantErr: true, errEntry: "anthropic/opus",
		},
		{
			name: "claude code context suffix rejected", channel: claudeCode, role: coder,
			in: modelrows.Row{Models: []string{"claude-opus-4-7[1m]"}}, wantErr: true, errEntry: "claude-opus-4-7[1m]",
		},
		{
			name: "claude code foreign model rejected", channel: claudeCode, role: coder,
			in: modelrows.Row{Models: []string{"gpt-5"}}, wantErr: true, errEntry: "gpt-5",
		},
		{
			name: "rejected entry named as typed", channel: claudeCode, role: coder,
			in: modelrows.Row{Models: []string{" Opus "}}, wantErr: true, errEntry: " Opus ",
		},
		{
			name: "claude code entries and effort trimmed", channel: claudeCode, role: coder,
			in:   modelrows.Row{Models: []string{"  sonnet ", "\tclaude-sonnet-5.5\n"}, Effort: " high "},
			want: modelrows.Row{Models: []string{"sonnet", "claude-sonnet-5-5"}, Effort: "high"},
		},
		{
			name: "endpoint entries trimmed and otherwise kept as typed", channel: endpoint, role: coder,
			in:   modelrows.Row{Models: []string{" OpenAI/GPT-5 ", "anthropic/claude-sonnet-5.5", "z-ai/glm-5:free"}},
			want: modelrows.Row{Models: []string{"OpenAI/GPT-5", "anthropic/claude-sonnet-5.5", "z-ai/glm-5:free"}},
		},
		{
			name: "endpoint entries differing only in case are distinct", channel: endpoint, role: coder,
			in:   modelrows.Row{Models: []string{"a/model", "A/Model"}},
			want: modelrows.Row{Models: []string{"a/model", "A/Model"}},
		},
		{
			name: "empty entry", channel: endpoint, role: coder,
			in: modelrows.Row{Models: []string{"a/model", ""}}, wantErr: true, errEntry: "",
		},
		{
			name: "blank entry", channel: claudeCode, role: coder,
			in: modelrows.Row{Models: []string{"opus", "   "}}, wantErr: true, errEntry: "   ",
		},
		{
			name: "endpoint duplicate", channel: endpoint, role: coder,
			in: modelrows.Row{Models: []string{"a/model", "b/model", "a/model"}}, wantErr: true, errEntry: "a/model",
		},
		{
			name: "duplicate after trimming", channel: endpoint, role: coder,
			in: modelrows.Row{Models: []string{"a/model", " a/model"}}, wantErr: true, errEntry: " a/model",
		},
		{
			name: "claude code forms that normalise to one ID", channel: claudeCode, role: coder,
			in:      modelrows.Row{Models: []string{"claude-sonnet-5.5", "anthropic/claude-sonnet-5-5:thinking"}},
			wantErr: true, errEntry: "anthropic/claude-sonnet-5-5:thinking",
		},
		{
			name: "nil models", channel: endpoint, role: coder,
			in: modelrows.Row{}, wantErr: true,
		},
		{
			name: "empty models", channel: claudeCode, role: coder,
			in: modelrows.Row{Models: []string{}, Effort: "high"}, wantErr: true,
		},
		{
			name: "effort on endpoint", channel: endpoint, role: coder,
			in: modelrows.Row{Models: []string{"a/model"}, Effort: "high"}, wantErr: true,
		},
		{
			name: "blank effort on endpoint is no effort", channel: endpoint, role: coder,
			in:   modelrows.Row{Models: []string{"a/model"}, Effort: "  "},
			want: modelrows.Row{Models: []string{"a/model"}},
		},
		{
			name: "unknown claude code effort", channel: claudeCode, role: coder,
			in: modelrows.Row{Models: []string{"opus"}, Effort: "turbo"}, wantErr: true,
		},
		{
			name: "claude code effort is case sensitive", channel: claudeCode, role: coder,
			in: modelrows.Row{Models: []string{"opus"}, Effort: "HIGH"}, wantErr: true,
		},
		{
			name: "claude code orchestrator holds one model", channel: claudeCode, role: orch,
			in:   modelrows.Row{Models: []string{"anthropic/claude-opus-5.5"}, Effort: "max"},
			want: modelrows.Row{Models: []string{"claude-opus-5-5"}, Effort: "max"},
		},
		{
			name: "claude code orchestrator with two models", channel: claudeCode, role: orch,
			in: modelrows.Row{Models: []string{"opus", "sonnet"}}, wantErr: true,
		},
		{
			name: "endpoint orchestrator may hold several", channel: endpoint, role: orch,
			in:   modelrows.Row{Models: []string{"a/model", "b/model", "c/model"}},
			want: modelrows.Row{Models: []string{"a/model", "b/model", "c/model"}},
		},
		{
			name: "a full row", channel: endpoint, role: coder,
			in:   modelrows.Row{Models: numberedModels(modelrows.MaxRowEntries)},
			want: modelrows.Row{Models: numberedModels(modelrows.MaxRowEntries)},
		},
		{
			name: "one entry over a full row", channel: claudeCode, role: coder,
			in: modelrows.Row{Models: numberedModels(modelrows.MaxRowEntries + 1)}, wantErr: true,
		},
		{
			name: "an entry at the length cap", channel: endpoint, role: coder,
			in:   modelrows.Row{Models: []string{"a/model", slugOfLength(modelrows.MaxEntryBytes)}},
			want: modelrows.Row{Models: []string{"a/model", slugOfLength(modelrows.MaxEntryBytes)}},
		},
		{
			name: "an entry over the length cap", channel: endpoint, role: coder,
			in:      modelrows.Row{Models: []string{"a/model", slugOfLength(modelrows.MaxEntryBytes + 1)}},
			wantErr: true, errEntry: slugOfLength(modelrows.MaxEntryBytes + 1),
		},
		{
			name: "the length cap counts the stored form", channel: endpoint, role: coder,
			in:   modelrows.Row{Models: []string{"  " + slugOfLength(modelrows.MaxEntryBytes) + "  "}},
			want: modelrows.Row{Models: []string{slugOfLength(modelrows.MaxEntryBytes)}},
		},
		{
			name: "a claude code entry over the length cap", channel: claudeCode, role: coder,
			in:      modelrows.Row{Models: []string{"claude-" + strings.Repeat("a", modelrows.MaxEntryBytes)}},
			wantErr: true, errEntry: "claude-" + strings.Repeat("a", modelrows.MaxEntryBytes),
		},
	}

	for _, effort := range config.ClaudeCodeEfforts {
		tests = append(tests, normalizeCase{
			name: "claude code effort " + effort, channel: claudeCode, role: coder,
			in:   modelrows.Row{Models: []string{"opus"}, Effort: effort},
			want: modelrows.Row{Models: []string{"opus"}, Effort: effort},
		})
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := modelrows.Normalize(tt.channel, tt.role, tt.in)
			if !tt.wantErr {
				require.NoError(t, err)
				assert.Equal(t, tt.want, got)

				return
			}

			var rowErr *modelrows.RowError

			require.ErrorAs(t, err, &rowErr)
			assert.Equal(t, tt.role, rowErr.Role)
			assert.Equal(t, tt.errEntry, rowErr.Entry)
			assert.NotEmpty(t, rowErr.Reason)
		})
	}
}

func TestNormalize_ErrorNamesRoleAndEntry(t *testing.T) {
	_, err := modelrows.Normalize(claudeCode, modelrows.RoleReviewer, modelrows.Row{Models: []string{"gpt-5"}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "reviewer")
	assert.Contains(t, err.Error(), "gpt-5")

	var rowErr *modelrows.RowError

	require.ErrorAs(t, fmt.Errorf("put rows: %w", err), &rowErr)
	assert.Equal(t, modelrows.RoleReviewer, rowErr.Role)
	assert.Equal(t, "gpt-5", rowErr.Entry)
}

func TestNormalize_UnknownChannelOrRole(t *testing.T) {
	row := modelrows.Row{Models: []string{"opus"}}

	_, err := modelrows.Normalize("openrouter", modelrows.RoleCoder, row)
	require.ErrorIs(t, err, modelrows.ErrUnknownChannel)

	_, err = modelrows.Normalize(claudeCode, "judge", row)
	require.ErrorIs(t, err, modelrows.ErrUnknownRole)
}

func TestNormalize_LeavesInputUntouched(t *testing.T) {
	in := modelrows.Row{Models: []string{" claude-sonnet-5.5 ", "opus"}, Effort: " low "}

	got, err := modelrows.Normalize(claudeCode, modelrows.RoleCoder, in)
	require.NoError(t, err)

	got.Models[1] = "changed"

	assert.Equal(t, []string{" claude-sonnet-5.5 ", "opus"}, in.Models)
}

func TestResolve(t *testing.T) {
	row := func(models ...string) modelrows.Row { return modelrows.Row{Models: models} }

	global := modelrows.Scope{
		endpoint: {
			modelrows.RoleOrchestrator: row("g/orch"),
			modelrows.RoleCoder:        row("g/coder-1", "g/coder-2"),
		},
		claudeCode: {
			modelrows.RoleReviewer: {Models: []string{"sonnet"}, Effort: "high"},
		},
	}
	project := modelrows.Scope{
		endpoint: {
			modelrows.RoleCoder: row("p/coder"),
		},
		claudeCode: {
			modelrows.RoleOrchestrator: {Models: []string{"opus"}, Effort: "max"},
		},
	}

	tests := []struct {
		name    string
		project modelrows.Scope
		global  modelrows.Scope
		channel modelrows.Channel
		want    modelrows.ChannelRows
	}{
		{
			name:    "project row wins per role, global fills the rest, absent role stays absent",
			project: project, global: global, channel: endpoint,
			want: modelrows.ChannelRows{
				modelrows.RoleOrchestrator: row("g/orch"),
				modelrows.RoleCoder:        row("p/coder"),
			},
		},
		{
			name:    "other channel's rows ignored",
			project: project, global: global, channel: claudeCode,
			want: modelrows.ChannelRows{
				modelrows.RoleOrchestrator: {Models: []string{"opus"}, Effort: "max"},
				modelrows.RoleReviewer:     {Models: []string{"sonnet"}, Effort: "high"},
			},
		},
		{
			name: "global only", global: global, channel: endpoint,
			want: modelrows.ChannelRows{
				modelrows.RoleOrchestrator: row("g/orch"),
				modelrows.RoleCoder:        row("g/coder-1", "g/coder-2"),
			},
		},
		{
			name: "project only", project: project, channel: endpoint,
			want: modelrows.ChannelRows{modelrows.RoleCoder: row("p/coder")},
		},
		{
			name:    "a project row with no models falls back to global",
			project: modelrows.Scope{endpoint: {modelrows.RoleCoder: row()}}, global: global, channel: endpoint,
			want: modelrows.ChannelRows{
				modelrows.RoleOrchestrator: row("g/orch"),
				modelrows.RoleCoder:        row("g/coder-1", "g/coder-2"),
			},
		},
		{
			name: "nil scopes", channel: claudeCode,
			want: modelrows.ChannelRows{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := modelrows.Resolve(tt.project, tt.global, tt.channel)
			require.NotNil(t, got)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestResolve_ReturnsACopy(t *testing.T) {
	global := modelrows.Scope{endpoint: {modelrows.RoleCoder: {Models: []string{"g/a", "g/b"}}}}
	project := modelrows.Scope{endpoint: {modelrows.RoleReviewer: {Models: []string{"p/a"}}}}

	got := modelrows.Resolve(project, global, endpoint)
	got[modelrows.RoleCoder].Models[0] = "changed"
	got[modelrows.RoleReviewer].Models[0] = "changed"
	got[modelrows.RoleOrchestrator] = modelrows.Row{Models: []string{"added"}}

	assert.Equal(t, []string{"g/a", "g/b"}, global[endpoint][modelrows.RoleCoder].Models)
	assert.Equal(t, []string{"p/a"}, project[endpoint][modelrows.RoleReviewer].Models)
	assert.NotContains(t, global[endpoint], modelrows.RoleOrchestrator)
	assert.NotContains(t, project[endpoint], modelrows.RoleOrchestrator)
}
