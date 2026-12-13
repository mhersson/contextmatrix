package sqlite

import (
	"context"
	"database/sql"
	"fmt"
)

// schemaVersion is the current opstore schema revision. Bump it when an older
// binary cannot run correctly against the new schema: an image older than the
// stamp refuses to start. A column with a default that older binaries never
// name does not bump, and neither does a new table an older binary never
// names, so a rollback still opens the database. Every CREATE is
// IF NOT EXISTS, so an older database grows the new table on open and is
// stamped; a newer database is refused.
const schemaVersion = 6

// ensureSchema creates every operational table if absent. There is no
// migration ledger: columns added to an existing table are grown by
// addColumnIfMissing, and a newer database is refused. One ops.db holds the
// chat schema (sessions, messages, cost archive), the model blacklist, the
// selector tier ladders and price headroom, the model rows, and the Jira
// writeback outbox. A database an older binary wrote may also hold
// model_outcomes, which nothing reads; it is never dropped, so a rollback to
// that binary still finds its rows.
func ensureSchema(ctx context.Context, db *sql.DB) error {
	var current int
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&current); err != nil {
		return fmt.Errorf("opstore: read schema version: %w", err)
	}

	if current > schemaVersion {
		return fmt.Errorf("opstore: db schema v%d is newer than this binary (expects v%d); "+
			"upgrade contextmatrix or delete the ops db to recreate", current, schemaVersion)
	}

	stmts := []string{
		`CREATE TABLE IF NOT EXISTS model_blacklist (
			slug         TEXT PRIMARY KEY,
			reason       TEXT NOT NULL,
			sample_card  TEXT,
			reported_by  TEXT NOT NULL,
			first_seen   INTEGER NOT NULL,
			last_seen    INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS chat_sessions (
			id                        TEXT PRIMARY KEY,
			title                     TEXT NOT NULL,
			project                   TEXT,
			status                    TEXT NOT NULL,
			created_at                INTEGER NOT NULL,
			last_active               INTEGER NOT NULL,
			created_by                TEXT NOT NULL,
			container_id              TEXT,
			workspace                 TEXT,
			model                     TEXT NOT NULL DEFAULT '',
			context_tokens            INTEGER NOT NULL DEFAULT 0,
			context_tokens_updated_at INTEGER,
			rehydration_active        INTEGER NOT NULL DEFAULT 0,
			rehydration_started_at    INTEGER,
			prompt_tokens             INTEGER NOT NULL DEFAULT 0,
			completion_tokens         INTEGER NOT NULL DEFAULT 0,
			cache_read_tokens         INTEGER NOT NULL DEFAULT 0,
			cache_creation_tokens     INTEGER NOT NULL DEFAULT 0,
			estimated_cost_usd        REAL NOT NULL DEFAULT 0,
			kind                      TEXT NOT NULL DEFAULT 'chat',
			mode                      TEXT NOT NULL DEFAULT '',
			cost_cap_usd              REAL NOT NULL DEFAULT 0,
			plain_language            INTEGER NOT NULL DEFAULT 0,
			unattended                INTEGER NOT NULL DEFAULT 0,
			origin_chat               TEXT NOT NULL DEFAULT '',
			origin_seq                INTEGER NOT NULL DEFAULT 0,
			pinned                    INTEGER NOT NULL DEFAULT 0,
			spent_usd                 REAL,
			llm_channel               TEXT NOT NULL DEFAULT 'endpoint',
			waiting_kind              TEXT NOT NULL DEFAULT '',
			waiting_since             INTEGER
		)`,
		`CREATE INDEX IF NOT EXISTS idx_chat_sessions_last_active ON chat_sessions(last_active)`,
		`CREATE INDEX IF NOT EXISTS idx_chat_sessions_status ON chat_sessions(status)`,
		`CREATE TABLE IF NOT EXISTS chat_messages (
			id                INTEGER PRIMARY KEY AUTOINCREMENT,
			session_id        TEXT NOT NULL,
			seq               INTEGER NOT NULL,
			role              TEXT NOT NULL,
			content           TEXT NOT NULL,
			created_at        INTEGER NOT NULL,
			rehydration_phase INTEGER NOT NULL DEFAULT 0,
			kind              TEXT NOT NULL DEFAULT '',
			FOREIGN KEY (session_id) REFERENCES chat_sessions(id) ON DELETE CASCADE
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_chat_messages_session_seq_unique ON chat_messages(session_id, seq)`,
		`CREATE INDEX IF NOT EXISTS idx_chat_messages_phase ON chat_messages(session_id, rehydration_phase)`,
		`CREATE TABLE IF NOT EXISTS chat_cost_archive (
			id                    TEXT PRIMARY KEY,
			project               TEXT,
			model                 TEXT NOT NULL DEFAULT '',
			last_active           INTEGER NOT NULL,
			prompt_tokens         INTEGER NOT NULL DEFAULT 0,
			completion_tokens     INTEGER NOT NULL DEFAULT 0,
			cache_read_tokens     INTEGER NOT NULL DEFAULT 0,
			cache_creation_tokens INTEGER NOT NULL DEFAULT 0,
			estimated_cost_usd    REAL NOT NULL DEFAULT 0,
			deleted_at            INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_chat_cost_archive_last_active ON chat_cost_archive(last_active)`,
		`CREATE TABLE IF NOT EXISTS selector_ladder (
			role       TEXT NOT NULL,
			tier       TEXT NOT NULL,
			bar        REAL NOT NULL,
			updated_at INTEGER NOT NULL,
			PRIMARY KEY (role, tier)
		)`,
		`CREATE TABLE IF NOT EXISTS selector_headroom (
			id         INTEGER PRIMARY KEY CHECK (id = 1),
			headroom   REAL NOT NULL,
			updated_at INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS llm_channel (
			id         INTEGER PRIMARY KEY CHECK (id = 1),
			mode       TEXT NOT NULL,
			updated_at INTEGER NOT NULL,
			updated_by TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS card_run_modes (
			project    TEXT NOT NULL,
			card_id    TEXT NOT NULL,
			mode       TEXT NOT NULL,
			started_at INTEGER NOT NULL,
			ended_at   INTEGER,
			PRIMARY KEY (project, card_id)
		)`,
		`CREATE TABLE IF NOT EXISTS subscription_usage (
			window      TEXT PRIMARY KEY,
			utilization REAL NOT NULL,
			status      TEXT NOT NULL DEFAULT '',
			resets_at   INTEGER NOT NULL,
			seen_at     INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS card_park_resets (
			project     TEXT NOT NULL,
			card_id     TEXT NOT NULL,
			resets_at   INTEGER NOT NULL,
			recorded_at INTEGER NOT NULL,
			PRIMARY KEY (project, card_id)
		)`,
		`CREATE TABLE IF NOT EXISTS jira_writeback (
			project         TEXT NOT NULL,
			card_id         TEXT NOT NULL,
			kind            TEXT NOT NULL CHECK (kind IN ('started','done')),
			issue_key       TEXT NOT NULL,
			state           TEXT NOT NULL CHECK (state IN ('pending','done','skipped','failed')),
			attempts        INTEGER NOT NULL DEFAULT 0,
			next_attempt_at INTEGER NOT NULL,
			last_error      TEXT,
			created_at      INTEGER NOT NULL,
			updated_at      INTEGER NOT NULL,
			PRIMARY KEY (project, card_id, kind)
		)`,
		`CREATE TABLE IF NOT EXISTS sentinel_settings (
			id                      INTEGER PRIMARY KEY CHECK (id = 1),
			enabled                 INTEGER NOT NULL,
			healing                 INTEGER NOT NULL,
			friction                INTEGER NOT NULL,
			ecosystem               INTEGER NOT NULL DEFAULT 0,
			daily_cap_usd           REAL NOT NULL,
			investigate_ceiling_usd REAL NOT NULL,
			headroom                REAL NOT NULL,
			updated_at              INTEGER NOT NULL,
			updated_by              TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_jira_writeback_due ON jira_writeback(state, next_attempt_at)`,
		`CREATE TABLE IF NOT EXISTS sentinel_heals (
			id                       INTEGER PRIMARY KEY AUTOINCREMENT,
			kind                     TEXT NOT NULL,
			project                  TEXT NOT NULL,
			card_id                  TEXT NOT NULL,
			run_started              INTEGER NOT NULL,
			created_at               INTEGER NOT NULL,
			run_id                   TEXT NOT NULL,
			cause                    TEXT NOT NULL,
			response                 TEXT NOT NULL,
			stage                    TEXT NOT NULL,
			reason                   TEXT NOT NULL,
			dispatch_kind            TEXT NOT NULL,
			dispatch_mode            TEXT NOT NULL,
			dispatch_ceiling_usd     REAL NOT NULL,
			dispatch_at              INTEGER,
			dispatch_answered_run_id TEXT NOT NULL,
			dispatch_failure         TEXT NOT NULL,
			investigation            TEXT NOT NULL,
			check_result             TEXT NOT NULL,
			sent_subtasks            TEXT NOT NULL,
			sent_siblings            TEXT NOT NULL,
			change                   TEXT NOT NULL,
			dropped                  TEXT NOT NULL DEFAULT 'null',
			relaunched_at            INTEGER,
			cost_base_usd            REAL NOT NULL,
			source_card              TEXT NOT NULL,
			updated_at               INTEGER NOT NULL,
			version                  INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_sentinel_heals_run
			ON sentinel_heals(project, card_id, run_started) WHERE kind = 'heal'`,
		`CREATE INDEX IF NOT EXISTS idx_sentinel_heals_card ON sentinel_heals(project, card_id)`,
		`CREATE TABLE IF NOT EXISTS sentinel_findings (
			id         INTEGER PRIMARY KEY AUTOINCREMENT,
			heal_id    INTEGER NOT NULL REFERENCES sentinel_heals(id),
			project    TEXT NOT NULL,
			card_id    TEXT NOT NULL,
			kind       TEXT NOT NULL,
			title      TEXT NOT NULL,
			text       TEXT NOT NULL,
			evidence   TEXT NOT NULL,
			created_at INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_sentinel_findings_card ON sentinel_findings(project, card_id)`,
		`CREATE TABLE IF NOT EXISTS sentinel_spend (
			heal_id INTEGER NOT NULL REFERENCES sentinel_heals(id),
			mode    TEXT NOT NULL,
			usd     REAL NOT NULL,
			at      INTEGER NOT NULL,
			run_id  TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_sentinel_spend_heal ON sentinel_spend(heal_id)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_sentinel_spend_run ON sentinel_spend(run_id) WHERE run_id != ''`,
		`CREATE TABLE IF NOT EXISTS playbook_pins (
			owner       TEXT NOT NULL,
			playbook_id TEXT NOT NULL,
			PRIMARY KEY (owner, playbook_id)
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_sentinel_analysis_run
			ON sentinel_heals(project, card_id, run_id) WHERE kind = 'analysis'`,
		`CREATE TABLE IF NOT EXISTS sentinel_standing_prs (
			project   TEXT PRIMARY KEY,
			pr_url    TEXT NOT NULL,
			head_sha  TEXT NOT NULL,
			file      TEXT NOT NULL,
			pushed_at INTEGER NOT NULL,
			pr_state  TEXT NOT NULL DEFAULT '',
			read_at   INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_sentinel_revision_open
			ON sentinel_heals(project) WHERE kind = 'revision' AND stage = 'revise'`,
		`CREATE TABLE IF NOT EXISTS model_rows (
			project    TEXT NOT NULL DEFAULT '',  -- '' = global
			channel    TEXT NOT NULL,
			role       TEXT NOT NULL,
			models     TEXT NOT NULL,             -- JSON array, operator order
			effort     TEXT NOT NULL DEFAULT '',
			updated_at INTEGER NOT NULL,
			updated_by TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (project, channel, role)
		)`,
	}

	for _, s := range stmts {
		if _, err := db.ExecContext(ctx, s); err != nil {
			return fmt.Errorf("opstore schema: %w", err)
		}
	}

	for _, col := range []struct{ name, decl string }{
		{"kind", "TEXT NOT NULL DEFAULT 'chat'"},
		{"mode", "TEXT NOT NULL DEFAULT ''"},
		{"cost_cap_usd", "REAL NOT NULL DEFAULT 0"},
		{"plain_language", "INTEGER NOT NULL DEFAULT 0"},
		{"unattended", "INTEGER NOT NULL DEFAULT 0"},
		{"origin_chat", "TEXT NOT NULL DEFAULT ''"},
		{"origin_seq", "INTEGER NOT NULL DEFAULT 0"},
		{"pinned", "INTEGER NOT NULL DEFAULT 0"},
		{"spent_usd", "REAL"},
		{"llm_channel", "TEXT NOT NULL DEFAULT 'endpoint'"},
		{"subscription_cost_usd", "REAL NOT NULL DEFAULT 0"},
		{"waiting_kind", "TEXT NOT NULL DEFAULT ''"},
		{"waiting_since", "INTEGER"},
		{"has_unpriced", "INTEGER NOT NULL DEFAULT 0"},
	} {
		if err := addColumnIfMissing(ctx, db, "chat_sessions", col.name, col.decl); err != nil {
			return err
		}
	}

	for _, col := range []struct{ name, decl string }{
		{"subscription_cost_usd", "REAL NOT NULL DEFAULT 0"},
		{"has_unpriced", "INTEGER NOT NULL DEFAULT 0"},
	} {
		if err := addColumnIfMissing(ctx, db, "chat_cost_archive", col.name, col.decl); err != nil {
			return err
		}
	}

	for _, col := range []struct{ name, decl string }{
		{"edit_snapshot", "TEXT NOT NULL DEFAULT ''"},
		{"autonomous", "INTEGER NOT NULL DEFAULT 0"},
		{"origin", "TEXT NOT NULL DEFAULT ''"},
		{"attempts", "INTEGER NOT NULL DEFAULT 0"},
		{"run_id", "TEXT NOT NULL DEFAULT ''"},
		{"stop_cause", "TEXT NOT NULL DEFAULT ''"},
		{"stopped_at", "INTEGER"},
		{"human_stop", "INTEGER NOT NULL DEFAULT 0"},
		{"usage_reruns", "INTEGER NOT NULL DEFAULT 0"},
		{"decided", "INTEGER NOT NULL DEFAULT 0"},
		{"analysis_queued", "INTEGER NOT NULL DEFAULT 0"},
	} {
		if err := addColumnIfMissing(ctx, db, "card_run_modes", col.name, col.decl); err != nil {
			return err
		}
	}

	if err := addColumnIfMissing(ctx, db, "sentinel_heals", "dropped", "TEXT NOT NULL DEFAULT 'null'"); err != nil {
		return err
	}

	for _, col := range []struct{ name, decl string }{
		{"analyse_every_run", "INTEGER NOT NULL DEFAULT 0"},
		{"analyse_ceiling_usd", "REAL NOT NULL DEFAULT 1"},
	} {
		if err := addColumnIfMissing(ctx, db, "sentinel_settings", col.name, col.decl); err != nil {
			return err
		}
	}

	if err := addColumnIfMissing(ctx, db, "sentinel_heals", "result", "TEXT NOT NULL DEFAULT 'null'"); err != nil {
		return err
	}

	for _, col := range []struct{ name, decl string }{
		{"state", "TEXT NOT NULL DEFAULT ''"},
		{"reason", "TEXT NOT NULL DEFAULT ''"},
		{"output", "TEXT NOT NULL DEFAULT ''"},
		{"output_project", "TEXT NOT NULL DEFAULT ''"},
		{"revision_id", "INTEGER NOT NULL DEFAULT 0"},
		{"updated_at", "INTEGER NOT NULL DEFAULT 0"},
	} {
		if err := addColumnIfMissing(ctx, db, "sentinel_findings", col.name, col.decl); err != nil {
			return err
		}
	}

	for _, col := range []string{"sent_findings", "allowed"} {
		if err := addColumnIfMissing(ctx, db, "sentinel_heals", col, "TEXT NOT NULL DEFAULT 'null'"); err != nil {
			return err
		}
	}

	if err := addColumnIfMissing(ctx, db, "sentinel_spend", "unpriced", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}

	if err := addColumnIfMissing(ctx, db, "sentinel_heals", "unpriced_base_tokens", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}

	// After the column loop: an upgraded database has the columns only now.
	if _, err := db.ExecContext(ctx, `CREATE UNIQUE INDEX IF NOT EXISTS idx_chat_sessions_origin
		ON chat_sessions(origin_chat, origin_seq) WHERE origin_chat != ''`); err != nil {
		return fmt.Errorf("opstore schema: %w", err)
	}

	// Stamp the version. PRAGMA user_version takes no bound parameter; the value
	// is a compile-time constant, not user input.
	if _, err := db.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", schemaVersion)); err != nil {
		return fmt.Errorf("opstore: stamp schema version: %w", err)
	}

	return nil
}

// addColumnIfMissing grows an existing table by one column. CREATE TABLE IF
// NOT EXISTS leaves an existing table untouched, so a column added after a
// database was first created only exists on fresh databases without this.
func addColumnIfMissing(ctx context.Context, db *sql.DB, table, column, decl string) error {
	rows, err := db.QueryContext(ctx, `PRAGMA table_info(`+table+`)`)
	if err != nil {
		return fmt.Errorf("opstore: table_info %s: %w", table, err)
	}

	defer rows.Close()

	for rows.Next() {
		var (
			cid       int
			name      string
			ctype     string
			notnull   int
			dfltValue sql.NullString
			pk        int
		)

		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dfltValue, &pk); err != nil {
			return fmt.Errorf("opstore: scan table_info %s: %w", table, err)
		}

		if name == column {
			return nil
		}
	}

	if err := rows.Err(); err != nil {
		return fmt.Errorf("opstore: table_info %s: %w", table, err)
	}

	if _, err := db.ExecContext(ctx, `ALTER TABLE `+table+` ADD COLUMN `+column+` `+decl); err != nil {
		return fmt.Errorf("opstore: add column %s.%s: %w", table, column, err)
	}

	return nil
}
