package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mhersson/contextmatrix/internal/chat"
)

// compile-time assertion that *Store satisfies chat.Store.
var _ chat.Store = (*Store)(nil)

// sessionColumns lists every column read by scanSession in the exact order
// the SELECT statement projects them. Kept as a single source of truth so
// new fields don't drift between GetSession, ListSessions, and scanSession.
const sessionColumns = `id, title, project, status, created_at, last_active, created_by,
    container_id, workspace, model, context_tokens, context_tokens_updated_at, rehydration_active,
    rehydration_started_at, prompt_tokens, completion_tokens, cache_read_tokens,
    cache_creation_tokens, estimated_cost_usd, kind, mode, cost_cap_usd, plain_language, unattended,
    origin_chat, origin_seq, pinned, spent_usd, llm_channel, subscription_cost_usd, waiting_kind,
    waiting_since, has_unpriced`

func (s *Store) CreateSession(ctx context.Context, sess chat.Session) error {
	workspaceJSON, err := json.Marshal(sess.Workspace)
	if err != nil {
		return fmt.Errorf("chat: marshal workspace: %w", err)
	}

	kind := sess.Kind
	if kind == "" {
		kind = chat.KindChat
	}

	plainLanguage := 0
	if sess.PlainLanguage {
		plainLanguage = 1
	}

	unattended := 0
	if sess.Unattended {
		unattended = 1
	}

	// An empty mode is stored as the column default.
	_, err = s.db.ExecContext(ctx, `INSERT INTO chat_sessions
        (id, title, project, status, created_at, last_active, created_by, container_id, workspace, model,
         kind, mode, cost_cap_usd, plain_language, unattended, origin_chat, origin_seq, llm_channel)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, COALESCE(NULLIF(?, ''), 'endpoint'))`,
		sess.ID, sess.Title, nullIf(sess.Project), string(sess.Status),
		sess.CreatedAt.Unix(), sess.LastActive.Unix(), sess.CreatedBy,
		nullIf(sess.ContainerID), string(workspaceJSON), sess.Model,
		string(kind), sess.Mode, sess.CostCapUSD, plainLanguage, unattended,
		sess.OriginChat, sess.OriginSeq, sess.LLMChannel,
	)
	if err != nil {
		if sess.OriginChat != "" && isUniqueViolation(err) {
			return fmt.Errorf("chat: insert session: %w", chat.ErrHandoffTaken)
		}

		return fmt.Errorf("chat: insert session: %w", err)
	}

	return nil
}

func (s *Store) GetSession(ctx context.Context, id string) (chat.Session, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+sessionColumns+` FROM chat_sessions WHERE id = ?`, id)

	return scanSession(row)
}

func (s *Store) ListSessions(ctx context.Context, f chat.SessionFilter) ([]chat.Session, error) {
	q := `SELECT ` + sessionColumns + ` FROM chat_sessions WHERE 1=1`

	var args []any

	if f.Kind != "" {
		q += " AND kind = ?"

		args = append(args, string(f.Kind))
	}

	if f.Project != "" {
		q += " AND project = ?"

		args = append(args, f.Project)
	}

	if f.Status != "" {
		q += " AND status = ?"

		args = append(args, string(f.Status))
	}

	if f.CreatedBy != "" {
		q += " AND created_by = ?"

		args = append(args, f.CreatedBy)
	}

	if f.RehydrationActive != nil {
		q += " AND rehydration_active = ?"

		if *f.RehydrationActive {
			args = append(args, 1)
		} else {
			args = append(args, 0)
		}
	}

	if !f.LastActiveBefore.IsZero() {
		q += " AND last_active < ?"

		args = append(args, f.LastActiveBefore.Unix())
	}

	if !f.RehydrationStartedBefore.IsZero() {
		q += " AND rehydration_started_at IS NOT NULL AND rehydration_started_at < ?"

		args = append(args, f.RehydrationStartedBefore.Unix())
	}

	q += " ORDER BY last_active DESC"

	if f.Limit > 0 {
		q += " LIMIT ?"

		args = append(args, f.Limit)
	}

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("chat: list sessions: %w", err)
	}

	defer rows.Close()

	var out []chat.Session

	for rows.Next() {
		sess, err := scanSession(rows)
		if err != nil {
			return nil, err
		}

		out = append(out, sess)
	}

	return out, rows.Err()
}

