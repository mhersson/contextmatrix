package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/mhersson/contextmatrix/internal/modelrows"
)

// errGlobalModelRows refuses a project-scoped write or delete with an empty
// project, which names the global rows.
var errGlobalModelRows = errors.New("empty project names the global model rows")

// ModelRowsUpdated is when and by whom a scope's most recently written row was
// written; zero when the scope has no rows.
type ModelRowsUpdated struct {
	At time.Time
	By string
}

// ModelRows returns every row of one scope ("" is global) by channel and role.
// A scope with no rows is an empty, non-nil Scope.
func (s *Store) ModelRows(ctx context.Context, project string) (modelrows.Scope, ModelRowsUpdated, error) {
	// Ordered so the last row scanned is the latest write; rowid breaks a tie
	// within one second in favour of the later insert.
	rows, err := s.db.QueryContext(ctx,
		`SELECT channel, role, models, effort, updated_at, updated_by FROM model_rows
		 WHERE project = ? ORDER BY updated_at, rowid`, project)
	if err != nil {
		return nil, ModelRowsUpdated{}, fmt.Errorf("read model rows %q: %w", project, err)
	}

	defer rows.Close()

	scope := modelrows.Scope{}

	var updated ModelRowsUpdated

	for rows.Next() {
		var (
			channel, role, models, effort, by string
			at                                int64
		)

		if err := rows.Scan(&channel, &role, &models, &effort, &at, &by); err != nil {
			return nil, ModelRowsUpdated{}, fmt.Errorf("scan model row: %w", err)
		}

		var row modelrows.Row
		if err := json.Unmarshal([]byte(models), &row.Models); err != nil {
			return nil, ModelRowsUpdated{}, fmt.Errorf("decode model row %q %s/%s: %w", project, channel, role, err)
		}

		// The puts never write an empty row, so one here is corruption.
		if len(row.Models) == 0 {
			return nil, ModelRowsUpdated{}, fmt.Errorf("decode model row %q %s/%s: no models", project, channel, role)
		}

		row.Effort = effort

		c := modelrows.Channel(channel)
		if scope[c] == nil {
			scope[c] = modelrows.ChannelRows{}
		}

		scope[c][modelrows.Role(role)] = row
		updated = ModelRowsUpdated{At: time.Unix(at, 0).UTC(), By: by}
	}

	if err := rows.Err(); err != nil {
		return nil, ModelRowsUpdated{}, fmt.Errorf("read model rows %q: %w", project, err)
	}

	return scope, updated, nil
}

// PutChannelModelRows replaces one scope's rows on one channel in a single
// transaction. A role absent from rows, or with no models, has no row after.
// The caller validates the rows.
func (s *Store) PutChannelModelRows(ctx context.Context, project string, channel modelrows.Channel,
	rows modelrows.ChannelRows, by string,
) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("put model rows: begin: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck

	if _, err := tx.ExecContext(ctx,
		`DELETE FROM model_rows WHERE project = ? AND channel = ?`, project, string(channel)); err != nil {
		return fmt.Errorf("put model rows %q %s: clear: %w", project, channel, err)
	}

	if err := insertModelRows(ctx, tx, project, channel, rows, by, time.Now().Unix()); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("put model rows: commit: %w", err)
	}

	return nil
}

// PutProjectModelRows replaces every row of one project, on both channels, in
// a single transaction. The caller validates the rows.
func (s *Store) PutProjectModelRows(ctx context.Context, project string, scope modelrows.Scope, by string) error {
	if project == "" {
		return fmt.Errorf("put project model rows: %w", errGlobalModelRows)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("put project model rows: begin: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck

	if _, err := tx.ExecContext(ctx, `DELETE FROM model_rows WHERE project = ?`, project); err != nil {
		return fmt.Errorf("put project model rows %q: clear: %w", project, err)
	}

	now := time.Now().Unix()

	for _, channel := range slices.Sorted(maps.Keys(scope)) {
		if err := insertModelRows(ctx, tx, project, channel, scope[channel], by, now); err != nil {
			return err
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("put project model rows: commit: %w", err)
	}

	return nil
}

// DeleteProjectModelRows drops every row of one project.
func (s *Store) DeleteProjectModelRows(ctx context.Context, project string) error {
	if project == "" {
		return fmt.Errorf("delete project model rows: %w", errGlobalModelRows)
	}

	if _, err := s.db.ExecContext(ctx, `DELETE FROM model_rows WHERE project = ?`, project); err != nil {
		return fmt.Errorf("delete project model rows %q: %w", project, err)
	}

	return nil
}

// ModelRowProjects returns the projects that hold rows, sorted, without the
// global scope.
func (s *Store) ModelRowProjects(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT DISTINCT project FROM model_rows WHERE project != '' ORDER BY project`)
	if err != nil {
		return nil, fmt.Errorf("list model row projects: %w", err)
	}

	defer rows.Close()

	var projects []string

	for rows.Next() {
		var project string
		if err := rows.Scan(&project); err != nil {
			return nil, fmt.Errorf("scan model row project: %w", err)
		}

		projects = append(projects, project)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list model row projects: %w", err)
	}

	return projects, nil
}

func insertModelRows(ctx context.Context, tx *sql.Tx, project string, channel modelrows.Channel,
	rows modelrows.ChannelRows, by string, now int64,
) error {
	for _, role := range slices.Sorted(maps.Keys(rows)) {
		row := rows[role]
		if len(row.Models) == 0 {
			continue
		}

		models, err := json.Marshal(row.Models)
		if err != nil {
			return fmt.Errorf("encode model row %q %s/%s: %w", project, channel, role, err)
		}

		if _, err := tx.ExecContext(ctx,
			`INSERT INTO model_rows (project, channel, role, models, effort, updated_at, updated_by)
			 VALUES (?, ?, ?, ?, ?, ?, ?)`,
			project, string(channel), string(role), string(models), row.Effort, now, by); err != nil {
			return fmt.Errorf("put model row %q %s/%s: %w", project, channel, role, err)
		}
	}

	return nil
}
