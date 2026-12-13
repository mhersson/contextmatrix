package sqlite

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mhersson/contextmatrix/internal/chat"
	"github.com/mhersson/contextmatrix/internal/modelrows"
	"github.com/mhersson/contextmatrix/internal/sqliteutil"
)

func TestEnsureSchema_CreatesChatAndBlacklistTables(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "ops.db")
	s, err := Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })

	// model_blacklist table and columns.
	assert.True(t, tableExists(t, s.db, "model_blacklist"))

	for _, col := range []string{
		"slug", "reason", "sample_card", "reported_by", "first_seen", "last_seen",
	} {
		assert.True(t, columnExists(t, s.db, "model_blacklist", col), "model_blacklist.%s missing", col)
	}

	// Unique index must exist; the old redundant non-unique one must not.
	assert.True(t, indexExists(t, s.db, "idx_chat_messages_session_seq_unique"))
	assert.False(t, indexExists(t, s.db, "idx_chat_messages_session_seq"))

	// chat_sessions columns.
	for _, col := range []string{
		"id", "title", "project", "status", "created_at", "last_active",
		"created_by", "container_id", "workspace", "model",
		"context_tokens", "context_tokens_updated_at", "rehydration_active",
		"rehydration_started_at", "prompt_tokens", "completion_tokens",
		"cache_read_tokens", "cache_creation_tokens", "estimated_cost_usd",
	} {
		assert.True(t, columnExists(t, s.db, "chat_sessions", col), "chat_sessions.%s missing", col)
	}

	// chat_messages columns.
	for _, col := range []string{
		"id", "session_id", "seq", "role", "content", "created_at",
		"rehydration_phase", "kind",
	} {
		assert.True(t, columnExists(t, s.db, "chat_messages", col), "chat_messages.%s missing", col)
	}

	// chat_cost_archive table and columns.
	assert.True(t, tableExists(t, s.db, "chat_cost_archive"))

	for _, col := range []string{
		"id", "project", "model", "last_active", "prompt_tokens",
		"completion_tokens", "cache_read_tokens", "cache_creation_tokens",
		"estimated_cost_usd", "deleted_at",
	} {
		assert.True(t, columnExists(t, s.db, "chat_cost_archive", col), "chat_cost_archive.%s missing", col)
	}

	// Indexes.
	for _, idx := range []string{
		"idx_chat_cost_archive_last_active",
		"idx_chat_messages_phase",
		"idx_chat_sessions_last_active",
		"idx_chat_sessions_status",
	} {
		assert.True(t, indexExists(t, s.db, idx), "index %s missing", idx)
	}
}

func TestEnsureSchema_ReopenIsIdempotent(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "ops.db")

	s1, err := Open(dbPath)
	require.NoError(t, err)
	require.NoError(t, s1.Close())

	// Reopening an existing DB must not error: every CREATE uses IF NOT EXISTS.
	s2, err := Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s2.Close() })

	assert.True(t, tableExists(t, s2.db, "chat_sessions"))
	assert.True(t, tableExists(t, s2.db, "model_blacklist"))
}

func TestEnsureSchema_FailsFastOnNewerDB(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ops.db")

	s, err := Open(path) // fresh open stamps the current version
	require.NoError(t, err)
	require.NoError(t, s.Close())

	// Simulate a DB written by a newer binary.
	db, err := sql.Open("sqlite", sqliteutil.DSN(path, sqliteutil.WithForeignKeys()))
	require.NoError(t, err)
	_, err = db.Exec("PRAGMA user_version = 999")
	require.NoError(t, err)
	require.NoError(t, db.Close())

	_, err = Open(path)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "newer than this binary")
}

