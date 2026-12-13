package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	protocol "github.com/mhersson/contextmatrix-protocol"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mhersson/contextmatrix/internal/chat"
	"github.com/mhersson/contextmatrix/internal/clock"
	"github.com/mhersson/contextmatrix/internal/sqliteutil"
)

func TestOpen_CreatesSchema(t *testing.T) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "chats.db")
	s, err := Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })

	ctx := context.Background()
	sess := chat.Session{
		ID:         chat.NewID(),
		Title:      "test",
		Project:    "alpha",
		Status:     chat.StatusCold,
		CreatedAt:  time.Now().UTC().Truncate(time.Second),
		LastActive: time.Now().UTC().Truncate(time.Second),
		CreatedBy:  "human:web-abc",
	}
	require.NoError(t, s.CreateSession(ctx, sess))

	got, err := s.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	assert.Equal(t, sess.Title, got.Title)
	assert.Equal(t, sess.Project, got.Project)
	assert.Equal(t, sess.Status, got.Status)
	assert.Equal(t, sess.CreatedBy, got.CreatedBy)
}

func TestOpen_IsIdempotent(t *testing.T) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "chats.db")
	s1, err := Open(dbPath)
	require.NoError(t, err)
	require.NoError(t, s1.Close())

	s2, err := Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s2.Close() })
}

func TestAppendAndList_Messages(t *testing.T) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "chats.db")
	s, err := Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })

	ctx := context.Background()
	sess := chat.Session{
		ID: chat.NewID(), Title: "t", Status: chat.StatusActive,
		CreatedAt: time.Now().UTC(), LastActive: time.Now().UTC(),
		CreatedBy: "human:web-x",
	}
	require.NoError(t, s.CreateSession(ctx, sess))

	for i, body := range []string{"hello", "world", "claude"} {
		seq, err := s.AppendMessage(ctx, chat.Message{
			SessionID: sess.ID,
			Seq:       int64(i + 1),
			Role:      chat.RoleUser,
			Content:   `{"text":"` + body + `"}`,
			CreatedAt: time.Now().UTC(),
		})
		require.NoError(t, err)
		assert.Equal(t, int64(i+1), seq)
	}

	msgs, err := s.ListMessages(ctx, sess.ID, 0, 100)
	require.NoError(t, err)
	require.Len(t, msgs, 3)
	assert.Equal(t, int64(1), msgs[0].Seq)
	assert.Equal(t, int64(3), msgs[2].Seq)

	msgs2, err := s.ListMessages(ctx, sess.ID, 1, 100)
	require.NoError(t, err)
	require.Len(t, msgs2, 2)
	assert.Equal(t, int64(2), msgs2[0].Seq)
}

func TestDeleteSession_CascadesMessages(t *testing.T) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "chats.db")
	s, err := Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })

	ctx := context.Background()
	sess := chat.Session{
		ID: chat.NewID(), Title: "t", Status: chat.StatusCold,
		CreatedAt: time.Now().UTC(), LastActive: time.Now().UTC(), CreatedBy: "x",
	}
	require.NoError(t, s.CreateSession(ctx, sess))
	_, err = s.AppendMessage(ctx, chat.Message{SessionID: sess.ID, Seq: 1, Role: chat.RoleUser, Content: "{}", CreatedAt: time.Now().UTC()})
	require.NoError(t, err)

	require.NoError(t, s.DeleteSession(ctx, sess.ID))
	msgs, err := s.ListMessages(ctx, sess.ID, 0, 100)
	require.NoError(t, err)
	assert.Empty(t, msgs)
}

// TestStore_OpenRelativePath verifies the store opens cleanly when given a
// path relative to the current working directory. This is the scenario that
// a url.URL-based DSN would break (it would produce `file://chats.db?...`,
// which modernc/sqlite rejects at first query).
func TestStore_OpenRelativePath(t *testing.T) {
	// Not parallel: mutates the process-wide working directory.
	dir := t.TempDir()

	origWD, err := os.Getwd()
	require.NoError(t, err)

	require.NoError(t, os.Chdir(dir))

	t.Cleanup(func() { _ = os.Chdir(origWD) })

	s, err := Open("chats.db")
	require.NoError(t, err)

	t.Cleanup(func() { _ = s.Close() })

	// Smoke-test that the database is actually usable, not just open.
	ctx := context.Background()
	sess := chat.Session{
		ID:         chat.NewID(),
		Title:      "relpath",
		Status:     chat.StatusCold,
		CreatedAt:  time.Now().UTC().Truncate(time.Second),
		LastActive: time.Now().UTC().Truncate(time.Second),
		CreatedBy:  "human:test",
	}
	require.NoError(t, s.CreateSession(ctx, sess))

	got, err := s.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	assert.Equal(t, sess.ID, got.ID)
}

func TestStore_ListMessagesTail_ReturnsNewestNInChronologicalOrder(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "chats.db")
	store, err := Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	ctx := context.Background()
	sessionID := chat.NewID()
	require.NoError(t, store.CreateSession(ctx, chat.Session{
		ID:         sessionID,
		Title:      "tail-test",
		Status:     chat.StatusCold,
		CreatedAt:  time.Now().UTC().Truncate(time.Second),
		LastActive: time.Now().UTC().Truncate(time.Second),
		CreatedBy:  "human:test",
	}))

	// Insert 50 messages with seq 1..50.
	for i := 1; i <= 50; i++ {
		_, err := store.AppendMessage(ctx, chat.Message{
			SessionID: sessionID,
			Seq:       int64(i),
			Role:      chat.RoleUser,
			Content:   fmt.Sprintf(`{"text":"m%d"}`, i),
			CreatedAt: time.Now().UTC().Truncate(time.Second),
		})
		require.NoError(t, err)
	}

	msgs, err := store.ListMessagesTail(ctx, sessionID, 10)
	require.NoError(t, err)
	require.Len(t, msgs, 10)

	// Newest 10 are seq 41..50, returned in ASC order.
	for i, m := range msgs {
		require.Equal(t, int64(41+i), m.Seq, "row %d", i)
	}
}

func TestStore_ListMessagesBefore_ReturnsNewestNBelowBoundInASC(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "chats.db")
	store, err := Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	ctx := context.Background()
	sessionID := newTestSession(t, store)

	for i := 1; i <= 50; i++ {
		_, err := store.AppendMessage(ctx, chat.Message{
			SessionID: sessionID,
			Seq:       int64(i),
			Role:      chat.RoleUser,
			Content:   fmt.Sprintf(`{"text":"m%d"}`, i),
			CreatedAt: time.Now().UTC().Truncate(time.Second),
		})
		require.NoError(t, err)
	}

	// Newest 10 strictly below 41 are 31..40, ASC.
	msgs, err := store.ListMessagesBefore(ctx, sessionID, 41, 10)
	require.NoError(t, err)
	require.Len(t, msgs, 10)

	for i, m := range msgs {
		require.Equal(t, int64(31+i), m.Seq, "row %d", i)
	}
}

func TestStore_ListMessagesBefore_Boundaries(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "chats.db")
	store, err := Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	ctx := context.Background()
	sessionID := newTestSession(t, store)

	for i := 1; i <= 50; i++ {
		_, err := store.AppendMessage(ctx, chat.Message{
			SessionID: sessionID,
			Seq:       int64(i),
			Role:      chat.RoleUser,
			Content:   fmt.Sprintf(`{"text":"m%d"}`, i),
			CreatedAt: time.Now().UTC().Truncate(time.Second),
		})
		require.NoError(t, err)
	}

	tests := []struct {
		name      string
		beforeSeq int64
		limit     int
		wantSeqs  []int64
	}{
		{name: "below first seq is empty", beforeSeq: 1, limit: 10, wantSeqs: nil},
		{name: "bound 2 returns only seq 1", beforeSeq: 2, limit: 10, wantSeqs: []int64{1}},
		{name: "bound above max behaves as tail", beforeSeq: 1000, limit: 3, wantSeqs: []int64{48, 49, 50}},
		{name: "zero limit is nil", beforeSeq: 41, limit: 0, wantSeqs: nil},
		{name: "negative limit is nil", beforeSeq: 41, limit: -1, wantSeqs: nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msgs, err := store.ListMessagesBefore(ctx, sessionID, tt.beforeSeq, tt.limit)
			require.NoError(t, err)
			require.Len(t, msgs, len(tt.wantSeqs))

			for i, m := range msgs {
				assert.Equal(t, tt.wantSeqs[i], m.Seq, "row %d", i)
			}
		})
	}
}