// CountSessionsByStatus returns the number of chat-kind sessions whose status
// is one of the supplied values; the limit bounds containers, which architect
// sessions do not run. A single SELECT COUNT(*) query avoids fetching full rows
// just to call len() on the result - used by openCold to enforce MaxConcurrent.
func (s *Store) CountSessionsByStatus(ctx context.Context, statuses ...chat.Status) (int, error) {
	if len(statuses) == 0 {
		return 0, nil
	}

	args := make([]any, 0, len(statuses)+1)
	for _, st := range statuses {
		args = append(args, string(st))
	}

	args = append(args, string(chat.KindChat))

	var placeholders strings.Builder
	placeholders.WriteString("?")

	for range statuses[1:] {
		placeholders.WriteString(",?")
	}

	var n int

	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM chat_sessions WHERE status IN (`+placeholders.String()+`) AND kind = ?`,
		args...,
	).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("chat: count sessions by status: %w", err)
	}

	return n, nil
}

// CountLiveSessionsByMode returns the active and warm-idle sessions counted by
// LLM channel mode, then by kind. Modes and kinds with no live session are
// absent.
func (s *Store) CountLiveSessionsByMode(ctx context.Context) (map[string]map[string]int, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT llm_channel, kind, COUNT(*) FROM chat_sessions WHERE status IN (?, ?) GROUP BY llm_channel, kind`,
		string(chat.StatusActive), string(chat.StatusWarmIdle))
	if err != nil {
		return nil, fmt.Errorf("chat: count live sessions by mode: %w", err)
	}

	defer rows.Close()

	out := map[string]map[string]int{}

	for rows.Next() {
		var (
			mode, kind string
			n          int
		)

		if err := rows.Scan(&mode, &kind, &n); err != nil {
			return nil, fmt.Errorf("chat: scan live session count: %w", err)
		}

		if out[mode] == nil {
			out[mode] = map[string]int{}
		}

		out[mode][kind] = n
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("chat: count live sessions by mode: %w", err)
	}

	return out, nil
}

func (s *Store) UpdateSession(ctx context.Context, sess chat.Session) error {
	workspaceJSON, err := json.Marshal(sess.Workspace)
	if err != nil {
		return fmt.Errorf("chat: marshal workspace: %w", err)
	}

	var startedAt any // nil → SQL NULL

	if sess.RehydrationStartedAt != nil {
		startedAt = sess.RehydrationStartedAt.Unix()
	}

	// An empty mode keeps the row's, so a writer that never set it cannot clear it.
	res, err := s.db.ExecContext(ctx, `UPDATE chat_sessions SET
        title=?, project=?, status=?, last_active=?, container_id=?, workspace=?, model=?,
        rehydration_started_at=?, llm_channel=COALESCE(NULLIF(?, ''), llm_channel)
        WHERE id=?`,
		sess.Title, nullIf(sess.Project), string(sess.Status),
		sess.LastActive.Unix(), nullIf(sess.ContainerID), string(workspaceJSON),
		sess.Model, startedAt, sess.LLMChannel, sess.ID)
	if err != nil {
		return fmt.Errorf("chat: update session: %w", err)
	}

	n, _ := res.RowsAffected()
	if n == 0 {
		return chat.ErrSessionNotFound
	}

	return nil
}

