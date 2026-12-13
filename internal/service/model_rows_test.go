package service

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mhersson/contextmatrix/internal/board"
	"github.com/mhersson/contextmatrix/internal/events"
	"github.com/mhersson/contextmatrix/internal/storage"
)

// recordingRowCleaner records every project whose model rows were dropped.
type recordingRowCleaner struct {
	mu       sync.Mutex
	err      error
	projects []string
}

func (c *recordingRowCleaner) DeleteProjectModelRows(_ context.Context, project string) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.projects = append(c.projects, project)

	return c.err
}

func (c *recordingRowCleaner) deleted() []string {
	c.mu.Lock()
	defer c.mu.Unlock()

	return slices.Clone(c.projects)
}

// fakeRowStore is an in-memory op store holding model rows per project.
type fakeRowStore struct {
	mu        sync.Mutex
	rows      map[string]bool
	listErr   error
	deleteErr map[string]error
	lists     int
	deleted   []string
	onList    func() // runs inside ModelRowProjects, before the rows are read
}

func newFakeRowStore(projects ...string) *fakeRowStore {
	f := &fakeRowStore{rows: map[string]bool{}, deleteErr: map[string]error{}}
	for _, p := range projects {
		f.rows[p] = true
	}

	return f
}

func (f *fakeRowStore) ModelRowProjects(context.Context) ([]string, error) {
	f.mu.Lock()
	f.lists++
	hook := f.onList
	f.mu.Unlock()

	if hook != nil {
		hook()
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	if f.listErr != nil {
		return nil, f.listErr
	}

	return slices.Sorted(maps.Keys(f.rows)), nil
}

func (f *fakeRowStore) DeleteProjectModelRows(_ context.Context, project string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if err := f.deleteErr[project]; err != nil {
		return err
	}

	delete(f.rows, project)
	f.deleted = append(f.deleted, project)

	return nil
}

func (f *fakeRowStore) add(project string) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.rows[project] = true
}

func (f *fakeRowStore) remaining() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Sorted(maps.Keys(f.rows))
}

func (f *fakeRowStore) listCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.lists
}

// fakeProjectLister serves fixed project listings.
type fakeProjectLister struct {
	projects  []string
	dirs      []string
	listErr   error
	dirsErr   error
	afterDirs func() // runs once the directory listing is taken
}

func (f *fakeProjectLister) ListProjects(context.Context) ([]board.ProjectConfig, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}

	out := make([]board.ProjectConfig, 0, len(f.projects))
	for _, p := range f.projects {
		out = append(out, board.ProjectConfig{Name: p})
	}

	return out, nil
}

func (f *fakeProjectLister) ProjectDirNames(context.Context) ([]string, error) {
	if f.dirsErr != nil {
		return nil, f.dirsErr
	}

	dirs := slices.Clone(f.dirs)

	if f.afterDirs != nil {
		f.afterDirs()
	}

	return dirs, nil
}

func writeTestProject(t *testing.T, boardsDir, name, prefix string) {
	t.Helper()

	cfg := testProject()
	cfg.Name, cfg.Prefix = name, prefix
	require.NoError(t, board.SaveProjectConfig(filepath.Join(boardsDir, name), cfg))
}

func TestSweepModelRows_DropsOnlyRowsWithoutAProject(t *testing.T) {
	ctx := context.Background()
	one, two := t.TempDir(), t.TempDir()

	writeTestProject(t, one, "listed", "LIST")
	writeTestProject(t, one, "dup", "DUP")
	writeTestProject(t, two, "dup", "DUP") // a hidden copy behind repo one

	broken := filepath.Join(one, "broken")
	require.NoError(t, os.MkdirAll(broken, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(broken, ".board.yaml"), []byte("invalid: [yaml"), 0o644))

	sOne, err := storage.NewFilesystemStore(one)
	require.NoError(t, err)

	sTwo, err := storage.NewFilesystemStore(two)
	require.NoError(t, err)

	composite, err := storage.NewComposite(
		storage.NamedStore{Name: "one", Store: sOne},
		storage.NamedStore{Name: "two", Store: sTwo},
	)
	require.NoError(t, err)
	require.Len(t, composite.Hidden(), 1)

	rows := newFakeRowStore("listed", "dup", "broken", "orphan")

	require.NoError(t, sweepModelRows(ctx, composite, rows))

	assert.Equal(t, []string{"orphan"}, rows.deleted)
	assert.Equal(t, []string{"broken", "dup", "listed"}, rows.remaining())
}

