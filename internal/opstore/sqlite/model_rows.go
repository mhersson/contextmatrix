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
// A scope with no rows is an empty, non-nil Scope. One row that does not
// decode fails the whole read.
func (s *Store) ModelRows(ctx context.Context, project string) (modelrows.Scope, ModelRowsUpdated, error) {
	scope, updated, unreadable, err := s.scanModelRows(ctx, project)
	if err != nil {
		return nil, ModelRowsUpdated{}, err
	}

	if len(unreadable) > 0 {
		u := unreadable[0]

		return nil, ModelRowsUpdated{}, fmt.Errorf("decode model row %q %s/%s: %w", project, u.Channel, u.Role, u.Err)
	}

	return scope, updated, nil
}

// UnreadableModelRow is a stored row that does not decode: its models are not
// a JSON list of strings, or the list is empty.
type UnreadableModelRow struct {
	Channel modelrows.Channel
	Role    modelrows.Role
	Err     error
}

// ReadableModelRows is ModelRows for a reader that must not fail on one bad
// row: it returns the scope's rows that decode, and each row that does not.
// A failed query still fails the read.
func (s *Store) ReadableModelRows(ctx context.Context, project string) (modelrows.Scope, []UnreadableModelRow, error) {
	scope, _, unreadable, err := s.scanModelRows(ctx, project)
	if err != nil {
		return nil, nil, err
	}

	return scope, unreadable, nil
}

// errEmptyModelRow marks a stored row with no models. The puts never write
// one, so one is corruption.
var errEmptyModelRow = errors.New("no models")

// scanModelRows reads one scope, setting aside each row that does not decode.
// updated covers the rows that decode.
func (s *Store) scanModelRows(ctx context.Context, project string) (modelrows.Scope, ModelRowsUpdated, []UnreadableModelRow, error) {
	// Ordered so the last row scanned is the latest write; rowid breaks a tie
	// within one second in favour of the later insert.
	rows, err := s.db.QueryContext(ctx,
		`SELECT channel, role, models, effort, updated_at, updated_by FROM model_rows
		 WHERE project = ? ORDER BY updated_at, rowid`, project)
	if err != nil {
		return nil, ModelRowsUpdated{}, nil, fmt.Errorf("read model rows %q: %w", project, err)
	}

	defer rows.Close()

	scope := modelrows.Scope{}

	var (
		updated    ModelRowsUpdated
		unreadable []UnreadableModelRow
	)

	for rows.Next() {
		var (
			channel, role, models, effort, by string
			at                                int64
		)

		if err := rows.Scan(&channel, &role, &models, &effort, &at, &by); err != nil {
			return nil, ModelRowsUpdated{}, nil, fmt.Errorf("scan model row: %w", err)
		}

		c, r := modelrows.Channel(channel), modelrows.Role(role)

		row := modelrows.Row{Effort: effort}
		if err := json.Unmarshal([]byte(models), &row.Models); err != nil {
			unreadable = append(unreadable, UnreadableModelRow{Channel: c, Role: r, Err: err})

			continue
		}

		if len(row.Models) == 0 {
			unreadable = append(unreadable, UnreadableModelRow{Channel: c, Role: r, Err: errEmptyModelRow})

			continue
		}

		if scope[c] == nil {
			scope[c] = modelrows.ChannelRows{}
		}

		scope[c][r] = row
		updated = ModelRowsUpdated{At: time.Unix(at, 0).UTC(), By: by}
	}

	if err := rows.Err(); err != nil {
		return nil, ModelRowsUpdated{}, nil, fmt.Errorf("read model rows %q: %w", project, err)
	}

	return scope, updated, unreadable, nil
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