// SetRehydrationActive flips the rehydration_active flag on a session row.
// When active is true, rehydration_started_at is set to startedAt (caller
// supplies the clock-sourced time); when false, it is set to NULL. Targeted
// update avoids scribbling the entire session, which the consumer path would
// otherwise have to do via UpdateSession.
func (s *Store) SetRehydrationActive(ctx context.Context, sessionID string, active bool, startedAt time.Time) error {
	flag := 0

	var startedAtVal any // nil → SQL NULL

	if active {
		flag = 1
		startedAtVal = startedAt.Unix()
	}

	res, err := s.db.ExecContext(ctx,
		`UPDATE chat_sessions SET rehydration_active = ?, rehydration_started_at = ? WHERE id = ?`,
		flag, startedAtVal, sessionID)
	if err != nil {
		return fmt.Errorf("chat: set rehydration_active: %w", err)
	}

	n, _ := res.RowsAffected()
	if n == 0 {
		return chat.ErrSessionNotFound
	}

	return nil
}

// UpdateSessionTitle writes only the title column. Used by the auto-title
// path in chat.Manager.AppendMessage so a concurrent OpenSession/MarkActive
// between the title-read and the title-write cannot have its
// ContainerID/Status/Workspace overwritten by a stale snapshot.
func (s *Store) UpdateSessionTitle(ctx context.Context, sessionID, title string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE chat_sessions SET title = ? WHERE id = ?`,
		title, sessionID)
	if err != nil {
		return fmt.Errorf("chat: update session title: %w", err)
	}

	n, _ := res.RowsAffected()
	if n == 0 {
		return chat.ErrSessionNotFound
	}

	return nil
}

// UpdateSessionCostCap writes only the cost_cap_usd column, so a concurrent
// status flip is not overwritten by a stale row snapshot.
func (s *Store) UpdateSessionCostCap(ctx context.Context, sessionID string, capUSD float64) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE chat_sessions SET cost_cap_usd = ? WHERE id = ?`,
		capUSD, sessionID)
	if err != nil {
		return fmt.Errorf("chat: update session cost cap: %w", err)
	}

	n, _ := res.RowsAffected()
	if n == 0 {
		return chat.ErrSessionNotFound
	}

	return nil
}

// UpdateSessionPinned writes only the pinned column, so pinning never moves
// last_active or races a status flip.
func (s *Store) UpdateSessionPinned(ctx context.Context, sessionID string, pinned bool) error {
	v := 0
	if pinned {
		v = 1
	}

	res, err := s.db.ExecContext(ctx,
		`UPDATE chat_sessions SET pinned = ? WHERE id = ?`, v, sessionID)
	if err != nil {
		return fmt.Errorf("chat: update session pinned: %w", err)
	}

	n, _ := res.RowsAffected()
	if n == 0 {
		return chat.ErrSessionNotFound
	}

	return nil
}

// UpdateSessionSpend writes only the spent_usd column (a recorded zero is
// distinct from the NULL of never recorded).
func (s *Store) UpdateSessionSpend(ctx context.Context, sessionID string, spentUSD float64) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE chat_sessions SET spent_usd = ? WHERE id = ?`, spentUSD, sessionID)
	if err != nil {
		return fmt.Errorf("chat: update session spend: %w", err)
	}

	n, _ := res.RowsAffected()
	if n == 0 {
		return chat.ErrSessionNotFound
	}

	return nil
}

// UpdateSessionWaiting writes only the waiting columns. The WHERE clause makes
// a write that changes nothing affect no row, so changed is the rows affected.
func (s *Store) UpdateSessionWaiting(ctx context.Context, sessionID, kind string, at time.Time) (bool, error) {
	q, args := `UPDATE chat_sessions SET waiting_kind = '', waiting_since = NULL
        WHERE id = ? AND waiting_kind != ''`, []any{sessionID}

	if kind != "" {
		q, args = `UPDATE chat_sessions SET waiting_kind = ?,
            waiting_since = CASE WHEN waiting_kind = '' THEN ? ELSE waiting_since END
        WHERE id = ? AND waiting_kind != ?`, []any{kind, at.Unix(), sessionID, kind}
	}

	res, err := s.db.ExecContext(ctx, q, args...)
	if err != nil {
		return false, fmt.Errorf("chat: update session waiting: %w", err)
	}

	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("chat: update session waiting: %w", err)
	}

	return n > 0, nil
}

// UpdateSessionMode writes only the mode column, so a concurrent status flip
// is not overwritten by a stale row snapshot.
func (s *Store) UpdateSessionMode(ctx context.Context, sessionID, mode string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE chat_sessions SET mode = ? WHERE id = ?`,
		mode, sessionID)
	if err != nil {
		return fmt.Errorf("chat: update session mode: %w", err)
	}

	n, _ := res.RowsAffected()
	if n == 0 {
		return chat.ErrSessionNotFound
	}

	return nil
}