func TestSweepModelRows_SkipsTheRunWhenAListingFails(t *testing.T) {
	boom := errors.New("listing failed")

	tests := []struct {
		name    string
		rowsErr error
		lister  *fakeProjectLister
	}{
		{"model row projects", boom, &fakeProjectLister{}},
		{"loaded projects", nil, &fakeProjectLister{listErr: boom}},
		{"project directories", nil, &fakeProjectLister{dirsErr: boom}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rows := newFakeRowStore("orphan")
			rows.listErr = tt.rowsErr

			err := sweepModelRows(context.Background(), tt.lister, rows)
			require.ErrorIs(t, err, boom)
			assert.Empty(t, rows.deleted)
			assert.Equal(t, []string{"orphan"}, rows.remaining())
		})
	}
}

func TestSweepModelRows_KeepsRowsSavedForAProjectCreatedDuringTheSweep(t *testing.T) {
	rows := newFakeRowStore("orphan")
	lister := &fakeProjectLister{dirs: []string{"kept"}}
	lister.afterDirs = func() {
		lister.projects = append(lister.projects, "fresh")

		rows.add("fresh")
	}

	require.NoError(t, sweepModelRows(context.Background(), lister, rows))
	assert.Equal(t, []string{"fresh"}, rows.remaining())
}

func TestSweepModelRows_OneFailedDeleteDoesNotStopTheOthers(t *testing.T) {
	boom := errors.New("delete failed")
	rows := newFakeRowStore("first", "second")
	rows.deleteErr["first"] = boom

	err := sweepModelRows(context.Background(), &fakeProjectLister{projects: []string{"kept"}}, rows)
	require.ErrorIs(t, err, boom)
	assert.Equal(t, []string{"second"}, rows.deleted)
}

func TestSweepModelRows_DeletesNothingWhenNoProjectIsListed(t *testing.T) {
	rows := newFakeRowStore("alpha", "beta")

	require.NoError(t, sweepModelRows(context.Background(), &fakeProjectLister{}, rows))
	assert.Empty(t, rows.deleted)
	assert.Equal(t, []string{"alpha", "beta"}, rows.remaining())
}

func TestStartModelRowSweeper_SweepsAtStartupAndAfterEachSync(t *testing.T) {
	bus := events.NewBus()
	rows := newFakeRowStore("orphan")

	var subscribedAtStartup atomic.Int64

	rows.onList = func() {
		if rows.listCount() == 1 {
			subscribedAtStartup.Store(int64(bus.SubscriberCount()))
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	StartModelRowSweeper(ctx, bus, &fakeProjectLister{projects: []string{"kept"}}, rows)

	require.Eventually(t, func() bool { return len(rows.remaining()) == 0 }, time.Second, 5*time.Millisecond,
		"the startup sweep drops the orphan")
	assert.Equal(t, 1, rows.listCount())
	assert.Equal(t, int64(1), subscribedAtStartup.Load(), "subscribed before the startup sweep")

	rows.add("late")
	bus.Publish(events.Event{Type: events.CardUpdated, Project: "p"})
	bus.Publish(events.Event{Type: events.SyncCompleted})

	require.Eventually(t, func() bool { return len(rows.remaining()) == 0 }, time.Second, 5*time.Millisecond,
		"a completed sync sweeps again")

	cancel()
	require.Eventually(t, func() bool { return bus.SubscriberCount() == 0 }, time.Second, 5*time.Millisecond)
	assert.Equal(t, 2, rows.listCount(), "one startup sweep and one per sync, none for other events")

	bus.Publish(events.Event{Type: events.SyncCompleted})
	assert.Never(t, func() bool { return rows.listCount() > 2 }, 50*time.Millisecond, 5*time.Millisecond)
}

func TestStartModelRowSweeper_StartsNothingWithoutItsDependencies(t *testing.T) {
	bus := events.NewBus()
	rows := newFakeRowStore("orphan")

	StartModelRowSweeper(context.Background(), bus, nil, rows)

	assert.Zero(t, bus.SubscriberCount())
	assert.Never(t, func() bool { return rows.listCount() > 0 }, 50*time.Millisecond, 5*time.Millisecond)
}
