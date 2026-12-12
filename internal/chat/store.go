package chat

import (
	"context"
	"errors"
	"time"
)

// ErrSessionNotFound is returned when a session ID has no row.
var ErrSessionNotFound = errors.New("chat: session not found")

// ErrHandoffTaken is returned by CreateSession when a blueprint was already
// started from the same hand-off.
var ErrHandoffTaken = errors.New("chat: a blueprint was already started from this hand-off")

// SessionCost is a session's running token and cost totals.
type SessionCost struct {
	PromptTokens        int64
	CompletionTokens    int64
	CacheReadTokens     int64
	CacheCreationTokens int64
	EstimatedCostUSD    float64
	SubscriptionCostUSD float64
	HasUnpriced         bool
}

// CostSummary is the chat cost over a 30-day window and the window before it.
type CostSummary struct {
	// Last30d sums each session's cost (a chat's estimate, a blueprint's
	// recorded spend, 0 until recorded) for sessions last active in the window.
	Last30d float64
	// Prior30d is the same sum over the equal-width window before.
	Prior30d float64
	// SubscriptionLast30d is the part of Last30d that is an API-equivalent
	// subscription estimate, never above a session's own cost.
	SubscriptionLast30d float64
	// Series30d holds one daily sum per day of the window, index 0 the first
	// day, 0.0 for days with no sessions.
	Series30d []float64
	// HasUnpriced is true when a session in the window used a model with no
	// gateway cost and no price, which Last30d leaves out.
	HasUnpriced bool
}