// A database an older binary wrote keeps its selector_ladder and
// selector_headroom tables and their rows, and stays at v6, so a rollback to
// that binary still opens it and finds them.
func TestEnsureSchema_KeepsOldSelectorTables(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ops.db")

	s, err := Open(path)
	require.NoError(t, err)
	require.NoError(t, s.Close())

	db, err := sql.Open("sqlite", sqliteutil.DSN(path, sqliteutil.WithForeignKeys()))
	require.NoError(t, err)

	for _, stmt := range []string{
		`CREATE TABLE selector_ladder (
			role       TEXT NOT NULL,
			tier       TEXT NOT NULL,
			bar        REAL NOT NULL,
			updated_at INTEGER NOT NULL,
			PRIMARY KEY (role, tier)
		)`,
		`CREATE TABLE selector_headroom (
			id         INTEGER PRIMARY KEY CHECK (id = 1),
			headroom   REAL NOT NULL,
			updated_at INTEGER NOT NULL
		)`,
		`INSERT INTO selector_ladder (role, tier, bar, updated_at) VALUES ('coder', 'complex', 0.9, 1700000000)`,
		`INSERT INTO selector_headroom (id, headroom, updated_at) VALUES (1, 2.5, 1700000000)`,
		"PRAGMA user_version = 6",
	} {
		_, err = db.Exec(stmt)
		require.NoError(t, err, stmt)
	}

	require.NoError(t, db.Close())

	s2, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s2.Close() })

	var v int

	require.NoError(t, s2.db.QueryRow("PRAGMA user_version").Scan(&v))
	assert.Equal(t, 6, v)

	var (
		role, tier string
		bar        float64
		headroom   float64
	)

	require.NoError(t, s2.db.QueryRow(`SELECT role, tier, bar FROM selector_ladder`).Scan(&role, &tier, &bar))
	assert.Equal(t, "coder", role)
	assert.Equal(t, "complex", tier)
	assert.InDelta(t, 0.9, bar, 1e-9)

	require.NoError(t, s2.db.QueryRow(`SELECT headroom FROM selector_headroom WHERE id = 1`).Scan(&headroom))
	assert.InDelta(t, 2.5, headroom, 1e-9)
}

func TestEnsureSchema_AddsSessionKindColumnsToV5DB(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ops.db")

	s, err := Open(path)
	require.NoError(t, err)
	require.NoError(t, s.Close())

	// A v5 database has chat_sessions without kind, mode and cost_cap_usd.
	db, err := sql.Open("sqlite", sqliteutil.DSN(path, sqliteutil.WithForeignKeys()))
	require.NoError(t, err)

	for _, stmt := range []string{
		"DROP TABLE chat_sessions",
		`CREATE TABLE chat_sessions (
			id TEXT PRIMARY KEY, title TEXT NOT NULL, project TEXT, status TEXT NOT NULL,
			created_at INTEGER NOT NULL, last_active INTEGER NOT NULL, created_by TEXT NOT NULL,
			container_id TEXT, workspace TEXT, model TEXT NOT NULL DEFAULT '',
			context_tokens INTEGER NOT NULL DEFAULT 0, context_tokens_updated_at INTEGER,
			rehydration_active INTEGER NOT NULL DEFAULT 0, rehydration_started_at INTEGER,
			prompt_tokens INTEGER NOT NULL DEFAULT 0, completion_tokens INTEGER NOT NULL DEFAULT 0,
			cache_read_tokens INTEGER NOT NULL DEFAULT 0, cache_creation_tokens INTEGER NOT NULL DEFAULT 0,
			estimated_cost_usd REAL NOT NULL DEFAULT 0)`,
		`INSERT INTO chat_sessions (id, title, status, created_at, last_active, created_by)
			VALUES ('OLD', 'old', 'cold', 1, 1, 'human:web')`,
		"PRAGMA user_version = 5",
	} {
		_, err = db.Exec(stmt)
		require.NoError(t, err, stmt)
	}

	require.NoError(t, db.Close())

	s2, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s2.Close() })

	for _, col := range []string{"kind", "mode", "cost_cap_usd"} {
		assert.True(t, columnExists(t, s2.db, "chat_sessions", col), col)
	}

	var v int

	require.NoError(t, s2.db.QueryRow("PRAGMA user_version").Scan(&v))
	assert.Equal(t, schemaVersion, v)

	old, err := s2.GetSession(context.Background(), "OLD")
	require.NoError(t, err)
	assert.Equal(t, chat.KindChat, old.Kind)
	assert.Empty(t, old.Mode)
	assert.Zero(t, old.CostCapUSD)
}

