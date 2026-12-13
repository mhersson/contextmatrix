package sqlite

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mhersson/contextmatrix/internal/modelrows"
)

const (
	rowsEndpoint   = modelrows.ChannelEndpoint
	rowsClaudeCode = modelrows.ChannelClaudeCode
)

func modelRow(models ...string) modelrows.Row { return modelrows.Row{Models: models} }

func readModelRows(t *testing.T, s *Store, project string) modelrows.Scope {
	t.Helper()

	scope, _, err := s.ModelRows(t.Context(), project)
	require.NoError(t, err)

	return scope
}

func TestModelRows_EmptyScope(t *testing.T) {
	s := openTestStore(t)

	for _, project := range []string{"", "alpha"} {
		scope, updated, err := s.ModelRows(t.Context(), project)
		require.NoError(t, err)
		require.NotNil(t, scope)
		assert.Empty(t, scope)
		assert.Equal(t, ModelRowsUpdated{}, updated)
	}
}

func TestModelRows_RoundTripKeepsOrderAndEffort(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()

	claudeCode := modelrows.ChannelRows{
		modelrows.RoleOrchestrator: {Models: []string{"opus"}, Effort: "high"},
		modelrows.RoleCoder:        {Models: []string{"sonnet", "claude-opus-5-5", "haiku"}},
	}
	endpoint := modelrows.ChannelRows{
		modelrows.RoleCoder:    modelRow("z/last-alphabetically", "a/first-alphabetically", "m/middle"),
		modelrows.RoleReviewer: modelRow("r/one"),
	}

	before := time.Now().Truncate(time.Second)

	require.NoError(t, s.PutChannelModelRows(ctx, "", rowsClaudeCode, claudeCode, "human:alice"))
	require.NoError(t, s.PutChannelModelRows(ctx, "", rowsEndpoint, endpoint, "human:alice"))

	scope, updated, err := s.ModelRows(ctx, "")
	require.NoError(t, err)
	assert.Equal(t, modelrows.Scope{rowsClaudeCode: claudeCode, rowsEndpoint: endpoint}, scope)
	assert.Equal(t, "human:alice", updated.By)
	assert.False(t, updated.At.Before(before), "updated at %v, before %v", updated.At, before)
	assert.False(t, updated.At.After(time.Now()))
}

func TestPutChannelModelRows_ReplacesOnlyThatChannel(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()

	claudeCode := modelrows.ChannelRows{modelrows.RoleCoder: modelRow("opus", "sonnet")}

	require.NoError(t, s.PutChannelModelRows(ctx, "", rowsClaudeCode, claudeCode, "human:alice"))
	require.NoError(t, s.PutChannelModelRows(ctx, "", rowsEndpoint, modelrows.ChannelRows{
		modelrows.RoleOrchestrator: modelRow("o/one"),
		modelrows.RoleCoder:        modelRow("c/one", "c/two"),
		modelrows.RoleReviewer:     modelRow("r/one"),
	}, "human:alice"))

	// The reviewer is absent and the orchestrator has no models: both rows go.
	require.NoError(t, s.PutChannelModelRows(ctx, "", rowsEndpoint, modelrows.ChannelRows{
		modelrows.RoleOrchestrator: {Models: []string{}},
		modelrows.RoleCoder:        modelRow("c/two", "c/three"),
	}, "human:bob"))

	assert.Equal(t, modelrows.Scope{
		rowsClaudeCode: claudeCode,
		rowsEndpoint:   {modelrows.RoleCoder: modelRow("c/two", "c/three")},
	}, readModelRows(t, s, ""))

	require.NoError(t, s.PutChannelModelRows(ctx, "", rowsEndpoint, nil, "human:bob"))
	assert.Equal(t, modelrows.Scope{rowsClaudeCode: claudeCode}, readModelRows(t, s, ""))
}