func TestStore_ListMessagesBefore_SessionIsolation(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "chats.db")
	store, err := Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	ctx := context.Background()
	sessionA := newTestSession(t, store)
	sessionB := newTestSession(t, store)

	for i := 1; i <= 5; i++ {
		for _, sid := range []string{sessionA, sessionB} {
			_, err := store.AppendMessage(ctx, chat.Message{
				SessionID: sid,
				Seq:       int64(i),
				Role:      chat.RoleUser,
				Content:   fmt.Sprintf(`{"text":"%s-m%d"}`, sid, i),
				CreatedAt: time.Now().UTC().Truncate(time.Second),
			})
			require.NoError(t, err)
		}
	}

	msgs, err := store.ListMessagesBefore(ctx, sessionA, 6, 10)
	require.NoError(t, err)
	require.Len(t, msgs, 5)

	for _, m := range msgs {
		assert.Equal(t, sessionA, m.SessionID)
	}
}

// newTestSession is a helper that creates a minimal session and returns its ID.
func newTestSession(t *testing.T, store *Store) string {
	t.Helper()

	ctx := context.Background()
	sessionID := chat.NewID()
	require.NoError(t, store.CreateSession(ctx, chat.Session{
		ID:         sessionID,
		Title:      "test",
		Status:     chat.StatusCold,
		CreatedAt:  time.Now().UTC().Truncate(time.Second),
		LastActive: time.Now().UTC().Truncate(time.Second),
		CreatedBy:  "human:test",
	}))

	return sessionID
}

func TestIncrementSessionCost_HappyPath(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "chats.db")
	store, err := Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	ctx := context.Background()
	sessionID := newTestSession(t, store)

	// First frame: 100 prompt, 50 completion, 200 cache_read, 10 cache_creation, $0.01
	got, err := store.IncrementSessionCost(ctx, sessionID, 100, 50, 200, 10, 0.01, 0, false, "claude-sonnet-4-6")
	require.NoError(t, err)
	assert.Equal(t, int64(100), got.PromptTokens)
	assert.Equal(t, int64(50), got.CompletionTokens)
	assert.Equal(t, int64(200), got.CacheReadTokens)
	assert.Equal(t, int64(10), got.CacheCreationTokens)
	assert.InDelta(t, 0.01, got.EstimatedCostUSD, 1e-9)

	// Second frame: another 100 prompt, 50 completion - totals double.
	got, err = store.IncrementSessionCost(ctx, sessionID, 100, 50, 0, 0, 0.01, 0, false, "claude-sonnet-4-6")
	require.NoError(t, err)
	assert.Equal(t, int64(200), got.PromptTokens)
	assert.Equal(t, int64(100), got.CompletionTokens)
	assert.Equal(t, int64(200), got.CacheReadTokens)
	assert.Equal(t, int64(10), got.CacheCreationTokens)
	assert.InDelta(t, 0.02, got.EstimatedCostUSD, 1e-9)

	// Verify the row also reflects the totals via GetSession.
	sess, err := store.GetSession(ctx, sessionID)
	require.NoError(t, err)
	assert.Equal(t, int64(200), sess.PromptTokens)
	assert.Equal(t, int64(100), sess.CompletionTokens)
	assert.InDelta(t, 0.02, sess.EstimatedCostUSD, 1e-9)
}

func TestIncrementSessionCost_NotFound(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "chats.db")
	store, err := Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	ctx := context.Background()
	_, err = store.IncrementSessionCost(ctx, "nonexistent-session", 100, 50, 0, 0, 0.01, 0, false, "claude-sonnet-4-6")
	require.ErrorIs(t, err, chat.ErrSessionNotFound)
}

func TestIncrementSessionCost_ConcurrentIncrementsAreRaceFree(t *testing.T) {
	// N goroutines each increment by 1 token and $0.001. The final totals must
	// equal N×1 and N×0.001 exactly, proving the UPDATE is atomic.
	const N = 20

	dbPath := filepath.Join(t.TempDir(), "chats.db")
	store, err := Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	ctx := context.Background()
	sessionID := newTestSession(t, store)

	var wg sync.WaitGroup
	for range N {
		wg.Go(func() {
			_, err := store.IncrementSessionCost(ctx, sessionID, 1, 0, 0, 0, 0.001, 0, false, "claude-sonnet-4-6")
			assert.NoError(t, err)
		})
	}

	wg.Wait()

	sess, err := store.GetSession(ctx, sessionID)
	require.NoError(t, err)
	assert.Equal(t, int64(N), sess.PromptTokens, "all increments must be visible")
	assert.InDelta(t, float64(N)*0.001, sess.EstimatedCostUSD, 1e-6)
}

func TestIncrementSessionCost_EmptyModelPreservesExisting(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "chats.db")
	store, err := Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	ctx := context.Background()

	// Seed session with a known model.
	sessionID := chat.NewID()
	require.NoError(t, store.CreateSession(ctx, chat.Session{
		ID:         sessionID,
		Title:      "model-preserve-test",
		Status:     chat.StatusCold,
		CreatedAt:  time.Now().UTC().Truncate(time.Second),
		LastActive: time.Now().UTC().Truncate(time.Second),
		CreatedBy:  "human:test",
		Model:      "claude-sonnet-4-6",
	}))

	// Call with empty model - existing column value must be preserved.
	_, err = store.IncrementSessionCost(ctx, sessionID, 10, 5, 0, 0, 0.001, 0, false, "")
	require.NoError(t, err)

	sess, err := store.GetSession(ctx, sessionID)
	require.NoError(t, err)
	assert.Equal(t, "claude-sonnet-4-6", sess.Model, "empty model must not overwrite existing value")

	// Call with a real model - column must be updated.
	_, err = store.IncrementSessionCost(ctx, sessionID, 10, 5, 0, 0, 0.001, 0, false, "claude-opus-4-7")
	require.NoError(t, err)

	sess, err = store.GetSession(ctx, sessionID)
	require.NoError(t, err)
	assert.Equal(t, "claude-opus-4-7", sess.Model, "non-empty model must update the column")
}

// newTestSessionAtTime creates a session with a specific last_active timestamp.
func newTestSessionAtTime(t *testing.T, store *Store, lastActive time.Time, cost float64) string {
	t.Helper()

	ctx := context.Background()
	sessionID := chat.NewID()
	now := time.Now().UTC().Truncate(time.Second)
	require.NoError(t, store.CreateSession(ctx, chat.Session{
		ID:         sessionID,
		Title:      "test-cost",
		Status:     chat.StatusCold,
		CreatedAt:  now,
		LastActive: lastActive,
		CreatedBy:  "human:test",
	}))

	if cost > 0 {
		_, err := store.IncrementSessionCost(ctx, sessionID, 10, 5, 0, 0, cost, 0, false, "claude-sonnet-4-6")
		require.NoError(t, err)
	}

	return sessionID
}

