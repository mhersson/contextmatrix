package boardmerge

import (
	"testing"

	"github.com/mhersson/contextmatrix/internal/board"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func projCfg() *board.ProjectConfig {
	return &board.ProjectConfig{
		Name: "alpha", Prefix: "ALPHA", NextID: 5,
		States:     []string{"todo", "in_progress", "done", "stalled", "not_planned"},
		Types:      []string{"task"},
		Priorities: []string{"low", "medium", "high"},
		Transitions: map[string][]string{
			"todo": {"in_progress"}, "in_progress": {"done"},
			"stalled": {"todo"}, "not_planned": {"todo"},
		},
	}
}

func serializeProj(t *testing.T, cfg *board.ProjectConfig) []byte {
	t.Helper()

	b, err := board.SerializeProjectConfig(cfg)
	require.NoError(t, err)

	return b
}

func TestResolveProject(t *testing.T) {
	base := projCfg()
	ours := projCfg()
	ours.NextID = 7
	ours.States = []string{"todo", "in_progress", "qa", "done", "stalled", "not_planned"}
	ours.Transitions["in_progress"] = []string{"qa", "done"}
	ours.Prefix = "ALPHA"
	theirs := projCfg()
	theirs.NextID = 6
	theirs.Types = []string{"task", "bug"}
	theirs.Repo = "https://github.com/x/y"
	theirs.States = []string{"todo", "done", "stalled", "not_planned"} // removed in_progress
	delete(theirs.Transitions, "todo")                                 // dangling target once in_progress is gone

	out, err := Resolve(Input{
		Path: "alpha/.board.yaml", Base: serializeProj(t, base),
		Ours: serializeProj(t, ours), Theirs: serializeProj(t, theirs),
	}, testCtx())
	require.NoError(t, err)

	got, err := board.ParseProjectConfig(out.Content)
	require.NoError(t, err)
	assert.Equal(t, 7, got.NextID)
	assert.ElementsMatch(t, []string{"todo", "in_progress", "qa", "done", "stalled", "not_planned"}, got.States)
	assert.ElementsMatch(t, []string{"task", "bug"}, got.Types)
	assert.ElementsMatch(t, []string{"qa", "done"}, got.Transitions["in_progress"])
	assert.Equal(t, "https://github.com/x/y", got.Repo)
	assert.Empty(t, out.Resolutions)
}

func TestResolveProject_ImmutableAndDelete(t *testing.T) {
	base, ours, theirs := projCfg(), projCfg(), projCfg()
	ours.Prefix = "BETA"
	out, err := Resolve(Input{
		Path: "alpha/.board.yaml", Base: serializeProj(t, base),
		Ours: serializeProj(t, ours), Theirs: serializeProj(t, theirs),
	}, testCtx())
	require.NoError(t, err)

	got, err := board.ParseProjectConfig(out.Content)
	require.NoError(t, err)
	assert.Equal(t, "ALPHA", got.Prefix)
	assert.Equal(t, RuleProjectImmutable, out.Resolutions[0].Rule)

	out, err = Resolve(Input{
		Path: "alpha/.board.yaml", Base: serializeProj(t, base),
		Ours: nil, Theirs: serializeProj(t, theirs),
	}, testCtx())
	require.NoError(t, err)
	assert.True(t, out.Deleted)
}

func TestResolveProject_ScalarAndDeepConflictsKeepRemote(t *testing.T) {
	base := projCfg()
	ours := projCfg()
	ours.Repo = "https://github.com/local/fork"
	ours.RemoteExecution = &board.RemoteExecutionConfig{WorkerImage: "local-image"}
	ours.CardDefaults = &board.CardDefaults{Autonomous: true}
	theirs := projCfg()
	theirs.Repo = "https://github.com/remote/canonical"
	theirs.RemoteExecution = &board.RemoteExecutionConfig{WorkerImage: "remote-image"}
	theirs.CardDefaults = &board.CardDefaults{MobParticipants: 3, MobPhases: []string{"review"}}

	out, err := Resolve(Input{
		Path: "alpha/.board.yaml", Base: serializeProj(t, base),
		Ours: serializeProj(t, ours), Theirs: serializeProj(t, theirs),
	}, testCtx())
	require.NoError(t, err)

	got, err := board.ParseProjectConfig(out.Content)
	require.NoError(t, err)
	assert.Equal(t, "https://github.com/remote/canonical", got.Repo)
	assert.Equal(t, "remote-image", got.RemoteExecution.WorkerImage)
	require.NotNil(t, got.CardDefaults)
	assert.False(t, got.CardDefaults.Autonomous)
	assert.Equal(t, 3, got.CardDefaults.MobParticipants)

	rules := make([]string, len(out.Resolutions))
	for i, r := range out.Resolutions {
		rules[i] = r.Rule
	}

	assert.ElementsMatch(t, []string{RuleLaterUpdated, RuleLaterUpdated, RuleLaterUpdated}, rules)
}

func TestResolveProject_CardDefaultsLocalOnlyChangeKept(t *testing.T) {
	base := projCfg()
	ours := projCfg()
	ours.CardDefaults = &board.CardDefaults{Autonomous: true, CreatePR: new(false)}
	theirs := projCfg()
	theirs.NextID = base.NextID + 1

	out, err := Resolve(Input{
		Path: "alpha/.board.yaml", Base: serializeProj(t, base),
		Ours: serializeProj(t, ours), Theirs: serializeProj(t, theirs),
	}, testCtx())
	require.NoError(t, err)

	got, err := board.ParseProjectConfig(out.Content)
	require.NoError(t, err)
	require.NotNil(t, got.CardDefaults)
	assert.True(t, got.CardDefaults.Autonomous)
	require.NotNil(t, got.CardDefaults.CreatePR)
	assert.False(t, *got.CardDefaults.CreatePR)
	assert.Equal(t, theirs.NextID, got.NextID)
	assert.Empty(t, out.Resolutions)
}

// TestResolveProject_DropsFavoritesAndMaxCapability: this instance's write
// already dropped favorites; an older peer still edits favorites and writes
// card_defaults.max_capability. The merge keeps the peer's real changes and
// carries neither key.
func TestResolveProject_DropsFavoritesAndMaxCapability(t *testing.T) {
	base := append(serializeProj(t, projCfg()), "favorites:\n  simple: [vendor/model-a]\n"...)
	ours := projCfg()
	ours.NextID = 6
	theirs := projCfg()
	theirs.Types = []string{"task", "bug"}
	theirsData := append(serializeProj(t, theirs),
		"card_defaults:\n  autonomous: true\n  max_capability: true\nfavorites:\n  simple: [vendor/model-b]\n"...)

	out, err := Resolve(Input{
		Path: "alpha/.board.yaml", Base: base,
		Ours: serializeProj(t, ours), Theirs: theirsData,
	}, testCtx())
	require.NoError(t, err)

	got, err := board.ParseProjectConfig(out.Content)
	require.NoError(t, err)
	assert.Equal(t, 6, got.NextID)
	assert.ElementsMatch(t, []string{"task", "bug"}, got.Types)
	require.NotNil(t, got.CardDefaults)
	assert.True(t, got.CardDefaults.Autonomous)

	var stored map[string]any
	require.NoError(t, yaml.Unmarshal(out.Content, &stored))
	assert.NotContains(t, stored, "favorites")

	defaults, ok := stored["card_defaults"].(map[string]any)
	require.True(t, ok)
	assert.NotContains(t, defaults, "max_capability")
}

// TestResolveProject_POCOneSidedChangeKept pins that a one-sided poc change
// survives a routine remote next_id bump, so a merge can neither drop a local
// switch-on nor resurrect a flag switched off locally.
func TestResolveProject_POCOneSidedChangeKept(t *testing.T) {
	tests := []struct {
		name                       string
		base, ours, theirs, wanted bool
	}{
		{"local switch-on kept", false, true, false, true},
		{"local switch-off kept", true, false, true, false},
		{"remote switch-off taken", true, true, false, false},
		{"remote switch-on taken", false, false, true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			base := projCfg()
			base.POC = tt.base
			ours := projCfg()
			ours.POC = tt.ours
			theirs := projCfg()
			theirs.POC = tt.theirs
			theirs.NextID = base.NextID + 1

			out, err := Resolve(Input{
				Path: "alpha/.board.yaml", Base: serializeProj(t, base),
				Ours: serializeProj(t, ours), Theirs: serializeProj(t, theirs),
			}, testCtx())
			require.NoError(t, err)

			got, err := board.ParseProjectConfig(out.Content)
			require.NoError(t, err)
			assert.Equal(t, tt.wanted, got.POC)
			assert.Empty(t, out.Resolutions)
		})
	}
}