func TestPutChannelModelRows_ScopesAreSeparate(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()

	global := modelrows.ChannelRows{modelrows.RoleCoder: modelRow("g/coder")}

	require.NoError(t, s.PutChannelModelRows(ctx, "", rowsEndpoint, global, "human:alice"))
	require.NoError(t, s.PutChannelModelRows(ctx, "alpha", rowsEndpoint,
		modelrows.ChannelRows{modelrows.RoleCoder: modelRow("p/coder")}, "human:alice"))
	require.NoError(t, s.PutChannelModelRows(ctx, "alpha", rowsEndpoint,
		modelrows.ChannelRows{modelrows.RoleReviewer: modelRow("p/reviewer")}, "human:alice"))

	assert.Equal(t, modelrows.Scope{rowsEndpoint: global}, readModelRows(t, s, ""))
	assert.Equal(t, modelrows.Scope{
		rowsEndpoint: {modelrows.RoleReviewer: modelRow("p/reviewer")},
	}, readModelRows(t, s, "alpha"))
}

func TestPutProjectModelRows_ReplacesBothChannelsOfOneProject(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()

	full := modelrows.Scope{
		rowsEndpoint:   {modelrows.RoleCoder: modelRow("e/coder"), modelrows.RoleReviewer: modelRow("e/reviewer")},
		rowsClaudeCode: {modelrows.RoleOrchestrator: {Models: []string{"opus"}, Effort: "max"}},
	}

	require.NoError(t, s.PutProjectModelRows(ctx, "alpha", full, "human:alice"))
	require.NoError(t, s.PutProjectModelRows(ctx, "beta", full, "human:alice"))
	require.NoError(t, s.PutChannelModelRows(ctx, "", rowsClaudeCode, full[rowsClaudeCode], "human:alice"))
	assert.Equal(t, full, readModelRows(t, s, "alpha"))

	replacement := modelrows.Scope{
		rowsEndpoint:   {modelrows.RoleCoder: modelRow("e/new", "e/coder"), modelrows.RoleOrchestrator: {}},
		rowsClaudeCode: {},
	}

	require.NoError(t, s.PutProjectModelRows(ctx, "alpha", replacement, "human:bob"))

	assert.Equal(t, modelrows.Scope{
		rowsEndpoint: {modelrows.RoleCoder: modelRow("e/new", "e/coder")},
	}, readModelRows(t, s, "alpha"))
	assert.Equal(t, full, readModelRows(t, s, "beta"))
	assert.Equal(t, modelrows.Scope{rowsClaudeCode: full[rowsClaudeCode]}, readModelRows(t, s, ""))

	require.NoError(t, s.PutProjectModelRows(ctx, "alpha", nil, "human:bob"))
	assert.Empty(t, readModelRows(t, s, "alpha"))
}

func TestModelRows_EmptyProjectRefused(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()

	global := modelrows.Scope{rowsEndpoint: {modelrows.RoleCoder: modelRow("g/coder")}}
	require.NoError(t, s.PutChannelModelRows(ctx, "", rowsEndpoint, global[rowsEndpoint], "human:alice"))

	require.Error(t, s.PutProjectModelRows(ctx, "", modelrows.Scope{
		rowsEndpoint: {modelrows.RoleReviewer: modelRow("x/other")},
	}, "human:bob"))
	require.Error(t, s.DeleteProjectModelRows(ctx, ""))

	assert.Equal(t, global, readModelRows(t, s, ""))
}

func TestDeleteProjectModelRows(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()

	scope := modelrows.Scope{
		rowsEndpoint:   {modelrows.RoleCoder: modelRow("e/coder")},
		rowsClaudeCode: {modelrows.RoleReviewer: modelRow("sonnet")},
	}

	require.NoError(t, s.PutProjectModelRows(ctx, "alpha", scope, "human:alice"))
	require.NoError(t, s.PutProjectModelRows(ctx, "beta", scope, "human:alice"))
	require.NoError(t, s.PutChannelModelRows(ctx, "", rowsEndpoint, scope[rowsEndpoint], "human:alice"))

	require.NoError(t, s.DeleteProjectModelRows(ctx, "alpha"))
	require.NoError(t, s.DeleteProjectModelRows(ctx, "never-had-rows"))

	assert.Empty(t, readModelRows(t, s, "alpha"))
	assert.Equal(t, scope, readModelRows(t, s, "beta"))
	assert.Equal(t, modelrows.Scope{rowsEndpoint: scope[rowsEndpoint]}, readModelRows(t, s, ""))
}