// UpdateContextTokens stamps the latest Claude usage block onto the session
// row. Called from the worker-log consumer when a "usage" event arrives.
func (s *Store) UpdateContextTokens(ctx context.Context, sessionID string, tokens int64, updatedAt time.Time) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE chat_sessions SET context_tokens = ?, context_tokens_updated_at = ? WHERE id = ?`,
		tokens, updatedAt.Unix(), sessionID)
	if err != nil {
		return fmt.Errorf("chat: update context_tokens: %w", err)
	}

	n, _ := res.RowsAffected()
	if n == 0 {
		return chat.ErrSessionNotFound
	}

	return nil
}

func (s *Store) DeleteSession(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("chat: delete session: begin tx: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	_, err = tx.ExecContext(ctx, `
		INSERT INTO chat_cost_archive
			(id, project, model, last_active,
			 prompt_tokens, completion_tokens, cache_read_tokens,
			 cache_creation_tokens, estimated_cost_usd, subscription_cost_usd, has_unpriced, deleted_at)
		SELECT id, project, model, last_active,
			prompt_tokens, completion_tokens, cache_read_tokens,
			cache_creation_tokens, `+sessionCostExpr+`, `+sessionSubscriptionCostExpr+`, has_unpriced, ?
		FROM chat_sessions WHERE id = ?
		ON CONFLICT(id) DO NOTHING`,
		time.Now().UTC().Unix(), id,
	)
	if err != nil {
		return fmt.Errorf("chat: delete session: archive: %w", err)
	}

	_, err = tx.ExecContext(ctx, `DELETE FROM chat_sessions WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("chat: delete session: delete: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("chat: delete session: commit: %w", err)
	}

	return nil
}

func (s *Store) AppendMessage(ctx context.Context, m chat.Message) (int64, error) {
	phase := 0
	if m.RehydrationPhase {
		phase = 1
	}

	_, err := s.db.ExecContext(ctx, `INSERT INTO chat_messages
        (session_id, seq, role, content, created_at, rehydration_phase, kind)
        VALUES (?, ?, ?, ?, ?, ?, ?)`,
		m.SessionID, m.Seq, string(m.Role), m.Content, m.CreatedAt.Unix(), phase, m.Kind)
	if err != nil {
		return 0, fmt.Errorf("chat: append message: %w", err)
	}

	return m.Seq, nil
}

func (s *Store) MaxSeq(ctx context.Context, sessionID string) (int64, error) {
	var maxSeq sql.NullInt64

	err := s.db.QueryRowContext(ctx,
		`SELECT MAX(seq) FROM chat_messages WHERE session_id = ?`,
		sessionID,
	).Scan(&maxSeq)
	if err != nil {
		return 0, fmt.Errorf("chat: max seq: %w", err)
	}

	return maxSeq.Int64, nil
}