// Store persists chat sessions and messages. Implementations must be
// safe for concurrent use.
type Store interface {
	CreateSession(ctx context.Context, s Session) error
	GetSession(ctx context.Context, id string) (Session, error)
	ListSessions(ctx context.Context, filter SessionFilter) ([]Session, error)
	UpdateSession(ctx context.Context, s Session) error

	// DeleteSession removes the session identified by id. Before the live
	// record is removed, its cost data and the metadata required for
	// AggregateCost are preserved so that AggregateCost continues to reflect
	// accurate historical spend across deleted sessions. Associated messages
	// are dropped atomically with the session. Deleting a non-existent or
	// already-deleted id is a no-op.
	DeleteSession(ctx context.Context, id string) error

	// SetRehydrationActive flips the rehydration_active flag on a session
	// row without rewriting the rest of the columns. When active is true,
	// rehydration_started_at is set to startedAt; when false it is cleared
	// to NULL. Returns ErrSessionNotFound if no row matches.
	SetRehydrationActive(ctx context.Context, sessionID string, active bool, startedAt time.Time) error

	// UpdateContextTokens stamps the context-window usage from the most
	// recent Claude turn onto the session row. updatedAt is the backend-side
	// timestamp of the usage event. Returns ErrSessionNotFound if no row
	// matches.
	UpdateContextTokens(ctx context.Context, sessionID string, tokens int64, updatedAt time.Time) error

	// IncrementSessionCost atomically adds the supplied token deltas and cost
	// to the session row using a single UPDATE … RETURNING statement. This is
	// race-free even under concurrent increments because the DB performs the
	// arithmetic, not the caller. Returns the new running totals. Returns
	// ErrSessionNotFound when no row matches (errors.Is(err, sql.ErrNoRows)).
	// dSubscriptionCost is the subscription-priced share of the frame: it is
	// added to the all-usage cost and to the subscription total, so pass 0 in
	// dCost for a frame that is all subscription. unpriced sets the session's
	// HasUnpriced flag; false never clears it.
	IncrementSessionCost(ctx context.Context, sessionID string,
		dPrompt, dCompletion, dCacheRead, dCacheCreation int64,
		dCost, dSubscriptionCost float64, unpriced bool, model string,
	) (SessionCost, error)

	// UpdateSessionTitle writes only the title column without touching the
	// rest of the session row. Used by the AppendMessage auto-title path so
	// a concurrent OpenSession/MarkActive between the title-read and the
	// title-write cannot have its ContainerID/Status/Workspace overwritten
	// by a stale snapshot. Returns ErrSessionNotFound if no row matches.
	UpdateSessionTitle(ctx context.Context, sessionID, title string) error

	// UpdateSessionCostCap writes only the cost_cap_usd column. Returns
	// ErrSessionNotFound if no row matches.
	UpdateSessionCostCap(ctx context.Context, sessionID string, capUSD float64) error

	// UpdateSessionPinned writes only the pinned column. Returns
	// ErrSessionNotFound if no row matches.
	UpdateSessionPinned(ctx context.Context, sessionID string, pinned bool) error

	// UpdateSessionSpend writes only the spent_usd column. Returns
	// ErrSessionNotFound if no row matches.
	UpdateSessionSpend(ctx context.Context, sessionID string, spentUSD float64) error

	// UpdateSessionWaiting writes only the waiting columns; "" clears both,
	// and a set keeps waiting_since while already waiting. changed is false
	// for a no-op and for a missing row.
	UpdateSessionWaiting(ctx context.Context, sessionID, kind string, at time.Time) (changed bool, err error)

	// UpdateSessionMode writes only the mode column. Returns
	// ErrSessionNotFound if no row matches.
	UpdateSessionMode(ctx context.Context, sessionID, mode string) error

	AppendMessage(ctx context.Context, m Message) (int64, error)
	ListMessages(ctx context.Context, sessionID string, sinceSeq int64, limit int) ([]Message, error)

	// LastSeqOfKind returns the newest seq of a message of the given kind in
	// the session, or 0 when there is none.
	LastSeqOfKind(ctx context.Context, sessionID, kind string) (int64, error)

	// ClearTranscriptAtomic marks all prior messages as rehydration_phase=1
	// and inserts the divider message in a single database transaction. If
	// either operation fails the transaction is rolled back, leaving the
	// transcript unchanged. Returns the number of rows marked plus the
	// inserted divider message (with its assigned ID).
	ClearTranscriptAtomic(ctx context.Context, sessionID string, divider Message) (markedCount int64, inserted Message, err error)

	// ListMessagesTail returns the newest limit messages for sessionID in
	// chronological (ASC) order. Used by buildResume so rehydration payloads
	// reflect recent context rather than oldest, and by the REST bootstrap
	// (tail=1) as the newest-first history page. limit <= 0 returns nil.
	ListMessagesTail(ctx context.Context, sessionID string, limit int) ([]Message, error)

	// ListMessagesBefore returns the newest limit messages with seq strictly
	// less than beforeSeq, in chronological (ASC) order. Backward keyset
	// pagination for lazy history loading (uses the UNIQUE(session_id, seq)
	// index). limit <= 0 returns nil.
	ListMessagesBefore(ctx context.Context, sessionID string, beforeSeq int64, limit int) ([]Message, error)

	// MaxSeq returns the largest seq for a session, or 0 if no messages exist.
	// Used by the Manager to seed monotonic seq assignment after restart
	// without scanning the full transcript.
	MaxSeq(ctx context.Context, sessionID string) (int64, error)

	// CountSessionsByStatus returns the number of chat-kind sessions whose
	// status is one of the supplied values; the limit bounds containers, and
	// architect sessions run none. Used by openCold to enforce MaxConcurrent
	// without fetching full rows just for len().
	CountSessionsByStatus(ctx context.Context, statuses ...Status) (int, error)

	// AggregateCost returns cost aggregates over the supplied time windows:
	// [since, until) and the prior window of equal width ending at since. The
	// caller is responsible for aligning since/until to UTC midnight
	// boundaries; no boundary adjustment is performed here.
	AggregateCost(ctx context.Context, since, until time.Time) (CostSummary, error)

	Close() error
}

// SessionFilter narrows ListSessions.
type SessionFilter struct {
	Kind      SessionKind
	Project   string
	Status    Status
	CreatedBy string
	// RehydrationActive, when non-nil, restricts results to rows where
	// rehydration_active matches the pointed value. Used by the reaper
	// to find sessions whose rehydration phase needs forcing off.
	RehydrationActive *bool
	// LastActiveBefore, when non-zero, restricts results to rows where
	// last_active is strictly older than this time.
	LastActiveBefore time.Time
	// RehydrationStartedBefore, when non-zero, restricts results to rows
	// where rehydration_started_at is strictly older than this time. Used by
	// the reaper instead of LastActiveBefore to detect stale rehydration
	// phases without being fooled by user typing that keeps LastActive fresh.
	RehydrationStartedBefore time.Time
	// Limit, when > 0, caps the number of rows returned (ORDER BY
	// last_active DESC). Zero means no limit.
	Limit int
}