func TestAggregateCost_HappyPath(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "chats.db")
	store, err := Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	ctx := context.Background()

	// Use a fixed "now" for deterministic bucket indices.
	now := time.Date(2026, 5, 22, 14, 0, 0, 0, time.UTC)
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	until := todayStart.Add(24 * time.Hour)
	since := todayStart.AddDate(0, 0, -29)

	// Session A: today (last_active = now-2h). Cost $1.00. -> series[29]
	newTestSessionAtTime(t, store, now.Add(-2*time.Hour), 1.00)

	// Session B: 10 days ago. Cost $2.00. -> series[19] (29-10)
	newTestSessionAtTime(t, store, todayStart.Add(-10*24*time.Hour).Add(6*time.Hour), 2.00)

	// Session C: 20 days ago. Cost $3.00. -> series[9] (29-20)
	newTestSessionAtTime(t, store, todayStart.Add(-20*24*time.Hour).Add(6*time.Hour), 3.00)

	sum, err := store.AggregateCost(ctx, since, until)
	require.NoError(t, err)

	last30d, prior30d, series30d := sum.Last30d, sum.Prior30d, sum.Series30d

	// Total last30d = 1 + 2 + 3 = 6
	assert.InDelta(t, 6.00, last30d, 1e-9, "last30d should be sum of all three")
	assert.InDelta(t, 0.0, prior30d, 1e-9, "prior30d should be 0")

	require.Len(t, series30d, 30)
	assert.InDelta(t, 1.00, series30d[29], 1e-9, "today's session at series[29]")
	assert.InDelta(t, 2.00, series30d[19], 1e-9, "10-days-ago session at series[19]")
	assert.InDelta(t, 3.00, series30d[9], 1e-9, "20-days-ago session at series[9]")

	// All other buckets zero.
	for i, v := range series30d {
		if i != 9 && i != 19 && i != 29 {
			assert.InDelta(t, 0.0, v, 1e-9, "bucket %d should be zero", i)
		}
	}

	// sum(series30d) must equal last30d.
	var seriesSum float64
	for _, v := range series30d {
		seriesSum += v
	}

	assert.InDelta(t, last30d, seriesSum, 1e-9, "sum(series30d) must equal last30d")
}

func TestAggregateCost_Empty(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "chats.db")
	store, err := Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	ctx := context.Background()
	now := time.Date(2026, 5, 22, 14, 0, 0, 0, time.UTC)
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	until := todayStart.Add(24 * time.Hour)
	since := todayStart.AddDate(0, 0, -29)

	sum, err := store.AggregateCost(ctx, since, until)
	require.NoError(t, err)

	last30d, prior30d, series30d := sum.Last30d, sum.Prior30d, sum.Series30d

	assert.InDelta(t, 0.0, last30d, 1e-9)
	assert.InDelta(t, 0.0, prior30d, 1e-9)
	require.Len(t, series30d, 30)

	for i, v := range series30d {
		assert.InDelta(t, 0.0, v, 1e-9, "bucket %d should be zero", i)
	}
}

func TestAggregateCost_PriorPeriod(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "chats.db")
	store, err := Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	ctx := context.Background()
	now := time.Date(2026, 5, 22, 14, 0, 0, 0, time.UTC)
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	until := todayStart.Add(24 * time.Hour)
	since := todayStart.AddDate(0, 0, -29)

	// Session 35 days ago - in the prior window (since-30..since).
	newTestSessionAtTime(t, store, todayStart.Add(-35*24*time.Hour).Add(6*time.Hour), 5.00)

	sum, err := store.AggregateCost(ctx, since, until)
	require.NoError(t, err)

	last30d, prior30d, series30d := sum.Last30d, sum.Prior30d, sum.Series30d

	assert.InDelta(t, 0.0, last30d, 1e-9, "last30d should be 0 (session is outside window)")
	assert.InDelta(t, 5.0, prior30d, 1e-9, "prior30d should capture the 35-day-old session")

	require.Len(t, series30d, 30)

	for i, v := range series30d {
		assert.InDelta(t, 0.0, v, 1e-9, "series bucket %d should be zero", i)
	}
}

// TestDeleteSession_ArchivesBehavior covers the archive-on-delete contract.
func TestDeleteSession_ArchivesBehavior(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "chats.db")
	store, err := Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	ctx := context.Background()

	now := time.Date(2026, 5, 22, 14, 0, 0, 0, time.UTC).Truncate(time.Second)
	sessionID := chat.NewID()
	require.NoError(t, store.CreateSession(ctx, chat.Session{
		ID:         sessionID,
		Title:      "archive-test",
		Project:    "myproject",
		Status:     chat.StatusCold,
		CreatedAt:  now,
		LastActive: now,
		CreatedBy:  "human:test",
		Model:      "claude-sonnet-4-6",
	}))
	// Add cost so we can assert it's preserved in the archive.
	_, err = store.IncrementSessionCost(ctx, sessionID, 100, 50, 20, 10, 0.042, 0, false, "claude-sonnet-4-6")
	require.NoError(t, err)

	// Append a message so we can verify CASCADE.
	_, err = store.AppendMessage(ctx, chat.Message{
		SessionID: sessionID, Seq: 1, Role: chat.RoleUser,
		Content: "{}", CreatedAt: now,
	})
	require.NoError(t, err)

	beforeDelete := time.Now().UTC().Unix()

	require.NoError(t, store.DeleteSession(ctx, sessionID))

	afterDelete := time.Now().UTC().Unix()

	// chat_sessions row gone.
	var sessionCount int
	require.NoError(t, store.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM chat_sessions WHERE id = ?`, sessionID,
	).Scan(&sessionCount))
	assert.Equal(t, 0, sessionCount, "chat_sessions row must be gone after delete")

	// chat_messages rows gone (CASCADE).
	var msgCount int
	require.NoError(t, store.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM chat_messages WHERE session_id = ?`, sessionID,
	).Scan(&msgCount))
	assert.Equal(t, 0, msgCount, "chat_messages must be cascade-deleted")

	// Archive row present with correct cost fields.
	var (
		archPrompt, archCompletion, archCacheRead, archCacheCreation int64
		archCost                                                     float64
		archDeletedAt                                                int64
	)
	require.NoError(t, store.db.QueryRowContext(ctx,
		`SELECT prompt_tokens, completion_tokens, cache_read_tokens,
		        cache_creation_tokens, estimated_cost_usd, deleted_at
		 FROM chat_cost_archive WHERE id = ?`, sessionID,
	).Scan(&archPrompt, &archCompletion, &archCacheRead, &archCacheCreation, &archCost, &archDeletedAt))

	assert.Equal(t, int64(100), archPrompt)
	assert.Equal(t, int64(50), archCompletion)
	assert.Equal(t, int64(20), archCacheRead)
	assert.Equal(t, int64(10), archCacheCreation)
	assert.InDelta(t, 0.042, archCost, 1e-9)
	assert.GreaterOrEqual(t, archDeletedAt, beforeDelete)
	assert.LessOrEqual(t, archDeletedAt, afterDelete)

	// GetSession, ListSessions, CountSessionsByStatus no longer see the id.
	_, err = store.GetSession(ctx, sessionID)
	require.ErrorIs(t, err, chat.ErrSessionNotFound)

	sessions, err := store.ListSessions(ctx, chat.SessionFilter{})
	require.NoError(t, err)

	for _, s := range sessions {
		assert.NotEqual(t, sessionID, s.ID)
	}

	count, err := store.CountSessionsByStatus(ctx, chat.StatusCold, chat.StatusActive)
	require.NoError(t, err)
	assert.Equal(t, 0, count)
}