// scanChatMessages drains rows into chat.Message values. Column order must be
// id, session_id, seq, role, content, created_at, rehydration_phase, kind.
func scanChatMessages(rows *sql.Rows) ([]chat.Message, error) {
	var out []chat.Message

	for rows.Next() {
		var (
			m         chat.Message
			createdAt int64
			role      string
			phase     int
		)

		if err := rows.Scan(&m.ID, &m.SessionID, &m.Seq, &role, &m.Content, &createdAt, &phase, &m.Kind); err != nil {
			return nil, err
		}

		m.Role = chat.Role(role)
		m.CreatedAt = time.Unix(createdAt, 0).UTC()
		m.RehydrationPhase = phase != 0
		out = append(out, m)
	}

	return out, rows.Err()
}

func (s *Store) ListMessages(ctx context.Context, sessionID string, sinceSeq int64, limit int) ([]chat.Message, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, session_id, seq, role, content, created_at, rehydration_phase, kind
        FROM chat_messages
        WHERE session_id = ? AND seq > ?
        ORDER BY seq ASC LIMIT ?`, sessionID, sinceSeq, limit)
	if err != nil {
		return nil, fmt.Errorf("chat: list messages: %w", err)
	}

	defer rows.Close()

	return scanChatMessages(rows)
}

func (s *Store) LastSeqOfKind(ctx context.Context, sessionID, kind string) (int64, error) {
	var seq int64

	err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(seq), 0) FROM chat_messages WHERE session_id = ? AND kind = ?`,
		sessionID, kind).Scan(&seq)
	if err != nil {
		return 0, fmt.Errorf("chat: last seq of kind: %w", err)
	}

	return seq, nil
}

// isUniqueViolation detects SQLite UNIQUE constraint failures; the driver has
// no stable typed error for them.
func isUniqueViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

func (s *Store) ListMessagesTail(ctx context.Context, sessionID string, limit int) ([]chat.Message, error) {
	if limit <= 0 {
		return nil, nil
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT id, session_id, seq, role, content, created_at, rehydration_phase, kind
		FROM (
			SELECT id, session_id, seq, role, content, created_at, rehydration_phase, kind
			FROM chat_messages
			WHERE session_id = ?
			ORDER BY seq DESC
			LIMIT ?
		)
		ORDER BY seq ASC
	`, sessionID, limit)
	if err != nil {
		return nil, fmt.Errorf("chat: list tail: %w", err)
	}

	defer rows.Close()

	return scanChatMessages(rows)
}

func (s *Store) ListMessagesBefore(ctx context.Context, sessionID string, beforeSeq int64, limit int) ([]chat.Message, error) {
	if limit <= 0 {
		return nil, nil
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT id, session_id, seq, role, content, created_at, rehydration_phase, kind
		FROM (
			SELECT id, session_id, seq, role, content, created_at, rehydration_phase, kind
			FROM chat_messages
			WHERE session_id = ? AND seq < ?
			ORDER BY seq DESC
			LIMIT ?
		)
		ORDER BY seq ASC
	`, sessionID, beforeSeq, limit)
	if err != nil {
		return nil, fmt.Errorf("chat: list before: %w", err)
	}

	defer rows.Close()

	return scanChatMessages(rows)
}

// ClearTranscriptAtomic runs the two-step Clear Context transcript mutation
// inside a single BEGIN/COMMIT transaction:
//  1. UPDATE … SET rehydration_phase = 1 WHERE … AND rehydration_phase = 0
//  2. INSERT the divider message row
//
// A rollback is deferred so any partial failure leaves the transcript
// unchanged - the caller can retry the full ClearContext without worrying
// about half-marked rows.
func (s *Store) ClearTranscriptAtomic(ctx context.Context, sessionID string, divider chat.Message) (int64, chat.Message, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, chat.Message{}, fmt.Errorf("chat: ClearTranscriptAtomic: begin tx: %w", err)
	}

	// Rollback is a no-op after a successful Commit.
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx,
		`UPDATE chat_messages SET rehydration_phase = 1 WHERE session_id = ? AND rehydration_phase = 0`,
		sessionID)
	if err != nil {
		return 0, chat.Message{}, fmt.Errorf("chat: ClearTranscriptAtomic: mark phase: %w", err)
	}

	markedCount, _ := res.RowsAffected()

	phase := 0
	if divider.RehydrationPhase {
		phase = 1
	}

	_, err = tx.ExecContext(ctx, `INSERT INTO chat_messages
        (session_id, seq, role, content, created_at, rehydration_phase, kind)
        VALUES (?, ?, ?, ?, ?, ?, ?)`,
		divider.SessionID, divider.Seq, string(divider.Role), divider.Content,
		divider.CreatedAt.Unix(), phase, divider.Kind)
	if err != nil {
		return 0, chat.Message{}, fmt.Errorf("chat: ClearTranscriptAtomic: insert divider: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return 0, chat.Message{}, fmt.Errorf("chat: ClearTranscriptAtomic: commit: %w", err)
	}

	return markedCount, divider, nil
}