// The column needs no schema bump: a database without it grows it and keeps
// its version, so an older image still opens it, and the insert that image
// runs, naming no plain_language, reads back as not plain.
func TestEnsureSchema_AddsPlainLanguageWithoutABump(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ops.db")

	s, err := Open(path)
	require.NoError(t, err)
	require.NoError(t, s.Close())

	db, err := sql.Open("sqlite", sqliteutil.DSN(path, sqliteutil.WithForeignKeys()))
	require.NoError(t, err)
	_, err = db.Exec("ALTER TABLE chat_sessions DROP COLUMN plain_language")
	require.NoError(t, err)
	require.NoError(t, db.Close())

	s2, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s2.Close() })

	assert.True(t, columnExists(t, s2.db, "chat_sessions", "plain_language"))

	var v int

	require.NoError(t, s2.db.QueryRow("PRAGMA user_version").Scan(&v))
	assert.Equal(t, schemaVersion, v)

	_, err = s2.db.Exec(`INSERT INTO chat_sessions
		(id, title, project, status, created_at, last_active, created_by, container_id, workspace, model, kind, mode, cost_cap_usd)
		VALUES ('OLD', 'old', NULL, 'cold', 1, 1, 'human:web', NULL, '["alpha"]', '', 'architect', 'default', 0)`)
	require.NoError(t, err)

	old, err := s2.GetSession(context.Background(), "OLD")
	require.NoError(t, err)
	assert.False(t, old.PlainLanguage)
}

func TestEnsureSchema_AddsOriginWithoutABump(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ops.db")

	s, err := Open(path)
	require.NoError(t, err)
	require.NoError(t, s.Close())

	db, err := sql.Open("sqlite", sqliteutil.DSN(path, sqliteutil.WithForeignKeys()))
	require.NoError(t, err)
	_, err = db.Exec("DROP INDEX idx_chat_sessions_origin")
	require.NoError(t, err)
	_, err = db.Exec("ALTER TABLE chat_sessions DROP COLUMN origin_chat")
	require.NoError(t, err)
	_, err = db.Exec("ALTER TABLE chat_sessions DROP COLUMN origin_seq")
	require.NoError(t, err)
	require.NoError(t, db.Close())

	s2, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s2.Close() })

	assert.True(t, columnExists(t, s2.db, "chat_sessions", "origin_chat"))
	assert.True(t, columnExists(t, s2.db, "chat_sessions", "origin_seq"))

	var v int

	require.NoError(t, s2.db.QueryRow("PRAGMA user_version").Scan(&v))
	assert.Equal(t, schemaVersion, v)

	_, err = s2.db.Exec(`INSERT INTO chat_sessions
		(id, title, project, status, created_at, last_active, created_by, container_id, workspace, model, kind, mode, cost_cap_usd)
		VALUES ('OLD', 'old', NULL, 'cold', 1, 1, 'human:web', NULL, '["alpha"]', '', 'architect', 'default', 0)`)
	require.NoError(t, err)

	old, err := s2.GetSession(context.Background(), "OLD")
	require.NoError(t, err)
	assert.Empty(t, old.OriginChat)
	assert.Zero(t, old.OriginSeq)

	ins := `INSERT INTO chat_sessions
		(id, title, status, created_at, last_active, created_by, origin_chat, origin_seq)
		VALUES (?, 't', 'cold', 1, 1, 'human:web', 'C', 1)`
	_, err = s2.db.Exec(ins, "A")
	require.NoError(t, err)
	_, err = s2.db.Exec(ins, "B")
	require.Error(t, err)
}

func columnExists(t *testing.T, db *sql.DB, table, column string) bool {
	t.Helper()

	rows, err := db.Query(`PRAGMA table_info(` + table + `)`)
	require.NoError(t, err)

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

		require.NoError(t, rows.Scan(&cid, &name, &ctype, &notnull, &dfltValue, &pk))

		if name == column {
			return true
		}
	}

	require.NoError(t, rows.Err())

	return false
}

