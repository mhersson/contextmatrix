package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/mhersson/contextmatrix/internal/board"
	"github.com/mhersson/contextmatrix/internal/ctxlog"
	"github.com/mhersson/contextmatrix/internal/events"
)

// ModelRowSweepStore is the slice of the op store the model-row sweep reads
// and prunes.
type ModelRowSweepStore interface {
	ModelRowCleaner
	ModelRowProjects(ctx context.Context) ([]string, error)
}

// ProjectDirLister lists the loaded projects and every boards directory that
// holds a .board.yaml, parsed or not. Implemented by *storage.Composite.
type ProjectDirLister interface {
	ListProjects(ctx context.Context) ([]board.ProjectConfig, error)
	ProjectDirNames(ctx context.Context) ([]string, error)
}

// StartModelRowSweeper drops the model rows of projects that no longer exist:
// once at startup and again after every completed board sync, until ctx ends.
// It subscribes before the startup sweep, so a sync finishing meanwhile is not
// missed.
func StartModelRowSweeper(ctx context.Context, bus *events.Bus, projects ProjectDirLister, rows ModelRowSweepStore) {
	logger := ctxlog.Logger(ctx)

	if bus == nil || projects == nil || rows == nil {
		logger.Warn("model row sweeper not started: missing dependency",
			"bus_nil", bus == nil, "projects_nil", projects == nil, "rows_nil", rows == nil)

		return
	}

	ch, unsubscribe := bus.Subscribe()

	go func() {
		defer unsubscribe()

		sweep := func() {
			if err := sweepModelRows(ctx, projects, rows); err != nil {
				logger.Warn("model row sweep failed", "error", err)
			}
		}

		sweep()

		for {
			select {
			case <-ctx.Done():
				return

			case e, ok := <-ch:
				if !ok {
					return
				}

				if e.Type == events.SyncCompleted {
					sweep()
				}
			}
		}
	}()
}

// sweepModelRows deletes the rows of every project that is neither loaded nor
// a directory holding a .board.yaml, so a broken config never costs a project
// its rows. When a listing fails, or both come back empty, it deletes nothing.
func sweepModelRows(ctx context.Context, projects ProjectDirLister, rows ModelRowSweepStore) error {
	// Rows are read before the projects, so rows saved for a project created
	// during the sweep are never taken for an orphan's.
	withRows, err := rows.ModelRowProjects(ctx)
	if err != nil {
		return fmt.Errorf("list model row projects: %w", err)
	}

	if len(withRows) == 0 {
		return nil
	}

	loaded, err := projects.ListProjects(ctx)
	if err != nil {
		return fmt.Errorf("list projects: %w", err)
	}

	dirs, err := projects.ProjectDirNames(ctx)
	if err != nil {
		return fmt.Errorf("list project directories: %w", err)
	}

	// A mistyped boards.dir or an unmounted volume lists no projects at all;
	// sweeping then would wipe every project's overrides.
	if len(loaded) == 0 && len(dirs) == 0 {
		ctxlog.Logger(ctx).Warn("model row sweep skipped: no projects found while rows exist",
			"projects_with_rows", len(withRows))

		return nil
	}

	keep := make(map[string]bool, len(loaded)+len(dirs))
	for _, p := range loaded {
		keep[p.Name] = true
	}

	for _, d := range dirs {
		keep[d] = true
	}

	var errs []error

	for _, project := range withRows {
		if keep[project] {
			continue
		}

		if err := rows.DeleteProjectModelRows(ctx, project); err != nil {
			errs = append(errs, err)

			continue
		}

		ctxlog.Logger(ctx).Info("dropped model rows of a project that no longer exists", "project", project)
	}

	return errors.Join(errs...)
}