// nullIf returns a sql.NullString that is NULL when s is empty.
func nullIf(s string) sql.NullString {
	if s == "" {
		return sql.NullString{}
	}

	return sql.NullString{String: s, Valid: true}
}

type scanner interface {
	Scan(dest ...any) error
}

func scanSession(sc scanner) (chat.Session, error) {
	var (
		s                           chat.Session
		project, containerID, model sql.NullString
		workspaceJSON               sql.NullString
		createdAt, lastActive       int64
		status                      string
		contextTokens               int64
		contextTokensUpdatedAt      sql.NullInt64
		rehydrationActive           int
		rehydrationStartedAt        sql.NullInt64
		promptTokens                int64
		completionTokens            int64
		cacheReadTokens             int64
		cacheCreationTokens         int64
		estimatedCostUSD            float64
		kind, mode, llmChannel      string
		costCapUSD                  float64
		plainLanguage               int
		unattended                  int
		pinned                      int
		spentUSD                    sql.NullFloat64
		subscriptionCostUSD         float64
		waitingSince                sql.NullInt64
		hasUnpriced                 int
	)

	if err := sc.Scan(
		&s.ID, &s.Title, &project, &status, &createdAt, &lastActive, &s.CreatedBy,
		&containerID, &workspaceJSON,
		&model, &contextTokens, &contextTokensUpdatedAt, &rehydrationActive,
		&rehydrationStartedAt,
		&promptTokens, &completionTokens, &cacheReadTokens, &cacheCreationTokens,
		&estimatedCostUSD, &kind, &mode, &costCapUSD, &plainLanguage, &unattended,
		&s.OriginChat, &s.OriginSeq, &pinned, &spentUSD, &llmChannel, &subscriptionCostUSD,
		&s.WaitingKind, &waitingSince, &hasUnpriced,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return chat.Session{}, chat.ErrSessionNotFound
		}

		return chat.Session{}, fmt.Errorf("chat: scan session: %w", err)
	}

	s.Project = project.String
	s.ContainerID = containerID.String
	s.Status = chat.Status(status)
	s.Kind = chat.SessionKind(kind)
	s.Mode = mode
	s.LLMChannel = llmChannel
	s.CostCapUSD = costCapUSD
	s.PlainLanguage = plainLanguage != 0
	s.Unattended = unattended != 0
	s.Pinned = pinned != 0

	if spentUSD.Valid {
		v := spentUSD.Float64
		s.SpentUSD = &v
	}

	if waitingSince.Valid {
		t := time.Unix(waitingSince.Int64, 0).UTC()
		s.WaitingSince = &t
	}

	s.CreatedAt = time.Unix(createdAt, 0).UTC()
	s.LastActive = time.Unix(lastActive, 0).UTC()
	s.Model = model.String
	s.ContextTokens = contextTokens

	if contextTokensUpdatedAt.Valid {
		s.ContextTokensUpdatedAt = time.Unix(contextTokensUpdatedAt.Int64, 0).UTC()
	}

	s.RehydrationActive = rehydrationActive != 0

	if rehydrationStartedAt.Valid {
		t := time.Unix(rehydrationStartedAt.Int64, 0).UTC()
		s.RehydrationStartedAt = &t
	}

	s.PromptTokens = promptTokens
	s.CompletionTokens = completionTokens
	s.CacheReadTokens = cacheReadTokens
	s.CacheCreationTokens = cacheCreationTokens
	s.EstimatedCostUSD = estimatedCostUSD
	s.SubscriptionCostUSD = subscriptionCostUSD
	s.HasUnpriced = hasUnpriced != 0

	if workspaceJSON.Valid && workspaceJSON.String != "" && workspaceJSON.String != "null" {
		if err := json.Unmarshal([]byte(workspaceJSON.String), &s.Workspace); err != nil {
			return chat.Session{}, fmt.Errorf("chat: unmarshal workspace: %w", err)
		}
	}

	return s, nil
}