func TestDeleteSession_NonExistentIsNoOp(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "chats.db")
	store, err := Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	ctx := context.Background()
	require.NoError(t, store.DeleteSession(ctx, "does-not-exist"))

	// No archive row created.
	var n int
	require.NoError(t, store.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM chat_cost_archive WHERE id = ?`, "does-not-exist",
	).Scan(&n))
	assert.Equal(t, 0, n)
}

func TestDeleteSession_IdempotentDoubleDelete(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "chats.db")
	store, err := Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	sessionID := chat.NewID()
	require.NoError(t, store.CreateSession(ctx, chat.Session{
		ID: sessionID, Title: "dbl", Status: chat.StatusCold,
		CreatedAt: now, LastActive: now, CreatedBy: "human:test",
	}))
	_, err = store.IncrementSessionCost(ctx, sessionID, 10, 5, 0, 0, 0.01, 0, false, "claude-sonnet-4-6")
	require.NoError(t, err)

	require.NoError(t, store.DeleteSession(ctx, sessionID))

	// Second delete: the source SELECT finds no chat_sessions row (hard-deleted
	// above), so the INSERT is a silent no-op; the existing archive row is
	// untouched. ON CONFLICT does NOT fire in this path - see
	// TestDeleteSession_ReinsertedIDPreservesArchive for that case.
	require.NoError(t, store.DeleteSession(ctx, sessionID))

	// Exactly one archive row.
	var n int
	require.NoError(t, store.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM chat_cost_archive WHERE id = ?`, sessionID,
	).Scan(&n))
	assert.Equal(t, 1, n)
}