func TestModelRowProjects(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()

	got, err := s.ModelRowProjects(ctx)
	require.NoError(t, err)
	assert.Empty(t, got)

	rows := modelrows.ChannelRows{modelrows.RoleCoder: modelRow("e/coder"), modelrows.RoleReviewer: modelRow("e/reviewer")}

	require.NoError(t, s.PutChannelModelRows(ctx, "", rowsEndpoint, rows, "human:alice"))
	require.NoError(t, s.PutChannelModelRows(ctx, "gamma", rowsEndpoint, rows, "human:alice"))
	require.NoError(t, s.PutChannelModelRows(ctx, "alpha", rowsEndpoint, rows, "human:alice"))
	require.NoError(t, s.PutChannelModelRows(ctx, "alpha", rowsClaudeCode,
		modelrows.ChannelRows{modelrows.RoleCoder: modelRow("opus")}, "human:alice"))
	require.NoError(t, s.PutChannelModelRows(ctx, "beta", rowsEndpoint, rows, "human:alice"))

	got, err = s.ModelRowProjects(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"alpha", "beta", "gamma"}, got)

	require.NoError(t, s.DeleteProjectModelRows(ctx, "beta"))

	got, err = s.ModelRowProjects(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"alpha", "gamma"}, got)
}

func TestModelRows_UpdatedIsTheLatestRow(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()

	rows := modelrows.ChannelRows{modelrows.RoleCoder: modelRow("x/coder")}

	require.NoError(t, s.PutChannelModelRows(ctx, "alpha", rowsEndpoint, rows, "human:alice"))

	_, err := s.db.ExecContext(ctx, `UPDATE model_rows SET updated_at = 1000 WHERE project = 'alpha'`)
	require.NoError(t, err)

	require.NoError(t, s.PutChannelModelRows(ctx, "alpha", rowsClaudeCode,
		modelrows.ChannelRows{modelrows.RoleCoder: modelRow("opus")}, "human:bob"))
	require.NoError(t, s.PutChannelModelRows(ctx, "", rowsEndpoint, rows, "human:carol"))

	_, updated, err := s.ModelRows(ctx, "alpha")
	require.NoError(t, err)
	assert.Equal(t, "human:bob", updated.By)
	assert.Greater(t, updated.At.Unix(), int64(1000))

	_, err = s.db.ExecContext(ctx,
		`UPDATE model_rows SET updated_at = 500 WHERE project = 'alpha' AND channel = 'claude_code'`)
	require.NoError(t, err)

	_, updated, err = s.ModelRows(ctx, "alpha")
	require.NoError(t, err)
	assert.Equal(t, ModelRowsUpdated{At: time.Unix(1000, 0).UTC(), By: "human:alice"}, updated)
}

func TestModelRows_CorruptModelsIsAnError(t *testing.T) {
	for _, models := range []string{"not json", "null", "[]", `"opus"`} {
		t.Run(models, func(t *testing.T) {
			s := openTestStore(t)
			ctx := t.Context()

			_, err := s.db.ExecContext(ctx,
				`INSERT INTO model_rows (project, channel, role, models, updated_at) VALUES ('', 'endpoint', 'coder', ?, 1)`,
				models)
			require.NoError(t, err)

			_, _, err = s.ModelRows(ctx, "")
			require.Error(t, err)
		})
	}
}