// sessionCostExpr is one cost per session: a blueprint's recorded spend (0 until
// recorded, never CM's estimate), a chat's estimate.
const sessionCostExpr = "CASE WHEN kind = 'architect' THEN COALESCE(spent_usd, 0) ELSE estimated_cost_usd END"

// sessionSubscriptionCostExpr is the API-equivalent estimate inside sessionCostExpr.
// Capped at the session total: a blueprint's total is the backend-reported spend, a
// different source from CM's own frame estimate.
const sessionSubscriptionCostExpr = "MIN(COALESCE(subscription_cost_usd, 0), " + sessionCostExpr + ")"

// costRowsSubquery is a UNION ALL over live and archived sessions that exposes
// the session cost AS cost, its subscription part AS sub_cost, has_unpriced and
// last_active for a half-open time window [?, ?). It accepts four bind
// parameters: since, until, since, until.
const costRowsSubquery = `SELECT ` + sessionCostExpr + ` AS cost, ` + sessionSubscriptionCostExpr + ` AS sub_cost, has_unpriced, last_active FROM chat_sessions     WHERE last_active >= ? AND last_active < ?
                          UNION ALL
                          SELECT estimated_cost_usd AS cost, subscription_cost_usd AS sub_cost, has_unpriced, last_active FROM chat_cost_archive WHERE last_active >= ? AND last_active < ?`

// AggregateCost returns cost aggregates over the 30-day window [since, until)
// and the equal-width prior window [since-30d, since). Series30d has 30 daily
// entries; index 0 = since, index 29 = the day before until. Both live
// sessions and archived (deleted) sessions contribute via UNION ALL over
// chat_sessions and chat_cost_archive.
func (s *Store) AggregateCost(ctx context.Context, since, until time.Time) (chat.CostSummary, error) {
	const numDays = 30

	out := chat.CostSummary{Series30d: make([]float64, numDays)}

	var hasUnpriced int

	row := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(cost), 0.0), COALESCE(SUM(sub_cost), 0.0), COALESCE(MAX(has_unpriced), 0) FROM (`+costRowsSubquery+`)`,
		since.Unix(), until.Unix(), since.Unix(), until.Unix(),
	)
	if err := row.Scan(&out.Last30d, &out.SubscriptionLast30d, &hasUnpriced); err != nil {
		return chat.CostSummary{}, fmt.Errorf("chat: aggregate cost last30d: %w", err)
	}

	out.HasUnpriced = hasUnpriced != 0

	priorStart := since.Add(-30 * 24 * time.Hour)

	row = s.db.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(cost), 0.0) FROM (`+costRowsSubquery+`)`,
		priorStart.Unix(), since.Unix(), priorStart.Unix(), since.Unix(),
	)
	if err := row.Scan(&out.Prior30d); err != nil {
		return chat.CostSummary{}, fmt.Errorf("chat: aggregate cost prior30d: %w", err)
	}

	// Per-day sums bucketed by date(last_active, 'unixepoch'). Returns only
	// rows with data; the series is pre-zeroed.
	rows, err := s.db.QueryContext(ctx,
		`SELECT date(last_active, 'unixepoch') AS day, SUM(cost) AS day_cost FROM (`+costRowsSubquery+`) GROUP BY day ORDER BY day ASC`,
		since.Unix(), until.Unix(), since.Unix(), until.Unix(),
	)
	if err != nil {
		return chat.CostSummary{}, fmt.Errorf("chat: aggregate cost series: %w", err)
	}
	defer rows.Close()

	// Compute once: midnight UTC of the start of the window.
	sinceDay := time.Date(since.Year(), since.Month(), since.Day(), 0, 0, 0, 0, time.UTC)

	for rows.Next() {
		var (
			dayStr  string
			dayCost float64
		)

		if err := rows.Scan(&dayStr, &dayCost); err != nil {
			return chat.CostSummary{}, fmt.Errorf("chat: aggregate cost series scan: %w", err)
		}

		// Parse the day string (SQLite date() returns "YYYY-MM-DD").
		t, parseErr := time.Parse("2006-01-02", dayStr)
		if parseErr != nil {
			continue // skip unparseable rows rather than abort
		}

		// Compute the bucket index: days since since (truncated to midnight UTC).
		tDay := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
		idx := int(tDay.Sub(sinceDay).Hours() / 24)

		if idx >= 0 && idx < numDays {
			out.Series30d[idx] += dayCost
		}
	}

	if err := rows.Err(); err != nil {
		return chat.CostSummary{}, fmt.Errorf("chat: aggregate cost series rows: %w", err)
	}

	return out, nil
}