func TestResolveProject_KnowledgeOneSidedChangeKept(t *testing.T) {
	tests := []struct {
		name                       string
		base, ours, theirs, wanted string
	}{
		{"local set kept", "", "intent", "", "intent"},
		{"local clear kept", "intent", "", "intent", ""},
		{"remote change taken", "intent", "intent", "other", "other"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			base, ours, theirs := projCfg(), projCfg(), projCfg()
			base.KnowledgeProvider, base.KnowledgeScope = tt.base, tt.base
			ours.KnowledgeProvider, ours.KnowledgeScope = tt.ours, tt.ours
			theirs.KnowledgeProvider, theirs.KnowledgeScope = tt.theirs, tt.theirs
			theirs.NextID = base.NextID + 1

			out, err := Resolve(Input{
				Path: "alpha/.board.yaml", Base: serializeProj(t, base),
				Ours: serializeProj(t, ours), Theirs: serializeProj(t, theirs),
			}, testCtx())
			require.NoError(t, err)

			got, err := board.ParseProjectConfig(out.Content)
			require.NoError(t, err)
			assert.Equal(t, tt.wanted, got.KnowledgeProvider)
			assert.Equal(t, tt.wanted, got.KnowledgeScope)
			assert.Empty(t, out.Resolutions)
		})
	}
}

func TestResolveProject_Unparseable(t *testing.T) {
	theirs := projCfg()
	valid := serializeProj(t, theirs)
	garbage := []byte("not: [valid")

	tests := []struct {
		name        string
		ours        []byte
		theirs      []byte
		wantContent []byte
	}{
		{"ours unparseable takes theirs", garbage, valid, valid},
		{"theirs unparseable takes ours", valid, garbage, valid},
		{"neither parses takes theirs", garbage, garbage, garbage},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := Resolve(Input{Path: "alpha/.board.yaml", Ours: tt.ours, Theirs: tt.theirs}, testCtx())
			require.NoError(t, err)
			assert.Equal(t, tt.wantContent, out.Content)
			require.Len(t, out.Resolutions, 1)
			assert.Equal(t, RuleUnparseable, out.Resolutions[0].Rule)
		})
	}
}