// TestDeleteSession_ReinsertedIDPreservesArchive exercises the ON CONFLICT(id)
// DO NOTHING clause in DeleteSession. It pre-inserts a row into chat_cost_archive
// with a sentinel cost and deleted_at, then creates a chat_sessions row with the
// same id and a different cost. When DeleteSession runs, the INSERT … SELECT
// finds the source row but the id already exists in the archive, so ON CONFLICT
// fires and the original archive values are preserved.
func TestDeleteSession_ReinsertedIDPreservesArchive(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "chats.db")
	store, err := Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	ctx := context.Background()
	id := chat.NewID()
	now := time.Now().UTC().Truncate(time.Second)

	const sentinelCost = 7.77

	sentinelDeletedAt := int64(1_700_000_000) // fixed Unix timestamp as sentinel

	// Step 1: Pre-insert a row directly into chat_cost_archive with sentinel values.
	_, err = store.db.ExecContext(ctx, `
		INSERT INTO chat_cost_archive
			(id, project, model, last_active,
			 prompt_tokens, completion_tokens, cache_read_tokens,
			 cache_creation_tokens, estimated_cost_usd, deleted_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, "test-project", "claude-sonnet-4-6", now.Unix(),
		100, 50, 10, 5, sentinelCost, sentinelDeletedAt,
	)
	require.NoError(t, err)

	// Step 2: Create a chat_sessions row with the SAME id and a clearly different cost.
	require.NoError(t, store.CreateSession(ctx, chat.Session{
		ID: id, Title: "reinsertion-test", Status: chat.StatusCold,
		CreatedAt: now, LastActive: now, CreatedBy: "human:test",
	}))
	_, err = store.IncrementSessionCost(ctx, id, 200, 100, 0, 0, 99.99, 0, false, "claude-sonnet-4-6")
	require.NoError(t, err)

	// Step 3: DeleteSession - INSERT … SELECT finds the source row AND the id
	// already exists in chat_cost_archive, so ON CONFLICT(id) DO NOTHING fires.
	require.NoError(t, store.DeleteSession(ctx, id))

	// Step 4: Assert the archive row retains the original sentinel values.
	var count int
	require.NoError(t, store.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM chat_cost_archive WHERE id = ?`, id,
	).Scan(&count))
	assert.Equal(t, 1, count, "exactly one archive row")

	var (
		gotCost      float64
		gotDeletedAt int64
	)
	require.NoError(t, store.db.QueryRowContext(ctx,
		`SELECT estimated_cost_usd, deleted_at FROM chat_cost_archive WHERE id = ?`, id,
	).Scan(&gotCost, &gotDeletedAt))
	assert.InDelta(t, sentinelCost, gotCost, 0.001, "archive cost must be the original sentinel, not the session cost")
	assert.Equal(t, sentinelDeletedAt, gotDeletedAt, "archive deleted_at must be the original sentinel, not updated")

	// The chat_sessions row must be gone.
	var sessionCount int
	require.NoError(t, store.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM chat_sessions WHERE id = ?`, id,
	).Scan(&sessionCount))
	assert.Equal(t, 0, sessionCount, "chat_sessions row must be hard-deleted")
}

// TestAggregateCost_IncludesArchivedSessions checks that deleted sessions
// contribute to all three aggregate outputs.
func TestAggregateCost_IncludesArchivedSessions(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "chats.db")
	store, err := Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	ctx := context.Background()

	now := time.Date(2026, 5, 22, 14, 0, 0, 0, time.UTC)
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	until := todayStart.Add(24 * time.Hour)
	since := todayStart.AddDate(0, 0, -29)

	// Live session: today, $1.00.
	newTestSessionAtTime(t, store, now.Add(-2*time.Hour), 1.00)

	// Session to delete: 10 days ago, $2.00. -> series[19]
	tenDaysAgo := todayStart.Add(-10 * 24 * time.Hour).Add(6 * time.Hour)
	idToDelete := newTestSessionAtTime(t, store, tenDaysAgo, 2.00)

	// Session to delete in prior window: 35 days ago, $5.00.
	thirtyFiveDaysAgo := todayStart.Add(-35 * 24 * time.Hour).Add(6 * time.Hour)
	idToDeletePrior := newTestSessionAtTime(t, store, thirtyFiveDaysAgo, 5.00)

	// Delete both sessions so they move to the archive.
	require.NoError(t, store.DeleteSession(ctx, idToDelete))
	require.NoError(t, store.DeleteSession(ctx, idToDeletePrior))

	sum, err := store.AggregateCost(ctx, since, until)
	require.NoError(t, err)

	last30d, prior30d, series30d := sum.Last30d, sum.Prior30d, sum.Series30d

	// last30d must include live ($1) + archived ($2) = $3.
	assert.InDelta(t, 3.00, last30d, 1e-9, "last30d must include archived session")

	// prior30d must include archived $5.
	assert.InDelta(t, 5.00, prior30d, 1e-9, "prior30d must include archived session")

	require.Len(t, series30d, 30)

	// series[29] = today's live session $1.
	assert.InDelta(t, 1.00, series30d[29], 1e-9, "today bucket")
	// series[19] = 10-days-ago archived session $2.
	assert.InDelta(t, 2.00, series30d[19], 1e-9, "10-days-ago archived bucket")

	// sum(series30d) must equal last30d.
	var seriesSum float64
	for _, v := range series30d {
		seriesSum += v
	}

	assert.InDelta(t, last30d, seriesSum, 1e-9, "sum(series30d) must equal last30d")
}

// sessionRow builds a minimal valid cold chat session with the given ID.
func sessionRow(id string) chat.Session {
	now := time.Now().UTC().Truncate(time.Second)

	return chat.Session{
		ID:         id,
		Title:      "test",
		Status:     chat.StatusCold,
		CreatedAt:  now,
		LastActive: now,
		CreatedBy:  "human:test",
	}
}

func TestSession_KindModeCostCapRoundTrip(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	sess := sessionRow("BP1")
	sess.Kind = chat.KindArchitect
	sess.Mode = "yolo"
	sess.CostCapUSD = 7.25
	sess.Workspace = []string{"alpha", "beta"}
	require.NoError(t, s.CreateSession(ctx, sess))

	got, err := s.GetSession(ctx, "BP1")
	require.NoError(t, err)
	assert.Equal(t, chat.KindArchitect, got.Kind)
	assert.Equal(t, "yolo", got.Mode)
	assert.InDelta(t, 7.25, got.CostCapUSD, 1e-9)
	assert.Equal(t, []string{"alpha", "beta"}, got.Workspace)

	plain := sessionRow("C1")
	require.NoError(t, s.CreateSession(ctx, plain))

	gotPlain, err := s.GetSession(ctx, "C1")
	require.NoError(t, err)
	assert.Equal(t, chat.KindChat, gotPlain.Kind)
}

func TestSession_PlainLanguageRoundTrip(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	bp := sessionRow("BP1")
	bp.Kind = chat.KindArchitect
	bp.Mode = "default"
	bp.PlainLanguage = true
	require.NoError(t, s.CreateSession(ctx, bp))
	require.NoError(t, s.CreateSession(ctx, sessionRow("C1")))

	got, err := s.GetSession(ctx, "BP1")
	require.NoError(t, err)
	assert.True(t, got.PlainLanguage)

	listed, err := s.ListSessions(ctx, chat.SessionFilter{Kind: chat.KindArchitect})
	require.NoError(t, err)
	require.Len(t, listed, 1)
	assert.True(t, listed[0].PlainLanguage)

	// Every open and status flip rewrites the row through UpdateSession.
	got.Status = chat.StatusActive
	require.NoError(t, s.UpdateSession(ctx, got))
	again, err := s.GetSession(ctx, "BP1")
	require.NoError(t, err)
	assert.True(t, again.PlainLanguage)

	chatRow, err := s.GetSession(ctx, "C1")
	require.NoError(t, err)
	assert.False(t, chatRow.PlainLanguage)
}

func TestListSessions_FilterByKind(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	bp := sessionRow("BP1")
	bp.Kind = chat.KindArchitect
	require.NoError(t, s.CreateSession(ctx, bp))
	require.NoError(t, s.CreateSession(ctx, sessionRow("C1")))

	got, err := s.ListSessions(ctx, chat.SessionFilter{Kind: chat.KindArchitect})
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "BP1", got[0].ID)

	all, err := s.ListSessions(ctx, chat.SessionFilter{})
	require.NoError(t, err)
	assert.Len(t, all, 2)
}

func TestCountSessionsByStatus_ExcludesArchitectSessions(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	bp := sessionRow("BP1")
	bp.Kind = chat.KindArchitect
	bp.Status = chat.StatusActive
	require.NoError(t, s.CreateSession(ctx, bp))

	c := sessionRow("C1")
	c.Status = chat.StatusActive
	require.NoError(t, s.CreateSession(ctx, c))

	n, err := s.CountSessionsByStatus(ctx, chat.StatusActive, chat.StatusWarmIdle)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
}

func TestUpdateSessionCostCap_WritesOnlyTheCap(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })

	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	sess := chat.Session{
		ID: chat.NewID(), Title: "keep", Kind: chat.KindArchitect, Status: chat.StatusCold,
		CostCapUSD: 2, CreatedAt: now, LastActive: now, CreatedBy: "human:web-abc",
	}
	require.NoError(t, s.CreateSession(ctx, sess))

	require.NoError(t, s.UpdateSessionCostCap(ctx, sess.ID, 4.5))

	got, err := s.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	assert.InDelta(t, 4.5, got.CostCapUSD, 1e-9)
	assert.Equal(t, "keep", got.Title)

	require.NoError(t, s.UpdateSessionCostCap(ctx, sess.ID, 0))

	got, err = s.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	assert.Zero(t, got.CostCapUSD)

	require.ErrorIs(t, s.UpdateSessionCostCap(ctx, "missing", 1), chat.ErrSessionNotFound)
}

func TestUpdateSessionMode_WritesOnlyTheMode(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })

	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	sess := chat.Session{
		ID: chat.NewID(), Title: "keep", Kind: chat.KindArchitect, Status: chat.StatusCold,
		Mode: "default", CostCapUSD: 2, CreatedAt: now, LastActive: now, CreatedBy: "human:web-abc",
	}
	require.NoError(t, s.CreateSession(ctx, sess))

	require.NoError(t, s.UpdateSessionMode(ctx, sess.ID, "auto+emit"))

	got, err := s.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	assert.Equal(t, "auto+emit", got.Mode)
	assert.Equal(t, "keep", got.Title)
	assert.InDelta(t, 2.0, got.CostCapUSD, 1e-9)
	assert.Equal(t, chat.StatusCold, got.Status)

	require.ErrorIs(t, s.UpdateSessionMode(ctx, "missing", "auto"), chat.ErrSessionNotFound)
}

func TestStore_OriginRoundTripsAndIsUnique(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	newSess := func(origin string, seq int64) chat.Session {
		return chat.Session{
			ID: chat.NewID(), Title: "t", Status: chat.StatusCold, Kind: chat.KindArchitect,
			CreatedAt: time.Now().UTC(), LastActive: time.Now().UTC(), CreatedBy: "human:web-x",
			OriginChat: origin, OriginSeq: seq,
		}
	}

	first := newSess("C", 7)
	require.NoError(t, s.CreateSession(ctx, first))

	got, err := s.GetSession(ctx, first.ID)
	require.NoError(t, err)
	assert.Equal(t, "C", got.OriginChat)
	assert.Equal(t, int64(7), got.OriginSeq)

	listed, err := s.ListSessions(ctx, chat.SessionFilter{})
	require.NoError(t, err)
	require.Len(t, listed, 1)
	assert.Equal(t, "C", listed[0].OriginChat)
	assert.Equal(t, int64(7), listed[0].OriginSeq)

	err = s.CreateSession(ctx, newSess("C", 7))
	require.ErrorIs(t, err, chat.ErrHandoffTaken)

	require.NoError(t, s.CreateSession(ctx, newSess("", 0)))
	require.NoError(t, s.CreateSession(ctx, newSess("", 0)))
	require.NoError(t, s.CreateSession(ctx, newSess("C", 8)))

	require.NoError(t, s.DeleteSession(ctx, first.ID))
	require.NoError(t, s.CreateSession(ctx, newSess("C", 7)))
}

func TestStore_LastSeqOfKind(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	mk := func() string {
		sess := chat.Session{
			ID: chat.NewID(), Title: "t", Status: chat.StatusCold,
			CreatedAt: time.Now().UTC(), LastActive: time.Now().UTC(), CreatedBy: "human:web-x",
		}
		require.NoError(t, s.CreateSession(ctx, sess))

		return sess.ID
	}

	id, other := mk(), mk()

	for i, kind := range []string{"handoff", "", "handoff", "handoff_need"} {
		_, err := s.AppendMessage(ctx, chat.Message{
			SessionID: id, Seq: int64(i + 1), Role: chat.RoleSystem, Kind: kind,
			Content: "x", CreatedAt: time.Now().UTC(),
		})
		require.NoError(t, err)
	}

	_, err := s.AppendMessage(ctx, chat.Message{
		SessionID: other, Seq: 1, Role: chat.RoleSystem, Kind: "marker",
		Content: "x", CreatedAt: time.Now().UTC(),
	})
	require.NoError(t, err)

	for kind, want := range map[string]int64{"handoff": 3, "handoff_need": 4, "marker": 0} {
		got, err := s.LastSeqOfKind(ctx, id, kind)
		require.NoError(t, err)
		assert.Equal(t, want, got, kind)
	}
}

func TestUpdateSessionPinned_WritesOnlyThePin(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	last := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)

	sess := sessionRow("P1")
	sess.Status = chat.StatusActive
	sess.ContainerID = "c1"
	sess.LastActive = last
	sess.Title = "keep"
	require.NoError(t, s.CreateSession(ctx, sess))

	require.NoError(t, s.UpdateSessionPinned(ctx, "P1", true))

	got, err := s.GetSession(ctx, "P1")
	require.NoError(t, err)
	assert.True(t, got.Pinned)
	assert.Equal(t, chat.StatusActive, got.Status)
	assert.Equal(t, "c1", got.ContainerID)
	assert.True(t, last.Equal(got.LastActive))
	assert.Equal(t, "keep", got.Title)

	list, err := s.ListSessions(ctx, chat.SessionFilter{})
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.True(t, list[0].Pinned)

	require.NoError(t, s.UpdateSessionPinned(ctx, "P1", false))

	got, err = s.GetSession(ctx, "P1")
	require.NoError(t, err)
	assert.False(t, got.Pinned)

	assert.ErrorIs(t, s.UpdateSessionPinned(ctx, "missing", true), chat.ErrSessionNotFound)
}

func TestUpdateSessionSpend_RecordsAndOverwrites(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	sess := sessionRow("S1")
	sess.Kind = chat.KindArchitect
	require.NoError(t, s.CreateSession(ctx, sess))

	_, err := s.IncrementSessionCost(ctx, "S1", 1, 1, 0, 0, 0.5, 0, false, "m")
	require.NoError(t, err)

	got, err := s.GetSession(ctx, "S1")
	require.NoError(t, err)
	assert.Nil(t, got.SpentUSD)

	require.NoError(t, s.UpdateSessionSpend(ctx, "S1", 1.25))

	got, err = s.GetSession(ctx, "S1")
	require.NoError(t, err)
	require.NotNil(t, got.SpentUSD)
	assert.InDelta(t, 1.25, *got.SpentUSD, 1e-9)
	assert.InDelta(t, 0.5, got.EstimatedCostUSD, 1e-9)

	require.NoError(t, s.UpdateSessionSpend(ctx, "S1", 0))

	got, err = s.GetSession(ctx, "S1")
	require.NoError(t, err)
	require.NotNil(t, got.SpentUSD)
	assert.Zero(t, *got.SpentUSD)

	assert.ErrorIs(t, s.UpdateSessionSpend(ctx, "missing", 1), chat.ErrSessionNotFound)
}

func TestUpdateSessionWaiting(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	sess := sessionRow("W1")
	sess.Kind = chat.KindArchitect
	require.NoError(t, s.CreateSession(ctx, sess))

	waitingOf := func() (string, *time.Time) {
		t.Helper()

		got, err := s.GetSession(ctx, "W1")
		require.NoError(t, err)

		return got.WaitingKind, got.WaitingSince
	}

	first := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)

	changed, err := s.UpdateSessionWaiting(ctx, "W1", "question", first)
	require.NoError(t, err)
	assert.True(t, changed)

	kind, since := waitingOf()
	assert.Equal(t, "question", kind)
	require.NotNil(t, since)
	assert.Equal(t, first, *since)

	changed, err = s.UpdateSessionWaiting(ctx, "W1", "question", first.Add(time.Minute))
	require.NoError(t, err)
	assert.False(t, changed, "the same wait again is a no-op")

	changed, err = s.UpdateSessionWaiting(ctx, "W1", "gate", first.Add(2*time.Minute))
	require.NoError(t, err)
	assert.True(t, changed)

	kind, since = waitingOf()
	assert.Equal(t, "gate", kind)
	require.NotNil(t, since)
	assert.Equal(t, first, *since, "a set while already waiting keeps the since")

	changed, err = s.UpdateSessionWaiting(ctx, "W1", "", first.Add(3*time.Minute))
	require.NoError(t, err)
	assert.True(t, changed)

	kind, since = waitingOf()
	assert.Empty(t, kind)
	assert.Nil(t, since)

	changed, err = s.UpdateSessionWaiting(ctx, "W1", "", first.Add(4*time.Minute))
	require.NoError(t, err)
	assert.False(t, changed, "clearing no wait is a no-op")

	changed, err = s.UpdateSessionWaiting(ctx, "missing", "question", first)
	require.NoError(t, err)
	assert.False(t, changed)
}

func TestUpdateSession_KeepsPinAndSpend(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	sess := sessionRow("K1")
	sess.Kind = chat.KindArchitect
	require.NoError(t, s.CreateSession(ctx, sess))
	require.NoError(t, s.UpdateSessionPinned(ctx, "K1", true))
	require.NoError(t, s.UpdateSessionSpend(ctx, "K1", 2.0))

	got, err := s.GetSession(ctx, "K1")
	require.NoError(t, err)

	got.Title = "renamed"
	require.NoError(t, s.UpdateSession(ctx, got))

	got, err = s.GetSession(ctx, "K1")
	require.NoError(t, err)
	assert.Equal(t, "renamed", got.Title)
	assert.True(t, got.Pinned)
	require.NotNil(t, got.SpentUSD)
	assert.InDelta(t, 2.0, *got.SpentUSD, 1e-9)
}

func newTestBlueprintAtTime(t *testing.T, store *Store, lastActive time.Time, cost float64, spend *float64) string {
	t.Helper()

	ctx := context.Background()
	id := newTestSessionAtTime(t, store, lastActive, cost)
	_, err := store.db.ExecContext(ctx, `UPDATE chat_sessions SET kind = ? WHERE id = ?`, string(chat.KindArchitect), id)
	require.NoError(t, err)

	if spend != nil {
		require.NoError(t, store.UpdateSessionSpend(ctx, id, *spend))
	}

	return id
}

func TestAggregateCost_BlueprintCostIsRecordedSpend(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	now := time.Date(2026, 5, 22, 14, 0, 0, 0, time.UTC)
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	until := todayStart.Add(24 * time.Hour)
	since := todayStart.AddDate(0, 0, -29)
	at := now.Add(-2 * time.Hour)
	spend := 2.00

	newTestSessionAtTime(t, store, at, 0.50)
	newTestBlueprintAtTime(t, store, at, 9.00, &spend)
	newTestBlueprintAtTime(t, store, at, 7.00, nil)

	sum, err := store.AggregateCost(context.Background(), since, until)
	require.NoError(t, err)
	assert.InDelta(t, 2.50, sum.Last30d, 1e-9)
	assert.InDelta(t, 2.50, sum.Series30d[29], 1e-9)
}

func TestDeleteSession_ArchivesABlueprintsRecordedSpend(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	ctx := context.Background()
	now := time.Date(2026, 5, 22, 14, 0, 0, 0, time.UTC)
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	until := todayStart.Add(24 * time.Hour)
	since := todayStart.AddDate(0, 0, -29)
	at := now.Add(-2 * time.Hour)
	spend := 2.00

	bp := newTestBlueprintAtTime(t, store, at, 9.00, &spend)
	c := newTestSessionAtTime(t, store, at, 0.50)

	require.NoError(t, store.DeleteSession(ctx, bp))
	require.NoError(t, store.DeleteSession(ctx, c))

	sum, err := store.AggregateCost(ctx, since, until)
	require.NoError(t, err)

	last30d := sum.Last30d
	assert.InDelta(t, 2.50, last30d, 1e-9)

	var archived float64
	require.NoError(t, store.db.QueryRowContext(ctx,
		`SELECT estimated_cost_usd FROM chat_cost_archive WHERE id = ?`, bp).Scan(&archived))
	assert.InDelta(t, 2.00, archived, 1e-9)
}

func TestSession_UnattendedRoundTrip(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	bp := sessionRow("BP1")
	bp.Kind = chat.KindArchitect
	bp.Mode = "default"
	bp.Unattended = true
	require.NoError(t, s.CreateSession(ctx, bp))
	require.NoError(t, s.CreateSession(ctx, sessionRow("C1")))

	got, err := s.GetSession(ctx, "BP1")
	require.NoError(t, err)
	assert.True(t, got.Unattended)

	listed, err := s.ListSessions(ctx, chat.SessionFilter{Kind: chat.KindArchitect})
	require.NoError(t, err)
	require.Len(t, listed, 1)
	assert.True(t, listed[0].Unattended)

	// Every open and status flip rewrites the row through UpdateSession.
	got.Status = chat.StatusActive
	require.NoError(t, s.UpdateSession(ctx, got))
	again, err := s.GetSession(ctx, "BP1")
	require.NoError(t, err)
	assert.True(t, again.Unattended)

	chatRow, err := s.GetSession(ctx, "C1")
	require.NoError(t, err)
	assert.False(t, chatRow.Unattended)
}

// An older image inserts without naming llm_channel; on a database that grew
// the column, its row reads back as an endpoint session.
func TestChatSessions_OlderInsertStillWorks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ops.db")

	s, err := Open(path)
	require.NoError(t, err)
	require.NoError(t, s.Close())

	db, err := sql.Open("sqlite", sqliteutil.DSN(path, sqliteutil.WithForeignKeys()))
	require.NoError(t, err)
	_, err = db.Exec("ALTER TABLE chat_sessions DROP COLUMN llm_channel")
	require.NoError(t, err)
	require.NoError(t, db.Close())

	s2, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s2.Close() })

	assert.True(t, columnExists(t, s2.db, "chat_sessions", "llm_channel"))

	var v int

	require.NoError(t, s2.db.QueryRow("PRAGMA user_version").Scan(&v))
	assert.Equal(t, schemaVersion, v)

	_, err = s2.db.Exec(`INSERT INTO chat_sessions
        (id, title, project, status, created_at, last_active, created_by, container_id, workspace, model,
         kind, mode, cost_cap_usd, plain_language, unattended, origin_chat, origin_seq)
        VALUES ('OLD', 'old', NULL, 'cold', 1, 1, 'human:web', NULL, '[]', 'deepseek/deepseek-v4-flash',
         'chat', '', 0, 0, 0, '', 0)`)
	require.NoError(t, err)

	old, err := s2.GetSession(context.Background(), "OLD")
	require.NoError(t, err)
	assert.Equal(t, "endpoint", old.LLMChannel)
}

func TestSession_LLMChannelRoundTrip(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	cc := sessionRow("CC")
	cc.LLMChannel = "claude_code"
	require.NoError(t, s.CreateSession(ctx, cc))
	require.NoError(t, s.CreateSession(ctx, sessionRow("UNSET")))

	got, err := s.GetSession(ctx, "CC")
	require.NoError(t, err)
	assert.Equal(t, "claude_code", got.LLMChannel)

	unset, err := s.GetSession(ctx, "UNSET")
	require.NoError(t, err)
	assert.Equal(t, "endpoint", unset.LLMChannel, "a row created without a mode is an endpoint session")

	// A writer that never set the field keeps the row's mode.
	blank := got
	blank.LLMChannel = ""
	blank.Status = chat.StatusActive
	require.NoError(t, s.UpdateSession(ctx, blank))

	kept, err := s.GetSession(ctx, "CC")
	require.NoError(t, err)
	assert.Equal(t, "claude_code", kept.LLMChannel)

	kept.LLMChannel = "endpoint"
	require.NoError(t, s.UpdateSession(ctx, kept))

	switched, err := s.GetSession(ctx, "CC")
	require.NoError(t, err)
	assert.Equal(t, "endpoint", switched.LLMChannel)
}

func TestCountLiveSessionsByMode(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	rows := []struct {
		id     string
		kind   chat.SessionKind
		status chat.Status
		mode   string
	}{
		{"C1", chat.KindChat, chat.StatusActive, "claude_code"},
		{"C2", chat.KindChat, chat.StatusWarmIdle, "claude_code"},
		{"C3", chat.KindChat, chat.StatusCold, "claude_code"},
		{"C4", chat.KindChat, chat.StatusActive, "endpoint"},
		{"B1", chat.KindArchitect, chat.StatusActive, "endpoint"},
		{"B2", chat.KindArchitect, chat.StatusWarmIdle, "endpoint"},
		{"B3", chat.KindArchitect, chat.StatusEnding, "claude_code"},
		{"B4", chat.KindArchitect, chat.StatusActive, "claude_code"},
	}

	for _, r := range rows {
		sess := sessionRow(r.id)
		sess.Kind, sess.Status, sess.LLMChannel = r.kind, r.status, r.mode
		require.NoError(t, s.CreateSession(ctx, sess))
	}

	got, err := s.CountLiveSessionsByMode(ctx)
	require.NoError(t, err)
	assert.Equal(t, map[string]map[string]int{
		"claude_code": {"chat": 2, "architect": 1},
		"endpoint":    {"chat": 1, "architect": 2},
	}, got)

	empty, err := openTestStore(t).CountLiveSessionsByMode(ctx)
	require.NoError(t, err)
	assert.Empty(t, empty)
}

func TestIncrementSessionCost_SubscriptionCostAddsToBothColumns(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	ctx := context.Background()
	sessionID := newTestSession(t, store)

	got, err := store.IncrementSessionCost(ctx, sessionID, 1, 1, 0, 0, 0.5, 0, false, "m")
	require.NoError(t, err)
	assert.InDelta(t, 0.5, got.EstimatedCostUSD, 1e-9)
	assert.Zero(t, got.SubscriptionCostUSD)

	got, err = store.IncrementSessionCost(ctx, sessionID, 1, 1, 0, 0, 0, 0.25, false, "m")
	require.NoError(t, err)
	assert.InDelta(t, 0.75, got.EstimatedCostUSD, 1e-9)
	assert.InDelta(t, 0.25, got.SubscriptionCostUSD, 1e-9)

	sess, err := store.GetSession(ctx, sessionID)
	require.NoError(t, err)
	assert.InDelta(t, 0.75, sess.EstimatedCostUSD, 1e-9)
	assert.InDelta(t, 0.25, sess.SubscriptionCostUSD, 1e-9)
}

func TestIncrementSessionCost_UnpricedFlagIsSticky(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	sessionID := newTestSession(t, store)

	got, err := store.IncrementSessionCost(ctx, sessionID, 10, 5, 0, 0, 0.01, 0, false, "priced")
	require.NoError(t, err)
	assert.False(t, got.HasUnpriced, "a priced frame leaves the flag unset")

	got, err = store.IncrementSessionCost(ctx, sessionID, 10, 5, 0, 0, 0, 0, true, "unpriced")
	require.NoError(t, err)
	assert.True(t, got.HasUnpriced)
	assert.Equal(t, int64(20), got.PromptTokens, "an unpriced frame still adds its tokens")
	assert.InDelta(t, 0.01, got.EstimatedCostUSD, 1e-9)

	got, err = store.IncrementSessionCost(ctx, sessionID, 10, 5, 0, 0, 0.02, 0, false, "priced")
	require.NoError(t, err)
	assert.True(t, got.HasUnpriced, "a later priced frame never clears the flag")

	sess, err := store.GetSession(ctx, sessionID)
	require.NoError(t, err)
	assert.True(t, sess.HasUnpriced)

	other := newTestSession(t, store)

	listed, err := store.ListSessions(ctx, chat.SessionFilter{})
	require.NoError(t, err)

	flags := map[string]bool{}
	for _, s := range listed {
		flags[s.ID] = s.HasUnpriced
	}

	assert.Equal(t, map[string]bool{sessionID: true, other: false}, flags)
}

func TestDeleteSession_ArchivesUnpricedFlag(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()

	unpriced := newTestSession(t, store)
	_, err := store.IncrementSessionCost(ctx, unpriced, 10, 5, 0, 0, 0, 0, true, "m")
	require.NoError(t, err)

	priced := newTestSession(t, store)
	_, err = store.IncrementSessionCost(ctx, priced, 10, 5, 0, 0, 0.01, 0, false, "m")
	require.NoError(t, err)

	require.NoError(t, store.DeleteSession(ctx, unpriced))
	require.NoError(t, store.DeleteSession(ctx, priced))

	for id, want := range map[string]int{unpriced: 1, priced: 0} {
		var got int
		require.NoError(t, store.db.QueryRowContext(ctx,
			`SELECT has_unpriced FROM chat_cost_archive WHERE id = ?`, id).Scan(&got))
		assert.Equal(t, want, got, id)
	}
}

func TestAggregateCost_HasUnpriced(t *testing.T) {
	now := time.Date(2026, 5, 22, 14, 0, 0, 0, time.UTC)
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	until := todayStart.Add(24 * time.Hour)
	since := todayStart.AddDate(0, 0, -29)
	inWindow := now.Add(-2 * time.Hour)
	priorWindow := todayStart.Add(-35 * 24 * time.Hour)

	tests := []struct {
		name       string
		lastActive time.Time
		unpriced   bool
		archived   bool
		want       bool
	}{
		{name: "unpriced session in the window", lastActive: inWindow, unpriced: true, want: true},
		{name: "archived unpriced session in the window", lastActive: inWindow, unpriced: true, archived: true, want: true},
		{name: "unpriced session before the window", lastActive: priorWindow, unpriced: true},
		{name: "archived unpriced session before the window", lastActive: priorWindow, unpriced: true, archived: true},
		{name: "priced session in the window", lastActive: inWindow},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := openTestStore(t)
			ctx := context.Background()

			newTestSessionAtTime(t, store, inWindow, 1.00)

			id := newTestSessionAtTime(t, store, tt.lastActive, 0)
			_, err := store.IncrementSessionCost(ctx, id, 10, 5, 0, 0, 0, 0, tt.unpriced, "m")
			require.NoError(t, err)

			if tt.archived {
				require.NoError(t, store.DeleteSession(ctx, id))
			}

			sum, err := store.AggregateCost(ctx, since, until)
			require.NoError(t, err)
			assert.Equal(t, tt.want, sum.HasUnpriced)
			assert.InDelta(t, 1.00, sum.Last30d, 1e-9, "unpriced usage adds nothing to the total")
		})
	}
}

// An older binary's inserts name no has_unpriced: on the grown tables they
// still succeed and read back unflagged.
func TestHasUnpriced_OlderInsertsReadUnflagged(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()

	_, err := store.db.ExecContext(ctx, `INSERT INTO chat_sessions
		(id, title, project, status, created_at, last_active, created_by, container_id, workspace, model,
		 kind, mode, cost_cap_usd, plain_language, unattended, origin_chat, origin_seq, llm_channel)
		VALUES ('OLD', 'old', NULL, 'cold', 1, 1, 'human:web', NULL, '[]', 'm', 'chat', '', 0, 0, 0, '', 0, 'endpoint')`)
	require.NoError(t, err)

	sess, err := store.GetSession(ctx, "OLD")
	require.NoError(t, err)
	assert.False(t, sess.HasUnpriced)

	_, err = store.db.ExecContext(ctx, `
		INSERT INTO chat_cost_archive
			(id, project, model, last_active,
			 prompt_tokens, completion_tokens, cache_read_tokens,
			 cache_creation_tokens, estimated_cost_usd, subscription_cost_usd, deleted_at)
		SELECT id, project, model, last_active,
			prompt_tokens, completion_tokens, cache_read_tokens,
			cache_creation_tokens, `+sessionCostExpr+`, `+sessionSubscriptionCostExpr+`, ?
		FROM chat_sessions WHERE id = ?`, 2, "OLD")
	require.NoError(t, err)

	var archived int
	require.NoError(t, store.db.QueryRowContext(ctx,
		`SELECT has_unpriced FROM chat_cost_archive WHERE id = 'OLD'`).Scan(&archived))
	assert.Zero(t, archived)
}

func TestAggregateCost_SubscriptionPart(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	ctx := context.Background()
	now := time.Date(2026, 5, 22, 14, 0, 0, 0, time.UTC)
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	until := todayStart.Add(24 * time.Hour)
	since := todayStart.AddDate(0, 0, -29)
	at := now.Add(-2 * time.Hour)

	// Metered chat: no subscription part.
	newTestSessionAtTime(t, store, at, 1.00)

	// Subscription chat, deleted afterwards: its share must survive in the archive.
	archived := newTestSessionAtTime(t, store, at, 0)
	_, err = store.IncrementSessionCost(ctx, archived, 1, 1, 0, 0, 0, 0.75, false, "m")
	require.NoError(t, err)
	require.NoError(t, store.DeleteSession(ctx, archived))

	// Live subscription chat.
	live := newTestSessionAtTime(t, store, at, 0)
	_, err = store.IncrementSessionCost(ctx, live, 1, 1, 0, 0, 0, 0.25, false, "m")
	require.NoError(t, err)

	// Blueprint whose recorded spend is below the subscription cost CM booked:
	// the subscription part is capped at the session total.
	spend := 0.10
	bp := newTestBlueprintAtTime(t, store, at, 0, &spend)
	_, err = store.IncrementSessionCost(ctx, bp, 1, 1, 0, 0, 0, 0.40, false, "m")
	require.NoError(t, err)

	sum, err := store.AggregateCost(ctx, since, until)
	require.NoError(t, err)

	last30d, sub30d := sum.Last30d, sum.SubscriptionLast30d
	assert.InDelta(t, 1.00+0.75+0.25+0.10, last30d, 1e-9, "totals still count everything")
	assert.InDelta(t, 0.75+0.25+0.10, sub30d, 1e-9)
}

// noopChatBackend is a minimal chat.Backend for tests that do not exercise
// the backend path (cold opens, message sends, log streaming).
type noopChatBackend struct{}

func (noopChatBackend) StartChat(_ context.Context, _ chat.StartChatOpts) (string, error) {
	return "noop-container", nil
}

func (noopChatBackend) EndChat(_ context.Context, _ string) error { return nil }

func (noopChatBackend) SendChatMessage(_ context.Context, _ protocol.MessagePayload) error {
	return nil
}

func (noopChatBackend) StreamLogs(_ context.Context, _ string, _ func(chat.LogEntry)) error {
	return nil
}

// TestGetChatCostSummary_DeletePreservesCost guards the invariant that after
// Manager.DeleteSession, the deleted session's estimated cost still appears in
// GetChatCostSummary because DeleteSession archives the cost columns into
// chat_cost_archive and AggregateCost UNIONs both tables.
func TestGetChatCostSummary_DeletePreservesCost(t *testing.T) {
	ctx := context.Background()

	// Open a real SQLite store backed by a temp directory.
	dbPath := filepath.Join(t.TempDir(), "chats.db")
	realStore, err := Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = realStore.Close() })

	// Fix the clock so "now - 1h" is well inside the 30-day window.
	now := time.Date(2026, 5, 23, 14, 0, 0, 0, time.UTC)
	clk := clock.Fake(now)

	// Build the first manager - used to capture the baseline and delete the session.
	mgr := chat.NewManager(chat.Config{
		Store:   realStore,
		Backend: noopChatBackend{},
		Clock:   clk,
		IdleTTL: time.Hour,
	})

	// Seed a cold session whose last_active falls inside the 30-day window.
	sessID := chat.NewID()
	require.NoError(t, realStore.CreateSession(ctx, chat.Session{
		ID:         sessID,
		Title:      "preserve-cost-test",
		Status:     chat.StatusCold,
		CreatedAt:  now.Add(-1 * time.Hour),
		LastActive: now.Add(-1 * time.Hour),
		CreatedBy:  "human:test",
	}))

	// Increment cost so estimated_cost_usd is non-zero.
	_, err = realStore.IncrementSessionCost(ctx, sessID, 100, 50, 0, 0, 1.50, 0, false, "claude-sonnet-4-6")
	require.NoError(t, err)

	// Capture baseline: the cost must appear before deletion.
	sum, err := mgr.GetChatCostSummary(ctx)
	require.NoError(t, err)

	baseline := sum.Last30d
	assert.InDelta(t, 1.50, baseline, 1e-9, "baseline last30d must include the seeded session cost")

	// Delete the session - DeleteSession archives cost into chat_cost_archive.
	require.NoError(t, mgr.DeleteSession(ctx, sessID))

	// Build a fresh manager on the same store to bypass the 30s costCache TTL.
	// A zero costCache on the new manager forces a re-query from the store.
	mgr2 := chat.NewManager(chat.Config{
		Store:   realStore,
		Backend: noopChatBackend{},
		Clock:   clk,
		IdleTTL: time.Hour,
	})

	// The cost must survive deletion via the UNION ALL over chat_cost_archive.
	sum, err = mgr2.GetChatCostSummary(ctx)
	require.NoError(t, err)

	afterDelete := sum.Last30d
	assert.InDelta(t, baseline, afterDelete, 1e-9,
		"deleted session cost must persist via chat_cost_archive UNION branch")
}