// IncrementSessionCost atomically adds token deltas and cost to the session row
// using a single UPDATE … RETURNING statement. Race-free: the DB performs the
// arithmetic so concurrent increments cannot interleave. dSubscriptionCost
// lands in both estimated_cost_usd and subscription_cost_usd. unpriced sets
// has_unpriced, which nothing here clears. Returns ErrSessionNotFound when no
// matching row exists.
func (s *Store) IncrementSessionCost(
	ctx context.Context,
	sessionID string,
	dPrompt, dCompletion, dCacheRead, dCacheCreation int64,
	dCost, dSubscriptionCost float64,
	unpriced bool,
	model string,
) (chat.SessionCost, error) {
	var setUnpriced, hasUnpriced int
	if unpriced {
		setUnpriced = 1
	}

	row := s.db.QueryRowContext(ctx, `
		UPDATE chat_sessions SET
			prompt_tokens       = prompt_tokens       + ?,
			completion_tokens   = completion_tokens   + ?,
			cache_read_tokens   = cache_read_tokens   + ?,
			cache_creation_tokens = cache_creation_tokens + ?,
			estimated_cost_usd  = estimated_cost_usd  + ? + ?,
			subscription_cost_usd = subscription_cost_usd + ?,
			has_unpriced        = MAX(has_unpriced, ?),
			model               = COALESCE(NULLIF(?, ''), model)
		WHERE id = ?
		RETURNING prompt_tokens, completion_tokens, cache_read_tokens,
		          cache_creation_tokens, estimated_cost_usd, subscription_cost_usd, has_unpriced`,
		dPrompt, dCompletion, dCacheRead, dCacheCreation, dCost, dSubscriptionCost, dSubscriptionCost,
		setUnpriced, model, sessionID,
	)

	var out chat.SessionCost

	if err := row.Scan(&out.PromptTokens, &out.CompletionTokens, &out.CacheReadTokens, &out.CacheCreationTokens,
		&out.EstimatedCostUSD, &out.SubscriptionCostUSD, &hasUnpriced); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return chat.SessionCost{}, chat.ErrSessionNotFound
		}

		return chat.SessionCost{}, fmt.Errorf("chat: increment session cost: %w", err)
	}

	out.HasUnpriced = hasUnpriced != 0

	return out, nil
}