func tableExists(t *testing.T, db *sql.DB, name string) bool {
	t.Helper()

	var n int

	err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&n)
	require.NoError(t, err)

	return n > 0
}

func indexExists(t *testing.T, db *sql.DB, name string) bool {
	t.Helper()

	var n int

	err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name=?`, name).Scan(&n)
	require.NoError(t, err)

	return n > 0
}

func TestEnsureSchema_AddsPinAndSpendWithoutABump(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ops.db")

	s, err := Open(path)
	require.NoError(t, err)
	require.NoError(t, s.Close())

	db, err := sql.Open("sqlite", sqliteutil.DSN(path, sqliteutil.WithForeignKeys()))
	require.NoError(t, err)
	_, err = db.Exec("ALTER TABLE chat_sessions DROP COLUMN pinned")
	require.NoError(t, err)
	_, err = db.Exec("ALTER TABLE chat_sessions DROP COLUMN spent_usd")
	require.NoError(t, err)
	require.NoError(t, db.Close())

	s2, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s2.Close() })

	assert.True(t, columnExists(t, s2.db, "chat_sessions", "pinned"))
	assert.True(t, columnExists(t, s2.db, "chat_sessions", "spent_usd"))

	var v int

	require.NoError(t, s2.db.QueryRow("PRAGMA user_version").Scan(&v))
	assert.Equal(t, schemaVersion, v)

	_, err = s2.db.Exec(`INSERT INTO chat_sessions
		(id, title, status, created_at, last_active, created_by)
		VALUES ('OLD', 'old', 'cold', 1, 1, 'human:web')`)
	require.NoError(t, err)

	old, err := s2.GetSession(context.Background(), "OLD")
	require.NoError(t, err)
	assert.False(t, old.Pinned)
	assert.Nil(t, old.SpentUSD)
}

func TestEnsureSchema_AddsWaitingWithoutABump(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ops.db")

	s, err := Open(path)
	require.NoError(t, err)
	require.NoError(t, s.Close())

	db, err := sql.Open("sqlite", sqliteutil.DSN(path, sqliteutil.WithForeignKeys()))
	require.NoError(t, err)
	_, err = db.Exec("ALTER TABLE chat_sessions DROP COLUMN waiting_kind")
	require.NoError(t, err)
	_, err = db.Exec("ALTER TABLE chat_sessions DROP COLUMN waiting_since")
	require.NoError(t, err)
	require.NoError(t, db.Close())

	s2, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s2.Close() })

	assert.True(t, columnExists(t, s2.db, "chat_sessions", "waiting_kind"))
	assert.True(t, columnExists(t, s2.db, "chat_sessions", "waiting_since"))

	var v int

	require.NoError(t, s2.db.QueryRow("PRAGMA user_version").Scan(&v))
	assert.Equal(t, schemaVersion, v)

	_, err = s2.db.Exec(`INSERT INTO chat_sessions
		(id, title, status, created_at, last_active, created_by)
		VALUES ('OLD', 'old', 'cold', 1, 1, 'human:web')`)
	require.NoError(t, err)

	old, err := s2.GetSession(context.Background(), "OLD")
	require.NoError(t, err)
	assert.Empty(t, old.WaitingKind)
	assert.Nil(t, old.WaitingSince)
}

// The column needs no schema bump: a database without it grows it and keeps
// its version, so an older image still opens it, and the insert that image
// runs, naming no unattended, reads back as not unattended.
func TestEnsureSchema_AddsUnattendedWithoutABump(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ops.db")

	s, err := Open(path)
	require.NoError(t, err)
	require.NoError(t, s.Close())

	db, err := sql.Open("sqlite", sqliteutil.DSN(path, sqliteutil.WithForeignKeys()))
	require.NoError(t, err)
	_, err = db.Exec("ALTER TABLE chat_sessions DROP COLUMN unattended")
	require.NoError(t, err)
	require.NoError(t, db.Close())

	s2, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s2.Close() })

	assert.True(t, columnExists(t, s2.db, "chat_sessions", "unattended"))

	var v int

	require.NoError(t, s2.db.QueryRow("PRAGMA user_version").Scan(&v))
	assert.Equal(t, schemaVersion, v)

	_, err = s2.db.Exec(`INSERT INTO chat_sessions
		(id, title, project, status, created_at, last_active, created_by, container_id, workspace, model, kind, mode, cost_cap_usd)
		VALUES ('OLD', 'old', NULL, 'cold', 1, 1, 'human:web', NULL, '["alpha"]', '', 'architect', 'default', 0)`)
	require.NoError(t, err)

	old, err := s2.GetSession(context.Background(), "OLD")
	require.NoError(t, err)
	assert.False(t, old.Unattended)
}

// An older database without has_unpriced on either chat cost table grows it on
// open and keeps its version, so an older image still opens the database.
func TestEnsureSchema_AddsHasUnpricedWithoutABump(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ops.db")

	s, err := Open(path)
	require.NoError(t, err)
	require.NoError(t, s.Close())

	db, err := sql.Open("sqlite", sqliteutil.DSN(path, sqliteutil.WithForeignKeys()))
	require.NoError(t, err)

	for _, table := range []string{"chat_sessions", "chat_cost_archive"} {
		_, err = db.Exec("ALTER TABLE " + table + " DROP COLUMN has_unpriced")
		require.NoError(t, err, table)
	}

	require.NoError(t, db.Close())

	s2, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s2.Close() })

	assert.True(t, columnExists(t, s2.db, "chat_sessions", "has_unpriced"))
	assert.True(t, columnExists(t, s2.db, "chat_cost_archive", "has_unpriced"))

	var v int

	require.NoError(t, s2.db.QueryRow("PRAGMA user_version").Scan(&v))
	assert.Equal(t, schemaVersion, v)
}

func TestEnsureSchema_AddsPlaybookPinsWithoutABump(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ops.db")

	s, err := Open(path)
	require.NoError(t, err)
	require.NoError(t, s.Close())

	db, err := sql.Open("sqlite", sqliteutil.DSN(path, sqliteutil.WithForeignKeys()))
	require.NoError(t, err)
	_, err = db.Exec("DROP TABLE playbook_pins")
	require.NoError(t, err)
	require.NoError(t, db.Close())

	s2, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s2.Close() })

	var v int

	require.NoError(t, s2.db.QueryRow("PRAGMA user_version").Scan(&v))
	assert.Equal(t, schemaVersion, v)

	require.NoError(t, s2.SetPlaybookPin(context.Background(), "", "PB-1", true))

	got, err := s2.PlaybookPins(context.Background(), "")
	require.NoError(t, err)
	assert.Equal(t, []string{"PB-1"}, got)
}

// An older database without model_rows grows it on open and keeps its version,
// so an older image still opens the database.
func TestEnsureSchema_AddsModelRowsWithoutABump(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ops.db")

	s, err := Open(path)
	require.NoError(t, err)
	require.NoError(t, s.Close())

	db, err := sql.Open("sqlite", sqliteutil.DSN(path, sqliteutil.WithForeignKeys()))
	require.NoError(t, err)
	_, err = db.Exec("DROP TABLE model_rows")
	require.NoError(t, err)
	require.NoError(t, db.Close())

	s2, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s2.Close() })

	var v int

	require.NoError(t, s2.db.QueryRow("PRAGMA user_version").Scan(&v))
	assert.Equal(t, schemaVersion, v)

	rows := modelrows.ChannelRows{modelrows.RoleCoder: {Models: []string{"opus"}, Effort: "high"}}
	require.NoError(t, s2.PutChannelModelRows(context.Background(), "", modelrows.ChannelClaudeCode, rows, "human:alice"))

	got, _, err := s2.ModelRows(context.Background(), "")
	require.NoError(t, err)
	assert.Equal(t, modelrows.Scope{modelrows.ChannelClaudeCode: rows}, got)
}