// The lenient read keeps the rows that decode and names each that does not,
// in both scopes, for bad JSON and for an empty list.
func TestReadableModelRows_SetsAsideUnreadableRows(t *testing.T) {
	for _, project := range []string{"", "alpha"} {
		for _, models := range []string{"not json", "[]"} {
			t.Run(project+" "+models, func(t *testing.T) {
				s := openTestStore(t)
				ctx := t.Context()

				good := modelrows.ChannelRows{
					modelrows.RoleOrchestrator: modelRow("o/one"),
					modelrows.RoleReviewer:     modelRow("r/one", "r/two"),
				}
				require.NoError(t, s.PutChannelModelRows(ctx, project, rowsEndpoint, good, "human:alice"))
				require.NoError(t, s.PutChannelModelRows(ctx, "other", rowsEndpoint,
					modelrows.ChannelRows{modelrows.RoleCoder: modelRow("x/other")}, "human:alice"))

				_, err := s.db.ExecContext(ctx,
					`INSERT INTO model_rows (project, channel, role, models, updated_at) VALUES (?, 'endpoint', 'coder', ?, 1)`,
					project, models)
				require.NoError(t, err)

				scope, unreadable, err := s.ReadableModelRows(ctx, project)
				require.NoError(t, err)
				assert.Equal(t, modelrows.Scope{rowsEndpoint: good}, scope)
				require.Len(t, unreadable, 1)
				assert.Equal(t, rowsEndpoint, unreadable[0].Channel)
				assert.Equal(t, modelrows.RoleCoder, unreadable[0].Role)
				require.Error(t, unreadable[0].Err)

				_, _, err = s.ModelRows(ctx, project)
				require.Error(t, err, "the strict read still fails the scope")

				other, unreadable, err := s.ReadableModelRows(ctx, "other")
				require.NoError(t, err)
				assert.Empty(t, unreadable, "another scope's bad row is not this scope's")
				assert.Equal(t, modelrows.Scope{rowsEndpoint: {modelrows.RoleCoder: modelRow("x/other")}}, other)
			})
		}
	}
}

func TestReadableModelRows_EmptyScope(t *testing.T) {
	s := openTestStore(t)

	scope, unreadable, err := s.ReadableModelRows(t.Context(), "alpha")
	require.NoError(t, err)
	require.NotNil(t, scope)
	assert.Empty(t, scope)
	assert.Empty(t, unreadable)
}

func TestReadableModelRows_QueryFailureFails(t *testing.T) {
	s := openTestStore(t)
	require.NoError(t, s.Close())

	_, _, err := s.ReadableModelRows(t.Context(), "alpha")
	require.Error(t, err)
}

// A put whose insert fails leaves every old row in place: the delete and the
// inserts run in one transaction.
func TestModelRows_PutsAreAtomic(t *testing.T) {
	old := modelrows.ChannelRows{modelrows.RoleCoder: modelRow("old/coder")}
	replacement := modelrows.ChannelRows{
		modelrows.RoleCoder:    modelRow("new/coder"),
		modelrows.RoleReviewer: modelRow("new/reviewer"),
	}

	tests := []struct {
		name    string
		project string
		put     func(t *testing.T, s *Store) error
	}{
		{
			name: "channel put",
			put: func(t *testing.T, s *Store) error {
				t.Helper()

				return s.PutChannelModelRows(t.Context(), "", rowsEndpoint, replacement, "human:bob")
			},
		},
		{
			name:    "project put",
			project: "alpha",
			put: func(t *testing.T, s *Store) error {
				t.Helper()

				return s.PutProjectModelRows(t.Context(), "alpha", modelrows.Scope{rowsEndpoint: replacement}, "human:bob")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := openTestStore(t)
			ctx := t.Context()

			require.NoError(t, s.PutChannelModelRows(ctx, tt.project, rowsEndpoint, old, "human:alice"))
			require.NoError(t, s.PutChannelModelRows(ctx, tt.project, rowsClaudeCode,
				modelrows.ChannelRows{modelrows.RoleCoder: modelRow("opus")}, "human:alice"))

			before := readModelRows(t, s, tt.project)

			_, err := s.db.ExecContext(ctx, `CREATE TRIGGER forced_failure BEFORE INSERT ON model_rows
				WHEN NEW.role = 'reviewer' BEGIN SELECT RAISE(ABORT, 'forced'); END`)
			require.NoError(t, err)

			require.Error(t, tt.put(t, s))
			assert.Equal(t, before, readModelRows(t, s, tt.project))
		})
	}
}
