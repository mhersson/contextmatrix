package chat_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	_ "modernc.org/sqlite"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	protocol "github.com/mhersson/contextmatrix-protocol"
	"github.com/mhersson/contextmatrix/internal/chat"
	"github.com/mhersson/contextmatrix/internal/clock"
	"github.com/mhersson/contextmatrix/internal/config"
	"github.com/mhersson/contextmatrix/internal/events"
	"github.com/mhersson/contextmatrix/internal/llmchannel"
	"github.com/mhersson/contextmatrix/internal/llmchannel/llmchanneltest"
	"github.com/mhersson/contextmatrix/internal/metrics"
	"github.com/mhersson/contextmatrix/internal/modelcatalog"
	"github.com/mhersson/contextmatrix/internal/opstore/sqlite"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

// stubBackend is a fake chat.Backend used by manager tests. Counters are atomic
// because Manager.startConsumer spawns a goroutine that calls StreamLogs
// independently of the test goroutine - plain ints would race under -race.
type stubBackend struct {
	startCalls    atomic.Int64
	endCalls      atomic.Int64
	sendCalls     atomic.Int64
	streamCalls   atomic.Int64
	activeStreams atomic.Int32
	startErr      error
	sendErr       error
	streamLogsFn  func(ctx context.Context, sessionID string, onEntry func(chat.LogEntry)) error
	// sendErrSeq, when non-nil, returns the i-th sendErr (i = call index,
	// starting at 0). Pads with nil when len(seq) is less than the call
	// count. Takes precedence over sendErr when set.
	sendErrSeq []error
	// sendFn, when non-nil, runs inside SendChatMessage before the error is
	// chosen, standing in for a backend that answers within /message.
	sendFn func()
	// startFn, when non-nil, runs inside StartChat before it returns.
	startFn  func()
	mu       sync.Mutex
	lastOpts chat.StartChatOpts
	// sendArgs captures every (content, messageID) pair passed to
	// SendChatMessage in call order. Tests assert ordering on clear+primer.
	sendArgs []sendArg
}

type sendArg struct {
	Content, MessageID string
	Round              *protocol.RoundReply
	Mockup             *protocol.MockupReply
}

func (s *stubBackend) StartChat(ctx context.Context, opts chat.StartChatOpts) (string, error) {
	s.startCalls.Add(1)
	s.mu.Lock()
	s.lastOpts = opts
	fn := s.startFn
	startErr := s.startErr
	s.mu.Unlock()

	if fn != nil {
		fn()
	}

	if startErr != nil {
		return "", startErr
	}

	return "container-abc", nil
}

func (s *stubBackend) EndChat(ctx context.Context, sessionID string) error {
	s.endCalls.Add(1)

	return nil
}

func (s *stubBackend) SendChatMessage(ctx context.Context, msg protocol.MessagePayload) error {
	idx := s.sendCalls.Add(1) - 1

	s.mu.Lock()
	s.sendArgs = append(s.sendArgs, sendArg{Content: msg.Content, MessageID: msg.MessageID, Round: msg.Round, Mockup: msg.Mockup})
	seq := s.sendErrSeq
	s.mu.Unlock()

	if s.sendFn != nil {
		s.sendFn()
	}

	if idx >= 0 && int(idx) < len(seq) {
		return seq[idx]
	}

	return s.sendErr
}

func (s *stubBackend) StreamLogs(ctx context.Context, sessionID string, onEntry func(chat.LogEntry)) error {
	s.streamCalls.Add(1)

	s.activeStreams.Add(1)
	defer s.activeStreams.Add(-1)

	s.mu.Lock()
	streamFn := s.streamLogsFn
	s.mu.Unlock()

	if streamFn != nil {
		return streamFn(ctx, sessionID, onEntry)
	}

	<-ctx.Done()

	return ctx.Err()
}

// newManager wraps chat.NewManager and registers the manager shutdown as a
// test cleanup. OpenSession and SendUserMessage spawn consumer goroutines that
// hold a checked-out sqlite connection; sql.DB.Close only closes idle
// connections, so without cancelling the consumers first a live handle
// outlives store.Close and recreates the WAL sidecars while t.TempDir is being
// removed. Registered after the store cleanup so LIFO ordering cancels
// consumers before the store and the directory go away.
func newManager(t *testing.T, cfg chat.Config) *chat.Manager {
	t.Helper()

	if cfg.LLMChannel == nil {
		cfg.LLMChannel = llmchanneltest.EndpointOnly(nil)
	}

	mgr := chat.NewManager(cfg)

	t.Cleanup(func() { _ = mgr.Close(context.Background()) })

	return mgr
}

func newManagerWithStubs(t *testing.T) (*chat.Manager, *stubBackend, chat.Store) {
	t.Helper()
	store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	backend := &stubBackend{}
	mgr := newManager(t, chat.Config{
		Store:   store,
		Backend: backend,
		Clock:   clock.Real(),
		IdleTTL: time.Hour,
	})

	return mgr, backend, store
}

func TestManager_CreateSession_RowExists(t *testing.T) {
	mgr, _, _ := newManagerWithStubs(t)
	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{
		Title:     "chat-auth",
		Project:   "contextmatrix-chat",
		CreatedBy: "human:web-abcd1234",
	})
	require.NoError(t, err)
	assert.NotEmpty(t, sess.ID)
	assert.Equal(t, chat.StatusCold, sess.Status, "newly-created sessions are cold")
	assert.Equal(t, "chat-auth", sess.Title)
}

func TestManager_OpenSession_ColdStartsContainer(t *testing.T) {
	store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	backend := &stubBackend{}
	mgr := newManager(t, chat.Config{
		Store:   store,
		Backend: backend,
		Clock:   clock.Real(),
		IdleTTL: time.Hour,
		ResolveProjectExec: func(_ context.Context, _ string) (chat.ProjectExecInfo, error) {
			return chat.ProjectExecInfo{RepoURL: "https://example.com/alpha.git"}, nil
		},
	})

	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", Project: "alpha", CreatedBy: "human:web-x"})
	require.NoError(t, err)

	got, err := mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)
	assert.Equal(t, chat.StatusActive, got.Status)
	assert.Equal(t, "container-abc", got.ContainerID)
	assert.Equal(t, int64(1), backend.startCalls.Load(), "container started exactly once")
	assert.Equal(t, []string{"alpha"}, got.Workspace, "project recorded in workspace list")
}

func TestManager_OpenSession_WarmIdleReattaches(t *testing.T) {
	mgr, backend, store := newManagerWithStubs(t)
	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "human:web-x"})
	require.NoError(t, err)

	sess.Status = chat.StatusWarmIdle
	sess.ContainerID = "container-existing"
	require.NoError(t, store.UpdateSession(ctx, sess))

	got, err := mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)
	assert.Equal(t, chat.StatusActive, got.Status)
	assert.Equal(t, "container-existing", got.ContainerID)
	assert.Equal(t, int64(0), backend.startCalls.Load(), "warm-idle reattach must not start a new container")
}

func TestManager_OpenSession_AlreadyActive_NoOp(t *testing.T) {
	mgr, backend, store := newManagerWithStubs(t)
	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "human:web-x"})
	require.NoError(t, err)

	sess.Status = chat.StatusActive
	sess.ContainerID = "container-x"
	require.NoError(t, store.UpdateSession(ctx, sess))

	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(0), backend.startCalls.Load())
}

// TestManager_OpenSession_AlreadyActive_StartsConsumer ensures the active
// branch reattaches the backend-log consumer. CM-restart strands the in-
// memory consumer goroutine while the session row stays active; without
// this, an /open call on an active session leaves the bridge missing.
func TestManager_OpenSession_AlreadyActive_StartsConsumer(t *testing.T) {
	mgr, backend, store := newManagerWithStubs(t)
	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "human:web-x"})
	require.NoError(t, err)

	sess.Status = chat.StatusActive
	sess.ContainerID = "container-x"
	require.NoError(t, store.UpdateSession(ctx, sess))

	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		return backend.streamCalls.Load() == 1
	}, 2*time.Second, 10*time.Millisecond, "consumer must stream logs from the backend")
	assert.Equal(t, int64(0), backend.startCalls.Load(), "no new container")
}

// TestManager_Reattach_Active starts a backend-log consumer for an already-
// active session whose in-memory consumer was lost (CM restart). The DB
// row is left as-is.
func TestManager_Reattach_Active(t *testing.T) {
	mgr, backend, store := newManagerWithStubs(t)
	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "x"})
	require.NoError(t, err)

	sess.Status = chat.StatusActive
	sess.ContainerID = "container-x"
	require.NoError(t, store.UpdateSession(ctx, sess))

	_, err = mgr.Reattach(ctx, sess.ID)
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		return backend.streamCalls.Load() == 1
	}, 2*time.Second, 10*time.Millisecond)

	got, err := store.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	assert.Equal(t, chat.StatusActive, got.Status, "Reattach must not change status")
	assert.Equal(t, int64(0), backend.startCalls.Load())
}

// TestManager_Reattach_WarmIdle starts a consumer for a warm-idle session
// and refreshes LastActive so the idle reaper doesn't end it. Status is
// intentionally left at warm-idle - Reattach is infrastructure-only;
// lifecycle promotion (warm-idle → active) is handled separately by
// MarkActive, called from the OnSubscribe callback.
func TestManager_Reattach_WarmIdle(t *testing.T) {
	mgr, backend, store := newManagerWithStubs(t)
	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "x"})
	require.NoError(t, err)

	sess.Status = chat.StatusWarmIdle
	sess.ContainerID = "container-warm"
	old := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	sess.LastActive = old
	require.NoError(t, store.UpdateSession(ctx, sess))

	_, err = mgr.Reattach(ctx, sess.ID)
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		return backend.streamCalls.Load() == 1
	}, 2*time.Second, 10*time.Millisecond)

	got, err := store.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	assert.Equal(t, chat.StatusWarmIdle, got.Status)
	assert.True(t, got.LastActive.After(old), "LastActive must be refreshed")
	assert.Equal(t, int64(0), backend.startCalls.Load())
}

// TestManager_Reattach_Cold is a no-op - cold sessions have no container
// to reattach to.
func TestManager_Reattach_Cold(t *testing.T) {
	mgr, backend, _ := newManagerWithStubs(t)
	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "x"})
	require.NoError(t, err)

	_, err = mgr.Reattach(ctx, sess.ID)
	require.NoError(t, err)

	// Give any (incorrect) goroutine spawn time to call StreamLogs.
	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, int64(0), backend.streamCalls.Load())
	assert.Equal(t, int64(0), backend.startCalls.Load())
}

// TestManager_Reattach_Idempotent guarantees concurrent or repeated calls
// don't spawn extra consumer goroutines.
func TestManager_Reattach_Idempotent(t *testing.T) {
	mgr, backend, store := newManagerWithStubs(t)
	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "x"})
	require.NoError(t, err)

	sess.Status = chat.StatusActive
	sess.ContainerID = "container-x"
	require.NoError(t, store.UpdateSession(ctx, sess))

	_, err = mgr.Reattach(ctx, sess.ID)
	require.NoError(t, err)
	_, err = mgr.Reattach(ctx, sess.ID)
	require.NoError(t, err)
	_, err = mgr.Reattach(ctx, sess.ID)
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		return backend.streamCalls.Load() == 1
	}, 2*time.Second, 10*time.Millisecond)
	// Give any duplicate goroutine spawn a chance to (wrongly) increment.
	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, int64(1), backend.streamCalls.Load(), "exactly one consumer")
}

// staleReadStore hands out one stale read: the armed GetSession reads the
// row, runs during, then returns the row it read before during ran.
type staleReadStore struct {
	chat.Store
	during atomic.Pointer[func()]
}

func (s *staleReadStore) GetSession(ctx context.Context, id string) (chat.Session, error) {
	sess, err := s.Store.GetSession(ctx, id)
	if fn := s.during.Swap(nil); fn != nil && err == nil {
		(*fn)()
	}

	return sess, err
}

func TestManager_Reattach_RacingEndSessionKeepsTheSessionCold(t *testing.T) {
	inner, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = inner.Close() })

	store := &staleReadStore{Store: inner}
	mgr := newManager(t, chat.Config{Store: store, Backend: &stubBackend{}, Clock: clock.Real(), IdleTTL: time.Hour})
	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "x"})
	require.NoError(t, err)

	// Active without a consumer, whose own read could take the armed hook.
	sess.Status = chat.StatusActive
	sess.ContainerID = "container-x"
	require.NoError(t, inner.UpdateSession(ctx, sess))

	// EndSession commits between Reattach's read and its write.
	end := func() { require.NoError(t, mgr.EndSession(ctx, sess.ID)) }
	store.during.Store(&end)

	got, err := mgr.Reattach(ctx, sess.ID)
	require.NoError(t, err)
	assert.Equal(t, chat.StatusCold, got.Status)

	stored, err := inner.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	assert.Equal(t, chat.StatusCold, stored.Status, "the stale read does not restore the old status")
	assert.Empty(t, stored.ContainerID)
}

func TestManager_EndSession_ActiveTransitionsToCold(t *testing.T) {
	mgr, backend, store := newManagerWithStubs(t)
	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "x"})
	require.NoError(t, err)

	sess.Status = chat.StatusActive
	sess.ContainerID = "container-x"
	require.NoError(t, store.UpdateSession(ctx, sess))

	require.NoError(t, mgr.EndSession(ctx, sess.ID))
	got, err := store.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	assert.Equal(t, chat.StatusCold, got.Status)
	assert.Empty(t, got.ContainerID)
	assert.Equal(t, int64(1), backend.endCalls.Load())
}

func TestManager_EndSession_AlreadyCold_NoOp(t *testing.T) {
	mgr, backend, _ := newManagerWithStubs(t)
	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "x"})
	require.NoError(t, err)
	require.NoError(t, mgr.EndSession(ctx, sess.ID))
	assert.Equal(t, int64(0), backend.endCalls.Load(), "ending an already-cold session must not call the backend")
}

// TestManager_EndSession_RecoversFromStuckEnding verifies that EndSession
// succeeds when the row is already in status=ending (a prior call failed
// between the two-write pattern and left the row wedged), and that the session
// can subsequently be reopened via OpenSession.
func TestManager_EndSession_RecoversFromStuckEnding(t *testing.T) {
	t.Parallel()
	mgr, _, store := newManagerWithStubs(t)
	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Project: "p", CreatedBy: "human:t"})
	require.NoError(t, err)

	// Simulate a prior partial failure: set status=ending directly in the store.
	sess.Status = chat.StatusEnding
	require.NoError(t, store.UpdateSession(ctx, sess))

	// EndSession must succeed even though the row is already in ending.
	require.NoError(t, mgr.EndSession(ctx, sess.ID))

	got, err := mgr.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	require.Equal(t, chat.StatusCold, got.Status, "session must be cold after EndSession recovers from stuck-ending")

	// The recovered session must be openable again - a stuck status=ending
	// row must not prevent reopening.
	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err, "session must be openable after EndSession clears the stuck-ending state")
}

// TestManager_EndSession_NeverPersistsEndingStatus verifies that a successful
// EndSession call never writes status=ending to the store (single-write
// contract). If the first write in the old two-step pattern had written
// status=ending, the injected fault on that write would cause EndSession to
// fail - but with the single-write pattern the fault is never triggered.
func TestManager_EndSession_NeverPersistsEndingStatus(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	inner, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = inner.Close() })

	ts := &trackingStore{Store: inner}
	backend := &stubBackend{}
	mgr := newManager(t, chat.Config{
		Store:   ts,
		Backend: backend,
		Clock:   clock.Real(),
		IdleTTL: time.Hour,
	})

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "x"})
	require.NoError(t, err)

	// Move the session to active so EndSession has real work to do.
	sess.Status = chat.StatusActive
	sess.ContainerID = "container-x"
	require.NoError(t, inner.UpdateSession(ctx, sess))

	require.NoError(t, mgr.EndSession(ctx, sess.ID))

	// Verify no intermediate write ever persisted status=ending.
	for _, s := range ts.writtenStatuses() {
		require.NotEqual(t, chat.StatusEnding, s,
			"EndSession must never persist status=ending; got intermediate statuses: %v", ts.writtenStatuses())
	}

	// Session must end up cold.
	got, err := inner.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	require.Equal(t, chat.StatusCold, got.Status)
}

func TestManager_AppendMessage_AssignsMonotonicSeq(t *testing.T) {
	mgr, _, store := newManagerWithStubs(t)
	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "x"})
	require.NoError(t, err)

	m1, err := mgr.AppendMessage(ctx, sess.ID, chat.RoleUser, `{"text":"hi"}`)
	require.NoError(t, err)
	assert.Equal(t, int64(1), m1.Seq)

	m2, err := mgr.AppendMessage(ctx, sess.ID, chat.RoleAssistantText, `{"text":"hello"}`)
	require.NoError(t, err)
	assert.Equal(t, int64(2), m2.Seq)

	msgs, err := store.ListMessages(ctx, sess.ID, 0, 100)
	require.NoError(t, err)
	require.Len(t, msgs, 2)
}

func TestManager_AutoTitle_FromFirstUserMessage(t *testing.T) {
	mgr, _, store := newManagerWithStubs(t)
	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "", CreatedBy: "x"})
	require.NoError(t, err)
	assert.Empty(t, sess.Title)

	_, err = mgr.AppendMessage(ctx, sess.ID, chat.RoleUser, "let's investigate the auth flow")
	require.NoError(t, err)

	got, _ := store.GetSession(ctx, sess.ID)
	assert.Equal(t, "let's investigate the auth flow", got.Title)
}

func TestManager_AutoTitle_TruncatesAt50Chars(t *testing.T) {
	mgr, _, store := newManagerWithStubs(t)
	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "", CreatedBy: "x"})
	require.NoError(t, err)

	long := "this is a fairly long first message that exceeds fifty characters total"
	_, err = mgr.AppendMessage(ctx, sess.ID, chat.RoleUser, long)
	require.NoError(t, err)

	got, _ := store.GetSession(ctx, sess.ID)
	assert.LessOrEqual(t, utf8.RuneCountInString(got.Title), 51) // 50 runes + ellipsis
	assert.True(t, strings.HasSuffix(got.Title, "…"))
}

// TestManager_AutoTitle_RuneSafe verifies that auto-title slices at a rune
// boundary, not a byte boundary. Multi-byte characters (UTF-8) like "é"
// (2 bytes) would otherwise be cut mid-rune and round-trip as U+FFFD garbage
// through JSON marshaling.
func TestManager_AutoTitle_RuneSafe(t *testing.T) {
	mgr, _, store := newManagerWithStubs(t)
	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "", CreatedBy: "x"})
	require.NoError(t, err)

	// 49 ASCII chars + "é" places the first byte of "é" at byte index 49 and
	// the second byte at index 50. A naive byte-slice [:50] cuts mid-rune.
	long := strings.Repeat("a", 49) + "é trailing words"
	_, err = mgr.AppendMessage(ctx, sess.ID, chat.RoleUser, long)
	require.NoError(t, err)

	got, _ := store.GetSession(ctx, sess.ID)
	assert.True(t, utf8.ValidString(got.Title),
		"auto-title must remain valid UTF-8; got %q", got.Title)
	assert.True(t, strings.HasSuffix(got.Title, "…"))
}

func TestManager_MarkWarmIdle_ActiveToWarmIdle(t *testing.T) {
	mgr, _, store := newManagerWithStubs(t)
	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "x"})
	require.NoError(t, err)

	sess.Status = chat.StatusActive
	sess.ContainerID = "c-1"
	require.NoError(t, store.UpdateSession(ctx, sess))

	require.NoError(t, mgr.MarkWarmIdle(ctx, sess.ID))
	got, err := store.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	assert.Equal(t, chat.StatusWarmIdle, got.Status)
	assert.Equal(t, "c-1", got.ContainerID, "container ID must survive warm-idle")
}

func TestManager_MarkWarmIdle_ColdNoOp(t *testing.T) {
	mgr, _, _ := newManagerWithStubs(t)
	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "x"})
	require.NoError(t, err)
	// session is cold; MarkWarmIdle should not change anything
	require.NoError(t, mgr.MarkWarmIdle(ctx, sess.ID))
	got, _ := mgr.GetSession(ctx, sess.ID)
	assert.Equal(t, chat.StatusCold, got.Status, "cold sessions stay cold")
}

// newManagerWithHub creates a Manager wired to a real SSEHub and a FakeClock
// so tests can advance time and observe SSE events deterministically.
func newManagerWithHub(t *testing.T) (*chat.Manager, *stubBackend, chat.Store, *chat.SSEHub, *clock.FakeClock) {
	t.Helper()

	store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	backend := &stubBackend{}
	hub := chat.NewSSEHub(128)
	clk := clock.Fake(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC))

	mgr := newManager(t, chat.Config{
		Store:   store,
		Backend: backend,
		Clock:   clk,
		IdleTTL: time.Hour,
		Hub:     hub,
	})

	return mgr, backend, store, hub, clk
}

func replayContents(t *testing.T, hub *chat.SSEHub, sessionID string) []string {
	t.Helper()

	ch, replay, err := hub.Subscribe(sessionID, 0)
	require.NoError(t, err)
	hub.Unsubscribe(sessionID, ch)

	var out []string
	for _, e := range replay {
		out = append(out, e.Content)
	}

	return out
}

func TestManager_EndSession_ClearsTheReplayRing(t *testing.T) {
	mgr, _, _, hub, _ := newManagerWithHub(t)
	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "x"})
	require.NoError(t, err)
	_, err = mgr.SendUserMessage(ctx, sess.ID, "first")
	require.NoError(t, err)
	require.Equal(t, []string{"first"}, replayContents(t, hub, sess.ID))

	live, _, err := hub.Subscribe(sess.ID, 0)
	require.NoError(t, err)
	t.Cleanup(func() { hub.Unsubscribe(sess.ID, live) })

	require.NoError(t, mgr.EndSession(ctx, sess.ID))
	assert.Empty(t, replayContents(t, hub, sess.ID), "a cold session holds no replay events")

	_, err = mgr.SendUserMessage(ctx, sess.ID, "second")
	require.NoError(t, err)
	assert.Equal(t, []string{"second"}, replayContents(t, hub, sess.ID), "the reopen publishes fresh")

	// A subscriber attached across the end still gets the reopened session's events.
	deadline := time.After(5 * time.Second)

	for {
		select {
		case e, ok := <-live:
			require.True(t, ok, "the live subscriber stays attached")

			if e.Kind == chat.SSEKindMessage && e.Content == "second" {
				return
			}
		case <-deadline:
			t.Fatal("the live subscriber never got the reopened session's message")
		}
	}
}

func TestManager_MarkWarmIdle_PublishesSessionUpdate(t *testing.T) {
	t.Parallel()
	mgr, _, store, hub, _ := newManagerWithHub(t)
	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "x"})
	require.NoError(t, err)

	sess.Status = chat.StatusActive
	sess.ContainerID = "c-1"
	require.NoError(t, store.UpdateSession(ctx, sess))

	ch, _, err := hub.Subscribe(sess.ID, 0)
	require.NoError(t, err)
	t.Cleanup(func() { hub.Unsubscribe(sess.ID, ch) })

	require.NoError(t, mgr.MarkWarmIdle(ctx, sess.ID))

	select {
	case e := <-ch:
		require.Equal(t, chat.SSEKindSessionUpdate, e.Kind)
		require.NotNil(t, e.SessionUpdate)
		require.NotNil(t, e.SessionUpdate.Status)
		assert.Equal(t, chat.StatusWarmIdle, *e.SessionUpdate.Status)
	case <-time.After(2 * time.Second):
		t.Fatal("expected session_updated event for warm-idle transition")
	}
}

func TestManager_EndSession_PublishesSessionUpdate(t *testing.T) {
	t.Parallel()
	mgr, _, _, hub, _ := newManagerWithHub(t)
	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "x"})
	require.NoError(t, err)

	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)

	ch, _, err := hub.Subscribe(sess.ID, 0)
	require.NoError(t, err)
	t.Cleanup(func() { hub.Unsubscribe(sess.ID, ch) })

	require.NoError(t, mgr.EndSession(ctx, sess.ID))

	// publishSessionUpdate runs in a goroutine, so we may receive status events
	// from earlier transitions (e.g. active from OpenSession) before cold.
	// Drain until we find the cold event or time out.
	deadline := time.After(2 * time.Second)

	for {
		select {
		case e := <-ch:
			require.Equal(t, chat.SSEKindSessionUpdate, e.Kind)
			require.NotNil(t, e.SessionUpdate)
			require.NotNil(t, e.SessionUpdate.Status)

			if *e.SessionUpdate.Status == chat.StatusCold {
				// Check that RehydrationActive is also set to false.
				require.NotNil(t, e.SessionUpdate.RehydrationActive,
					"EndSession session_updated must include RehydrationActive")
				assert.False(t, *e.SessionUpdate.RehydrationActive)

				return
			}
			// Any other status (e.g. active from OpenSession's goroutine) - keep draining.
		case <-deadline:
			t.Fatal("expected session_updated event for cold transition")
		}
	}
}

func TestManager_MarkActive_WarmIdleToActive_PublishesUpdate(t *testing.T) {
	t.Parallel()
	mgr, _, store, hub, clk := newManagerWithHub(t)
	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "x"})
	require.NoError(t, err)

	sess.Status = chat.StatusActive
	sess.ContainerID = "c-1"
	require.NoError(t, store.UpdateSession(ctx, sess))

	require.NoError(t, mgr.MarkWarmIdle(ctx, sess.ID))

	ch, _, err := hub.Subscribe(sess.ID, 0)
	require.NoError(t, err)
	t.Cleanup(func() { hub.Unsubscribe(sess.ID, ch) })

	// publishSessionUpdate runs in a goroutine, so the warm-idle event from
	// MarkWarmIdle may race with our subscribe. We snapshot LastActive
	// before calling MarkActive and drain events until we find active.

	// Snapshot LastActive before MarkActive.
	before, err := store.GetSession(ctx, sess.ID)
	require.NoError(t, err)

	// Advance clock so MarkActive stamps a distinct LastActive.
	clk.Advance(5 * time.Second)

	require.NoError(t, mgr.MarkActive(ctx, sess.ID))

	got, err := store.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	assert.Equal(t, chat.StatusActive, got.Status)
	assert.True(t, got.LastActive.After(before.LastActive), "LastActive must be refreshed")

	// Drain until we find the active event (may be preceded by the warm-idle
	// goroutine racing the subscribe).
	deadline := time.After(2 * time.Second)

	for {
		select {
		case e := <-ch:
			require.Equal(t, chat.SSEKindSessionUpdate, e.Kind)
			require.NotNil(t, e.SessionUpdate)
			require.NotNil(t, e.SessionUpdate.Status)

			if *e.SessionUpdate.Status == chat.StatusActive {
				return // found it
			}
			// warm-idle event from the earlier goroutine - keep draining.
		case <-deadline:
			t.Fatal("expected session_updated event for active promotion")
		}
	}
}

func TestManager_MarkActive_AlreadyActive_NoOp(t *testing.T) {
	t.Parallel()
	mgr, _, store, hub, _ := newManagerWithHub(t)
	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "x"})
	require.NoError(t, err)

	sess.Status = chat.StatusActive
	sess.ContainerID = "c-1"
	require.NoError(t, store.UpdateSession(ctx, sess))

	beforeLastActive := sess.LastActive

	ch, _, err := hub.Subscribe(sess.ID, 0)
	require.NoError(t, err)
	t.Cleanup(func() { hub.Unsubscribe(sess.ID, ch) })

	// MarkActive on an already-active session is a no-op.
	require.NoError(t, mgr.MarkActive(ctx, sess.ID))

	got, err := store.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	assert.Equal(t, chat.StatusActive, got.Status)
	assert.Equal(t, beforeLastActive, got.LastActive, "LastActive must not change on no-op")

	// No SSE event should be published.
	select {
	case <-ch:
		t.Fatal("unexpected SSE event for no-op MarkActive on active session")
	default:
	}
}

func TestManager_MarkActive_Cold_NoOp(t *testing.T) {
	t.Parallel()
	mgr, _, store, hub, _ := newManagerWithHub(t)
	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "x"})
	require.NoError(t, err)

	ch, _, err := hub.Subscribe(sess.ID, 0)
	require.NoError(t, err)
	t.Cleanup(func() { hub.Unsubscribe(sess.ID, ch) })

	// Session is cold by default; MarkActive must not change it.
	require.NoError(t, mgr.MarkActive(ctx, sess.ID))

	got, err := store.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	assert.Equal(t, chat.StatusCold, got.Status, "cold session must stay cold")

	// No SSE event.
	select {
	case <-ch:
		t.Fatal("unexpected SSE event for no-op MarkActive on cold session")
	default:
	}
}

func TestManager_SendUserMessage_WarmIdle_PromotesToActive(t *testing.T) {
	t.Parallel()
	mgr, _, store, _, _ := newManagerWithHub(t)
	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "x"})
	require.NoError(t, err)

	// Force to warm-idle.
	sess.Status = chat.StatusWarmIdle
	sess.ContainerID = "c-1"
	require.NoError(t, store.UpdateSession(ctx, sess))

	_, err = mgr.SendUserMessage(ctx, sess.ID, "hello")
	require.NoError(t, err)

	got, err := store.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	assert.Equal(t, chat.StatusActive, got.Status, "SendUserMessage must promote warm-idle to active")
}

// TestManager_OpenSession_MaxConcurrent_ParallelTOCTOU exercises the
// concurrency cap under a tight race: ten goroutines call OpenSession at
// once with MaxConcurrent=2. Without the lock fix, the two ListSessions
// reads happen before any StartChat call mutates the store, so several
// goroutines pass the limit check simultaneously and the backend sees
// more than two StartChat calls. With the fix exactly two start.
func TestManager_OpenSession_MaxConcurrent_ParallelTOCTOU(t *testing.T) {
	store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	const total = 10

	// slowStartBackend stalls StartChat briefly to widen the race window.
	backend := &slowStartBackend{delay: 10 * time.Millisecond}

	mgr := newManager(t, chat.Config{
		Store: store, Backend: backend, Clock: clock.Real(),
		IdleTTL: time.Hour, MaxConcurrent: 2,
	})

	ctx := context.Background()

	ids := make([]string, total)

	for i := range total {
		sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "", CreatedBy: "x"})
		require.NoError(t, err)

		ids[i] = sess.ID
	}

	var (
		wg        sync.WaitGroup
		successes atomic.Int64
		rejects   atomic.Int64
	)

	for _, id := range ids {
		wg.Add(1)

		go func(sessID string) {
			defer wg.Done()

			_, err := mgr.OpenSession(ctx, sessID)

			switch {
			case err == nil:
				successes.Add(1)
			case errors.Is(err, chat.ErrTooManyConcurrent):
				rejects.Add(1)
			default:
				t.Errorf("OpenSession(%s) unexpected error: %v", sessID, err)
			}
		}(id)
	}

	wg.Wait()

	assert.Equal(t, int64(2), successes.Load(), "exactly MaxConcurrent (=2) opens must succeed")
	assert.Equal(t, int64(total-2), rejects.Load(), "all other opens must be rejected")
	assert.LessOrEqual(t, backend.startCalls.Load(), int64(2),
		"Backend.StartChat must be called at most MaxConcurrent times (no leaked containers)")
}

// TestManager_AppendMessage_SeqMonotonicUnderConcurrency exercises the
// serialisation fix: concurrent AppendMessage calls on the same session must
// land in the store both (a) with strictly monotonic seq values and (b) in
// insertion order - so the rowid order matches the seq order. Without
// holding m.mu across the store insert, two appends can race past one
// another and land out of seq order on disk.
func TestManager_AppendMessage_SeqMonotonicUnderConcurrency(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "chats.db")

	store, err := sqlite.Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	mgr := newManager(t, chat.Config{
		Store: store, Backend: &stubBackend{}, Clock: clock.Real(), IdleTTL: time.Hour,
	})

	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "seq", CreatedBy: "x"})
	require.NoError(t, err)

	const N = 50

	var wg sync.WaitGroup

	wg.Add(N)

	for i := range N {
		go func(i int) {
			defer wg.Done()

			_, err := mgr.AppendMessage(ctx, sess.ID, chat.RoleAssistantText, strconv.Itoa(i))
			assert.NoError(t, err)
		}(i)
	}

	wg.Wait()

	// (a) ListMessages orders by seq; verify seqs are 1..N with no holes.
	msgs, err := store.ListMessages(ctx, sess.ID, 0, 1000)
	require.NoError(t, err)
	require.Len(t, msgs, N)

	for i, m := range msgs {
		assert.Equal(t, int64(i+1), m.Seq, "seq %d should be %d", i, i+1)
	}

	// (b) Open the DB directly and query in rowid order. The seq column
	// must increase monotonically with rowid - i.e. the insertion order
	// matches the seq order. This is the assertion that fails when the
	// store write happens outside the seq-assignment lock.
	db, err := sql.Open("sqlite", dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	rows, err := db.QueryContext(ctx,
		`SELECT seq FROM chat_messages WHERE session_id = ? ORDER BY id ASC`, sess.ID)
	require.NoError(t, err)
	t.Cleanup(func() { _ = rows.Close() })

	var prev int64

	for rows.Next() {
		var seq int64
		require.NoError(t, rows.Scan(&seq))
		assert.Greater(t, seq, prev,
			"insertion order: seq must increase with rowid, got prev=%d cur=%d", prev, seq)
		prev = seq
	}

	require.NoError(t, rows.Err())
}

type slowStartBackend struct {
	delay      time.Duration
	startCalls atomic.Int64
}

func (s *slowStartBackend) StartChat(_ context.Context, _ chat.StartChatOpts) (string, error) {
	s.startCalls.Add(1)
	time.Sleep(s.delay)

	return "container-" + strconv.FormatInt(s.startCalls.Load(), 10), nil
}

func (s *slowStartBackend) EndChat(_ context.Context, _ string) error { return nil }

func (s *slowStartBackend) SendChatMessage(_ context.Context, _ protocol.MessagePayload) error {
	return nil
}

func (s *slowStartBackend) StreamLogs(ctx context.Context, _ string, _ func(chat.LogEntry)) error {
	<-ctx.Done()

	return ctx.Err()
}

func TestManager_OpenSession_RespectsMaxConcurrent(t *testing.T) {
	store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	backend := &stubBackend{}
	mgr := newManager(t, chat.Config{
		Store: store, Backend: backend, Clock: clock.Real(),
		IdleTTL: time.Hour, MaxConcurrent: 2,
		ResolveProjectExec: func(_ context.Context, _ string) (chat.ProjectExecInfo, error) {
			return chat.ProjectExecInfo{}, nil
		},
	})

	ctx := context.Background()
	for range 2 {
		sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "", CreatedBy: "x"})
		require.NoError(t, err)
		_, err = mgr.OpenSession(ctx, sess.ID)
		require.NoError(t, err)
	}

	// Third open should fail with ErrTooManyConcurrent.
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "", CreatedBy: "x"})
	require.NoError(t, err)
	_, err = mgr.OpenSession(ctx, sess.ID)
	require.ErrorIs(t, err, chat.ErrTooManyConcurrent)
}

func TestManager_ListSessions_FilterByStatus(t *testing.T) {
	mgr, _, store := newManagerWithStubs(t)
	ctx := context.Background()

	sess1, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "a", CreatedBy: "x"})
	require.NoError(t, err)
	sess2, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "b", CreatedBy: "x"})
	require.NoError(t, err)

	// Flip sess2 to warm-idle in the store.
	sess2.Status = chat.StatusWarmIdle
	require.NoError(t, store.UpdateSession(ctx, sess2))

	all, err := mgr.ListSessions(ctx, chat.SessionFilter{})
	require.NoError(t, err)
	assert.Len(t, all, 2)

	cold, err := mgr.ListSessions(ctx, chat.SessionFilter{Status: chat.StatusCold})
	require.NoError(t, err)
	assert.Len(t, cold, 1)
	assert.Equal(t, sess1.ID, cold[0].ID)
}

func TestManager_DeleteSession_ColdDeletesRow(t *testing.T) {
	mgr, _, store := newManagerWithStubs(t)
	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "x"})
	require.NoError(t, err)

	require.NoError(t, mgr.DeleteSession(ctx, sess.ID))

	_, err = store.GetSession(ctx, sess.ID)
	require.ErrorIs(t, err, chat.ErrSessionNotFound)
}

func TestManager_DeleteSession_ActiveEndsFirst(t *testing.T) {
	mgr, backend, store := newManagerWithStubs(t)
	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "x"})
	require.NoError(t, err)

	sess.Status = chat.StatusActive
	sess.ContainerID = "c-1"
	require.NoError(t, store.UpdateSession(ctx, sess))

	require.NoError(t, mgr.DeleteSession(ctx, sess.ID))

	assert.Equal(t, int64(1), backend.endCalls.Load(), "EndSession must have stopped the container")

	_, err = store.GetSession(ctx, sess.ID)
	require.ErrorIs(t, err, chat.ErrSessionNotFound)
}

func TestManager_SendUserMessage_HappyPath(t *testing.T) {
	mgr, backend, store := newManagerWithStubs(t)
	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "x"})
	require.NoError(t, err)
	// Pre-open to active so OpenSession is not needed inside SendUserMessage.
	sess.Status = chat.StatusActive
	sess.ContainerID = "c-1"
	require.NoError(t, store.UpdateSession(ctx, sess))

	msgID, err := mgr.SendUserMessage(ctx, sess.ID, "hello world")
	require.NoError(t, err)
	assert.NotEmpty(t, msgID)
	assert.Equal(t, int64(1), backend.sendCalls.Load(), "SendChatMessage must be called once")

	msgs, err := store.ListMessages(ctx, sess.ID, 0, 100)
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	assert.Equal(t, chat.RoleUser, msgs[0].Role)
	assert.Equal(t, "hello world", msgs[0].Content)
}

// TestManager_SendUserMessage_BackendErrorDoesNotPersist exercises the
// backend-first ordering: if the backend.SendChatMessage call fails, the
// user message is NOT persisted and not published to the hub. The UI sees
// the error and can retry without ending up with an orphaned echo.
func TestManager_SendUserMessage_BackendErrorDoesNotPersist(t *testing.T) {
	mgr, backend, store := newManagerWithStubs(t)
	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "x"})
	require.NoError(t, err)

	sess.Status = chat.StatusActive
	sess.ContainerID = "c-1"
	require.NoError(t, store.UpdateSession(ctx, sess))

	backend.sendErr = errors.New("backend unreachable")

	_, err = mgr.SendUserMessage(ctx, sess.ID, "hello")
	require.Error(t, err, "backend failure must propagate to the caller")
	assert.Contains(t, err.Error(), "backend unreachable")

	// No persisted user message - the backend-first ordering means we never
	// got past the backend call.
	msgs, err := store.ListMessages(ctx, sess.ID, 0, 100)
	require.NoError(t, err)
	assert.Empty(t, msgs, "no user message must be persisted when Backend.SendChatMessage fails")
}

// TestManager_SendUserMessage_AutoRecoverColdOnRepeatedBackendUnreachable: an
// unreachable chat backend is only detectable via repeated send failures.
// After maxConsecutiveSendFailures the session must flip to cold so the next
// send resumes through the cold open.
func TestManager_SendUserMessage_AutoRecoverColdOnRepeatedBackendUnreachable(t *testing.T) {
	mgr, backend, store := newManagerWithStubs(t)
	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "x"})
	require.NoError(t, err)

	sess.Status = chat.StatusActive
	sess.ContainerID = "c-1"
	require.NoError(t, store.UpdateSession(ctx, sess))

	dialErr := fmt.Errorf("dial tcp 127.0.0.1:8090: connect: connection refused: %w", chat.ErrBackendUnreachable)
	backend.sendErr = dialErr

	// First two failures must NOT flip the session - only the threshold does.
	for range 2 {
		_, sendErr := mgr.SendUserMessage(ctx, sess.ID, "hello")
		require.Error(t, sendErr)
	}

	got, err := store.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	assert.Equal(t, chat.StatusActive, got.Status, "session must stay active before the threshold is reached")

	// Third consecutive failure crosses the threshold.
	_, err = mgr.SendUserMessage(ctx, sess.ID, "hello again")
	require.Error(t, err, "the call that trips the threshold still reports its own send failure")

	got, err = store.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	assert.Equal(t, chat.StatusCold, got.Status, "session must auto-flip to cold after repeated backend-unreachable failures")
	assert.Empty(t, got.ContainerID, "cold session must have its container_id cleared")

	// The next send attempt must resume via the existing cold-open path.
	backend.sendErr = nil

	_, err = mgr.SendUserMessage(ctx, sess.ID, "recovered")
	require.NoError(t, err, "next send must succeed via cold-open once the backend is reachable again")
	assert.Equal(t, int64(1), backend.startCalls.Load(), "cold-open must call StartChat to resume the session")
}

func TestManager_SendUserMessage_OpensColdSession(t *testing.T) {
	mgr, backend, _ := newManagerWithStubs(t)
	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "x"})
	require.NoError(t, err)
	// Session remains cold - SendUserMessage must open it first.

	_, err = mgr.SendUserMessage(ctx, sess.ID, "hi")
	require.NoError(t, err)
	assert.Equal(t, int64(1), backend.startCalls.Load(), "cold session must trigger StartChat")
	assert.Equal(t, int64(1), backend.sendCalls.Load())
}

func TestManager_SetTitle_ChangesTitle(t *testing.T) {
	mgr, _, store := newManagerWithStubs(t)
	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "old", CreatedBy: "x"})
	require.NoError(t, err)

	require.NoError(t, mgr.SetTitle(ctx, sess.ID, "new title"))

	got, err := store.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	assert.Equal(t, "new title", got.Title)
}

// TestManager_OpenSession_BridgesWorkerLogs verifies that an assistant text
// event emitted by the backend's /logs stream is persisted as an
// assistant_text message and published to the SSE hub. Without this
// bridge, the browser would see only the user echo and no reply.
func TestManager_OpenSession_BridgesWorkerLogs(t *testing.T) {
	store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	delivered := make(chan struct{})
	backend := &stubBackend{
		streamLogsFn: func(ctx context.Context, _ string, onEntry func(chat.LogEntry)) error {
			onEntry(chat.LogEntry{Type: "text", Content: "Hello back."})
			close(delivered)

			<-ctx.Done()

			return ctx.Err()
		},
	}

	hub := chat.NewSSEHub(128)
	mgr := newManager(t, chat.Config{
		Store:   store,
		Backend: backend,
		Clock:   clock.Real(),
		IdleTTL: time.Hour,
		Hub:     hub,
	})

	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "bridge", CreatedBy: "human:test"})
	require.NoError(t, err)

	ch, _, _ := hub.Subscribe(sess.ID, 0)

	t.Cleanup(func() { hub.Unsubscribe(sess.ID, ch) })

	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)

	select {
	case <-delivered:
	case <-time.After(2 * time.Second):
		t.Fatal("StreamLogs onEntry never invoked")
	}

	// Drain until we find the assistant_text message event. The goroutine-based
	// publishSessionUpdate from OpenSession (cold→active) may deliver a session_updated
	// event first - skip those.
	deadline := time.After(2 * time.Second)

	for {
		select {
		case e := <-ch:
			if e.Kind == chat.SSEKindSessionUpdate {
				continue // skip lifecycle events
			}

			assert.Equal(t, chat.RoleAssistantText, e.Role)
			assert.Equal(t, "Hello back.", e.Content)
			assert.Equal(t, int64(1), e.Seq)

			goto foundMessage
		case <-deadline:
			t.Fatal("hub did not receive assistant_text event")
		}
	}

foundMessage:

	// EndSession should stop the consumer; verify via streamCalls staying at 1.
	require.NoError(t, mgr.EndSession(ctx, sess.ID))

	// Re-opening should kick off a new consumer (idempotency check would
	// require another OpenSession; verifying stop is enough for this test).
	assert.Equal(t, int64(1), backend.streamCalls.Load())
}

// TestManager_StatusFrames_DriveAssistantWorking verifies the run-state frame
// contract: "status" frames from the backend's /logs stream flip the in-memory
// assistant-working flag, publish session_updated transitions, and never
// become transcript rows.
func TestManager_StatusFrames_DriveAssistantWorking(t *testing.T) {
	store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	delivered := make(chan struct{})
	backend := &stubBackend{
		streamLogsFn: func(ctx context.Context, _ string, onEntry func(chat.LogEntry)) error {
			onEntry(chat.LogEntry{Type: "status", Content: "working"})
			onEntry(chat.LogEntry{Type: "status", Content: "idle"})
			close(delivered)

			<-ctx.Done()

			return ctx.Err()
		},
	}

	hub := chat.NewSSEHub(128)
	mgr := newManager(t, chat.Config{
		Store:   store,
		Backend: backend,
		Clock:   clock.Real(),
		IdleTTL: time.Hour,
		Hub:     hub,
	})

	t.Cleanup(func() { _ = mgr.Close(context.Background()) })

	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "status", CreatedBy: "human:test"})
	require.NoError(t, err)

	ch, _, _ := hub.Subscribe(sess.ID, 0)

	t.Cleanup(func() { hub.Unsubscribe(sess.ID, ch) })

	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)

	select {
	case <-delivered:
	case <-time.After(2 * time.Second):
		t.Fatal("StreamLogs onEntry never invoked")
	}

	// Collect the working transitions, skipping unrelated session updates
	// (e.g. the cold→active status publish from OpenSession).
	var transitions []bool

	deadline := time.After(2 * time.Second)

	for len(transitions) < 2 {
		select {
		case e := <-ch:
			if e.Kind != chat.SSEKindSessionUpdate || e.SessionUpdate == nil ||
				e.SessionUpdate.AssistantWorking == nil {
				continue
			}

			if *e.SessionUpdate.AssistantWorking {
				assert.NotNil(t, e.SessionUpdate.AssistantWorkingSince,
					"working=true must carry the start timestamp")
			} else {
				assert.Nil(t, e.SessionUpdate.AssistantWorkingSince)
			}

			transitions = append(transitions, *e.SessionUpdate.AssistantWorking)
		case <-deadline:
			t.Fatalf("timed out waiting for working transitions, got %v", transitions)
		}
	}

	assert.Equal(t, []bool{true, false}, transitions)

	// Status frames must never become transcript rows.
	msgs, err := mgr.ListMessages(ctx, sess.ID, 0, 100)
	require.NoError(t, err)
	assert.Empty(t, msgs, "status frames must not be persisted")
}

// TestManager_EndThenReopen_SpawnsFreshConsumer is the regression for the
// startConsumer ↔ stopConsumer cleanup race. With the unfixed code,
// stopConsumer cancels the consumer context and returns immediately; the
// goroutine's deferred map-delete runs asynchronously. A fast Reopen that
// runs while the deferred delete is still pending finds a stale entry in
// m.consumers and returns early - the new session has no log bridge.
//
// We simulate slow goroutine exit with a streamLogsFn that sleeps after
// ctx.Done. With the fix, stopConsumer waits on a per-consumer done channel
// and the entry is gone before Reopen runs.
func TestManager_EndThenReopen_SpawnsFreshConsumer(t *testing.T) {
	store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	backend := &stubBackend{
		streamLogsFn: func(ctx context.Context, _ string, _ func(chat.LogEntry)) error {
			<-ctx.Done()
			// Simulate slow goroutine exit - the goroutine has received cancel
			// but has not yet run its cleanup defers.
			time.Sleep(50 * time.Millisecond)

			return ctx.Err()
		},
	}

	mgr := newManager(t, chat.Config{
		Store:   store,
		Backend: backend,
		Clock:   clock.Real(),
		IdleTTL: time.Hour,
	})

	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "human:x"})
	require.NoError(t, err)

	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)
	require.Eventually(t, func() bool { return backend.streamCalls.Load() == 1 },
		time.Second, 5*time.Millisecond, "first open must start consumer")

	require.NoError(t, mgr.EndSession(ctx, sess.ID))

	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)

	// Without the fix, streamCalls stays at 1 because the second startConsumer
	// returned early on a stale map entry.
	require.Eventually(t, func() bool { return backend.streamCalls.Load() == 2 },
		time.Second, 5*time.Millisecond,
		"Reopen after End must spawn a fresh worker-log consumer")

	require.NoError(t, mgr.EndSession(ctx, sess.ID))
}

// TestManager_AppendMessage_TruncatesOversizedContent verifies that
// backend-emitted entries beyond the per-message size cap are truncated with
// a marker before persistence. Without this cap, a chatty tool (cat of a
// large file, verbose tool_result) fills chats.db linearly and never
// reclaims the space.
func TestManager_AppendMessage_TruncatesOversizedContent(t *testing.T) {
	mgr, _, store := newManagerWithStubs(t)
	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "x"})
	require.NoError(t, err)

	huge := strings.Repeat("a", 100*1024)

	msg, err := mgr.AppendMessage(ctx, sess.ID, chat.RoleAssistantText, huge)
	require.NoError(t, err)
	assert.Less(t, len(msg.Content), len(huge), "oversized content must be truncated")
	assert.LessOrEqual(t, len(msg.Content), 32*1024+64, "truncated content must fit the cap (with marker)")
	assert.Contains(t, msg.Content, "[truncated]", "truncation must leave a marker")

	msgs, err := store.ListMessages(ctx, sess.ID, 0, 10)
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	assert.Equal(t, msg.Content, msgs[0].Content, "persisted content must match returned content")
}

// TestManager_AppendMessage_DoesNotTruncateSmallContent ensures the cap only
// fires on oversized content.
func TestManager_AppendMessage_DoesNotTruncateSmallContent(t *testing.T) {
	mgr, _, _ := newManagerWithStubs(t)
	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "x"})
	require.NoError(t, err)

	msg, err := mgr.AppendMessage(ctx, sess.ID, chat.RoleAssistantText, "hello world")
	require.NoError(t, err)
	assert.Equal(t, "hello world", msg.Content, "small content must not be touched")
}

func TestManager_OpenSession_ColdWithPriorTranscript_SendsResume(t *testing.T) {
	mgr, backend, _ := newManagerWithStubsAndConfig(t, chat.Config{IdleTTL: time.Hour})
	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "x"})
	require.NoError(t, err)

	// Seed a transcript so transcript.Build returns a non-nil resume.
	_, err = mgr.AppendMessage(ctx, sess.ID, chat.RoleUser, "first goal")
	require.NoError(t, err)
	_, err = mgr.AppendMessage(ctx, sess.ID, chat.RoleAssistantText, "okay")
	require.NoError(t, err)

	// End so the next OpenSession follows the cold-branch.
	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)
	require.NoError(t, mgr.EndSession(ctx, sess.ID))

	// Reopen.
	reopened, err := mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)
	assert.Equal(t, chat.StatusActive, reopened.Status)

	backend.mu.Lock()
	opts := backend.lastOpts
	backend.mu.Unlock()

	assert.Equal(t, sess.ID, opts.SessionID)
	require.NotNil(t, opts.Resume, "Resume must be sent on cold-reopen with prior transcript")
	require.GreaterOrEqual(t, len(opts.Resume.Turns), 2,
		"resume payload should carry the prior user + assistant turns")
}

func TestManager_OpenSession_ColdEmptyTranscript_OmitsResume(t *testing.T) {
	mgr, backend, _ := newManagerWithStubsAndConfig(t, chat.Config{IdleTTL: time.Hour})
	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "x"})
	require.NoError(t, err)

	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)

	backend.mu.Lock()
	opts := backend.lastOpts
	backend.mu.Unlock()

	assert.Nil(t, opts.Resume, "fresh session must not carry a Resume")
}

func TestManager_OpenSession_PassesModel(t *testing.T) {
	mgr, backend, _ := newManagerWithStubsAndConfig(t, chat.Config{
		IdleTTL:      time.Hour,
		DefaultModel: "claude-sonnet-4-6",
	})
	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{
		Title:     "t",
		CreatedBy: "x",
		Model:     "claude-opus-4-7",
	})
	require.NoError(t, err)

	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)

	backend.mu.Lock()
	opts := backend.lastOpts
	backend.mu.Unlock()

	assert.Equal(t, "claude-opus-4-7", opts.Model,
		"session-stored model must be passed to the backend")
}

func TestManager_OpenSession_FallsBackToDefaultModel(t *testing.T) {
	mgr, backend, _ := newManagerWithStubsAndConfig(t, chat.Config{
		IdleTTL:      time.Hour,
		DefaultModel: "claude-sonnet-4-6",
	})
	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "x"})
	require.NoError(t, err)

	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)

	backend.mu.Lock()
	opts := backend.lastOpts
	backend.mu.Unlock()

	assert.Equal(t, "claude-sonnet-4-6", opts.Model,
		"empty session.Model falls back to config DefaultModel")
}

func TestManager_CompleteRehydration_PersistsSummaryAndFlipsFlag(t *testing.T) {
	mgr, _, store := newManagerWithStubsAndConfig(t, chat.Config{IdleTTL: time.Hour})
	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "x"})
	require.NoError(t, err)

	// Seed a transcript and reopen so rehydration_active flips on.
	_, err = mgr.AppendMessage(ctx, sess.ID, chat.RoleUser, "task")
	require.NoError(t, err)
	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)
	require.NoError(t, mgr.EndSession(ctx, sess.ID))
	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)

	reopened, err := store.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	require.True(t, reopened.RehydrationActive, "reopen with prior transcript should set rehydration_active=true")

	err = mgr.CompleteRehydration(ctx, sess.ID, "Picking up where we left off - re-cloned foo.")
	require.NoError(t, err)

	flipped, err := store.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	assert.False(t, flipped.RehydrationActive, "CompleteRehydration must flip flag off")

	msgs, err := store.ListMessages(ctx, sess.ID, 0, 100)
	require.NoError(t, err)

	var summary *chat.Message

	for i, msg := range msgs {
		if msg.Role == chat.RoleAssistantText && msg.Content[:7] == "Picking" {
			summary = &msgs[i]

			break
		}
	}

	require.NotNil(t, summary, "summary message must be persisted")
	assert.False(t, summary.RehydrationPhase, "summary message must NOT carry the phase flag")
}

func TestManager_CompleteRehydration_Idempotent(t *testing.T) {
	t.Parallel()
	mgr, _, store := newManagerWithStubsAndConfig(t, chat.Config{IdleTTL: time.Hour})
	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "x"})
	require.NoError(t, err)

	// Set rehydration active, then complete it.
	require.NoError(t, mgr.SetRehydrationActiveForTest(ctx, sess.ID, true))
	require.NoError(t, mgr.CompleteRehydration(ctx, sess.ID, "first call"))

	// Second call - must succeed and NOT append a second summary.
	before, err := store.ListMessages(ctx, sess.ID, 0, 100)
	require.NoError(t, err)

	require.NoError(t, mgr.CompleteRehydration(ctx, sess.ID, "second call"))

	after, err := store.ListMessages(ctx, sess.ID, 0, 100)
	require.NoError(t, err)

	assert.Len(t, after, len(before),
		"second call must not append another summary")
}

func TestManager_SendUserMessage_EndsRehydrationPhase(t *testing.T) {
	mgr, _, store := newManagerWithStubsAndConfig(t, chat.Config{IdleTTL: time.Hour})
	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "x"})
	require.NoError(t, err)

	_, err = mgr.AppendMessage(ctx, sess.ID, chat.RoleUser, "task")
	require.NoError(t, err)
	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)
	require.NoError(t, mgr.EndSession(ctx, sess.ID))
	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)

	active, err := store.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	require.True(t, active.RehydrationActive)

	_, err = mgr.SendUserMessage(ctx, sess.ID, "follow up")
	require.NoError(t, err)

	after, err := store.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	assert.False(t, after.RehydrationActive,
		"first user message during rehydration must flip the flag off")
}

func TestManager_EndSession_ResetsRehydrationActive(t *testing.T) {
	mgr, _, store := newManagerWithStubsAndConfig(t, chat.Config{IdleTTL: time.Hour})
	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "x"})
	require.NoError(t, err)

	_, err = mgr.AppendMessage(ctx, sess.ID, chat.RoleUser, "task")
	require.NoError(t, err)
	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)
	require.NoError(t, mgr.EndSession(ctx, sess.ID))
	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)

	require.NoError(t, mgr.EndSession(ctx, sess.ID))

	got, err := store.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	assert.False(t, got.RehydrationActive,
		"EndSession must clear the rehydration flag in the cold transition")
}

// TestManager_OpenSession_RollbackOnRehydrationPersistFailure verifies that if
// the store.SetRehydrationActive write fails after the container is already up,
// OpenSession rolls back the container (EndChat), clears the in-memory cache,
// resets the session row to cold, and returns an error - leaving no orphaned
// active container with an unset rehydration flag.
func TestManager_OpenSession_RollbackOnRehydrationPersistFailure(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	inner, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = inner.Close() })

	fstore := &failingStore{Store: inner}
	backend := &stubBackend{}

	mgr := newManager(t, chat.Config{
		Store:   fstore,
		Backend: backend,
		Clock:   clock.Real(),
		IdleTTL: time.Hour,
	})

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Project: "p", CreatedBy: "human:t"})
	require.NoError(t, err)

	// Seed a message so cold-reopen triggers the rehydration path.
	_, err = mgr.AppendMessage(ctx, sess.ID, chat.RoleUser, `{"text":"hi"}`)
	require.NoError(t, err)

	// End the session so next OpenSession is cold with a non-empty transcript.
	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)
	require.NoError(t, mgr.EndSession(ctx, sess.ID))

	// Arm the one-shot fault: next SetRehydrationActive call will fail.
	fstore.FailNextSetRehydration()

	_, err = mgr.OpenSession(ctx, sess.ID)
	require.Error(t, err, "OpenSession must fail when the rehydration flag cannot be persisted")

	// The container that was started must have been rolled back.
	require.Equal(t, int64(2), backend.endCalls.Load(),
		"EndChat must be called once for the explicit EndSession, once for the rollback")

	// Session must be back to cold so the next open is a clean retry.
	got, err := inner.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	require.Equal(t, chat.StatusCold, got.Status, "failed open must leave session cold")
	assert.Empty(t, got.ContainerID, "container ID must be cleared on rollback")
	assert.False(t, got.RehydrationActive, "rehydration_active must not be set after failed open")
}

// TestSetRehydrationActive_StoreAndCacheStayInSync drives many concurrent
// flips through setRehydrationActive and asserts the on-disk value equals
// the in-memory cache value once the dust settles. When the store write
// happens outside m.mu, two callers writing opposite booleans can land in
// opposite orders on disk vs cache, leaving the cache permanently desynced.
// Holding m.mu across both writes forces a single serialization point so
// whichever value commits to disk last is also the cache value on return.
//
// The store is wrapped in yieldingStore which sleeps a jittered amount
// after every SetRehydrationActive call. SQLite's UPDATE is heavyweight
// relative to the trivial cache write that follows, so without an
// explicit, variable post-store delay the cache writes drain in lockstep
// with the store commits and the race window collapses. The jitter
// scatters cache writes out of store-commit order - the schedule that
// exposes the regression. Multiple flips per goroutine compound the
// variance; iterating the outer batch a few times makes a single CI run
// likely to catch the bug.
func TestSetRehydrationActive_StoreAndCacheStayInSync(t *testing.T) {
	inner, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = inner.Close() })

	store := &yieldingStore{Store: inner}
	backend := &stubBackend{}
	mgr := newManager(t, chat.Config{
		Store:   store,
		Backend: backend,
		Clock:   clock.Real(),
		IdleTTL: time.Hour,
	})

	sess, err := mgr.CreateSession(context.Background(), chat.CreateInput{
		Title:     "ordering",
		Project:   "alpha",
		CreatedBy: "human:test",
	})
	require.NoError(t, err)

	// Several batches of 100 concurrent flips. After each batch the
	// cache value must equal the persisted store value - they are
	// written under the same lock, so no schedule should split them.
	// Each batch is an independent observation; running enough of them
	// makes a single -count=10 CI run very likely to surface a
	// regression.
	//
	// flipErr captures any error from inside the goroutines. testifylint
	// (go-require) bans require.* in goroutines because it Goexits the
	// caller, not the test - flip errors are funneled out here instead.
	var flipErr atomic.Pointer[error]

	for batch := range 5 {
		var wg sync.WaitGroup

		for i := range 100 {
			wg.Add(1)

			active := i%2 == 0

			go func() {
				defer wg.Done()

				if err := mgr.SetRehydrationActiveForTest(context.Background(), sess.ID, active); err != nil {
					flipErr.Store(&err)
				}
			}()
		}

		wg.Wait()

		if err := flipErr.Load(); err != nil {
			require.NoError(t, *err, "setRehydrationActive flip failed inside goroutine")
		}

		stored, err := store.GetSession(context.Background(), sess.ID)
		require.NoError(t, err)

		cached, ok := mgr.RehydrationActiveCacheForTest(sess.ID)
		require.True(t, ok, "cache must be populated after setRehydrationActive calls")
		require.Equalf(t, stored.RehydrationActive, cached,
			"batch %d: cache value %v diverged from stored value %v",
			batch, cached, stored.RehydrationActive)
	}
}

func TestManager_HandleUsageEntry_UpdatesContextTokens(t *testing.T) {
	hub := chat.NewSSEHub(64)

	store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	backend := &usageStreamingBackend{
		entries: []chat.LogEntry{
			{
				Type: "usage",
				Usage: &chat.TokenUsage{
					InputTokens:       1000,
					OutputTokens:      500,
					CacheReadTokens:   4000,
					CacheCreateTokens: 200,
				},
				Model: "claude-sonnet-4-6",
			},
		},
	}

	mgr := newManager(t, chat.Config{
		Store:        store,
		Backend:      backend,
		Clock:        clock.Real(),
		IdleTTL:      time.Hour,
		Hub:          hub,
		DefaultModel: "claude-sonnet-4-6",
	})

	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "x"})
	require.NoError(t, err)

	// Subscribe BEFORE opening so we observe the session_updated event.
	events, _, _ := hub.Subscribe(sess.ID, 0)

	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)

	// Wait for the usage event to propagate through the consumer. Drain any
	// lifecycle events (e.g. active from cold→active goroutine publish) until
	// we find a session_updated with ContextTokens set.
	var got chat.SSEEvent

	deadline := time.After(2 * time.Second)

	for {
		select {
		case got = <-events:
		case <-deadline:
			t.Fatal("timed out waiting for session_updated event with context_tokens")
		}

		require.Equal(t, chat.SSEKindSessionUpdate, got.Kind, "event must be a session_updated push")
		require.NotNil(t, got.SessionUpdate)

		if got.SessionUpdate.ContextTokens > 0 {
			break // found the usage event
		}
		// Skip lifecycle-status events (e.g. active from cold→active publish).
	}

	// 1000 + 4000 + 200 = 5200 (output tokens NOT included in context).
	assert.Equal(t, int64(5200), got.SessionUpdate.ContextTokens,
		"context_tokens = input + cache_read + cache_create")

	// Wait briefly for the DB write (handleUsageEntry persists then publishes).
	dbDeadline := time.Now().Add(time.Second)
	for time.Now().Before(dbDeadline) {
		s, err := store.GetSession(ctx, sess.ID)
		require.NoError(t, err)

		if s.ContextTokens == 5200 {
			return
		}

		time.Sleep(10 * time.Millisecond)
	}

	t.Fatalf("session.context_tokens never reached 5200")
}

// usageStreamingBackend is a stub Backend that delivers a canned list
// of LogEntry values through StreamLogs (in order, with a small delay so
// the consumer reliably observes them).
type usageStreamingBackend struct {
	entries []chat.LogEntry
}

func (r *usageStreamingBackend) StartChat(_ context.Context, _ chat.StartChatOpts) (string, error) {
	return "container-usage", nil
}

func (r *usageStreamingBackend) EndChat(_ context.Context, _ string) error { return nil }

func (r *usageStreamingBackend) SendChatMessage(_ context.Context, _ protocol.MessagePayload) error {
	return nil
}

func (r *usageStreamingBackend) StreamLogs(ctx context.Context, _ string, onEntry func(chat.LogEntry)) error {
	for _, e := range r.entries {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		onEntry(e)
	}

	<-ctx.Done()

	return ctx.Err()
}

// newManagerWithStubsAndConfig is like newManagerWithStubs but lets the
// caller override the manager Config fields (DefaultModel, IdleTTL, etc.)
// without duplicating the store + stubBackend wiring boilerplate.
func newManagerWithStubsAndConfig(t *testing.T, base chat.Config) (*chat.Manager, *stubBackend, chat.Store) {
	t.Helper()

	store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	backend := &stubBackend{}

	base.Store = store
	base.Backend = backend

	if base.Clock == nil {
		base.Clock = clock.Real()
	}

	mgr := newManager(t, base)

	return mgr, backend, store
}

// TestManager_BuildResume_UsesTailOnLongSession is a regression for
// buildResume loading the oldest 600 messages instead of the newest.
// Sessions past ~600 messages would lose recent context - the "pin last 20
// turns" guarantee in transcript.Build operated on a stale prefix.
func TestManager_BuildResume_UsesTailOnLongSession(t *testing.T) {
	t.Parallel()

	mgr, _, store := newManagerWithStubs(t)
	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "long", Project: "p", CreatedBy: "human:test"})
	require.NoError(t, err)

	// Seed 650 messages directly via the store (bypasses Manager seq tracking,
	// which is intentional - we are testing the read path, not the write path).
	// maxMessagesForBuild is 600, so messages 1..50 must be excluded when
	// using the old ListMessages(0, 600) call but present when using the tail.
	const total = 650

	for i := 1; i <= total; i++ {
		_, err := store.AppendMessage(ctx, chat.Message{
			SessionID: sess.ID,
			Seq:       int64(i),
			Role:      chat.RoleAssistantText,
			Content:   fmt.Sprintf(`{"text":"msg-%d"}`, i),
			CreatedAt: time.Now().UTC().Truncate(time.Second),
		})
		require.NoError(t, err)
	}

	rc := mgr.BuildResumeForTest(ctx, sess.ID)
	require.NotNil(t, rc)
	require.NotEmpty(t, rc.Turns)

	// The most recent message must be in the resume payload.
	last := rc.Turns[len(rc.Turns)-1]
	require.Contains(t, last.Content, `msg-650`, "tail must include the newest message")
}

func TestManager_CompleteRehydration_UnknownSession(t *testing.T) {
	t.Parallel()
	mgr, _, _ := newManagerWithStubs(t)
	err := mgr.CompleteRehydration(context.Background(), "01DOES_NOT_EXIST", "summary text")
	require.Error(t, err)
	require.ErrorIs(t, err, chat.ErrSessionNotFound)
}

func TestManager_OpenSession_WorkspaceDedupesOnReopen(t *testing.T) {
	t.Parallel()
	mgr, _, _ := newManagerWithStubs(t)
	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Project: "proj", CreatedBy: "human:t"})
	require.NoError(t, err)

	for range 5 {
		_, err := mgr.OpenSession(ctx, sess.ID)
		require.NoError(t, err)
		err = mgr.EndSession(ctx, sess.ID)
		require.NoError(t, err)
	}

	got, err := mgr.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	require.Equal(t, []string{"proj"}, got.Workspace, "project must appear once regardless of reopen count")
}

func TestManager_Close_StopsAllConsumers(t *testing.T) {
	t.Parallel()
	mgr, backend, _ := newManagerWithStubs(t)
	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Project: "p", CreatedBy: "human:t"})
	require.NoError(t, err)

	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)

	// Wait for StreamLogs goroutine to start and increment activeStreams.
	require.Eventually(t, func() bool {
		return backend.activeStreams.Load() == 1
	}, time.Second, time.Millisecond, "StreamLogs goroutine must start before Close")

	require.NoError(t, mgr.Close(context.Background()))
	require.Equal(t, int32(0), backend.activeStreams.Load(), "Close must stop all log streams")
}

// countingBackend is a fake Backend whose StartChat behaviour is fully
// controlled by the test via the startChat func field. Used to gate cold-open
// progress on a per-test signal so we can assert that two distinct sessions
// reach the backend concurrently.
type countingBackend struct {
	startChat func(ctx context.Context, opts chat.StartChatOpts) (string, error)
}

func (r *countingBackend) StartChat(ctx context.Context, opts chat.StartChatOpts) (string, error) {
	if r.startChat != nil {
		return r.startChat(ctx, opts)
	}

	return "container-" + opts.SessionID, nil
}

func (r *countingBackend) EndChat(_ context.Context, _ string) error { return nil }

func (r *countingBackend) SendChatMessage(_ context.Context, _ protocol.MessagePayload) error {
	return nil
}

func (r *countingBackend) StreamLogs(ctx context.Context, _ string, _ func(chat.LogEntry)) error {
	<-ctx.Done()

	return ctx.Err()
}

// newTestManagerWithBackend constructs a chat.Manager wired to the supplied
// Backend and a fresh sqlite store, with MaxConcurrent explicitly set
// to 0 (unlimited) so the limit-bounded serialisation path does not gate
// the cold-open singleflight test.
func newTestManagerWithBackend(t *testing.T, backend chat.Backend) (*chat.Manager, chat.Store, func()) {
	t.Helper()

	store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)

	mgr := newManager(t, chat.Config{
		Store:         store,
		Backend:       backend,
		Clock:         clock.Real(),
		IdleTTL:       time.Hour,
		MaxConcurrent: 0,
	})

	cleanup := func() {
		_ = mgr.Close(context.Background())
		_ = store.Close()
	}

	return mgr, store, cleanup
}

// newTestManagerWithStore constructs a chat.Manager wired to the supplied
// Store (typically a wrapper around the real sqlite store that injects faults
// or instruments calls) and a stubBackend. The wrapped store is responsible
// for embedding the real chat.Store; this helper just wires it in. Used by
// tests that need to gate AppendMessage independently from the backend path.
func newTestManagerWithStore(t *testing.T, store chat.Store) (*chat.Manager, *stubBackend, func()) {
	t.Helper()

	backend := &stubBackend{}
	mgr := newManager(t, chat.Config{
		Store:         store,
		Backend:       backend,
		Clock:         clock.Real(),
		IdleTTL:       time.Hour,
		MaxConcurrent: 0,
	})

	cleanup := func() {
		_ = mgr.Close(context.Background())
		_ = store.Close()
	}

	return mgr, backend, cleanup
}

// TestAppendMessage_UnrelatedSessionsDoNotSerialize asserts that two appends
// to two different sessions execute in parallel. The gatingStore parks the
// underlying store write on a per-session channel; the test verifies that
// both calls reach the parked point before either returns. Guards against the
// global m.mu lock in AppendMessage coupling unrelated sessions through the
// seq-assign window.
func TestAppendMessage_UnrelatedSessionsDoNotSerialize(t *testing.T) {
	t.Parallel()

	innerStore, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)

	gate := newSessionGate()
	gating := &gatingStore{Store: innerStore, gate: gate}

	mgr, _, cleanup := newTestManagerWithStore(t, gating)
	defer cleanup()

	sess1, err := mgr.CreateSession(context.Background(), chat.CreateInput{Title: "a", CreatedBy: "human:t"})
	require.NoError(t, err)
	sess2, err := mgr.CreateSession(context.Background(), chat.CreateInput{Title: "b", CreatedBy: "human:t"})
	require.NoError(t, err)

	gate.block(sess1.ID)
	gate.block(sess2.ID)

	var wg sync.WaitGroup

	wg.Add(2)

	go func() {
		defer wg.Done()

		_, _ = mgr.AppendMessage(context.Background(), sess1.ID, chat.RoleUser, "x")
	}()

	go func() {
		defer wg.Done()

		_, _ = mgr.AppendMessage(context.Background(), sess2.ID, chat.RoleUser, "y")
	}()

	require.Eventually(t, func() bool { return gate.waiting(sess1.ID) && gate.waiting(sess2.ID) },
		time.Second, 5*time.Millisecond,
		"both AppendMessage calls must reach the store write concurrently")

	gate.release(sess1.ID)
	gate.release(sess2.ID)
	wg.Wait()
}

// TestOpenSession_ConcurrentColdOpensRunInParallel asserts that two cold
// opens for distinct session IDs route through their own singleflight slot
// and reach the backend concurrently. Singleflight is keyed on sessionID, so
// the second call does not wait behind the first's full StartChat latency and
// one slow docker pull does not stall every other cold open: two distinct
// sessions complete within ~one StartChat duration.
func TestOpenSession_ConcurrentColdOpensRunInParallel(t *testing.T) {
	release := make(chan struct{})

	var calls atomic.Int64

	backend := &countingBackend{
		startChat: func(_ context.Context, opts chat.StartChatOpts) (string, error) {
			calls.Add(1)
			<-release

			return "container-" + opts.SessionID, nil
		},
	}

	mgr, _, cleanup := newTestManagerWithBackend(t, backend)
	defer cleanup()

	sess1, err := mgr.CreateSession(context.Background(), chat.CreateInput{Title: "a", Project: "alpha", CreatedBy: "human:t"})
	require.NoError(t, err)
	sess2, err := mgr.CreateSession(context.Background(), chat.CreateInput{Title: "b", Project: "alpha", CreatedBy: "human:t"})
	require.NoError(t, err)

	var wg sync.WaitGroup

	wg.Add(2)

	go func() { defer wg.Done(); _, _ = mgr.OpenSession(context.Background(), sess1.ID) }()
	go func() { defer wg.Done(); _, _ = mgr.OpenSession(context.Background(), sess2.ID) }()

	require.Eventually(t, func() bool { return calls.Load() == 2 }, time.Second, 5*time.Millisecond,
		"both Backend.StartChat calls must be in flight concurrently")

	close(release)
	wg.Wait()
}

// --- chat-mode primer tests ---

// --- llm_endpoint provisioning tests ---

func TestManager_OpenCold_PassesLLMEndpointToBackend(t *testing.T) {
	store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	ctx := context.Background()
	backend := &stubBackend{}
	endpoint := &protocol.LLMEndpoint{
		Type:    "openrouter",
		BaseURL: "https://openrouter.ai/api/v1",
		APIKey:  "sk-test-key",
	}
	mgr := newManager(t, chat.Config{
		Store:      store,
		Backend:    backend,
		Clock:      clock.Real(),
		IdleTTL:    time.Hour,
		LLMChannel: llmchanneltest.EndpointOnly(endpoint),
	})

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "human:web-x"})
	require.NoError(t, err)

	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)

	backend.mu.Lock()
	defer backend.mu.Unlock()

	require.NotNil(t, backend.lastOpts.LLMEndpoint, "the configured endpoint must reach StartChatOpts")
	assert.Equal(t, *endpoint, *backend.lastOpts.LLMEndpoint)
}

func TestManager_OpenCold_OmitsLLMEndpointWhenUnconfigured(t *testing.T) {
	store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	backend := &stubBackend{}
	mgr := newManager(t, chat.Config{
		Store:      store,
		Backend:    backend,
		Clock:      clock.Real(),
		IdleTTL:    time.Hour,
		LLMChannel: llmchanneltest.EndpointOnly(nil),
	})

	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "human:web-x"})
	require.NoError(t, err)

	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)

	backend.mu.Lock()
	defer backend.mu.Unlock()

	assert.Nil(t, backend.lastOpts.LLMEndpoint, "a channel without llm_endpoint must leave StartChatOpts nil")
}

// --- per-project backend image tests ---

func TestManager_OpenCold_PassesWorkerImageToBackend(t *testing.T) {
	store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	backend := &stubBackend{}
	mgr := newManager(t, chat.Config{
		Store:   store,
		Backend: backend,
		Clock:   clock.Real(),
		IdleTTL: time.Hour,
		ResolveProjectExec: func(_ context.Context, _ string) (chat.ProjectExecInfo, error) {
			return chat.ProjectExecInfo{
				RepoURL:     "https://example.com/alpha.git",
				WorkerImage: "ghcr.io/acme/rust-worker:latest",
			}, nil
		},
	})

	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", Project: "alpha", CreatedBy: "human:web-x"})
	require.NoError(t, err)

	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)

	backend.mu.Lock()
	defer backend.mu.Unlock()

	assert.Equal(t, "https://example.com/alpha.git", backend.lastOpts.RepoURL)
	assert.Equal(t, "ghcr.io/acme/rust-worker:latest", backend.lastOpts.WorkerImage,
		"resolved worker image must reach StartChatOpts")
}

func TestManager_OpenCold_OmitsWorkerImageWhenUnset(t *testing.T) {
	store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	backend := &stubBackend{}
	mgr := newManager(t, chat.Config{
		Store:   store,
		Backend: backend,
		Clock:   clock.Real(),
		IdleTTL: time.Hour,
		ResolveProjectExec: func(_ context.Context, _ string) (chat.ProjectExecInfo, error) {
			return chat.ProjectExecInfo{RepoURL: "https://example.com/alpha.git"}, nil
		},
	})

	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", Project: "alpha", CreatedBy: "human:web-x"})
	require.NoError(t, err)

	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)

	backend.mu.Lock()
	defer backend.mu.Unlock()

	assert.Empty(t, backend.lastOpts.WorkerImage, "empty project worker image must leave StartChatOpts empty")
}

// --- worker git-credentials bearer provisioning tests ---

func TestManager_OpenCold_PassesGitCredentialsTokenToBackend(t *testing.T) {
	store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	backend := &stubBackend{}
	mgr := newManager(t, chat.Config{
		Store:   store,
		Backend: backend,
		Clock:   clock.Real(),
		IdleTTL: time.Hour,
		WorkerCredentialsToken: func(sessionID string) string {
			return "token-for-" + sessionID
		},
	})

	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "human:web-x"})
	require.NoError(t, err)

	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)

	backend.mu.Lock()
	defer backend.mu.Unlock()

	assert.Equal(t, "token-for-"+sess.ID, backend.lastOpts.GitCredentialsToken,
		"configured Manager.WorkerCredentialsToken must reach StartChatOpts, keyed on this session's id")
}

func TestManager_OpenCold_OmitsGitCredentialsTokenWhenTokenFuncNil(t *testing.T) {
	store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	backend := &stubBackend{}
	mgr := newManager(t, chat.Config{
		Store:   store,
		Backend: backend,
		Clock:   clock.Real(),
		IdleTTL: time.Hour,
	})

	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "human:web-x"})
	require.NoError(t, err)

	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)

	backend.mu.Lock()
	defer backend.mu.Unlock()

	assert.Empty(t, backend.lastOpts.GitCredentialsToken,
		"unconfigured Manager.WorkerCredentialsToken must leave StartChatOpts.GitCredentialsToken empty")
}

// --- SessionLiveness (worker git-credentials liveness gate) ---

func TestManager_SessionLiveness(t *testing.T) {
	tests := []struct {
		name     string
		status   chat.Status
		wantLive bool
	}{
		{name: "cold is not live", status: chat.StatusCold, wantLive: false},
		{name: "active is live", status: chat.StatusActive, wantLive: true},
		{name: "warm-idle is live", status: chat.StatusWarmIdle, wantLive: true},
		{name: "ending is live", status: chat.StatusEnding, wantLive: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mgr, _, store := newManagerWithStubs(t)
			ctx := context.Background()

			sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "human:web-x"})
			require.NoError(t, err)

			sess.Status = tt.status
			require.NoError(t, store.UpdateSession(ctx, sess))

			kind, live, err := mgr.SessionLiveness(ctx, sess.ID)
			require.NoError(t, err)
			assert.Equal(t, chat.KindChat, kind)
			assert.Equal(t, tt.wantLive, live)
		})
	}
}

func TestManager_SessionLiveness_ReportsArchitectKind(t *testing.T) {
	mgr, _, _ := newManagerWithArchitectStub(t)
	ctx := context.Background()

	bp, err := mgr.CreateSession(ctx, chat.CreateInput{Kind: chat.KindArchitect, Projects: []string{"alpha"}, CreatedBy: "human:web"})
	require.NoError(t, err)
	_, err = mgr.OpenSession(ctx, bp.ID)
	require.NoError(t, err)

	kind, live, err := mgr.SessionLiveness(ctx, bp.ID)
	require.NoError(t, err)
	assert.Equal(t, chat.KindArchitect, kind)
	assert.True(t, live)
}

func TestManager_SessionLiveness_UnknownSession(t *testing.T) {
	mgr, _, _ := newManagerWithStubs(t)

	_, _, err := mgr.SessionLiveness(context.Background(), "does-not-exist")
	require.Error(t, err)
	assert.ErrorIs(t, err, chat.ErrSessionNotFound)
}

func TestManager_OpenCold_ResumePayloadPresent(t *testing.T) {
	mgr, backend, _ := newManagerWithStubs(t)

	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "human:web-x"})
	require.NoError(t, err)

	// Seed a prior transcript so buildResume returns non-nil. AppendMessage
	// does not change session status; the session stays cold and OpenSession
	// takes the cold path.
	_, err = mgr.AppendMessage(ctx, sess.ID, chat.RoleUser, "earlier turn")
	require.NoError(t, err)
	_, err = mgr.AppendMessage(ctx, sess.ID, chat.RoleAssistantText, "earlier reply")
	require.NoError(t, err)

	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)

	backend.mu.Lock()
	defer backend.mu.Unlock()

	assert.NotNil(t, backend.lastOpts.Resume, "resume payload must be present")
}

// --- ClearContext tests ---

func TestClearContext_HappyPath(t *testing.T) {
	mgr, backend, store := newManagerWithStubs(t)
	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "human:web-x"})
	require.NoError(t, err)

	// Open the session so the backend container is active.
	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)

	// Pre-clear: 3 transcript messages.
	for i := range 3 {
		_, err := mgr.AppendMessage(ctx, sess.ID, chat.RoleAssistantText, "msg-"+strconv.Itoa(i))
		require.NoError(t, err)
	}

	require.NoError(t, mgr.ClearContext(ctx, sess.ID))

	// Backend saw exactly the /clear control message - the worker re-orients
	// its next epoch from its own embedded primer.
	backend.mu.Lock()
	args := append([]sendArg(nil), backend.sendArgs...)
	backend.mu.Unlock()
	require.Len(t, args, 1)
	assert.Equal(t, "/clear", args[0].Content)

	// All three pre-clear rows now have rehydration_phase=true.
	msgs, err := store.ListMessagesTail(ctx, sess.ID, 100)
	require.NoError(t, err)
	require.Len(t, msgs, 4, "3 pre-clear + 1 divider")

	for _, m := range msgs[:3] {
		assert.True(t, m.RehydrationPhase,
			"pre-clear row seq=%d must be flipped to rehydration_phase=true", m.Seq)
	}

	// Divider row is the last entry: system role, marker content, kind=divider.
	divider := msgs[3]
	assert.Equal(t, chat.RoleSystem, divider.Role)
	assert.Equal(t, chat.ContextClearedMarker, divider.Content)
	assert.Equal(t, chat.EventKindDivider, divider.Kind,
		"divider row must persist kind so REST-bootstrap reload renders the rule")
}

func TestClearContext_BackendFailure_ClearStep(t *testing.T) {
	mgr, backend, store := newManagerWithStubs(t)

	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "human:web-x"})
	require.NoError(t, err)

	// Open so the session is active.
	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)

	_, err = mgr.AppendMessage(ctx, sess.ID, chat.RoleAssistantText, "pre-clear")
	require.NoError(t, err)

	// Arm the failure: the next SendChatMessage (i.e. the /clear call) returns
	// an error. sendCalls are indexed from 0; StartChat does not count.
	backend.mu.Lock()
	backend.sendErrSeq = []error{errors.New("backend unreachable")}
	backend.mu.Unlock()

	err = mgr.ClearContext(ctx, sess.ID)
	require.Error(t, err)
	require.ErrorIs(t, err, chat.ErrBackendSend,
		"backend /clear failure must wrap ErrBackendSend so API maps to 502, got: %v", err)

	// Transcript untouched: only the pre-clear row, no divider, phase=false.
	msgs, err := store.ListMessagesTail(ctx, sess.ID, 100)
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	assert.False(t, msgs[0].RehydrationPhase, "phase must not flip when /clear fails")
}

func TestClearContext_RepeatedClears(t *testing.T) {
	mgr, _, store := newManagerWithStubs(t)
	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "human:web-x"})
	require.NoError(t, err)

	// Open so the session is active.
	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)

	// Batch A - 2 messages, then clear.
	for i := range 2 {
		_, err := mgr.AppendMessage(ctx, sess.ID, chat.RoleAssistantText, "a-"+strconv.Itoa(i))
		require.NoError(t, err)
	}

	require.NoError(t, mgr.ClearContext(ctx, sess.ID))

	// Batch B - 1 message, then clear again.
	_, err = mgr.AppendMessage(ctx, sess.ID, chat.RoleAssistantText, "b-0")
	require.NoError(t, err)
	require.NoError(t, mgr.ClearContext(ctx, sess.ID))

	msgs, err := store.ListMessagesTail(ctx, sess.ID, 100)
	require.NoError(t, err)
	// 2 batch-A + 1 divider + 1 batch-B + 1 divider = 5
	require.Len(t, msgs, 5)

	// Cumulative marking: every row prior to the latest divider is in
	// phase=true. The most recent divider (appended AFTER the mark step)
	// stays phase=false - it is the "current marker" until the next clear.
	for _, m := range msgs[:4] {
		assert.True(t, m.RehydrationPhase,
			"seq=%d role=%s must be flipped after the second clear", m.Seq, m.Role)
	}

	assert.False(t, msgs[4].RehydrationPhase,
		"the most-recent divider stays phase=false until a subsequent clear")
	assert.Equal(t, chat.EventKindDivider, msgs[4].Kind)
}

func TestClearContext_SessionNotFound(t *testing.T) {
	mgr, _, _ := newManagerWithStubs(t)
	err := mgr.ClearContext(context.Background(), "nope")
	require.Error(t, err)
	require.ErrorIs(t, err, chat.ErrSessionNotFound,
		"unknown session must surface ErrSessionNotFound for 404 mapping, got: %v", err)
}

// clearGatingBackend blocks the first SendChatMessage until release closes,
// holding the clear singleflight slot open. Later sends never block, so a
// /clear that escapes the slot shows as an extra divider, not a hung test.
type clearGatingBackend struct {
	*stubBackend

	gated   atomic.Bool
	release chan struct{}
}

func (r *clearGatingBackend) SendChatMessage(ctx context.Context, msg protocol.MessagePayload) error {
	if r.gated.CompareAndSwap(false, true) {
		<-r.release
	}

	return r.stubBackend.SendChatMessage(ctx, msg)
}

// TestClearContext_ConcurrentCallsSerialised verifies that singleflight
// serialises concurrent ClearContext calls for the same session. Because
// singleflight.Do deduplicates in-flight calls keyed on sessionID, only
// one /clear actually runs (the others share the result). The transcript
// must contain exactly one divider row.
func TestClearContext_ConcurrentCallsSerialised(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
		require.NoError(t, err)
		t.Cleanup(func() { _ = store.Close() })

		base := &stubBackend{}
		backend := &clearGatingBackend{stubBackend: base, release: make(chan struct{})}

		mgr := newManager(t, chat.Config{
			Store:   store,
			Backend: backend,
			Clock:   clock.Real(),
			IdleTTL: time.Hour,
		})

		ctx := context.Background()

		sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "human:web-x"})
		require.NoError(t, err)

		// Open so the session is active.
		_, err = mgr.OpenSession(ctx, sess.ID)
		require.NoError(t, err)

		const n = 5

		var wg sync.WaitGroup

		errs := make([]error, n)

		for i := range n {
			wg.Go(func() { errs[i] = mgr.ClearContext(ctx, sess.ID) })
		}

		// Returns once every caller is parked: one in the gated /clear, the rest
		// in clearGroup.Do on it. An earlier release lets a caller short of Do run its own.
		synctest.Wait()

		close(backend.release)

		wg.Wait()

		// All callers must succeed (singleflight shares the result).
		for i, e := range errs {
			require.NoError(t, e, "goroutine %d got unexpected error", i)
		}

		// Exactly one divider row should be in the transcript - singleflight
		// deduplicates concurrent calls so only one tx commits.
		msgs, err := store.ListMessagesTail(ctx, sess.ID, 100)
		require.NoError(t, err)

		var dividerCount int

		for _, m := range msgs {
			if m.Kind == chat.EventKindDivider {
				dividerCount++
			}
		}

		require.Equal(t, 1, dividerCount,
			"singleflight must deduplicate concurrent clears to exactly one divider row")

		// Every backend send that did run must be a /clear control message.
		base.mu.Lock()
		args := append([]sendArg(nil), base.sendArgs...)
		base.mu.Unlock()

		require.NotEmpty(t, args, "at least one /clear must have run")

		for i, a := range args {
			assert.Equal(t, "/clear", a.Content,
				"expected /clear at index %d, got %q", i, a.Content)
		}
	})
}

// TestClearContext_DividerFailureLeavesTranscriptClean verifies that when
// ClearTranscriptAtomic fails (simulating a divider INSERT failure inside the
// transaction), no rows are marked as rehydration_phase=true. The transaction
// rollback must leave the transcript completely unchanged.
func TestClearContext_DividerFailureLeavesTranscriptClean(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	inner, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = inner.Close() })

	fstore := &clearAtomicFailingStore{Store: inner}
	backend := &stubBackend{}
	mgr := newManager(t, chat.Config{
		Store:   fstore,
		Backend: backend,
		Clock:   clock.Real(),
		IdleTTL: time.Hour,
	})

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "human:web-x"})
	require.NoError(t, err)

	// Open so the session is active.
	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)

	// Seed 3 messages.
	for i := range 3 {
		_, err := mgr.AppendMessage(ctx, sess.ID, chat.RoleAssistantText, "msg-"+strconv.Itoa(i))
		require.NoError(t, err)
	}

	// Arm the one-shot failure so ClearTranscriptAtomic returns an error.
	fstore.FailNext()

	err = mgr.ClearContext(ctx, sess.ID)
	require.Error(t, err, "ClearContext must propagate the atomic tx failure")

	// Read directly from inner store so we bypass any manager cache.
	msgs, err := inner.ListMessagesTail(ctx, sess.ID, 100)
	require.NoError(t, err)
	require.Len(t, msgs, 3, "no divider row must have been inserted")

	for _, m := range msgs {
		assert.False(t, m.RehydrationPhase,
			"seq=%d must not be marked: transaction must have rolled back", m.Seq)
	}
}

// TestClearContext_ColdReopen_RehydrationPayloadEmpty verifies the full
// clear → cold → reopen seam: after ClearContext all prior messages are
// stamped rehydration_phase=true, so when the session is ended and reopened
// transcript.Build finds nothing to include and StartChat receives a nil
// Resume (fresh start, no rehydration payload).
func TestClearContext_ColdReopen_RehydrationPayloadEmpty(t *testing.T) {
	t.Parallel()

	mgr, backend, _ := newManagerWithStubs(t)
	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "human:web-x"})
	require.NoError(t, err)

	// Open so the session is active.
	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)

	// Append 3 assistant messages before clearing.
	for i := range 3 {
		_, err := mgr.AppendMessage(ctx, sess.ID, chat.RoleAssistantText,
			`{"text":"pre-clear-`+strconv.Itoa(i)+`"}`)
		require.NoError(t, err)
	}

	// Clear - marks all 3 messages as rehydration_phase=true.
	require.NoError(t, mgr.ClearContext(ctx, sess.ID))

	// End the session so the next open is a cold start.
	require.NoError(t, mgr.EndSession(ctx, sess.ID))

	// Reopen - cold path, buildResume reads the transcript.
	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)

	backend.mu.Lock()
	opts := backend.lastOpts
	backend.mu.Unlock()

	// All pre-clear rows are in rehydration_phase=true, so transcript.Build
	// must return nil (nothing to include after the Clear divider).
	assert.Nil(t, opts.Resume,
		"Resume must be nil after clear: all prior messages are phase=true and should be excluded by transcript.Build")
}

// TestClearContext_ColdSession asserts that ClearContext returns
// ErrSessionNotRunning when the session is cold (no live backend container)
// and that the backend is never called.
func TestClearContext_ColdSession(t *testing.T) {
	t.Parallel()
	mgr, backend, _ := newManagerWithStubs(t)
	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "human:web-x"})
	require.NoError(t, err)

	// Session is cold (newly created). ClearContext must reject it.
	err = mgr.ClearContext(ctx, sess.ID)
	require.Error(t, err)
	require.ErrorIs(t, err, chat.ErrSessionNotRunning,
		"cold session must return ErrSessionNotRunning, got: %v", err)

	// Backend must never have been contacted.
	assert.Equal(t, int64(0), backend.sendCalls.Load(), "the backend must not be called for a cold session")
}

// TestClearContext_EndingSession asserts that ClearContext returns
// ErrSessionNotRunning when the session is in the "ending" state.
func TestClearContext_EndingSession(t *testing.T) {
	t.Parallel()
	mgr, backend, store := newManagerWithStubs(t)
	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "human:web-x"})
	require.NoError(t, err)

	// Force the session into the "ending" state directly in the store.
	sess.Status = chat.StatusEnding
	require.NoError(t, store.UpdateSession(ctx, sess))

	err = mgr.ClearContext(ctx, sess.ID)
	require.Error(t, err)
	require.ErrorIs(t, err, chat.ErrSessionNotRunning,
		"ending session must return ErrSessionNotRunning, got: %v", err)

	assert.Equal(t, int64(0), backend.sendCalls.Load(), "the backend must not be called for an ending session")
}

// TestMarkActive_OnSubscribe_NoDeadlock is a regression test for the
// OnSubscribe → MarkActive → PublishSessionUpdate deadlock. SSEHub.Subscribe
// holds the per-session lock (sh.mu) while invoking OnSubscribe. When the
// session is warm-idle, MarkActive calls publishSessionUpdate, which runs
// hub.PublishSessionUpdate in a separate goroutine to avoid re-entering
// sh.mu on the same thread. Without that separate goroutine, this test
// would hang forever (deadlock) with:
//
//	hub.Subscribe → sh.mu.Lock → OnSubscribe → MarkActive →
//	hub.PublishSessionUpdate → sh.mu.Lock  (deadlock: non-reentrant)
func TestMarkActive_OnSubscribe_NoDeadlock(t *testing.T) {
	t.Parallel()

	store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	hub := chat.NewSSEHub(128)
	backend := &stubBackend{}
	mgr := newManager(t, chat.Config{
		Store:   store,
		Backend: backend,
		Clock:   clock.Real(),
		IdleTTL: time.Hour,
		Hub:     hub,
	})

	ctx := context.Background()

	// Create a session and manually set it to warm-idle (container already running).
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "deadlock-test", CreatedBy: "human:test"})
	require.NoError(t, err)

	sess.Status = chat.StatusWarmIdle
	sess.ContainerID = "container-warm"
	require.NoError(t, store.UpdateSession(ctx, sess))

	// Wire OnSubscribe to call MarkActive - exactly as main.go does.
	hub.OnSubscribe = func(sessionID string) {
		reattachSess, reattachErr := mgr.Reattach(ctx, sessionID)
		if reattachErr != nil {
			return
		}

		if reattachSess.Status == chat.StatusWarmIdle {
			_ = mgr.MarkActive(ctx, sessionID)
		}
	}

	// Subscribe in a goroutine; assert it returns within 2 seconds (no deadlock).
	done := make(chan struct{})

	var ch <-chan chat.SSEEvent

	go func() {
		defer close(done)

		var subErr error

		ch, _, subErr = hub.Subscribe(sess.ID, 0)
		if subErr != nil {
			t.Errorf("Subscribe returned error: %v", subErr)
		}
	}()

	select {
	case <-done:
		// Subscribe returned - no deadlock.
	case <-time.After(2 * time.Second):
		t.Fatal("deadlock: hub.Subscribe did not return within 2 seconds")
	}

	// Give the goroutine-publish a moment to land.
	var gotUpdate *chat.SSEEvent

	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()

	select {
	case ev := <-ch:
		gotUpdate = &ev
	case <-timer.C:
		t.Fatal("timeout waiting for session_updated SSE event")
	}

	require.NotNil(t, gotUpdate, "expected a session_updated SSE event")
	require.NotNil(t, gotUpdate.SessionUpdate, "expected SessionUpdate payload")
	require.NotNil(t, gotUpdate.SessionUpdate.Status, "expected Status in SessionUpdate")
	assert.Equal(t, chat.StatusActive, *gotUpdate.SessionUpdate.Status)

	// Confirm the DB row was promoted.
	got, err := store.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	assert.Equal(t, chat.StatusActive, got.Status, "session must be active after OnSubscribe-triggered MarkActive")
}

// TestOpenSession_WarmIdle_PublishesActive asserts that OpenSession on a
// warm-idle session publishes a session_updated SSE event with status=active.
func TestOpenSession_WarmIdle_PublishesActive(t *testing.T) {
	t.Parallel()

	store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	hub := chat.NewSSEHub(128)
	backend := &stubBackend{}
	mgr := newManager(t, chat.Config{
		Store:   store,
		Backend: backend,
		Clock:   clock.Real(),
		IdleTTL: time.Hour,
		Hub:     hub,
	})

	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "human:test"})
	require.NoError(t, err)

	sess.Status = chat.StatusWarmIdle
	sess.ContainerID = "container-warm"
	require.NoError(t, store.UpdateSession(ctx, sess))

	// Subscribe before OpenSession to capture the event.
	ch, _, err := hub.Subscribe(sess.ID, 0)
	require.NoError(t, err)

	got, err := mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)
	assert.Equal(t, chat.StatusActive, got.Status)

	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()

	select {
	case ev := <-ch:
		require.NotNil(t, ev.SessionUpdate)
		require.NotNil(t, ev.SessionUpdate.Status)
		assert.Equal(t, chat.StatusActive, *ev.SessionUpdate.Status, "warm-idle→active must publish SSE event")
	case <-timer.C:
		t.Fatal("timeout waiting for session_updated SSE event from warm-idle OpenSession")
	}
}

// TestOpenSession_Cold_PublishesActive asserts that OpenSession on a cold
// session publishes a session_updated SSE event with status=active after the
// container is started (cold→active branch in openCold).
func TestOpenSession_Cold_PublishesActive(t *testing.T) {
	t.Parallel()

	store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	hub := chat.NewSSEHub(128)
	backend := &stubBackend{}
	mgr := newManager(t, chat.Config{
		Store:   store,
		Backend: backend,
		Clock:   clock.Real(),
		IdleTTL: time.Hour,
		Hub:     hub,
	})

	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "human:test"})
	require.NoError(t, err)
	// Leave session cold (default).

	// Subscribe before OpenSession to capture the event.
	ch, _, err := hub.Subscribe(sess.ID, 0)
	require.NoError(t, err)

	got, err := mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)
	assert.Equal(t, chat.StatusActive, got.Status)

	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()

	select {
	case ev := <-ch:
		require.NotNil(t, ev.SessionUpdate)
		require.NotNil(t, ev.SessionUpdate.Status)
		assert.Equal(t, chat.StatusActive, *ev.SessionUpdate.Status, "cold→active must publish SSE event")
	case <-timer.C:
		t.Fatal("timeout waiting for session_updated SSE event from cold OpenSession")
	}
}

// TestOpenSession_WarmIdle_RaceWith_MarkWarmIdle exercises the per-session
// statusLock across the OpenSession warm-idle→active branch and a concurrent
// MarkWarmIdle call. Without the lock, the two goroutines can interleave their
// read→write windows and leave the row in an inconsistent state.
//
// Each iteration starts with status=active so MarkWarmIdle performs a real
// write (active→warm-idle) rather than a no-op. OpenSession is called
// concurrently; the interleaving exercises both the warm-idle fast path and
// the re-check-after-lock guard. After each pair resolves:
//   - No goroutine panics (the -race detector catches data races).
//   - The final DB row is active or warm-idle (no impossible state).
//   - OpenSession's return value is internally consistent: whenever it
//     returned status=active the ContainerID must be non-empty.
func TestOpenSession_WarmIdle_RaceWith_MarkWarmIdle(t *testing.T) {
	const iterations = 50

	store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	backend := &stubBackend{}
	mgr := newManager(t, chat.Config{
		Store:   store,
		Backend: backend,
		Clock:   clock.Real(),
		IdleTTL: time.Hour,
	})

	ctx := context.Background()

	// Create the session once; reset on each iteration.
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "race-test", CreatedBy: "human:test"})
	require.NoError(t, err)

	for i := range iterations {
		// Start each iteration in active state so MarkWarmIdle performs a
		// real active→warm-idle write rather than a no-op. OpenSession will
		// then race against that write on the warm-idle→active transition.
		sess.Status = chat.StatusActive
		sess.ContainerID = "container-warm"
		require.NoError(t, store.UpdateSession(ctx, sess), "reset iteration %d", i)

		// Immediately flip to warm-idle so OpenSession sees the warm-idle
		// path on entry, while MarkWarmIdle also competes for the same
		// status lock.
		sess.Status = chat.StatusWarmIdle
		require.NoError(t, store.UpdateSession(ctx, sess), "warm-idle reset iteration %d", i)

		var (
			wg      sync.WaitGroup
			openRet chat.Session
		)

		wg.Add(2)

		// Goroutine 1: OpenSession (warm-idle → active path, or drift path).
		go func() {
			defer wg.Done()

			openRet, _ = mgr.OpenSession(ctx, sess.ID)
		}()

		// Goroutine 2: MarkWarmIdle (active→warm-idle when racing, no-op
		// when it sees warm-idle/cold). Pre-arm the DB with active so the
		// call has real work to do on at least some iterations.
		go func() {
			defer wg.Done()

			// Flip to active directly in the store so MarkWarmIdle races
			// with OpenSession for real.
			active := sess
			active.Status = chat.StatusActive
			_ = store.UpdateSession(ctx, active)

			_ = mgr.MarkWarmIdle(ctx, sess.ID)
		}()

		wg.Wait()

		// Post-condition 1: DB row must be in a valid state.
		got, err := store.GetSession(ctx, sess.ID)
		require.NoError(t, err, "iteration %d: GetSession", i)
		assert.True(t,
			got.Status == chat.StatusActive || got.Status == chat.StatusWarmIdle,
			"iteration %d: DB status must be active or warm-idle, got %q", i, got.Status)

		// Post-condition 2: if OpenSession returned active, ContainerID
		// must be non-empty - an active session without a container is
		// the inconsistency the statusLock guards against.
		if openRet.Status == chat.StatusActive {
			assert.NotEmpty(t, openRet.ContainerID,
				"iteration %d: OpenSession returned active but ContainerID is empty", i)
		}
	}
}

// ---------------------------------------------------------------------------
// handleUsageEntry behaviour tests
// ---------------------------------------------------------------------------

// stubPricer is a minimal chat.Pricer implementation for tests. knownModels
// maps model name → cost-per-call. An unknown model returns (0, false).
type stubPricer struct {
	knownModels map[string]float64 // model → cost returned per PriceTokens call
}

func newStubPricer(known map[string]float64) *stubPricer {
	return &stubPricer{knownModels: known}
}

func (p *stubPricer) PriceTokens(model string, _, _, _, _ int64) (float64, bool) {
	cost, ok := p.knownModels[model]

	return cost, ok
}

// incrementFailingStore wraps a real chat.Store and can inject a one-shot error
// into IncrementSessionCost. All other methods delegate to the inner store.
type incrementFailingStore struct {
	chat.Store
	failNext atomic.Bool
}

func (s *incrementFailingStore) FailNextIncrement() { s.failNext.Store(true) }

func (s *incrementFailingStore) IncrementSessionCost(ctx context.Context, sessionID string, dPrompt, dCompletion, dCacheRead, dCacheCreation int64, dCost, dSub float64, unpriced bool, model string) (chat.SessionCost, error) {
	if s.failNext.CompareAndSwap(true, false) {
		return chat.SessionCost{}, errors.New("injected: IncrementSessionCost failure")
	}

	return s.Store.IncrementSessionCost(ctx, sessionID, dPrompt, dCompletion, dCacheRead, dCacheCreation, dCost, dSub, unpriced, model)
}

// openAndWaitForUsageEvent opens the session and waits for a session_updated
// event with non-zero ContextTokens (the signal that handleUsageEntry ran).
// Returns the event or fails after 2s.
func openAndWaitForUsageEvent(t *testing.T, mgr *chat.Manager, hub *chat.SSEHub, sessionID string) chat.SSEEvent {
	t.Helper()

	ctx := context.Background()
	events, _, err := hub.Subscribe(sessionID, 0)
	require.NoError(t, err)

	_, err = mgr.OpenSession(ctx, sessionID)
	require.NoError(t, err)

	deadline := time.After(2 * time.Second)

	for {
		select {
		case e := <-events:
			if e.Kind == chat.SSEKindSessionUpdate && e.SessionUpdate != nil && e.SessionUpdate.ContextTokens > 0 {
				return e
			}
		case <-deadline:
			t.Fatal("timed out waiting for session_updated event with context_tokens")
		}
	}
}

// TestHandleUsageEntry_AccumulatesAcrossFrames verifies that three sequential
// per-turn usage frames are summed correctly into the session row. Each frame
// carries the token counts for a single assistant turn - not cumulative totals.
func TestHandleUsageEntry_AccumulatesAcrossFrames(t *testing.T) {
	hub := chat.NewSSEHub(64)

	store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	// Pricer returns $0.01 per call regardless of token counts.
	pricer := newStubPricer(map[string]float64{"claude-sonnet-4-6": 0.01})

	backend := &usageStreamingBackend{
		entries: []chat.LogEntry{
			// Frame 1: turn tokens 100/50/200/10
			{Type: "usage", Usage: &chat.TokenUsage{InputTokens: 100, OutputTokens: 50, CacheReadTokens: 200, CacheCreateTokens: 10}, Model: "claude-sonnet-4-6"},
			// Frame 2: turn tokens 50/25/100/5
			{Type: "usage", Usage: &chat.TokenUsage{InputTokens: 50, OutputTokens: 25, CacheReadTokens: 100, CacheCreateTokens: 5}, Model: "claude-sonnet-4-6"},
			// Frame 3: turn tokens 80/40/150/8
			{Type: "usage", Usage: &chat.TokenUsage{InputTokens: 80, OutputTokens: 40, CacheReadTokens: 150, CacheCreateTokens: 8}, Model: "claude-sonnet-4-6"},
		},
	}

	mgr := newManager(t, chat.Config{
		Store:        store,
		Backend:      backend,
		Clock:        clock.Real(),
		IdleTTL:      time.Hour,
		Hub:          hub,
		DefaultModel: "claude-sonnet-4-6",
		Pricer:       pricer,
	})

	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "x"})
	require.NoError(t, err)

	events, _, _ := hub.Subscribe(sess.ID, 0)
	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)

	// Wait for the 3rd frame's session_updated:
	// context_tokens = input + cache_read + cache_create = 80 + 150 + 8 = 238 (last frame only, UpdateContextTokens is per-frame).
	// We detect completion by waiting until prompt_tokens in DB reaches 230 (100+50+80).
	var lastUpdate *chat.SessionUpdate

	deadline := time.After(3 * time.Second)

	for {
		select {
		case e := <-events:
			if e.Kind == chat.SSEKindSessionUpdate && e.SessionUpdate != nil && e.SessionUpdate.PromptTokens == 230 {
				lastUpdate = e.SessionUpdate
			}
		case <-deadline:
			if lastUpdate == nil {
				t.Fatal("timed out waiting for 3rd usage frame (PromptTokens==230)")
			}
		}

		if lastUpdate != nil {
			break
		}
	}

	// After 3 frames, DB totals: 230 prompt (100+50+80), 115 completion (50+25+40),
	// 450 cache_read (200+100+150), 23 cache_creation (10+5+8), $0.03 cost.
	dbDeadline := time.Now().Add(time.Second)
	for time.Now().Before(dbDeadline) {
		s, err := store.GetSession(ctx, sess.ID)
		require.NoError(t, err)

		if s.PromptTokens == 230 {
			assert.Equal(t, int64(230), s.PromptTokens)
			assert.Equal(t, int64(115), s.CompletionTokens)
			assert.Equal(t, int64(450), s.CacheReadTokens)
			assert.Equal(t, int64(23), s.CacheCreationTokens)
			assert.InDelta(t, 0.03, s.EstimatedCostUSD, 1e-6)

			return
		}

		time.Sleep(10 * time.Millisecond)
	}

	t.Fatal("DB prompt_tokens never reached 230")
}

// TestHandleUsageEntry_NegativeDeltaRegression is a regression test ensuring
// that a smaller frame following a larger one does not produce a negative
// delta. Frames are not treated as cumulative totals: doing so would subtract
// the previous snapshot and produce negative increments when turn B < turn A.
func TestHandleUsageEntry_NegativeDeltaRegression(t *testing.T) {
	hub := chat.NewSSEHub(64)

	store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	pricer := newStubPricer(map[string]float64{"claude-sonnet-4-6": 0.01})

	backend := &usageStreamingBackend{
		entries: []chat.LogEntry{
			// Turn A: large turn.
			{Type: "usage", Usage: &chat.TokenUsage{InputTokens: 200, OutputTokens: 80}, Model: "claude-sonnet-4-6"},
			// Turn B: smaller turn - would have produced negative delta under old math.
			{Type: "usage", Usage: &chat.TokenUsage{InputTokens: 50, OutputTokens: 20}, Model: "claude-sonnet-4-6"},
		},
	}

	mgr := newManager(t, chat.Config{
		Store:        store,
		Backend:      backend,
		Clock:        clock.Real(),
		IdleTTL:      time.Hour,
		Hub:          hub,
		DefaultModel: "claude-sonnet-4-6",
		Pricer:       pricer,
	})

	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "x"})
	require.NoError(t, err)

	events, _, _ := hub.Subscribe(sess.ID, 0)
	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)

	// Wait until prompt_tokens reaches 250 (200+50).
	deadline := time.After(3 * time.Second)

	for {
		select {
		case e := <-events:
			if e.Kind == chat.SSEKindSessionUpdate && e.SessionUpdate != nil && e.SessionUpdate.PromptTokens == 250 {
				// Both turns accumulated correctly - verify DB.
				dbDeadline := time.Now().Add(time.Second)
				for time.Now().Before(dbDeadline) {
					s, err := store.GetSession(ctx, sess.ID)
					require.NoError(t, err)

					if s.PromptTokens == 250 {
						assert.Equal(t, int64(250), s.PromptTokens, "smaller turn must not produce negative delta")
						assert.Equal(t, int64(100), s.CompletionTokens)

						return
					}

					time.Sleep(10 * time.Millisecond)
				}

				t.Fatal("DB prompt_tokens never reached 250")
			}
		case <-deadline:
			t.Fatal("timed out waiting for PromptTokens==250")
		}
	}
}

// TestHandleUsageEntry_EndSessionReopenAccumulates verifies that cost
// accumulation persists correctly across an EndSession + reopen cycle. The
// second open must not reset or subtract from the first open's totals.
func TestHandleUsageEntry_EndSessionReopenAccumulates(t *testing.T) {
	hub := chat.NewSSEHub(64)

	store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	pricer := newStubPricer(map[string]float64{"claude-sonnet-4-6": 0.01})

	// A backend that delivers one frame per open, alternating on each StartChat.
	backend := &twoPhaseUsageBackend{
		phase1: []chat.LogEntry{
			{Type: "usage", Usage: &chat.TokenUsage{InputTokens: 100, OutputTokens: 40}, Model: "claude-sonnet-4-6"},
		},
		phase2: []chat.LogEntry{
			{Type: "usage", Usage: &chat.TokenUsage{InputTokens: 50, OutputTokens: 20}, Model: "claude-sonnet-4-6"},
		},
	}

	mgr := newManager(t, chat.Config{
		Store:        store,
		Backend:      backend,
		Clock:        clock.Real(),
		IdleTTL:      time.Hour,
		Hub:          hub,
		DefaultModel: "claude-sonnet-4-6",
		Pricer:       pricer,
	})

	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "x"})
	require.NoError(t, err)

	// --- Phase 1: open, wait for frame, end session ---
	events1, _, _ := hub.Subscribe(sess.ID, 0)
	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)

	// Wait for phase-1 frame to land (PromptTokens == 100 in SSE).
	deadline1 := time.After(3 * time.Second)

waitPhase1:
	for {
		select {
		case e := <-events1:
			if e.Kind == chat.SSEKindSessionUpdate && e.SessionUpdate != nil && e.SessionUpdate.PromptTokens == 100 {
				break waitPhase1
			}
		case <-deadline1:
			t.Fatal("timed out waiting for phase-1 usage frame (PromptTokens==100)")
		}
	}

	// Verify DB after phase 1.
	s1, err := store.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(100), s1.PromptTokens, "phase-1 prompt tokens")

	// End the session (cold transition).
	require.NoError(t, mgr.EndSession(ctx, sess.ID))

	// --- Phase 2: reopen, wait for frame, assert cumulative totals ---
	events2, _, _ := hub.Subscribe(sess.ID, 0)
	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)

	// Wait for phase-2 frame to land (PromptTokens == 150 cumulative in SSE).
	deadline2 := time.After(3 * time.Second)

waitPhase2:
	for {
		select {
		case e := <-events2:
			if e.Kind == chat.SSEKindSessionUpdate && e.SessionUpdate != nil && e.SessionUpdate.PromptTokens == 150 {
				break waitPhase2
			}
		case <-deadline2:
			t.Fatal("timed out waiting for phase-2 usage frame (PromptTokens==150)")
		}
	}

	// DB must show cumulative total: 100 + 50 = 150 (no negative-delta reset on reopen).
	dbDeadline := time.Now().Add(time.Second)
	for time.Now().Before(dbDeadline) {
		s, err := store.GetSession(ctx, sess.ID)
		require.NoError(t, err)

		if s.PromptTokens == 150 {
			assert.Equal(t, int64(150), s.PromptTokens, "EndSession+reopen must not reset or subtract")
			assert.Equal(t, int64(60), s.CompletionTokens)

			return
		}

		time.Sleep(10 * time.Millisecond)
	}

	t.Fatal("DB prompt_tokens never reached 150 after EndSession+reopen")
}

// twoPhaseUsageBackend is a stub Backend that delivers phase1 entries on the
// first StartChat, and phase2 entries on the second (simulating EndSession + reopen).
type twoPhaseUsageBackend struct {
	mu     sync.Mutex
	calls  int
	phase1 []chat.LogEntry
	phase2 []chat.LogEntry
}

func (r *twoPhaseUsageBackend) StartChat(_ context.Context, _ chat.StartChatOpts) (string, error) {
	r.mu.Lock()
	r.calls++
	r.mu.Unlock()

	return "container-twophase", nil
}

func (r *twoPhaseUsageBackend) EndChat(_ context.Context, _ string) error { return nil }

func (r *twoPhaseUsageBackend) SendChatMessage(_ context.Context, _ protocol.MessagePayload) error {
	return nil
}

func (r *twoPhaseUsageBackend) StreamLogs(ctx context.Context, _ string, onEntry func(chat.LogEntry)) error {
	r.mu.Lock()
	calls := r.calls
	r.mu.Unlock()

	entries := r.phase1
	if calls > 1 {
		entries = r.phase2
	}

	for _, e := range entries {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		onEntry(e)
	}

	<-ctx.Done()

	return ctx.Err()
}

// TestHandleUsageEntry_NilPricer verifies that tokens still accumulate and no
// panic occurs when Manager is wired without a Pricer.
func TestHandleUsageEntry_NilPricer(t *testing.T) {
	hub := chat.NewSSEHub(64)

	store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	backend := &usageStreamingBackend{
		entries: []chat.LogEntry{
			{Type: "usage", Usage: &chat.TokenUsage{InputTokens: 500, OutputTokens: 100}, Model: "claude-sonnet-4-6"},
		},
	}

	mgr := newManager(t, chat.Config{
		Store:        store,
		Backend:      backend,
		Clock:        clock.Real(),
		IdleTTL:      time.Hour,
		Hub:          hub,
		DefaultModel: "claude-sonnet-4-6",
		Pricer:       nil, // explicitly nil
	})

	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "x"})
	require.NoError(t, err)

	openAndWaitForUsageEvent(t, mgr, hub, sess.ID)

	// Token counters must have advanced, cost must stay 0.
	dbDeadline := time.Now().Add(time.Second)
	for time.Now().Before(dbDeadline) {
		s, err := store.GetSession(ctx, sess.ID)
		require.NoError(t, err)

		if s.PromptTokens == 500 {
			assert.Equal(t, int64(500), s.PromptTokens)
			assert.Equal(t, int64(100), s.CompletionTokens)
			assert.InDelta(t, 0.0, s.EstimatedCostUSD, 1e-9, "nil-pricer must produce zero cost")

			return
		}

		time.Sleep(10 * time.Millisecond)
	}

	t.Fatal("DB prompt_tokens never reached 500 with nil pricer")
}

// TestHandleUsageEntry_UnknownModel verifies that an unknown model still
// advances token counters, records cost $0, and does not panic.
func TestHandleUsageEntry_UnknownModel(t *testing.T) {
	hub := chat.NewSSEHub(64)

	store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	backend := &usageStreamingBackend{
		entries: []chat.LogEntry{
			{Type: "usage", Usage: &chat.TokenUsage{InputTokens: 300, OutputTokens: 50}, Model: "totally-unknown-model-xyz"},
		},
	}

	pricer := newStubPricer(map[string]float64{}) // empty - all models unknown
	mgr := newManager(t, chat.Config{
		Store:        store,
		Backend:      backend,
		Clock:        clock.Real(),
		IdleTTL:      time.Hour,
		Hub:          hub,
		DefaultModel: "claude-sonnet-4-6",
		Pricer:       pricer,
	})

	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "x"})
	require.NoError(t, err)

	openAndWaitForUsageEvent(t, mgr, hub, sess.ID)

	dbDeadline := time.Now().Add(time.Second)
	for time.Now().Before(dbDeadline) {
		s, err := store.GetSession(ctx, sess.ID)
		require.NoError(t, err)

		if s.PromptTokens == 300 {
			assert.Equal(t, int64(300), s.PromptTokens)
			assert.InDelta(t, 0.0, s.EstimatedCostUSD, 1e-9, "unknown-model cost must be $0")

			return
		}

		time.Sleep(10 * time.Millisecond)
	}

	t.Fatal("DB prompt_tokens never reached 300 for unknown model")
}

// TestHandleUsageEntry_NoSSEPublishOnPersistError verifies that no
// session_updated event is published when IncrementSessionCost fails.
func TestHandleUsageEntry_NoSSEPublishOnPersistError(t *testing.T) {
	hub := chat.NewSSEHub(64)

	realStore, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = realStore.Close() })

	fStore := &incrementFailingStore{Store: realStore}

	backend := &usageStreamingBackend{
		entries: []chat.LogEntry{
			{Type: "usage", Usage: &chat.TokenUsage{InputTokens: 100, OutputTokens: 50}, Model: "claude-sonnet-4-6"},
		},
	}

	pricer := newStubPricer(map[string]float64{"claude-sonnet-4-6": 0.01})
	mgr := newManager(t, chat.Config{
		Store:        fStore,
		Backend:      backend,
		Clock:        clock.Real(),
		IdleTTL:      time.Hour,
		Hub:          hub,
		DefaultModel: "claude-sonnet-4-6",
		Pricer:       pricer,
	})

	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "x"})
	require.NoError(t, err)

	events, _, err := hub.Subscribe(sess.ID, 0)
	require.NoError(t, err)

	// Arm the fault BEFORE opening so the first usage frame fails on IncrementSessionCost.
	fStore.FailNextIncrement()

	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)

	// Wait briefly - if a session_updated with EstimatedCostUSD is published,
	// that's the bug. We only accept a session_updated with status (cold→active).
	timeout := time.After(500 * time.Millisecond)

	for {
		select {
		case e := <-events:
			if e.Kind == chat.SSEKindSessionUpdate && e.SessionUpdate != nil {
				// An active status push is expected from OpenSession - allow it.
				if e.SessionUpdate.Status != nil {
					continue
				}

				// Any other session_updated (with context_tokens from the
				// UpdateContextTokens call or cost fields) means the usage
				// event ran - that's the context_tokens one. But if
				// EstimatedCostUSD is non-zero that's the bug.
				if e.SessionUpdate.EstimatedCostUSD != 0 {
					t.Fatalf("session_updated with EstimatedCostUSD published despite IncrementSessionCost error: %+v", e.SessionUpdate)
				}
			}
		case <-timeout:
			return // no spurious cost event published - test passes
		}
	}
}

// TestHandleUsageEntry_PreservesContextTokens verifies that both
// UpdateContextTokens AND IncrementSessionCost are called per frame -
// the existing context-tokens flow must not be dropped.
func TestHandleUsageEntry_PreservesContextTokens(t *testing.T) {
	hub := chat.NewSSEHub(64)

	store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	pricer := newStubPricer(map[string]float64{"claude-sonnet-4-6": 0.005})
	backend := &usageStreamingBackend{
		entries: []chat.LogEntry{
			{Type: "usage", Usage: &chat.TokenUsage{InputTokens: 1000, OutputTokens: 500, CacheReadTokens: 4000, CacheCreateTokens: 200}, Model: "claude-sonnet-4-6"},
		},
	}

	mgr := newManager(t, chat.Config{
		Store:        store,
		Backend:      backend,
		Clock:        clock.Real(),
		IdleTTL:      time.Hour,
		Hub:          hub,
		DefaultModel: "claude-sonnet-4-6",
		Pricer:       pricer,
	})

	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "x"})
	require.NoError(t, err)

	openAndWaitForUsageEvent(t, mgr, hub, sess.ID)

	// context_tokens = input + cache_read + cache_create = 1000 + 4000 + 200 = 5200
	dbDeadline := time.Now().Add(time.Second)
	for time.Now().Before(dbDeadline) {
		s, err := store.GetSession(ctx, sess.ID)
		require.NoError(t, err)

		if s.ContextTokens == 5200 && s.PromptTokens == 1000 {
			// Both paths ran correctly.
			assert.Equal(t, int64(5200), s.ContextTokens, "UpdateContextTokens must still run")
			assert.Equal(t, int64(1000), s.PromptTokens, "IncrementSessionCost must also run")
			assert.Equal(t, int64(500), s.CompletionTokens)
			assert.InDelta(t, 0.005, s.EstimatedCostUSD, 1e-6)

			return
		}

		time.Sleep(10 * time.Millisecond)
	}

	t.Fatal("session never had both context_tokens=5200 and prompt_tokens=1000")
}

// aggregateCountingStore wraps a real chat.Store and counts AggregateCost calls.
type aggregateCountingStore struct {
	chat.Store
	calls atomic.Int64
}

func (a *aggregateCountingStore) AggregateCost(ctx context.Context, since, until time.Time) (chat.CostSummary, error) {
	a.calls.Add(1)

	return a.Store.AggregateCost(ctx, since, until)
}

// failingAggregateCostStore wraps a real store and returns an error for every
// AggregateCost call. Used to verify that errors are not cached.
type failingAggregateCostStore struct {
	chat.Store
	calls atomic.Int64
}

func (f *failingAggregateCostStore) AggregateCost(_ context.Context, _, _ time.Time) (chat.CostSummary, error) {
	f.calls.Add(1)

	return chat.CostSummary{}, errors.New("injected AggregateCost failure")
}

// TestGetChatCostSummary_UTCAlignment seeds a session with last_active = now-2h
// and asserts that its cost appears in both last30d AND series30d[29].
func TestGetChatCostSummary_UTCAlignment(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "chats.db")
	realStore, err := sqlite.Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = realStore.Close() })

	ctx := context.Background()

	// Fix clock at 14:00 UTC so "now - 2h" = 12:00 UTC today (still today).
	now := time.Date(2026, 5, 22, 14, 0, 0, 0, time.UTC)
	clk := clock.Fake(now)

	mgr := newManager(t, chat.Config{
		Store:   realStore,
		Backend: &stubBackend{},
		Clock:   clk,
		IdleTTL: time.Hour,
	})

	// Seed a session with last_active = now - 2h.
	sessID := chat.NewID()
	require.NoError(t, realStore.CreateSession(ctx, chat.Session{
		ID:         sessID,
		Title:      "utc-align-test",
		Status:     chat.StatusCold,
		CreatedAt:  now.Add(-2 * time.Hour),
		LastActive: now.Add(-2 * time.Hour),
		CreatedBy:  "human:test",
	}))

	// Add cost via IncrementSessionCost.
	_, err = realStore.IncrementSessionCost(ctx, sessID, 100, 50, 0, 0, 1.50, 0, false, "claude-sonnet-4-6")
	require.NoError(t, err)

	sum, err := mgr.GetChatCostSummary(ctx)
	require.NoError(t, err)

	last30d, series30d := sum.Last30d, sum.Series30d

	// last30d should include the cost.
	assert.InDelta(t, 1.50, last30d, 1e-9, "last30d must include the session seeded 2h ago")

	// series30d[29] = today's bucket (UTC midnight alignment).
	require.Len(t, series30d, 30, "series30d must be length 30")
	assert.InDelta(t, 1.50, series30d[29], 1e-9, "series30d[29] must contain today's cost (regression: UTC off-by-one)")
}

// TestGetChatCostSummary_Cache verifies that rapid successive calls hit the
// store exactly once, and that advancing the clock by 31s causes a re-query.
func TestGetChatCostSummary_Cache(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "chats.db")
	realStore, err := sqlite.Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = realStore.Close() })

	countingStore := &aggregateCountingStore{Store: realStore}

	now := time.Date(2026, 5, 22, 14, 0, 0, 0, time.UTC)
	clk := clock.Fake(now)

	mgr := newManager(t, chat.Config{
		Store:   countingStore,
		Backend: &stubBackend{},
		Clock:   clk,
		IdleTTL: time.Hour,
	})

	ctx := context.Background()

	// First call: cache miss → store hit (count = 1).
	_, err = mgr.GetChatCostSummary(ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(1), countingStore.calls.Load(), "first call should hit store")

	// Second call: cache hit → store NOT hit (count stays 1).
	_, err = mgr.GetChatCostSummary(ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(1), countingStore.calls.Load(), "second call within TTL should use cache")

	// Advance clock by 31s past the TTL → cache expired.
	clk.Advance(31 * time.Second)

	// Third call: cache expired → store hit again (count = 2).
	_, err = mgr.GetChatCostSummary(ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(2), countingStore.calls.Load(), "third call after TTL expiry should re-query store")
}

func TestGetChatCostSummary_CachesUnpricedFlag(t *testing.T) {
	realStore, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = realStore.Close() })

	countingStore := &aggregateCountingStore{Store: realStore}
	now := time.Date(2026, 5, 22, 14, 0, 0, 0, time.UTC)
	ctx := context.Background()

	sessID := chat.NewID()
	require.NoError(t, realStore.CreateSession(ctx, chat.Session{
		ID: sessID, Title: "t", Status: chat.StatusCold,
		CreatedAt: now.Add(-time.Hour), LastActive: now.Add(-time.Hour), CreatedBy: "human:test",
	}))
	_, err = realStore.IncrementSessionCost(ctx, sessID, 100, 50, 0, 0, 0, 0, true, "m")
	require.NoError(t, err)

	mgr := newManager(t, chat.Config{
		Store: countingStore, Backend: &stubBackend{}, Clock: clock.Fake(now), IdleTTL: time.Hour,
	})

	for range 2 {
		sum, err := mgr.GetChatCostSummary(ctx)
		require.NoError(t, err)
		assert.True(t, sum.HasUnpriced)
	}

	assert.Equal(t, int64(1), countingStore.calls.Load(), "the second summary comes from the cache")
}

// TestGetChatCostSummary_ErrorNotCached verifies that errors from AggregateCost
// are never cached: every call on an error path reaches the store.
func TestGetChatCostSummary_ErrorNotCached(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "chats.db")
	realStore, err := sqlite.Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = realStore.Close() })

	failStore := &failingAggregateCostStore{Store: realStore}

	now := time.Date(2026, 5, 22, 14, 0, 0, 0, time.UTC)
	clk := clock.Fake(now)

	mgr := newManager(t, chat.Config{
		Store:   failStore,
		Backend: &stubBackend{},
		Clock:   clk,
		IdleTTL: time.Hour,
	})

	ctx := context.Background()

	// First error call → count = 1.
	_, err = mgr.GetChatCostSummary(ctx)
	require.Error(t, err, "should return error from failing store")
	assert.Equal(t, int64(1), failStore.calls.Load())

	// Second call → error not cached → count = 2.
	_, err = mgr.GetChatCostSummary(ctx)
	require.Error(t, err)
	assert.Equal(t, int64(2), failStore.calls.Load(), "error must not be cached: second call should also hit store")
}

// TestGetChatCostSummary_SeriesDefensiveCopy verifies that mutating the
// series30d slice returned by the first call does not corrupt the cached entry
// or the slice returned by a second call within the same TTL window.
func TestGetChatCostSummary_SeriesDefensiveCopy(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "chats.db")
	realStore, err := sqlite.Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = realStore.Close() })

	ctx := context.Background()

	// Fix clock so both calls fall within the 30s TTL.
	now := time.Date(2026, 5, 22, 14, 0, 0, 0, time.UTC)
	clk := clock.Fake(now)

	mgr := newManager(t, chat.Config{
		Store:   realStore,
		Backend: &stubBackend{},
		Clock:   clk,
		IdleTTL: time.Hour,
	})

	// Seed a session whose cost will appear in series30d[29].
	sessID := chat.NewID()
	require.NoError(t, realStore.CreateSession(ctx, chat.Session{
		ID:         sessID,
		Title:      "copy-test",
		Status:     chat.StatusCold,
		CreatedAt:  now.Add(-1 * time.Hour),
		LastActive: now.Add(-1 * time.Hour),
		CreatedBy:  "human:test",
	}))
	_, err = realStore.IncrementSessionCost(ctx, sessID, 100, 50, 0, 0, 2.00, 0, false, "claude-sonnet-4-6")
	require.NoError(t, err)

	// First call - populates cache and returns a copy.
	sum, err := mgr.GetChatCostSummary(ctx)
	require.NoError(t, err)

	series1 := sum.Series30d
	require.Len(t, series1, 30, "series1 must have 30 elements")

	// Mutate the returned slice.
	origVal := series1[29]
	series1[29] = 999.99

	// Second call - still within TTL window, must use the cache.
	// The cached entry must be unaffected by the mutation above.
	sum, err = mgr.GetChatCostSummary(ctx)
	require.NoError(t, err)

	series2 := sum.Series30d
	require.Len(t, series2, 30, "series2 must have 30 elements")

	assert.InDelta(t, origVal, series2[29], 1e-9,
		"mutating series1 must not corrupt the cached entry: series2[29] should still equal the original value")
}

// TestHandleUsageEntry_EmitsChatMetrics verifies that a priced usage frame
// advances the project/model-labeled chat cost and token counters.
func TestHandleUsageEntry_EmitsChatMetrics(t *testing.T) {
	hub := chat.NewSSEHub(64)

	store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	const model = "chat-metrics-model"

	pricer := newStubPricer(map[string]float64{model: 0.02})

	backend := &usageStreamingBackend{
		entries: []chat.LogEntry{
			{Type: "usage", Usage: &chat.TokenUsage{InputTokens: 100, OutputTokens: 50, CacheReadTokens: 200, CacheCreateTokens: 10}, Model: model},
		},
	}

	mgr := newManager(t, chat.Config{
		Store:        store,
		Backend:      backend,
		Clock:        clock.Real(),
		IdleTTL:      time.Hour,
		Hub:          hub,
		DefaultModel: model,
		Pricer:       pricer,
	})

	costBase := testutil.ToFloat64(metrics.ChatCostUSDTotal.WithLabelValues("metrics-project", model))
	promptBase := testutil.ToFloat64(metrics.ChatTokensTotal.WithLabelValues("metrics-project", model, "prompt"))
	cacheReadBase := testutil.ToFloat64(metrics.ChatTokensTotal.WithLabelValues("metrics-project", model, "cache_read"))

	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", Project: "metrics-project", CreatedBy: "x"})
	require.NoError(t, err)

	openAndWaitForUsageEvent(t, mgr, hub, sess.ID)

	// The SSE publish happens after IncrementSessionCost and the metric
	// increments run between the two, so the event guarantees visibility.
	assert.InDelta(t, costBase+0.02,
		testutil.ToFloat64(metrics.ChatCostUSDTotal.WithLabelValues("metrics-project", model)), 1e-9)
	assert.InDelta(t, promptBase+100,
		testutil.ToFloat64(metrics.ChatTokensTotal.WithLabelValues("metrics-project", model, "prompt")), 1e-9)
	assert.InDelta(t, cacheReadBase+200,
		testutil.ToFloat64(metrics.ChatTokensTotal.WithLabelValues("metrics-project", model, "cache_read")), 1e-9)
}

func TestHandleUsageEntry_ArchitectFrameWithoutModelUsesSessionModel(t *testing.T) {
	hub := chat.NewSSEHub(64)

	store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	pricer := newStubPricer(map[string]float64{"arch/default": 0.02, "chat/default": 0.5})

	archBackend := &usageStreamingBackend{
		entries: []chat.LogEntry{
			{Type: "usage", Usage: &chat.TokenUsage{InputTokens: 100, OutputTokens: 50}},
		},
	}

	mgr := newManager(t, chat.Config{
		Store:                 store,
		Backend:               &stubBackend{},
		ArchitectBackend:      archBackend,
		ArchitectDefaultModel: "arch/default",
		Clock:                 clock.Real(),
		IdleTTL:               time.Hour,
		Hub:                   hub,
		DefaultModel:          "chat/default",
		Pricer:                pricer,
		ResolveProjectExec: func(context.Context, string) (chat.ProjectExecInfo, error) {
			return chat.ProjectExecInfo{}, nil
		},
	})

	ctx := context.Background()
	bp, err := mgr.CreateSession(ctx, chat.CreateInput{Kind: chat.KindArchitect, Projects: []string{"alpha"}, CreatedBy: "x"})
	require.NoError(t, err)

	ev := openAndWaitForUsageEvent(t, mgr, hub, bp.ID)

	assert.Equal(t, "arch/default", ev.SessionUpdate.Model)
	assert.InDelta(t, 0.02, ev.SessionUpdate.EstimatedCostUSD, 1e-9, "priced at the architect default, not the chat default")
}

func TestHandleUsageEntry_ChatFrameWithoutModelUsesSessionModel(t *testing.T) {
	hub := chat.NewSSEHub(64)

	store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	pricer := newStubPricer(map[string]float64{"chat/picked": 0.02, "chat/default": 0.5})

	backend := &usageStreamingBackend{
		entries: []chat.LogEntry{
			{Type: "usage", Usage: &chat.TokenUsage{InputTokens: 100, OutputTokens: 50}},
		},
	}

	mgr := newManager(t, chat.Config{
		Store:        store,
		Backend:      backend,
		Clock:        clock.Real(),
		IdleTTL:      time.Hour,
		Hub:          hub,
		DefaultModel: "chat/default",
		Pricer:       pricer,
	})

	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", Project: "alpha", CreatedBy: "x", Model: "chat/picked"})
	require.NoError(t, err)

	ev := openAndWaitForUsageEvent(t, mgr, hub, sess.ID)

	assert.Equal(t, "chat/picked", ev.SessionUpdate.Model)
	assert.InDelta(t, 0.02, ev.SessionUpdate.EstimatedCostUSD, 1e-9, "priced at the session's model, not the chat default")
}

// TestManager_SendUserMessage_ArmsAssistantWorking pins the server-side start
// signal: a successful send flips assistant_working before the HTTP response
// returns, so every subscriber (including the sender) learns a turn is in
// flight without waiting for the first worker frame.
func TestManager_SendUserMessage_ArmsAssistantWorking(t *testing.T) {
	mgr, _, _ := newManagerWithStubs(t)
	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "arm", CreatedBy: "human:test"})
	require.NoError(t, err)

	_, err = mgr.SendUserMessage(ctx, sess.ID, "hello")
	require.NoError(t, err)

	got, err := mgr.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	assert.True(t, got.AssistantWorking, "successful send must arm assistant_working")
	require.NotNil(t, got.AssistantWorkingSince)
	assert.False(t, got.AssistantWorkingSince.IsZero())
}

// TestManager_SendUserMessage_ArmsBeforeTheBackendIsCalled pins the arm-first
// ordering: a backend that answers inside /message publishes its idle frame
// before the send returns, and that frame only clears the indicator if it was
// armed beforehand.
func TestManager_SendUserMessage_ArmsBeforeTheBackendIsCalled(t *testing.T) {
	mgr, backend, _ := newManagerWithStubs(t)
	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "arm", CreatedBy: "human:test"})
	require.NoError(t, err)

	var armedDuringSend bool

	backend.sendFn = func() {
		got, err := mgr.GetSession(ctx, sess.ID)
		require.NoError(t, err)

		armedDuringSend = got.AssistantWorking
	}

	_, err = mgr.SendUserMessage(ctx, sess.ID, "hello")
	require.NoError(t, err)
	assert.True(t, armedDuringSend, "a backend that answers inside /message must find the indicator already armed")
}

// TestManager_SendUserMessage_FailureDoesNotArm proves a rejected send leaves
// the indicator off - no turn is in flight if the backend never accepted the
// message.
func TestManager_SendUserMessage_FailureDoesNotArm(t *testing.T) {
	mgr, backend, _ := newManagerWithStubs(t)
	backend.sendErr = errors.New("backend down")
	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "fail", CreatedBy: "human:test"})
	require.NoError(t, err)

	_, err = mgr.SendUserMessage(ctx, sess.ID, "hello")
	require.Error(t, err)

	got, err := mgr.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	assert.False(t, got.AssistantWorking, "failed send must not arm assistant_working")
}

// TestManager_SendUserMessage_FailureKeepsEarlierTurnArmed proves a failed send
// does not clear the indicator of a turn that an earlier send already armed.
func TestManager_SendUserMessage_FailureKeepsEarlierTurnArmed(t *testing.T) {
	mgr, backend, _ := newManagerWithStubs(t)
	backend.sendErrSeq = []error{nil, errors.New("backend down")}
	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "mid-turn", CreatedBy: "human:test"})
	require.NoError(t, err)

	_, err = mgr.SendUserMessage(ctx, sess.ID, "first")
	require.NoError(t, err)

	_, err = mgr.SendUserMessage(ctx, sess.ID, "second")
	require.Error(t, err)

	got, err := mgr.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	assert.True(t, got.AssistantWorking, "failed send must leave the earlier turn's indicator on")
}

// TestManager_EndSession_ClearsAssistantWorking pins the teardown path: ending
// a session with a turn in flight drops the working flag.
func TestManager_EndSession_ClearsAssistantWorking(t *testing.T) {
	mgr, _, _ := newManagerWithStubs(t)
	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "end", CreatedBy: "human:test"})
	require.NoError(t, err)

	_, err = mgr.SendUserMessage(ctx, sess.ID, "hello")
	require.NoError(t, err)

	require.NoError(t, mgr.EndSession(ctx, sess.ID))

	got, err := mgr.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	assert.False(t, got.AssistantWorking, "EndSession must clear assistant_working")
}

// TestManager_StatusWorking_IgnoredDuringRehydration pins the replay guard:
// run-state frames emitted while the session is rehydrating must not arm the
// indicator - the first real turn starts with the user's next message.
func TestManager_StatusWorking_IgnoredDuringRehydration(t *testing.T) {
	store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	delivered := make(chan struct{})
	backend := &stubBackend{
		streamLogsFn: func(ctx context.Context, _ string, onEntry func(chat.LogEntry)) error {
			onEntry(chat.LogEntry{Type: "status", Content: "working"})
			close(delivered)

			<-ctx.Done()

			return ctx.Err()
		},
	}

	mgr := newManager(t, chat.Config{
		Store:   store,
		Backend: backend,
		Clock:   clock.Real(),
		IdleTTL: time.Hour,
	})

	t.Cleanup(func() { _ = mgr.Close(context.Background()) })

	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "rehy", CreatedBy: "human:test"})
	require.NoError(t, err)

	require.NoError(t, store.SetRehydrationActive(ctx, sess.ID, true, time.Now().UTC()))

	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)

	select {
	case <-delivered:
	case <-time.After(2 * time.Second):
		t.Fatal("StreamLogs onEntry never invoked")
	}

	// Give the (incorrect) arm time to land before asserting it did not.
	time.Sleep(50 * time.Millisecond)

	got, err := mgr.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	assert.False(t, got.AssistantWorking, "rehydration-phase status frames must not arm")
}

// TestAppendMessage_CommittedButErroredDoesNotWedge verifies that an append
// failure where the row WAS committed (simulating the modernc cancellation
// race) does not wedge subsequent appends on a UNIQUE(session_id, seq)
// collision. The reseed from MAX(seq) heals the in-memory counter, so the
// next append takes N+1.
func TestAppendMessage_CommittedButErroredDoesNotWedge(t *testing.T) {
	t.Parallel()

	inner, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = inner.Close() })

	cteStore := &commitThenErrorStore{Store: inner}

	mgr, _, cleanup := newTestManagerWithStore(t, cteStore)
	defer cleanup()

	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "human:t"})
	require.NoError(t, err)

	// Seed seq counter with one persisted message (seq=1).
	msg1, err := mgr.AppendMessage(ctx, sess.ID, chat.RoleUser, "first")
	require.NoError(t, err)
	assert.Equal(t, int64(1), msg1.Seq)

	// Arm one-shot: next AppendMessage will INSERT the row (committed) then
	// return an error, mimicking the modernc cancellation race.
	cteStore.FailNext()

	_, err = mgr.AppendMessage(ctx, sess.ID, chat.RoleUser, "second")
	require.Error(t, err, "the second append must propagate the injected store error")

	// Third append must succeed with seq=3 (the failed one committed at seq 2,
	// reseed picked up seq 2 from MAX(seq), next takes 3). Without the fix
	// this hits UNIQUE(session_id, seq) on seq 2 and wedges.
	msg3, err := mgr.AppendMessage(ctx, sess.ID, chat.RoleUser, "third")
	require.NoError(t, err, "third append must not UNIQUE-collide with the committed-but-errored row")
	assert.Equal(t, int64(3), msg3.Seq, "seq must be 3: the committed row owns seq 2")
}

// TestAppendMessage_NotCommittedAppendReusesSeq verifies that an append
// failure where the row was NOT persisted (no INSERT) reuses the failed seq
// after reseeding the counter from MAX(seq). The reseed finds N-1 (the prior
// committed max), so the next append increments back to N.
func TestAppendMessage_NotCommittedAppendReusesSeq(t *testing.T) {
	t.Parallel()

	inner, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = inner.Close() })

	naStore := &noopAppendStore{Store: inner}

	mgr, _, cleanup := newTestManagerWithStore(t, naStore)
	defer cleanup()

	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "human:t"})
	require.NoError(t, err)

	// Seed seq counter with one persisted message (seq=1).
	msg1, err := mgr.AppendMessage(ctx, sess.ID, chat.RoleUser, "first")
	require.NoError(t, err)
	assert.Equal(t, int64(1), msg1.Seq)

	// Arm one-shot: next AppendMessage returns error without INSERTing.
	naStore.FailNext()

	_, err = mgr.AppendMessage(ctx, sess.ID, chat.RoleUser, "second")
	require.Error(t, err, "the second append must propagate the injected store error")

	// Third append must succeed and reuse seq=2 (the reseed found MAX(seq)=1,
	// so the counter went back to 1 then incremented to 2).
	msg3, err := mgr.AppendMessage(ctx, sess.ID, chat.RoleUser, "third")
	require.NoError(t, err, "third append must succeed with reused seq")
	assert.Equal(t, int64(2), msg3.Seq, "seq must be 2, reusing the failed append's slot")
}

// TestAppendMessage_CancelledContextDoesNotCancelPersistence verifies that
// cancelling the caller context after the store write is in flight does not
// prevent the message from being persisted. The detached persist context
// (context.WithoutCancel) guarantees this.
func TestAppendMessage_CancelledContextDoesNotCancelPersistence(t *testing.T) {
	t.Parallel()

	inner, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = inner.Close() })

	gate := newSessionGate()
	gs := &gatingStore{Store: inner, gate: gate}

	mgr, _, cleanup := newTestManagerWithStore(t, gs)
	defer cleanup()

	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "human:t"})
	require.NoError(t, err)

	// Seed seq counter with one message so the lazy seed is not on the hot path.
	_, err = mgr.AppendMessage(ctx, sess.ID, chat.RoleUser, "first")
	require.NoError(t, err)

	// Block AppendMessage at the store gate.
	gate.block(sess.ID)

	cancelCtx, cancel := context.WithCancel(context.Background())

	var appendErr error

	var wg sync.WaitGroup

	wg.Go(func() {
		_, appendErr = mgr.AppendMessage(cancelCtx, sess.ID, chat.RoleUser, "second")
	})

	// Wait until the goroutine is parked inside the store's AppendMessage.
	require.Eventually(t, func() bool { return gate.waiting(sess.ID) },
		time.Second, 5*time.Millisecond,
		"goroutine must reach the parked store write")

	// Cancel the caller context. Because manager.go now wraps the store write
	// in context.WithTimeout(context.WithoutCancel(ctx), persistTimeout), this
	// cancellation should NOT abort the in-flight write.
	cancel()

	// Release the gate so the store write proceeds.
	gate.release(sess.ID)
	wg.Wait()

	// The message must have been persisted despite cancellation.
	maxSeq, err := inner.MaxSeq(context.Background(), sess.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(2), maxSeq, "the second message must have been persisted")

	assert.NoError(t, appendErr, "AppendMessage must succeed: the persist context is detached from cancellation")
}

// TestClearContext_DividerCommittedButErrored verifies that a
// ClearTranscriptAtomic failure where the divider row WAS committed does not
// wedge the seq counter. A subsequent AppendMessage must succeed without a
// UNIQUE(session_id, seq) violation.
func TestClearContext_DividerCommittedButErrored(t *testing.T) {
	t.Parallel()

	inner, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = inner.Close() })

	cteStore := &clearCommitThenErrorStore{Store: inner}

	backend := &stubBackend{}
	mgr := newManager(t, chat.Config{
		Store:   cteStore,
		Backend: backend,
		Clock:   clock.Real(),
		IdleTTL: time.Hour,
	})

	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "human:t"})
	require.NoError(t, err)

	// Open so the session is active.
	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)

	// Seed 3 messages so the clear has something to mark.
	for i := range 3 {
		_, err := mgr.AppendMessage(ctx, sess.ID, chat.RoleAssistantText, "msg-"+strconv.Itoa(i))
		require.NoError(t, err)
	}

	// Arm one-shot: next ClearTranscriptAtomic will commit the divider and
	// the mark step, then return an error.
	cteStore.FailNext()

	err = mgr.ClearContext(ctx, sess.ID)
	require.Error(t, err, "ClearContext must propagate the injected error")

	// A subsequent AppendMessage must succeed without a UNIQUE violation.
	// The divider was committed at seq 4; the reseed picks up seq 4 from
	// MAX(seq), so the next append takes seq 5.
	msg, err := mgr.AppendMessage(ctx, sess.ID, chat.RoleUser, "after-clear")
	require.NoError(t, err, "post-clear append must not UNIQUE-collide with the committed divider")
	assert.Equal(t, int64(5), msg.Seq,
		"seq must be 5: the clear divider committed at seq 4, reseed healed the counter")

	// Verify the divider row exists on disk.
	msgs, err := inner.ListMessagesTail(ctx, sess.ID, 100)
	require.NoError(t, err)
	require.Len(t, msgs, 5, "3 pre-clear + 1 committed divider + 1 post-clear = 5")
	assert.Equal(t, chat.EventKindDivider, msgs[3].Kind, "the fourth row must be the divider")
	assert.Equal(t, chat.ContextClearedMarker, msgs[3].Content)
}

// TestAppendMessage_ReseedFailureLeavesCounterAheadOfDisk covers the fallback
// branch: the row committed, the append still errored, and the reseed read
// also failed. The counter must be left ahead of disk rather than decremented
// back onto the committed row, because a counter behind disk collides on
// UNIQUE(session_id, seq) and wedges every later append. A gap in seq is
// harmless - nothing depends on it being contiguous.
func TestAppendMessage_ReseedFailureLeavesCounterAheadOfDisk(t *testing.T) {
	t.Parallel()

	inner, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = inner.Close() })

	store := &commitThenErrorNoReseedStore{Store: inner}

	mgr, _, cleanup := newTestManagerWithStore(t, store)
	defer cleanup()

	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "human:t"})
	require.NoError(t, err)

	// Seed seq counter with one persisted message (seq=1).
	msg1, err := mgr.AppendMessage(ctx, sess.ID, chat.RoleUser, "first")
	require.NoError(t, err)
	assert.Equal(t, int64(1), msg1.Seq)

	// Arm both faults: the next append commits at seq 2 then errors, and the
	// reseed MaxSeq that follows also fails.
	store.FailNext()

	_, err = mgr.AppendMessage(ctx, sess.ID, chat.RoleUser, "second")
	require.Error(t, err, "the second append must propagate the injected store error")

	// The counter stayed at 2, so the next append takes 3 and skips the
	// committed row. A decrement here would retry seq 2 and hit the UNIQUE
	// index on the row that did commit.
	msg3, err := mgr.AppendMessage(ctx, sess.ID, chat.RoleUser, "third")
	require.NoError(t, err, "append after a failed reseed must not UNIQUE-collide with the committed row")
	assert.Equal(t, int64(3), msg3.Seq, "seq must be 3: the committed row owns seq 2")
}

// newManagerWithArchitectStub wires a chat stub and an architect stub so
// dispatch by session kind is observable.
func newManagerWithArchitectStub(t *testing.T, edits ...func(*chat.Config)) (*chat.Manager, *stubBackend, *stubBackend) {
	t.Helper()

	store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	chatStub := &stubBackend{}
	archStub := &stubBackend{}
	cfg := chat.Config{
		Store:                 store,
		Backend:               chatStub,
		ArchitectBackend:      archStub,
		ArchitectDefaultModel: "arch/default",
		Clock:                 clock.Real(),
		IdleTTL:               time.Hour,
		MaxConcurrent:         1,
		ResolveProjectExec: func(_ context.Context, project string) (chat.ProjectExecInfo, error) {
			if project != "alpha" && project != "beta" {
				return chat.ProjectExecInfo{}, errors.New("no such project")
			}

			return chat.ProjectExecInfo{RepoURL: "https://example.com/" + project + ".git"}, nil
		},
		ArchitectWorkerCredentialsToken: func(id string) string { return "arch-token-" + id },
	}

	for _, edit := range edits {
		edit(&cfg)
	}

	mgr := newManager(t, cfg)

	return mgr, chatStub, archStub
}

func TestManager_CreateSession_ArchitectValidation(t *testing.T) {
	mgr, _, _ := newManagerWithArchitectStub(t)
	ctx := context.Background()

	cases := []struct {
		name string
		in   chat.CreateInput
	}{
		{"no projects", chat.CreateInput{Kind: chat.KindArchitect, CreatedBy: "human:web"}},
		{"unknown project", chat.CreateInput{Kind: chat.KindArchitect, Projects: []string{"nope"}, CreatedBy: "human:web"}},
		{"bad mode", chat.CreateInput{Kind: chat.KindArchitect, Projects: []string{"alpha"}, Mode: "turbo", CreatedBy: "human:web"}},
		{"negative cap", chat.CreateInput{Kind: chat.KindArchitect, Projects: []string{"alpha"}, CostCapUSD: -1, CreatedBy: "human:web"}},
		{"project on blueprint", chat.CreateInput{Kind: chat.KindArchitect, Project: "alpha", Projects: []string{"alpha"}, CreatedBy: "human:web"}},
		{"unknown kind", chat.CreateInput{Kind: "planner", CreatedBy: "human:web"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := mgr.CreateSession(ctx, tc.in)
			require.ErrorIs(t, err, chat.ErrInvalidSessionInput)
		})
	}
}

func TestManager_CreateSession_ArchitectDefaultsAndWorkspace(t *testing.T) {
	mgr, _, _ := newManagerWithArchitectStub(t)

	sess, err := mgr.CreateSession(context.Background(), chat.CreateInput{
		Kind: chat.KindArchitect, Projects: []string{"alpha", "beta"}, CreatedBy: "human:web", CostCapUSD: 3,
	})
	require.NoError(t, err)
	assert.Equal(t, chat.KindArchitect, sess.Kind)
	assert.Equal(t, "default", sess.Mode)
	assert.Equal(t, []string{"alpha", "beta"}, sess.Workspace)
	assert.Empty(t, sess.Project)
	assert.InDelta(t, 3.0, sess.CostCapUSD, 1e-9)
}

func TestManager_CreateSession_PlainLanguageIsForBlueprintsOnly(t *testing.T) {
	mgr, _, _ := newManagerWithArchitectStub(t)
	ctx := context.Background()

	bp, err := mgr.CreateSession(ctx, chat.CreateInput{
		Kind: chat.KindArchitect, Projects: []string{"alpha"}, PlainLanguage: true, CreatedBy: "human:web",
	})
	require.NoError(t, err)
	assert.True(t, bp.PlainLanguage)

	c, err := mgr.CreateSession(ctx, chat.CreateInput{PlainLanguage: true, CreatedBy: "human:web"})
	require.NoError(t, err)

	got, err := mgr.GetSession(ctx, c.ID)
	require.NoError(t, err)
	assert.False(t, got.PlainLanguage, "a chat session keeps no plain-language flag")
}

func TestManager_EveryArchitectStartCarriesPlainLanguage(t *testing.T) {
	mgr, _, arch := newManagerWithArchitectStub(t)
	ctx := context.Background()

	startPlain := func() bool {
		t.Helper()
		arch.mu.Lock()
		defer arch.mu.Unlock()

		require.NotNil(t, arch.lastOpts.Architect)

		return arch.lastOpts.Architect.PlainLanguage
	}

	bp, err := mgr.CreateSession(ctx, chat.CreateInput{
		Kind: chat.KindArchitect, Projects: []string{"alpha"}, PlainLanguage: true, CreatedBy: "human:web",
	})
	require.NoError(t, err)
	_, err = mgr.OpenSession(ctx, bp.ID)
	require.NoError(t, err)
	assert.True(t, startPlain(), "the first start")

	// A cold open, as after a CM restart, starts from the session row.
	require.NoError(t, mgr.EndSession(ctx, bp.ID))
	_, err = mgr.OpenSession(ctx, bp.ID)
	require.NoError(t, err)
	require.Equal(t, int64(2), arch.startCalls.Load())
	assert.True(t, startPlain(), "a cold reopen")

	// An architect that lost the session gets the start re-sent before the message.
	arch.mu.Lock()
	seq := make([]error, arch.sendCalls.Load()+1)
	seq[len(seq)-1] = errSessionUnknown()
	arch.sendErrSeq = seq
	arch.mu.Unlock()

	_, err = mgr.SendUserMessage(ctx, bp.ID, "approve")
	require.NoError(t, err)
	require.Equal(t, int64(3), arch.startCalls.Load())
	assert.True(t, startPlain(), "the re-sent start")

	openArchitect(t, mgr)
	assert.False(t, startPlain(), "a blueprint created without it")
}

func TestManager_CreateSession_ArchitectUnavailableWithoutBackend(t *testing.T) {
	mgr, _, _ := newManagerWithStubs(t)

	_, err := mgr.CreateSession(context.Background(), chat.CreateInput{
		Kind: chat.KindArchitect, Projects: []string{"alpha"}, CreatedBy: "human:web",
	})
	require.ErrorIs(t, err, chat.ErrKindUnavailable)
}

func TestManager_CreateSession_DefaultsToChatKind(t *testing.T) {
	mgr, _, _ := newManagerWithArchitectStub(t)

	sess, err := mgr.CreateSession(context.Background(), chat.CreateInput{Title: "t", CreatedBy: "human:web"})
	require.NoError(t, err)
	assert.Equal(t, chat.KindChat, sess.Kind)
}

func TestManager_OpenSession_DispatchesByKind(t *testing.T) {
	mgr, chatStub, archStub := newManagerWithArchitectStub(t)
	ctx := context.Background()

	bp, err := mgr.CreateSession(ctx, chat.CreateInput{
		Kind: chat.KindArchitect, Projects: []string{"alpha", "beta"}, Mode: "yolo", CostCapUSD: 5, CreatedBy: "human:web",
	})
	require.NoError(t, err)

	_, err = mgr.OpenSession(ctx, bp.ID)
	require.NoError(t, err)

	assert.Equal(t, int64(1), archStub.startCalls.Load())
	assert.Equal(t, int64(0), chatStub.startCalls.Load())

	archStub.mu.Lock()
	opts := archStub.lastOpts
	archStub.mu.Unlock()

	require.NotNil(t, opts.Architect)
	assert.Equal(t, []string{"alpha", "beta"}, opts.Architect.Projects)
	assert.Equal(t, "yolo", opts.Architect.Mode)
	assert.InDelta(t, 5.0, opts.Architect.CostCapUSD, 1e-9)
	assert.Equal(t, "arch/default", opts.Model)
	assert.Equal(t, "arch-token-"+bp.ID, opts.GitCredentialsToken)
	assert.Empty(t, opts.Project)
	assert.Empty(t, opts.RepoURL)
	assert.Empty(t, opts.WorkerImage)
	assert.Nil(t, opts.Resume)

	// A chat session still goes to the chat backend, and the open architect
	// session did not consume the single chat slot (MaxConcurrent is 1).
	c, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "c", CreatedBy: "human:web"})
	require.NoError(t, err)
	_, err = mgr.OpenSession(ctx, c.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(1), chatStub.startCalls.Load())
	assert.Equal(t, int64(1), archStub.startCalls.Load())

	chatStub.mu.Lock()
	chatOpts := chatStub.lastOpts
	chatStub.mu.Unlock()
	assert.Nil(t, chatOpts.Architect)
}

func TestManager_EndAndSend_DispatchByKind(t *testing.T) {
	mgr, chatStub, archStub := newManagerWithArchitectStub(t)
	ctx := context.Background()

	bp, err := mgr.CreateSession(ctx, chat.CreateInput{
		Kind: chat.KindArchitect, Projects: []string{"alpha"}, CreatedBy: "human:web",
	})
	require.NoError(t, err)
	_, err = mgr.OpenSession(ctx, bp.ID)
	require.NoError(t, err)

	_, err = mgr.SendUserMessage(ctx, bp.ID, "containerise this")
	require.NoError(t, err)
	assert.Equal(t, int64(1), archStub.sendCalls.Load())
	assert.Equal(t, int64(0), chatStub.sendCalls.Load())

	require.NoError(t, mgr.EndSession(ctx, bp.ID))
	assert.Equal(t, int64(1), archStub.endCalls.Load())
	assert.Equal(t, int64(0), chatStub.endCalls.Load())
}

func TestManager_ClearContext_RefusesArchitectSession(t *testing.T) {
	mgr, _, archStub := newManagerWithArchitectStub(t)
	ctx := context.Background()

	bp, err := mgr.CreateSession(ctx, chat.CreateInput{
		Kind: chat.KindArchitect, Projects: []string{"alpha"}, CreatedBy: "human:web",
	})
	require.NoError(t, err)
	_, err = mgr.OpenSession(ctx, bp.ID)
	require.NoError(t, err)

	err = mgr.ClearContext(ctx, bp.ID)
	require.ErrorIs(t, err, chat.ErrInvalidSessionInput)
	assert.Equal(t, int64(0), archStub.sendCalls.Load())

	msgs, err := mgr.ListMessagesTail(ctx, bp.ID, 10)
	require.NoError(t, err)
	assert.Empty(t, msgs, "no divider may be appended")
}

func TestManager_CreateSession_ChatKindIgnoresCostCap(t *testing.T) {
	mgr, _, _ := newManagerWithArchitectStub(t)

	sess, err := mgr.CreateSession(context.Background(), chat.CreateInput{
		Title: "c", CreatedBy: "human:web", CostCapUSD: 7,
	})
	require.NoError(t, err)

	got, err := mgr.GetSession(context.Background(), sess.ID)
	require.NoError(t, err)
	assert.InDelta(t, 0.0, got.CostCapUSD, 1e-9)
}

// An endpoint start carries the model's price; a claude_code start carries
// none, whatever the price lookup knows, because Claude Code caps the run on
// its own figure. Both carry the cap.
func TestManager_OpenSession_ArchitectStartCarriesPrice(t *testing.T) {
	want := protocol.ModelPrice{PromptUSDPerMTok: 3, CompletionUSDPerMTok: 15, CacheReadUSDPerMTok: 0.3, CacheWriteUSDPerMTok: 3.75}

	tests := []struct {
		name      string
		mode      llmchannel.Mode
		wantModel string
		wantPrice *protocol.ModelPrice
	}{
		{"endpoint", llmchannel.ModeEndpoint, "arch/default", &want},
		{"claude_code", llmchannel.ModeClaudeCode, "claude-sonnet-5-5", nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			mgr, _, archStub := newManagerWithArchitectStub(t, func(c *chat.Config) {
				c.LLMChannel = newChannel(t, tt.mode, config.BackendNameChat, config.BackendNameArchitect)
				c.ArchitectPrice = func(string) (protocol.ModelPrice, bool) { return want, true }
			})

			bp, err := mgr.CreateSession(ctx, chat.CreateInput{
				Kind: chat.KindArchitect, Projects: []string{"alpha"}, CostCapUSD: 4, CreatedBy: "human:web",
			})
			require.NoError(t, err)
			_, err = mgr.OpenSession(ctx, bp.ID)
			require.NoError(t, err)

			got := archStub.startOpts()
			assert.Equal(t, tt.wantModel, got.Model)
			require.NotNil(t, got.Architect)
			assert.Equal(t, tt.wantPrice, got.Architect.Price)
			assert.InDelta(t, 4.0, got.Architect.CostCapUSD, 1e-9)
		})
	}
}

func TestManager_ArchitectStartCarriesResearchOnlyWhenOn(t *testing.T) {
	research := &protocol.ResearchStart{Provider: "brave", APIKey: "brave-key"}

	mgr, _, arch := newManagerWithArchitectStub(t, func(c *chat.Config) { c.ArchitectResearch = research })
	openArchitect(t, mgr)

	arch.mu.Lock()
	got := arch.lastOpts.Architect
	arch.mu.Unlock()

	require.NotNil(t, got)
	assert.Equal(t, research, got.Research)

	plain, _, plainArch := newManagerWithArchitectStub(t)
	openArchitect(t, plain)

	plainArch.mu.Lock()
	defer plainArch.mu.Unlock()

	assert.Nil(t, plainArch.lastOpts.Architect.Research)
}

// An unpriced model still starts, without a price; the start warns only when
// the blueprint has a cap the missing price weakens.
func TestManager_OpenSession_ArchitectStartOmitsUnknownPrice(t *testing.T) {
	tests := []struct {
		name     string
		capUSD   float64
		wantWarn bool
	}{
		{"no cap", 0, false},
		{"a cap", 4, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			warns := &warnCounter{}
			mgr, _, archStub := newManagerWithArchitectStub(t, func(c *chat.Config) {
				c.ArchitectPrice = func(string) (protocol.ModelPrice, bool) { return protocol.ModelPrice{}, false }
				c.Logger = slog.New(warns)
			})
			ctx := context.Background()

			bp, err := mgr.CreateSession(ctx, chat.CreateInput{
				Kind: chat.KindArchitect, Projects: []string{"alpha"}, CostCapUSD: tt.capUSD, CreatedBy: "human:web",
			})
			require.NoError(t, err)
			_, err = mgr.OpenSession(ctx, bp.ID)
			require.NoError(t, err, "an unpriced model still starts")

			archStub.mu.Lock()
			got := archStub.lastOpts
			archStub.mu.Unlock()

			require.NotNil(t, got.Architect)
			assert.Nil(t, got.Architect.Price)
			assert.Equal(t, tt.wantWarn, warns.count() > 0)
		})
	}
}

func TestManager_OpenSession_ArchitectIgnoresFullChatSlots(t *testing.T) {
	mgr, chatStub, archStub := newManagerWithArchitectStub(t)
	ctx := context.Background()

	c, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "c", CreatedBy: "human:web"})
	require.NoError(t, err)
	_, err = mgr.OpenSession(ctx, c.ID)
	require.NoError(t, err)

	bp, err := mgr.CreateSession(ctx, chat.CreateInput{
		Kind: chat.KindArchitect, Projects: []string{"alpha"}, CreatedBy: "human:web",
	})
	require.NoError(t, err)
	_, err = mgr.OpenSession(ctx, bp.ID)
	require.NoError(t, err)

	assert.Equal(t, int64(1), chatStub.startCalls.Load())
	assert.Equal(t, int64(1), archStub.startCalls.Load())
}

func TestManager_OpenSession_ArchitectStreamsFromArchitectBackend(t *testing.T) {
	mgr, chatStub, archStub := newManagerWithArchitectStub(t)
	ctx := context.Background()

	bp, err := mgr.CreateSession(ctx, chat.CreateInput{Kind: chat.KindArchitect, Projects: []string{"alpha"}, CreatedBy: "human:web"})
	require.NoError(t, err)
	_, err = mgr.OpenSession(ctx, bp.ID)
	require.NoError(t, err)

	require.Eventually(t, func() bool { return archStub.streamCalls.Load() == 1 },
		2*time.Second, 5*time.Millisecond, "the consumer must stream from the architect backend")
	assert.Equal(t, int64(0), chatStub.streamCalls.Load(), "never from the chat backend")
}

func TestHandleUsageEntry_RowModel(t *testing.T) {
	tests := []struct {
		name      string
		kind      chat.SessionKind
		wantFrame bool // the row takes the frame's model
	}{
		{"architect row keeps its model", chat.KindArchitect, false},
		{"chat row takes the gateway-echoed model", chat.KindChat, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hub := chat.NewSSEHub(64)

			store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
			require.NoError(t, err)
			t.Cleanup(func() { _ = store.Close() })

			frames := &usageStreamingBackend{entries: []chat.LogEntry{
				{Type: "usage", Model: "gateway/echoed", Usage: &chat.TokenUsage{InputTokens: 100, OutputTokens: 50}},
			}}

			cfg := chat.Config{
				Store: store, Backend: frames, ArchitectBackend: frames,
				ArchitectDefaultModel: "arch/default", DefaultModel: "chat/default",
				Clock: clock.Real(), IdleTTL: time.Hour, Hub: hub,
				Pricer: newStubPricer(map[string]float64{"gateway/echoed": 0.01}),
				ResolveProjectExec: func(context.Context, string) (chat.ProjectExecInfo, error) {
					return chat.ProjectExecInfo{}, nil
				},
			}
			mgr := newManager(t, cfg)

			ctx := context.Background()
			in := chat.CreateInput{Kind: tt.kind, CreatedBy: "x"}

			if tt.kind == chat.KindArchitect {
				in.Projects = []string{"alpha"}
			} else {
				in.Project = "alpha"
			}

			sess, err := mgr.CreateSession(ctx, in)
			require.NoError(t, err)

			_ = openAndWaitForUsageEvent(t, mgr, hub, sess.ID)

			after, err := store.GetSession(ctx, sess.ID)
			require.NoError(t, err)

			if tt.wantFrame {
				assert.Equal(t, "gateway/echoed", after.Model)
			} else {
				assert.Equal(t, "arch/default", after.Model, "the blueprint's model is the one cold open persisted")
				assert.Positive(t, after.EstimatedCostUSD, "the frame is still priced")
			}
		})
	}
}

func errSessionUnknown() error {
	return fmt.Errorf("chat: /message: status 404: %w", chat.ErrSessionUnknown)
}

func openArchitect(t *testing.T, mgr *chat.Manager) chat.Session {
	t.Helper()

	ctx := context.Background()

	bp, err := mgr.CreateSession(ctx, chat.CreateInput{Kind: chat.KindArchitect, Projects: []string{"alpha"}, CreatedBy: "human:web"})
	require.NoError(t, err)

	_, err = mgr.OpenSession(ctx, bp.ID)
	require.NoError(t, err)

	return bp
}

func TestManager_SendUserMessage_ArchitectRestartsAndResendsOnUnknownSession(t *testing.T) {
	mgr, _, arch := newManagerWithArchitectStub(t)
	ctx := context.Background()
	bp := openArchitect(t, mgr)
	require.Equal(t, int64(1), arch.startCalls.Load())

	arch.mu.Lock()
	arch.sendErrSeq = []error{errSessionUnknown(), nil}
	arch.mu.Unlock()

	msgID, err := mgr.SendUserMessage(ctx, bp.ID, "approve")
	require.NoError(t, err)

	assert.Equal(t, int64(2), arch.startCalls.Load(), "one re-sent start")

	arch.mu.Lock()
	opts := arch.lastOpts
	sends := append([]sendArg(nil), arch.sendArgs...)
	arch.mu.Unlock()

	require.NotNil(t, opts.Architect, "the plain cold-open inputs: the architect block")
	assert.Equal(t, []string{"alpha"}, opts.Architect.Projects)
	assert.Nil(t, opts.Resume, "architect sessions never rehydrate")
	assert.Equal(t, "arch-token-"+bp.ID, opts.GitCredentialsToken)

	require.Len(t, sends, 2)
	assert.Equal(t, msgID, sends[0].MessageID)
	assert.Equal(t, msgID, sends[1].MessageID, "the same message id")

	msgs, err := mgr.ListMessages(ctx, bp.ID, 0, 100)
	require.NoError(t, err)

	users := 0

	for _, m := range msgs {
		if m.Role == chat.RoleUser {
			users++
		}
	}

	assert.Equal(t, 1, users, "persisted once")

	sess, err := mgr.GetSession(ctx, bp.ID)
	require.NoError(t, err)
	assert.Equal(t, chat.StatusActive, sess.Status, "the row is unchanged")
}

// replayCache mimics the webhook kit's replay cache: it records every verified
// (timestamp, signature) pair and reports a repeat.
type replayCache struct {
	mu   sync.Mutex
	seen map[string]struct{}
}

func (c *replayCache) CheckAndInsert(timestamp, signature string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	k := timestamp + "|" + signature
	if _, ok := c.seen[k]; ok {
		return true
	}

	if c.seen == nil {
		c.seen = map[string]struct{}{}
	}

	c.seen[k] = struct{}{}

	return false
}

func (c *replayCache) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.seen = nil
}

type deliveredMessage struct{ content, messageID string }

// fakeArchitect is an HTTP chat-protocol backend (architect or chat) with the
// webhook kit's replay cache. The signature is verified before routing, so a
// pair is recorded even when the handler then answers 404.
type fakeArchitect struct {
	srv   *httptest.Server
	key   string
	cache replayCache

	mu        sync.Mutex
	held      map[string]bool
	delivered []deliveredMessage
}

func newFakeArchitect(t *testing.T, key string) *fakeArchitect {
	t.Helper()

	f := &fakeArchitect{key: key, held: map[string]bool{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)

	return f
}

// restart simulates an architect process restart: no sessions, empty replay cache.
func (f *fakeArchitect) restart() {
	f.mu.Lock()
	f.held = map[string]bool{}
	f.mu.Unlock()
	f.cache.reset()
}

// workerExited simulates a chat worker exiting under a live backend: no
// sessions, replay cache kept.
func (f *fakeArchitect) workerExited() {
	f.mu.Lock()
	f.held = map[string]bool{}
	f.mu.Unlock()
}

func (f *fakeArchitect) deliveredMessages() []deliveredMessage {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]deliveredMessage(nil), f.delivered...)
}

func (f *fakeArchitect) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)

	if r.Method == http.MethodPost && !protocol.VerifySignatureWithTimestamp(f.key, r.Method, r.URL.RequestURI(),
		strings.TrimPrefix(r.Header.Get("X-Signature-256"), "sha256="),
		r.Header.Get("X-Webhook-Timestamp"), body, 5*time.Minute, &f.cache) {
		w.WriteHeader(http.StatusUnauthorized)

		return
	}

	w.Header().Set("Content-Type", "application/json")

	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/logs":
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	case r.URL.Path == "/chat/start":
		var p protocol.ChatStartPayload

		_ = json.Unmarshal(body, &p)

		f.mu.Lock()
		f.held[p.SessionID] = true
		f.mu.Unlock()

		_ = json.NewEncoder(w).Encode(protocol.ChatStartResponse{OK: true})
	case r.URL.Path == "/message":
		var p protocol.MessagePayload

		_ = json.Unmarshal(body, &p)

		f.mu.Lock()
		held := f.held[p.SessionID]

		if held {
			f.delivered = append(f.delivered, deliveredMessage{p.Content, p.MessageID})
		}
		f.mu.Unlock()

		if !held {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(protocol.ErrorResponse{Code: protocol.CodeNotFound, Message: "unknown session"})

			return
		}

		w.WriteHeader(http.StatusAccepted)
	default:
		w.WriteHeader(http.StatusOK)
	}
}

func TestManager_SendUserMessage_ArchitectResendSignsInALaterSecond(t *testing.T) {
	const key = "arch-hmac-key"

	fake := newFakeArchitect(t, key)
	mgr, _, _ := newManagerWithArchitectStub(t, func(c *chat.Config) {
		c.ArchitectBackend = chat.NewBackendClient(chat.BackendClientConfig{BaseURL: fake.srv.URL, HMACKey: key})
	})
	ctx := context.Background()
	bp := openArchitect(t, mgr)

	fake.restart()

	msgID, err := mgr.SendUserMessage(ctx, bp.ID, "approve")
	require.NoError(t, err)

	assert.Equal(t, []deliveredMessage{{"approve", msgID}}, fake.deliveredMessages(), "delivered once, same id")

	msgs, err := mgr.ListMessages(ctx, bp.ID, 0, 100)
	require.NoError(t, err)

	users := 0

	for _, m := range msgs {
		if m.Role == chat.RoleUser {
			users++
		}
	}

	assert.Equal(t, 1, users, "persisted once")
}

func TestManager_SendUserMessage_ArchitectRetriesOnce(t *testing.T) {
	mgr, _, arch := newManagerWithArchitectStub(t)
	ctx := context.Background()
	bp := openArchitect(t, mgr)

	arch.mu.Lock()
	arch.sendErrSeq = []error{errSessionUnknown(), errSessionUnknown(), nil}
	arch.mu.Unlock()

	_, err := mgr.SendUserMessage(ctx, bp.ID, "approve")
	require.ErrorIs(t, err, chat.ErrSessionUnknown)
	assert.Equal(t, int64(2), arch.sendCalls.Load(), "one retry, no loop")
	assert.Equal(t, int64(2), arch.startCalls.Load(), "one re-sent start")

	msgs, err := mgr.ListMessages(ctx, bp.ID, 0, 100)
	require.NoError(t, err)

	for _, m := range msgs {
		assert.NotEqual(t, chat.RoleUser, m.Role, "a failed send persists nothing")
	}
}

// openChatWithMessage opens a chat session by sending it a first message, so a
// later cold open has a transcript to resume.
func openChatWithMessage(t *testing.T, mgr *chat.Manager) chat.Session {
	t.Helper()

	ctx := context.Background()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Project: "alpha", CreatedBy: "x"})
	require.NoError(t, err)

	_, err = mgr.SendUserMessage(ctx, sess.ID, "first")
	require.NoError(t, err)

	return sess
}

func userRows(t *testing.T, store chat.Store, sessionID, content string) []chat.Message {
	t.Helper()

	msgs, err := store.ListMessages(context.Background(), sessionID, 0, 100)
	require.NoError(t, err)

	var out []chat.Message

	for _, m := range msgs {
		if m.Role == chat.RoleUser && m.Content == content {
			out = append(out, m)
		}
	}

	return out
}

func TestManager_SendUserMessage_ChatReopensColdOnUnknownSession(t *testing.T) {
	mgr, backend, store := newManagerWithStubs(t)
	ctx := context.Background()
	sess := openChatWithMessage(t, mgr)

	backend.mu.Lock()
	backend.sendErrSeq = []error{nil, errSessionUnknown()}
	backend.mu.Unlock()

	msgID, err := mgr.SendUserMessage(ctx, sess.ID, "second")
	require.NoError(t, err)

	assert.Equal(t, int64(1), backend.endCalls.Load(), "the session was ended")
	assert.Equal(t, int64(2), backend.startCalls.Load(), "and opened cold once")

	backend.mu.Lock()
	resume := backend.lastOpts.Resume
	sends := append([]sendArg(nil), backend.sendArgs...)
	backend.mu.Unlock()

	require.NotNil(t, resume, "the reopen resumes the transcript")

	var resumed []string
	for _, turn := range resume.Turns {
		resumed = append(resumed, turn.Content)
	}

	assert.Equal(t, []string{"first"}, resumed, "the unsent message is not in the resume")

	require.Len(t, sends, 3)
	assert.Equal(t, msgID, sends[1].MessageID)
	assert.Equal(t, msgID, sends[2].MessageID, "the same message id")

	rows := userRows(t, store, sess.ID, "second")
	require.Len(t, rows, 1, "persisted once")
	assert.False(t, rows[0].RehydrationPhase, "the message ends the reopen's rehydration phase")

	got, err := mgr.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	assert.Equal(t, chat.StatusActive, got.Status)
	assert.True(t, got.AssistantWorking, "the re-sent message starts a turn")
}

func TestManager_SendUserMessage_ChatResendsOnce(t *testing.T) {
	mgr, backend, store := newManagerWithStubs(t)
	ctx := context.Background()
	sess := openChatWithMessage(t, mgr)

	backend.mu.Lock()
	backend.sendErrSeq = []error{nil, errSessionUnknown(), errSessionUnknown(), nil}
	backend.mu.Unlock()

	_, err := mgr.SendUserMessage(ctx, sess.ID, "second")
	require.ErrorIs(t, err, chat.ErrSessionUnknown)
	assert.Equal(t, int64(3), backend.sendCalls.Load(), "one re-send, no loop")
	assert.Equal(t, int64(2), backend.startCalls.Load(), "one cold open")
	assert.Empty(t, userRows(t, store, sess.ID, "second"), "a failed send persists nothing")

	got, err := mgr.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	assert.False(t, got.AssistantWorking, "the indicator is disarmed")
}

func TestManager_SendUserMessage_ChatResendSignsInALaterSecond(t *testing.T) {
	const key = "chat-hmac-key"

	fake := newFakeArchitect(t, key)
	mgr, _, _ := newManagerWithArchitectStub(t, func(c *chat.Config) {
		c.Backend = chat.NewBackendClient(chat.BackendClientConfig{BaseURL: fake.srv.URL, HMACKey: key})
	})
	ctx := context.Background()
	sess := openChatWithMessage(t, mgr)

	fake.workerExited()

	// The first send and an immediate re-send must share a second for the
	// replay cache to see one pair twice.
	time.Sleep(time.Until(time.Now().Truncate(time.Second).Add(time.Second)))

	msgID, err := mgr.SendUserMessage(ctx, sess.ID, "second")
	require.NoError(t, err)

	var second []deliveredMessage

	for _, d := range fake.deliveredMessages() {
		if d.content == "second" {
			second = append(second, d)
		}
	}

	assert.Equal(t, []deliveredMessage{{"second", msgID}}, second, "delivered once, same id")

	msgs, err := mgr.ListMessages(ctx, sess.ID, 0, 100)
	require.NoError(t, err)

	rows := 0

	for _, m := range msgs {
		if m.Role == chat.RoleUser && m.Content == "second" {
			rows++
		}
	}

	assert.Equal(t, 1, rows, "persisted once")
}

func TestManager_SendUserMessage_ChatReopenFailureIsNotResent(t *testing.T) {
	mgr, backend, store := newManagerWithStubs(t)
	ctx := context.Background()
	sess := openChatWithMessage(t, mgr)

	startErr := fmt.Errorf("chat: /chat/start: status 404: %w", chat.ErrSessionUnknown)

	backend.mu.Lock()
	backend.sendErrSeq = []error{nil, errSessionUnknown()}
	backend.startErr = startErr
	backend.mu.Unlock()

	_, err := mgr.SendUserMessage(ctx, sess.ID, "second")
	require.ErrorIs(t, err, startErr, "the reopen's failure surfaces")
	assert.Equal(t, int64(2), backend.sendCalls.Load(), "no re-send after a failed reopen")
	assert.Equal(t, int64(2), backend.startCalls.Load())
	assert.Empty(t, userRows(t, store, sess.ID, "second"), "a failed send persists nothing")

	got, err := mgr.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	assert.Equal(t, chat.StatusCold, got.Status)
}

func TestManager_SendUserMessage_ArchitectRestartFailureIsNotResent(t *testing.T) {
	mgr, _, arch := newManagerWithArchitectStub(t)
	ctx := context.Background()
	bp := openArchitect(t, mgr)

	startErr := errors.New("start refused")

	arch.mu.Lock()
	arch.sendErrSeq = []error{errSessionUnknown()}
	arch.mu.Unlock()

	arch.mu.Lock()
	arch.startErr = startErr
	arch.mu.Unlock()

	_, err := mgr.SendUserMessage(ctx, bp.ID, "approve")
	require.ErrorIs(t, err, chat.ErrSessionUnknown)
	require.ErrorIs(t, err, startErr)
	assert.Equal(t, int64(1), arch.sendCalls.Load(), "no resend after a failed start")
	assert.Equal(t, int64(2), arch.startCalls.Load())

	msgs, err := mgr.ListMessages(ctx, bp.ID, 0, 100)
	require.NoError(t, err)

	for _, m := range msgs {
		assert.NotEqual(t, chat.RoleUser, m.Role, "a failed send persists nothing")
	}

	got, err := mgr.GetSession(ctx, bp.ID)
	require.NoError(t, err)
	assert.False(t, got.AssistantWorking, "the indicator is disarmed")
}

func TestManager_RestartArchitect_EndSessionWaitsForTheStart(t *testing.T) {
	mgr, _, arch := newManagerWithArchitectStub(t)
	ctx := context.Background()
	bp := openArchitect(t, mgr)

	entered := make(chan struct{})
	release := make(chan struct{})

	arch.mu.Lock()
	arch.sendErrSeq = []error{errSessionUnknown(), nil}
	arch.startFn = func() {
		close(entered)
		<-release
	}
	arch.mu.Unlock()

	sendDone := make(chan error, 1)

	go func() {
		_, err := mgr.SendUserMessage(ctx, bp.ID, "approve")
		sendDone <- err
	}()

	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("restart start never began")
	}

	endDone := make(chan error, 1)

	go func() { endDone <- mgr.EndSession(ctx, bp.ID) }()

	// EndChat must not run while the restart's start is in flight.
	assert.Never(t, func() bool { return arch.endCalls.Load() > 0 }, 200*time.Millisecond, 10*time.Millisecond)

	close(release)

	require.NoError(t, <-sendDone)
	require.NoError(t, <-endDone)
	assert.Equal(t, int64(1), arch.endCalls.Load(), "EndChat follows the start")
}

func TestManager_Consumer_ArchitectRestartsAfterTheStreamEnds(t *testing.T) {
	for _, tt := range []struct {
		name string
		end  error
	}{
		{"clean close", nil},
		{"transport error", errors.New("connection reset")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			mgr, _, arch := newManagerWithArchitectStub(t)

			var streams atomic.Int64

			arch.streamLogsFn = func(ctx context.Context, _ string, _ func(chat.LogEntry)) error {
				if streams.Add(1) == 1 {
					return tt.end
				}

				<-ctx.Done()

				return ctx.Err()
			}

			_ = openArchitect(t, mgr)

			require.Eventually(t, func() bool { return streams.Load() == 2 }, 3*time.Second, 10*time.Millisecond,
				"the consumer streams again")
			assert.Equal(t, int64(2), arch.startCalls.Load(), "the cold open, then one re-sent start before the second stream")
		})
	}
}

func TestManager_Consumer_ArchitectBacksOffWhenTheRestartFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mgr, _, arch := newManagerWithArchitectStub(t)

		var streams atomic.Int64

		arch.streamLogsFn = func(ctx context.Context, _ string, _ func(chat.LogEntry)) error {
			if streams.Add(1) == 1 {
				// Set before the stream ends so the first restart already fails.
				arch.mu.Lock()
				arch.startErr = errors.New("architect down")
				arch.mu.Unlock()

				return nil
			}

			<-ctx.Done()

			return ctx.Err()
		}

		_ = openArchitect(t, mgr)

		// Restarts at 250 ms (fails) and at 750 ms.
		time.Sleep(700 * time.Millisecond)
		synctest.Wait()
		assert.Equal(t, int64(1), streams.Load(), "no stream while the start fails")
		assert.Equal(t, int64(2), arch.startCalls.Load(), "the cold open, then one failed restart: backoff, not a spin")

		arch.mu.Lock()
		arch.startErr = nil
		arch.mu.Unlock()

		time.Sleep(100 * time.Millisecond)
		synctest.Wait()
		assert.Equal(t, int64(2), streams.Load(), "the next restart succeeds and streams")
		assert.Equal(t, int64(3), arch.startCalls.Load())
	})
}

// A consumer deep in backoff reconnects as soon as the send path has
// restarted the architect, and sends no start of its own on top of it.
func TestManager_Consumer_ArchitectReconnectsAtOnceAfterTheSendPathRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mgr, _, arch := newManagerWithArchitectStub(t)

		var streams atomic.Int64

		endSecond := make(chan struct{})

		arch.streamLogsFn = func(ctx context.Context, _ string, _ func(chat.LogEntry)) error {
			switch streams.Add(1) {
			case 1:
				arch.mu.Lock()
				arch.startErr = errors.New("architect down")
				arch.mu.Unlock()

				return nil
			case 2:
				select {
				case <-endSecond:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}

			<-ctx.Done()

			return ctx.Err()
		}

		bp := openArchitect(t, mgr)

		// The cold open plus three failed restarts after waits of 250 ms, 500 ms
		// and 1 s: the consumer is now in a 2 s backoff.
		time.Sleep(1800 * time.Millisecond)
		synctest.Wait()
		require.Equal(t, int64(4), arch.startCalls.Load())

		arch.mu.Lock()
		arch.startErr = nil
		arch.sendErrSeq = []error{errSessionUnknown(), nil}
		arch.mu.Unlock()

		sendDone := make(chan error, 1)

		go func() {
			_, err := mgr.SendUserMessage(context.Background(), bp.ID, "approve")
			sendDone <- err
		}()

		// No time passes before the send parks in its wait for the next second.
		synctest.Wait()
		assert.Equal(t, int64(2), streams.Load(), "the consumer reconnects at once, inside its 2 s backoff")

		require.NoError(t, <-sendDone)
		assert.Equal(t, int64(5), arch.startCalls.Load(), "the woken consumer sent no start of its own")

		// The wake reset the backoff ladder: the next drop waits 250 ms, not the
		// 4 s the old ladder would give.
		close(endSecond)
		time.Sleep(300 * time.Millisecond)
		synctest.Wait()
		assert.Equal(t, int64(3), streams.Load(), "the next stream starts from the base backoff")
	})
}

// Streams end at once and every restart succeeds: only the wait between
// restarts keeps the consumer from spinning. The stub's cap keeps a spin from
// running forever.
func TestManager_Consumer_ArchitectBacksOffWhenTheStreamKeepsEnding(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mgr, _, arch := newManagerWithArchitectStub(t)

		var streams atomic.Int64

		arch.streamLogsFn = func(ctx context.Context, _ string, _ func(chat.LogEntry)) error {
			if streams.Add(1) > 20 {
				<-ctx.Done()
			}

			return nil
		}

		_ = openArchitect(t, mgr)

		// Restarts at 250 ms and 750 ms; the next one waits until 1750 ms.
		time.Sleep(1200 * time.Millisecond)
		synctest.Wait()
		assert.Equal(t, int64(3), streams.Load(), "with backoff between restarts, not a spin")
		assert.Equal(t, int64(3), arch.startCalls.Load(), "one start for the cold open, then one before each later stream")
	})
}

func TestManager_Consumer_ChatRetriesATransportErrorWithoutRestart(t *testing.T) {
	mgr, backend, _ := newManagerWithStubs(t)
	ctx := context.Background()

	var streams atomic.Int64

	backend.streamLogsFn = func(ctx context.Context, _ string, _ func(chat.LogEntry)) error {
		if streams.Add(1) == 1 {
			return errors.New("connection reset")
		}

		<-ctx.Done()

		return ctx.Err()
	}

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Project: "alpha", CreatedBy: "x"})
	require.NoError(t, err)
	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)

	require.Eventually(t, func() bool { return backend.streamCalls.Load() == 2 }, 3*time.Second, 10*time.Millisecond,
		"a chat consumer streams again after a transport error")
	assert.Equal(t, int64(1), backend.startCalls.Load(), "and re-sends no start")
}

func TestManager_Consumer_ChatStopsOnACleanClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mgr, backend, _ := newManagerWithStubs(t)
		ctx := context.Background()

		backend.streamLogsFn = func(context.Context, string, func(chat.LogEntry)) error { return nil }

		sess, err := mgr.CreateSession(ctx, chat.CreateInput{Project: "alpha", CreatedBy: "x"})
		require.NoError(t, err)
		_, err = mgr.OpenSession(ctx, sess.ID)
		require.NoError(t, err)

		// Well past the 250 ms a retry would wait.
		time.Sleep(time.Minute)
		synctest.Wait()
		assert.Equal(t, int64(1), backend.streamCalls.Load(), "a chat consumer ends on a clean close")
		assert.Equal(t, int64(1), backend.startCalls.Load(), "and re-sends nothing")
	})
}

func TestManager_ArchitectConsumerEntryPoints_SendTheStartBeforeStreaming(t *testing.T) {
	cases := []struct {
		name  string
		enter func(ctx context.Context, t *testing.T, mgr *chat.Manager, id string)
	}{
		{"open an active row", func(ctx context.Context, t *testing.T, mgr *chat.Manager, id string) {
			t.Helper()

			_, err := mgr.OpenSession(ctx, id)
			require.NoError(t, err)
		}},
		{"open a warm-idle row", func(ctx context.Context, t *testing.T, mgr *chat.Manager, id string) {
			t.Helper()
			require.NoError(t, mgr.MarkWarmIdle(ctx, id))
			mgr.StopConsumerForTest(id)

			_, err := mgr.OpenSession(ctx, id)
			require.NoError(t, err)
		}},
		{"reattach", func(ctx context.Context, t *testing.T, mgr *chat.Manager, id string) {
			t.Helper()

			_, err := mgr.Reattach(ctx, id)
			require.NoError(t, err)
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mgr, _, arch := newManagerWithArchitectStub(t)
			ctx := context.Background()
			bp := openArchitect(t, mgr)

			require.Eventually(t, func() bool { return arch.streamCalls.Load() == 1 }, time.Second, 5*time.Millisecond)

			// A CM restart drops the consumer; the entry point replaces it.
			mgr.StopConsumerForTest(bp.ID)

			var startsAtStream atomic.Int64

			arch.mu.Lock()
			arch.streamLogsFn = func(ctx context.Context, _ string, _ func(chat.LogEntry)) error {
				startsAtStream.Store(arch.startCalls.Load())
				<-ctx.Done()

				return ctx.Err()
			}
			arch.mu.Unlock()

			tc.enter(ctx, t, mgr, bp.ID)

			require.Eventually(t, func() bool { return arch.streamCalls.Load() == 2 }, 2*time.Second, 5*time.Millisecond)
			assert.Equal(t, int64(2), startsAtStream.Load(), "the start went out before the stream")
		})
	}
}

func TestManager_ArchitectConsumer_ExitsWhenTheRowIsNoLongerLive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var store chat.Store

		mgr, _, arch := newManagerWithArchitectStub(t, func(c *chat.Config) { store = c.Store })
		ctx := context.Background()

		arch.streamLogsFn = func(context.Context, string, func(chat.LogEntry)) error { return nil }

		bp := openArchitect(t, mgr)

		// The first stream ended at once; the restart waits 250 ms.
		synctest.Wait()
		require.Equal(t, int64(1), arch.streamCalls.Load())

		// Cold the row behind the consumer's back, as a racing EndSession does.
		sess, err := store.GetSession(ctx, bp.ID)
		require.NoError(t, err)

		sess.Status = chat.StatusCold
		require.NoError(t, store.UpdateSession(ctx, sess))

		time.Sleep(time.Minute)
		synctest.Wait()
		assert.Equal(t, int64(1), arch.streamCalls.Load(), "no stream after the row went cold")
		assert.Equal(t, int64(1), arch.startCalls.Load(), "no start after the row went cold")

		// The exited consumer left no map entry behind.
		sess.Status = chat.StatusActive
		require.NoError(t, store.UpdateSession(ctx, sess))

		_, err = mgr.Reattach(ctx, bp.ID)
		require.NoError(t, err)
		synctest.Wait()
		assert.Equal(t, int64(2), arch.streamCalls.Load(), "a later start for the id is not a no-op")
	})
}

func TestManager_EndSession_NoRestartAfterEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mgr, _, arch := newManagerWithArchitectStub(t)
		ctx := context.Background()

		arch.streamLogsFn = func(context.Context, string, func(chat.LogEntry)) error { return nil }

		bp := openArchitect(t, mgr)
		require.NoError(t, mgr.EndSession(ctx, bp.ID))

		starts := arch.startCalls.Load()

		time.Sleep(time.Minute)
		synctest.Wait()
		assert.Equal(t, starts, arch.startCalls.Load(), "no start after the end")
	})
}

// streamEntries returns a StreamLogs func that hands entries to the consumer
// once, then holds the stream open.
func streamEntries(entries ...chat.LogEntry) func(context.Context, string, func(chat.LogEntry)) error {
	return func(ctx context.Context, _ string, onEntry func(chat.LogEntry)) error {
		for _, e := range entries {
			onEntry(e)
		}

		<-ctx.Done()

		return ctx.Err()
	}
}

// nextMessageEvent returns the next transcript event on ch, skipping session updates.
func nextMessageEvent(t *testing.T, ch <-chan chat.SSEEvent) chat.SSEEvent {
	t.Helper()

	deadline := time.After(2 * time.Second)

	for {
		select {
		case e := <-ch:
			if e.Kind == chat.SSEKindSessionUpdate {
				continue
			}

			return e
		case <-deadline:
			t.Fatal("no transcript event within 2s")

			return chat.SSEEvent{}
		}
	}
}

type promptEnvelope struct {
	Text   string             `json:"text"`
	Prompt protocol.LogPrompt `json:"prompt"`
}

func storedArchitectRow(t *testing.T, entry chat.LogEntry) chat.Message {
	t.Helper()

	mgr, _, arch := newManagerWithArchitectStub(t)
	arch.streamLogsFn = streamEntries(entry)

	bp := openArchitect(t, mgr)

	var msgs []chat.Message

	require.Eventually(t, func() bool {
		var err error

		msgs, err = mgr.ListMessages(context.Background(), bp.ID, 0, 10)

		return err == nil && len(msgs) == 1
	}, 2*time.Second, 5*time.Millisecond)

	return msgs[0]
}

func TestManager_Consumer_PromptDisplayFieldsRoundTrip(t *testing.T) {
	p := &protocol.LogPrompt{
		ID:   "q1",
		Kind: "question",
		Text: "Which storage?",
		Actions: []protocol.LogAction{
			{Label: "SQLite", Reply: "1", Recommended: true},
			{Label: "Postgres", Reply: "2"},
			{Label: "Neither", Reply: "neither", Feedback: true, Ask: "What should it use instead?"},
		},
	}

	msg := storedArchitectRow(t, chat.LogEntry{Type: "text", Content: "Which storage?\n1. SQLite\n2. Postgres", Prompt: p})
	assert.Equal(t, chat.EventKindPrompt, msg.Kind)

	var env promptEnvelope
	require.NoError(t, json.Unmarshal([]byte(msg.Content), &env))
	assert.Equal(t, *p, env.Prompt, "kind, text, recommended and ask survive")
}

func TestManager_Consumer_OversizedContentIsCutBeforePromptText(t *testing.T) {
	// Multibyte runes and characters JSON escapes, so the cut must respect both.
	bigContent := strings.Repeat("😀<\n", 15000)
	// Alone it fits the row cap, but a shared cut length would still shorten it.
	text := strings.Repeat("😀<\n", 2500)
	p := &protocol.LogPrompt{
		Kind:    "question",
		Text:    text,
		Actions: []protocol.LogAction{{Label: "Yes", Reply: "1", Recommended: true}, {Label: "No", Reply: "2"}},
	}

	msg := storedArchitectRow(t, chat.LogEntry{Type: "text", Content: bigContent, Prompt: p})
	assert.Equal(t, chat.EventKindPrompt, msg.Kind, "stays a prompt row")
	assert.LessOrEqual(t, len(msg.Content), 32*1024)

	var env promptEnvelope
	require.NoError(t, json.Unmarshal([]byte(msg.Content), &env))
	assert.Equal(t, text, env.Prompt.Text, "the prompt text is kept whole")
	assert.False(t, strings.ContainsRune(env.Text, utf8.RuneError), "the cut did not split a rune")
	assert.True(t, strings.HasSuffix(env.Text, "\n... [truncated]"))
	assert.Less(t, len(env.Text), len(bigContent))
	assert.Equal(t, p.Actions, env.Prompt.Actions, "every action survives")
	assert.Equal(t, "question", env.Prompt.Kind)
}

func TestManager_Consumer_OversizedPromptTextIsCutOnlyWhenItAloneOverflows(t *testing.T) {
	big := strings.Repeat("😀<\n", 15000)
	p := &protocol.LogPrompt{
		Kind:    "question",
		Text:    big,
		Actions: []protocol.LogAction{{Label: "Yes", Reply: "1", Recommended: true}, {Label: "No", Reply: "2"}},
	}

	msg := storedArchitectRow(t, chat.LogEntry{Type: "text", Content: big, Prompt: p})
	assert.Equal(t, chat.EventKindPrompt, msg.Kind, "stays a prompt row")
	assert.LessOrEqual(t, len(msg.Content), 32*1024)

	var env promptEnvelope
	require.NoError(t, json.Unmarshal([]byte(msg.Content), &env))
	assert.True(t, strings.HasSuffix(env.Text, "\n... [truncated]"))
	assert.True(t, strings.HasSuffix(env.Prompt.Text, "\n... [truncated]"))
	assert.Less(t, len(env.Prompt.Text), len(big))
	assert.Greater(t, len(env.Prompt.Text), 1024, "the prompt text keeps as much as fits")
	assert.False(t, strings.ContainsRune(env.Text, utf8.RuneError), "the cut did not split a rune")
	assert.False(t, strings.ContainsRune(env.Prompt.Text, utf8.RuneError), "the cut did not split a rune")
	assert.Equal(t, p.Actions, env.Prompt.Actions, "every action survives")
	assert.Equal(t, big, p.Text, "the caller's prompt is not mutated")
}

func TestManager_Consumer_PromptRows(t *testing.T) {
	gate := &protocol.LogPrompt{ID: "gate:sign-off:v2", Actions: []protocol.LogAction{
		{Label: "Approve", Reply: "approve"},
		{Label: "Reject", Reply: "reject", Feedback: true},
	}}
	huge := &protocol.LogPrompt{Actions: []protocol.LogAction{{Label: strings.Repeat("x", 40*1024), Reply: "x"}}}

	tests := []struct {
		name       string
		kind       chat.SessionKind
		entry      chat.LogEntry
		wantPrompt bool
	}{
		{"architect text with a prompt", chat.KindArchitect, chat.LogEntry{Type: "text", Content: "Sign off v2?", Prompt: gate}, true},
		{"architect text without a prompt", chat.KindArchitect, chat.LogEntry{Type: "text", Content: "Sign off v2?"}, false},
		{"architect system frame with a prompt", chat.KindArchitect, chat.LogEntry{Type: "system", Content: "Sign off v2?", Prompt: gate}, false},
		{"chat text with a prompt", chat.KindChat, chat.LogEntry{Type: "text", Content: "Sign off v2?", Prompt: gate}, false},
		{"architect prompt whose actions exceed the cap", chat.KindArchitect, chat.LogEntry{Type: "text", Content: "Sign off v2?", Prompt: huge}, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hub := chat.NewSSEHub(128)
			mgr, chatStub, arch := newManagerWithArchitectStub(t, func(c *chat.Config) { c.Hub = hub })

			in := chat.CreateInput{Kind: tt.kind, CreatedBy: "human:web"}
			stub := chatStub

			if tt.kind == chat.KindArchitect {
				in.Projects = []string{"alpha"}
				stub = arch
			} else {
				in.Project = "alpha"
			}

			stub.streamLogsFn = streamEntries(tt.entry)

			ctx := context.Background()

			sess, err := mgr.CreateSession(ctx, in)
			require.NoError(t, err)

			ch, _, err := hub.Subscribe(sess.ID, 0)
			require.NoError(t, err)
			t.Cleanup(func() { hub.Unsubscribe(sess.ID, ch) })

			_, err = mgr.OpenSession(ctx, sess.ID)
			require.NoError(t, err)

			ev := nextMessageEvent(t, ch)

			msgs, err := mgr.ListMessages(ctx, sess.ID, 0, 10)
			require.NoError(t, err)
			require.Len(t, msgs, 1)
			assert.Equal(t, ev.Content, msgs[0].Content, "a reload sees what the live wire carried")
			assert.Equal(t, ev.DataKind, msgs[0].Kind)

			if !tt.wantPrompt {
				assert.Empty(t, ev.DataKind)
				assert.Equal(t, tt.entry.Content, ev.Content, "stored as the plain message")

				return
			}

			assert.Equal(t, chat.EventKindPrompt, ev.DataKind)
			assert.Equal(t, chat.RoleAssistantText, ev.Role)

			var env promptEnvelope
			require.NoError(t, json.Unmarshal([]byte(ev.Content), &env))
			assert.Equal(t, tt.entry.Content, env.Text)
			assert.Equal(t, *tt.entry.Prompt, env.Prompt)
		})
	}
}

func TestManager_Consumer_OversizedPromptTextKeepsTheEnvelopeValid(t *testing.T) {
	gate := &protocol.LogPrompt{Actions: []protocol.LogAction{{Label: "Approve", Reply: "approve"}}}
	// Multibyte runes and characters JSON escapes, so the cut must respect both.
	text := strings.Repeat("😀<\n", 15000)
	msg := storedArchitectRow(t, chat.LogEntry{Type: "text", Content: text, Prompt: gate})

	content := msg.Content
	assert.LessOrEqual(t, len(content), 32*1024, "the row fits the message cap")

	var env promptEnvelope
	require.NoError(t, json.Unmarshal([]byte(content), &env), "the stored envelope parses")
	assert.Less(t, len(env.Text), len(text), "the text was cut")
	assert.True(t, strings.HasPrefix(text, env.Text[:1024]), "cut at its end, not replaced")
	assert.True(t, strings.HasSuffix(env.Text, "\n... [truncated]"), "the cut leaves the marker")
	// The widest rune in the text, '<', escapes to 6 bytes, so a maximal cut
	// leaves less than that unused.
	assert.Greater(t, len(content), 32*1024-6, "the cut keeps as much text as fits")
	assert.Equal(t, *gate, env.Prompt, "every action survives")
}

type markerEnvelope struct {
	Text   string             `json:"text"`
	Marker protocol.LogMarker `json:"marker"`
}

func TestManager_Consumer_MarkerRows(t *testing.T) {
	divider := &protocol.LogMarker{Kind: "stage", Stage: "solution_design", Persona: "System designer"}
	sheet := &protocol.LogMarker{Kind: "artifact", Stage: "solution_design", Persona: "System designer", Version: 2, Note: "Revised for the 3 findings"}
	longNote := &protocol.LogMarker{Kind: "artifact", Stage: "need", Persona: "Analyst", Version: 1, Note: strings.Repeat("😀<", 12000)}
	hugeStage := &protocol.LogMarker{Kind: "stage", Stage: strings.Repeat("s", 40*1024)}
	gate := &protocol.LogPrompt{ID: "gate:solution_design:v2", Actions: []protocol.LogAction{{Label: "Approve", Reply: "approve"}}}

	tests := []struct {
		name     string
		kind     chat.SessionKind
		entry    chat.LogEntry
		wantKind string
		wantRole chat.Role
	}{
		{"stage divider", chat.KindArchitect, chat.LogEntry{Type: "system", Content: "Design: System designer", Marker: divider}, chat.EventKindMarker, chat.RoleSystem},
		{"sheet reference", chat.KindArchitect, chat.LogEntry{Type: "text", Content: "Design rev 2", Marker: sheet}, chat.EventKindMarker, chat.RoleAssistantText},
		{"marker beats a prompt on the same frame", chat.KindArchitect, chat.LogEntry{Type: "text", Content: "Design rev 2", Marker: sheet, Prompt: gate}, chat.EventKindMarker, chat.RoleAssistantText},
		{"long note is cut, the marker stays", chat.KindArchitect, chat.LogEntry{Type: "text", Content: "Need rev 1", Marker: longNote}, chat.EventKindMarker, chat.RoleAssistantText},
		{"architect frame without a marker", chat.KindArchitect, chat.LogEntry{Type: "system", Content: "Design: System designer"}, "", chat.RoleSystem},
		{"chat session ignores the marker", chat.KindChat, chat.LogEntry{Type: "system", Content: "Design: System designer", Marker: divider}, "", chat.RoleSystem},
		{"marker whose stage alone overflows the row", chat.KindArchitect, chat.LogEntry{Type: "system", Content: "Design", Marker: hugeStage}, "", chat.RoleSystem},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hub := chat.NewSSEHub(128)
			mgr, chatStub, arch := newManagerWithArchitectStub(t, func(c *chat.Config) { c.Hub = hub })

			in := chat.CreateInput{Kind: tt.kind, CreatedBy: "human:web"}
			stub := chatStub

			if tt.kind == chat.KindArchitect {
				in.Projects = []string{"alpha"}
				stub = arch
			} else {
				in.Project = "alpha"
			}

			stub.streamLogsFn = streamEntries(tt.entry)

			ctx := context.Background()

			sess, err := mgr.CreateSession(ctx, in)
			require.NoError(t, err)

			ch, _, err := hub.Subscribe(sess.ID, 0)
			require.NoError(t, err)
			t.Cleanup(func() { hub.Unsubscribe(sess.ID, ch) })

			_, err = mgr.OpenSession(ctx, sess.ID)
			require.NoError(t, err)

			ev := nextMessageEvent(t, ch)
			assert.Equal(t, tt.wantKind, ev.DataKind)
			assert.Equal(t, tt.wantRole, ev.Role)

			msgs, err := mgr.ListMessages(ctx, sess.ID, 0, 10)
			require.NoError(t, err)
			require.Len(t, msgs, 1)
			assert.Equal(t, ev.Content, msgs[0].Content, "a reload sees what the live wire carried")
			assert.Equal(t, ev.DataKind, msgs[0].Kind)

			late, replay, err := hub.Subscribe(sess.ID, 0)
			require.NoError(t, err)
			t.Cleanup(func() { hub.Unsubscribe(sess.ID, late) })
			require.Len(t, replay, 1)
			assert.Equal(t, ev.DataKind, replay[0].DataKind, "a reconnect replays the same row")
			assert.Equal(t, ev.Content, replay[0].Content, "a reconnect replays the same row")

			if tt.wantKind == "" {
				assert.Equal(t, tt.entry.Content, ev.Content, "stored as the plain message")

				return
			}

			assert.LessOrEqual(t, len(ev.Content), 32*1024)

			var env markerEnvelope
			require.NoError(t, json.Unmarshal([]byte(ev.Content), &env))
			assert.Equal(t, tt.entry.Marker.Kind, env.Marker.Kind)
			assert.Equal(t, tt.entry.Marker.Stage, env.Marker.Stage)
			assert.Equal(t, tt.entry.Marker.Persona, env.Marker.Persona)
			assert.Equal(t, tt.entry.Marker.Version, env.Marker.Version)

			if len(tt.entry.Marker.Note) < 1024 {
				assert.Equal(t, tt.entry.Content, env.Text)
				assert.Equal(t, tt.entry.Marker.Note, env.Marker.Note)
			} else {
				assert.Equal(t, "\n... [truncated]", env.Text, "the fallback line is cut to its minimum before the note")
				assert.True(t, strings.HasSuffix(env.Marker.Note, "\n... [truncated]"))
				assert.True(t, strings.HasPrefix(longNote.Note, strings.TrimSuffix(env.Marker.Note, "\n... [truncated]")), "the note is cut at its end")
				assert.False(t, strings.ContainsRune(env.Marker.Note, utf8.RuneError), "the cut did not split a rune")
				assert.Greater(t, len(env.Marker.Note), 1024, "the note keeps as much as fits")
				assert.Greater(t, len(ev.Content), 32*1024-6, "the row is filled to the cap")
				assert.Equal(t, strings.Repeat("😀<", 12000), longNote.Note, "the caller's marker is not mutated")
			}
		})
	}
}

func TestManager_Consumer_OversizedMarkerContentIsCutBeforeTheMarker(t *testing.T) {
	mk := &protocol.LogMarker{Kind: "artifact", Stage: "solution_design", Persona: "System designer", Version: 3, Note: "Revised for the 2 findings"}
	// Multibyte runes and characters JSON escapes, so the cut must respect both.
	text := strings.Repeat("😀<\n", 15000)

	msg := storedArchitectRow(t, chat.LogEntry{Type: "text", Content: text, Marker: mk})

	assert.Equal(t, chat.EventKindMarker, msg.Kind, "stays a marker row")
	assert.LessOrEqual(t, len(msg.Content), 32*1024)

	var env markerEnvelope
	require.NoError(t, json.Unmarshal([]byte(msg.Content), &env), "the stored envelope parses")
	assert.Equal(t, *mk, env.Marker, "the marker is kept whole")
	assert.True(t, strings.HasSuffix(env.Text, "\n... [truncated]"))
	assert.True(t, strings.HasPrefix(text, env.Text[:1024]), "cut at its end, not replaced")
	assert.False(t, strings.ContainsRune(env.Text, utf8.RuneError), "the cut did not split a rune")
	assert.Greater(t, len(msg.Content), 32*1024-6, "the text keeps as much as fits")
}

// frameStream returns a StreamLogs func that hands each frame sent on frames
// to the consumer, one at a time.
func frameStream(frames <-chan chat.LogEntry) func(context.Context, string, func(chat.LogEntry)) error {
	return func(ctx context.Context, _ string, onEntry func(chat.LogEntry)) error {
		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case e := <-frames:
				onEntry(e)
			}
		}
	}
}

// pushFrame hands a frame to the consumer, then leaves a consumer that does
// not wait on the send time to persist it.
func pushFrame(t *testing.T, frames chan<- chat.LogEntry, e chat.LogEntry) {
	t.Helper()

	select {
	case frames <- e:
	case <-time.After(2 * time.Second):
		t.Error("the consumer never took the frame")
	}

	time.Sleep(100 * time.Millisecond)
}

func TestManager_SendUserMessage_ArchitectAnswerInsideTheSendLandsAfterTheUserRow(t *testing.T) {
	hub := chat.NewSSEHub(128)
	mgr, _, arch := newManagerWithArchitectStub(t, func(c *chat.Config) { c.Hub = hub })
	ctx := context.Background()

	frames := make(chan chat.LogEntry)
	arch.streamLogsFn = frameStream(frames)

	bp := openArchitect(t, mgr)

	ch, _, err := hub.Subscribe(bp.ID, 0)
	require.NoError(t, err)
	t.Cleanup(func() { hub.Unsubscribe(bp.ID, ch) })

	arch.sendFn = func() {
		pushFrame(t, frames, chat.LogEntry{Type: "system", Content: "Approved. Emission starts."})
	}

	_, err = mgr.SendUserMessage(ctx, bp.ID, "approve")
	require.NoError(t, err)

	first := nextMessageEvent(t, ch)
	second := nextMessageEvent(t, ch)

	assert.Equal(t, chat.RoleUser, first.Role, "the user's row is published first")
	assert.Equal(t, chat.RoleSystem, second.Role)
	assert.Less(t, first.Seq, second.Seq, "and holds the lower seq")
}

func TestManager_SendUserMessage_ArchitectReopenFramesLandBeforeTheResentMessage(t *testing.T) {
	hub := chat.NewSSEHub(128)
	mgr, _, arch := newManagerWithArchitectStub(t, func(c *chat.Config) { c.Hub = hub })
	ctx := context.Background()

	frames := make(chan chat.LogEntry)
	arch.streamLogsFn = frameStream(frames)

	bp := openArchitect(t, mgr)

	ch, _, err := hub.Subscribe(bp.ID, 0)
	require.NoError(t, err)
	t.Cleanup(func() { hub.Unsubscribe(bp.ID, ch) })

	// A second subscription, so the assertions below still see both events.
	probe, _, err := hub.Subscribe(bp.ID, 0)
	require.NoError(t, err)
	t.Cleanup(func() { hub.Unsubscribe(bp.ID, probe) })

	arch.mu.Lock()
	arch.sendErrSeq = []error{errSessionUnknown(), nil}
	arch.startFn = func() {
		select {
		case frames <- chat.LogEntry{Type: "system", Content: "Blueprint reopened."}:
		case <-time.After(2 * time.Second):
			t.Error("the consumer never took the frame")

			return
		}

		// The consumer publishes the frame while it holds the lock, so the
		// frame is published only after it has taken the lock ahead of the sender.
		deadline := time.After(2 * time.Second)

		for {
			select {
			case e := <-probe:
				if e.Kind == chat.SSEKindSessionUpdate {
					continue
				}
			case <-deadline:
				t.Error("the reopened architect's frame was never published")
			}

			return
		}
	}
	arch.mu.Unlock()

	_, err = mgr.SendUserMessage(ctx, bp.ID, "approve")
	require.NoError(t, err)

	first := nextMessageEvent(t, ch)
	second := nextMessageEvent(t, ch)

	assert.Equal(t, "Blueprint reopened.", first.Content, "the restart's frames precede the message that caused it")
	assert.Equal(t, chat.RoleUser, second.Role)
	assert.Less(t, first.Seq, second.Seq)
}

// The third unreachable send ends the session, and EndSession waits for the
// consumer, so a consumer holding a frame must not be waiting on that send.
func TestManager_SendUserMessage_ArchitectFailureEndsTheSessionWithoutDeadlock(t *testing.T) {
	mgr, _, arch := newManagerWithArchitectStub(t)
	ctx := context.Background()

	frames := make(chan chat.LogEntry)
	arch.streamLogsFn = frameStream(frames)

	bp := openArchitect(t, mgr)

	arch.sendErr = fmt.Errorf("chat: /message: %w", chat.ErrBackendUnreachable)
	// Only the ending send hands over a frame: a send may retake the lock while the
	// consumer still waits to persist the previous frame, so none would take its own.
	arch.sendFn = func() {
		if arch.sendCalls.Load() == 3 {
			pushFrame(t, frames, chat.LogEntry{Type: "system", Content: "noted"})
		}
	}

	done := make(chan struct{})

	go func() {
		defer close(done)

		for range 3 {
			_, _ = mgr.SendUserMessage(ctx, bp.ID, "hello")
		}
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("SendUserMessage deadlocked against the consumer")
	}

	sess, err := mgr.GetSession(ctx, bp.ID)
	require.NoError(t, err)
	assert.Equal(t, chat.StatusCold, sess.Status, "the third failure ended the session")
}

// A panic inside the send must not leave the transcript lock held: net/http
// recovers the handler, and a held lock would wedge the session for good.
func TestManager_SendUserMessage_ArchitectPanicInTheSendReleasesTheTranscriptLock(t *testing.T) {
	hub := chat.NewSSEHub(128)
	mgr, _, arch := newManagerWithArchitectStub(t, func(c *chat.Config) { c.Hub = hub })
	ctx := context.Background()

	frames := make(chan chat.LogEntry)
	arch.streamLogsFn = frameStream(frames)

	bp := openArchitect(t, mgr)

	ch, _, err := hub.Subscribe(bp.ID, 0)
	require.NoError(t, err)
	t.Cleanup(func() { hub.Unsubscribe(bp.ID, ch) })

	arch.sendFn = func() { panic("backend send blew up") }

	require.Panics(t, func() { _, _ = mgr.SendUserMessage(ctx, bp.ID, "approve") })

	arch.sendFn = nil

	done := make(chan struct{})

	go func() {
		defer close(done)

		select {
		case frames <- chat.LogEntry{Type: "system", Content: "after the panic"}:
		case <-time.After(2 * time.Second):
			t.Error("the consumer never took the frame")
		}

		_, err := mgr.SendUserMessage(ctx, bp.ID, "approve")
		assert.NoError(t, err)
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the session is wedged: the transcript lock was left held")
	}

	// The frame and the user row race for the transcript lock, so their order
	// is unspecified; only that both land matters.
	first, second := nextMessageEvent(t, ch), nextMessageEvent(t, ch)
	assert.ElementsMatch(t, []string{"after the panic", "approve"}, []string{first.Content, second.Content})
}

func TestManager_SendUserMessage_ChatConsumerDoesNotWaitOnTheSend(t *testing.T) {
	hub := chat.NewSSEHub(128)
	mgr, chatStub, _ := newManagerWithArchitectStub(t, func(c *chat.Config) { c.Hub = hub })
	ctx := context.Background()

	frames := make(chan chat.LogEntry)
	chatStub.streamLogsFn = frameStream(frames)

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", Project: "alpha", CreatedBy: "human:web"})
	require.NoError(t, err)

	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)

	ch, _, err := hub.Subscribe(sess.ID, 0)
	require.NoError(t, err)
	t.Cleanup(func() { hub.Unsubscribe(sess.ID, ch) })

	chatStub.sendFn = func() {
		frames <- chat.LogEntry{Type: "text", Content: "streamed during the send"}

		deadline := time.After(2 * time.Second)

		for {
			select {
			case e := <-ch:
				if e.Kind == chat.SSEKindSessionUpdate {
					continue
				}

				assert.Equal(t, chat.RoleAssistantText, e.Role, "a chat consumer persists while a send is in flight")

				return
			case <-deadline:
				t.Error("the chat consumer waited on the send")

				return
			}
		}
	}

	_, err = mgr.SendUserMessage(ctx, sess.ID, "hello")
	require.NoError(t, err)
}

func TestManager_SendUserMessage_PlainArchitectSendStoresNoKind(t *testing.T) {
	hub := chat.NewSSEHub(128)
	mgr, _, _ := newManagerWithArchitectStub(t, func(c *chat.Config) { c.Hub = hub })
	ctx := context.Background()
	bp := openArchitect(t, mgr)

	ch, _, err := hub.Subscribe(bp.ID, 0)
	require.NoError(t, err)
	t.Cleanup(func() { hub.Unsubscribe(bp.ID, ch) })

	_, err = mgr.SendUserMessage(ctx, bp.ID, "hello")
	require.NoError(t, err)

	msgs, err := mgr.ListMessages(ctx, bp.ID, 0, 10)
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	assert.Equal(t, "hello", msgs[0].Content)
	assert.Empty(t, msgs[0].Kind)

	ev := nextMessageEvent(t, ch)
	assert.Equal(t, "hello", ev.Content)
	assert.Empty(t, ev.DataKind)
}

func TestManager_SendRoundReply_ForwardsTheRoundUnchanged(t *testing.T) {
	hub := chat.NewSSEHub(128)
	mgr, _, arch := newManagerWithArchitectStub(t, func(c *chat.Config) { c.Hub = hub })
	bp := openArchitect(t, mgr)

	ch, _, err := hub.Subscribe(bp.ID, 0)
	require.NoError(t, err)
	t.Cleanup(func() { hub.Unsubscribe(bp.ID, ch) })

	reply := protocol.RoundReply{
		PromptID:  "round:1",
		Answers:   []protocol.RoundAnswer{{Number: 1, Option: 2}, {Number: 2, Text: "Loki only"}},
		Decisions: []protocol.AssumptionDecision{{ID: "A1", Accept: false}},
		Final:     true,
	}

	_, err = mgr.SendRoundReply(context.Background(), bp.ID, "Submitted all 3 answers.", reply)
	require.NoError(t, err)

	arch.mu.Lock()
	sent := append([]sendArg(nil), arch.sendArgs...)
	arch.mu.Unlock()

	require.Len(t, sent, 1)
	assert.Equal(t, "Submitted all 3 answers.", sent[0].Content)
	assert.Equal(t, &reply, sent[0].Round)

	msgs, err := mgr.ListMessages(context.Background(), bp.ID, 0, 10)
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	assert.Equal(t, chat.RoleUser, msgs[0].Role)
	assert.Equal(t, "Submitted all 3 answers.", msgs[0].Content)
	assert.Equal(t, chat.EventKindRoundReply, msgs[0].Kind)
	assert.Equal(t, "round_reply", chat.EventKindRoundReply, "the kind is a wire contract")

	ev := nextMessageEvent(t, ch)
	assert.Equal(t, chat.EventKindRoundReply, ev.DataKind)
}

func TestManager_SendRoundReply_RefusesAChatSession(t *testing.T) {
	mgr, chatStub, _ := newManagerWithArchitectStub(t)

	sess, err := mgr.CreateSession(context.Background(), chat.CreateInput{CreatedBy: "human:web"})
	require.NoError(t, err)

	_, err = mgr.SendRoundReply(context.Background(), sess.ID, "x", protocol.RoundReply{PromptID: "round:1"})
	require.ErrorIs(t, err, chat.ErrInvalidSessionInput)
	assert.Zero(t, chatStub.sendCalls.Load(), "nothing reaches a backend")
}

func TestManager_SendRoundReply_ResendsTheRoundAfterAnArchitectRestart(t *testing.T) {
	mgr, _, arch := newManagerWithArchitectStub(t)
	bp := openArchitect(t, mgr)

	arch.mu.Lock()
	arch.sendErrSeq = []error{errSessionUnknown(), nil}
	arch.mu.Unlock()

	reply := protocol.RoundReply{PromptID: "round:2", Answers: []protocol.RoundAnswer{{Number: 4, Option: 1}}}

	_, err := mgr.SendRoundReply(context.Background(), bp.ID, "Sent 1 of 2 answers; the rest later.", reply)
	require.NoError(t, err)

	arch.mu.Lock()
	defer arch.mu.Unlock()

	require.Len(t, arch.sendArgs, 2)
	assert.Equal(t, &reply, arch.sendArgs[1].Round)
	assert.Equal(t, arch.sendArgs[0].MessageID, arch.sendArgs[1].MessageID)
}

func TestManager_SendRoundChat_ForwardsAPlainMessageAndStoresARoundChatRow(t *testing.T) {
	hub := chat.NewSSEHub(128)
	mgr, _, arch := newManagerWithArchitectStub(t, func(c *chat.Config) { c.Hub = hub })
	ctx := context.Background()
	bp := openArchitect(t, mgr)

	ch, _, err := hub.Subscribe(bp.ID, 0)
	require.NoError(t, err)
	t.Cleanup(func() { hub.Unsubscribe(bp.ID, ch) })

	_, err = mgr.SendRoundChat(ctx, bp.ID, "Why not Helm?", "round:1")
	require.NoError(t, err)

	arch.mu.Lock()
	sent := append([]sendArg(nil), arch.sendArgs...)
	arch.mu.Unlock()

	require.Len(t, sent, 1)
	assert.Equal(t, "Why not Helm?", sent[0].Content)
	assert.Nil(t, sent[0].Round)

	msgs, err := mgr.ListMessages(ctx, bp.ID, 0, 10)
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	assert.Equal(t, chat.RoleUser, msgs[0].Role)
	assert.Equal(t, "Why not Helm?", msgs[0].Content)
	assert.Equal(t, chat.EventKindRoundChat, msgs[0].Kind)

	ev := nextMessageEvent(t, ch)
	assert.Equal(t, chat.RoleUser, ev.Role)
	assert.Equal(t, "Why not Helm?", ev.Content)
	assert.Equal(t, chat.EventKindRoundChat, ev.DataKind, "the live row carries its kind as the stored one does")
}

func TestManager_SendRoundChat_RefusesAChatSession(t *testing.T) {
	mgr, chatStub, _ := newManagerWithArchitectStub(t)

	sess, err := mgr.CreateSession(context.Background(), chat.CreateInput{CreatedBy: "human:web"})
	require.NoError(t, err)

	_, err = mgr.SendRoundChat(context.Background(), sess.ID, "x", "round:1")
	require.ErrorIs(t, err, chat.ErrInvalidSessionInput)
	assert.Zero(t, chatStub.sendCalls.Load(), "nothing reaches a backend")
}

func TestManager_SendMockupReply_ForwardsTheReplyAsAnOrdinaryUserRow(t *testing.T) {
	mgr, _, arch := newManagerWithArchitectStub(t)
	bp := openArchitect(t, mgr)

	reply := protocol.MockupReply{
		PromptID: "mockup:1", Revision: 2, Action: protocol.MockupChat,
		Settings: map[string]string{"layout": "cards", "group": "on"},
	}

	_, err := mgr.SendMockupReply(context.Background(), bp.ID, "Can you add tabs for different shops?", reply)
	require.NoError(t, err)

	arch.mu.Lock()
	sent := append([]sendArg(nil), arch.sendArgs...)
	arch.mu.Unlock()

	require.Len(t, sent, 1)
	assert.Equal(t, "Can you add tabs for different shops?", sent[0].Content)
	assert.Equal(t, &reply, sent[0].Mockup)
	assert.Nil(t, sent[0].Round)

	msgs, err := mgr.ListMessages(context.Background(), bp.ID, 0, 10)
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	assert.Equal(t, chat.RoleUser, msgs[0].Role)
	assert.Equal(t, "Can you add tabs for different shops?", msgs[0].Content)
	assert.Empty(t, msgs[0].Kind, "the transcript shows it as an ordinary message")
}

func TestManager_SendMockupReply_RefusesAChatSession(t *testing.T) {
	mgr, chatStub, _ := newManagerWithArchitectStub(t)

	sess, err := mgr.CreateSession(context.Background(), chat.CreateInput{CreatedBy: "human:web"})
	require.NoError(t, err)

	_, err = mgr.SendMockupReply(context.Background(), sess.ID, "x", protocol.MockupReply{PromptID: "mockup:1"})
	require.ErrorIs(t, err, chat.ErrInvalidSessionInput)
	assert.Zero(t, chatStub.sendCalls.Load(), "nothing reaches a backend")
}

func TestManager_SendMockupReply_ResendsTheReplyAfterAnArchitectRestart(t *testing.T) {
	mgr, _, arch := newManagerWithArchitectStub(t)
	bp := openArchitect(t, mgr)

	arch.mu.Lock()
	arch.sendErrSeq = []error{errSessionUnknown(), nil}
	arch.mu.Unlock()

	reply := protocol.MockupReply{
		PromptID: "mockup:1", Revision: 3, Action: protocol.MockupUse,
		Settings: map[string]string{"layout": "rows"},
	}

	_, err := mgr.SendMockupReply(context.Background(), bp.ID, "Use this design (rev 3)", reply)
	require.NoError(t, err)

	arch.mu.Lock()
	defer arch.mu.Unlock()

	require.Len(t, arch.sendArgs, 2)
	assert.Equal(t, &reply, arch.sendArgs[1].Mockup)
	assert.Equal(t, arch.sendArgs[0].MessageID, arch.sendArgs[1].MessageID)
}

func bigRound(questions, chatMessages, chatBytes int) *protocol.LogRound {
	r := &protocol.LogRound{Persona: "system_designer", Stage: "solution_design"}
	for i := 1; i <= questions; i++ {
		r.Questions = append(r.Questions, protocol.RoundQuestion{
			Number: i, Title: fmt.Sprintf("Q%d", i), Text: strings.Repeat("why <would> we 😀 ", 40),
			Options: []protocol.RoundOption{
				{Title: "A", Summary: strings.Repeat("a", 300), Pros: []string{strings.Repeat("p", 200)}, Cons: []string{strings.Repeat("c", 200)}},
				{Title: "B", Summary: strings.Repeat("b", 300)},
			},
			Recommended: 1,
		})
	}

	for i := range chatMessages {
		r.Chat = append(r.Chat, protocol.RoundChat{From: "user", Text: fmt.Sprintf("%04d %s", i, strings.Repeat("m", chatBytes))})
	}

	return r
}

func TestManager_Consumer_RoundPromptRoundTripsAboveTheRowCap(t *testing.T) {
	p := &protocol.LogPrompt{ID: "round:1", Kind: "round", Round: bigRound(60, 0, 0)}

	msg := storedArchitectRow(t, chat.LogEntry{Type: "text", Content: "60 questions from the system designer", Prompt: p})
	assert.Equal(t, chat.EventKindPrompt, msg.Kind, "stays a prompt row")
	assert.Greater(t, len(msg.Content), 32*1024, "a round may exceed the plain row cap")

	var env promptEnvelope
	require.NoError(t, json.Unmarshal([]byte(msg.Content), &env), "the JSON is never cut")
	assert.Equal(t, *p, env.Prompt)
}

func TestManager_Consumer_OversizedRoundDropsTheOldestChatFirst(t *testing.T) {
	p := &protocol.LogPrompt{ID: "round:1", Kind: "round", Round: bigRound(20, 60, 8*1024)}

	msg := storedArchitectRow(t, chat.LogEntry{Type: "text", Content: "20 questions", Prompt: p})
	assert.Equal(t, chat.EventKindPrompt, msg.Kind)
	assert.LessOrEqual(t, len(msg.Content), 256*1024)

	var env promptEnvelope
	require.NoError(t, json.Unmarshal([]byte(msg.Content), &env))
	assert.Equal(t, p.Round.Questions, env.Prompt.Round.Questions, "every question survives")

	kept := env.Prompt.Round.Chat
	require.NotEmpty(t, kept)
	assert.Less(t, len(kept), 60)
	assert.Equal(t, p.Round.Chat[len(p.Round.Chat)-len(kept):], kept, "the newest messages are the ones kept")
}

func TestManager_Consumer_RoundWhoseQuestionsAloneOverflowIsStoredAsItsText(t *testing.T) {
	p := &protocol.LogPrompt{ID: "round:1", Kind: "round", Round: bigRound(200, 4, 64)}

	bare := *p.Round
	bare.Chat = nil

	questions, err := json.Marshal(bare)
	require.NoError(t, err)
	require.Greater(t, len(questions), 256*1024, "the questions alone overflow the round row cap")

	const text = "200 questions from the system designer"

	msg := storedArchitectRow(t, chat.LogEntry{Type: "text", Content: text, Prompt: p})
	assert.Empty(t, msg.Kind, "not a prompt row")
	assert.Equal(t, chat.RoleAssistantText, msg.Role)
	assert.Equal(t, text, msg.Content, "the frame's text is kept")
}

func TestManager_SetCostCap_SendsTheCommandAndUpdatesTheRow(t *testing.T) {
	ctx := context.Background()

	for _, tc := range []struct {
		name    string
		capUSD  float64
		content string
		stored  float64
	}{
		{"whole dollars", 4, "cap 4", 4},
		{"half dollar", 4.5, "cap 4.5", 4.5},
		{"cents", 4.25, "cap 4.25", 4.25},
		{"rounds to cents", 4.254, "cap 4.25", 4.25},
		{"rounds up to a whole", 3.999, "cap 4", 4},
		{"zero removes the cap", 0, "cap off", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mgr, _, arch := newManagerWithArchitectStub(t)
			bp := openArchitect(t, mgr)

			sess, err := mgr.SetCostCap(ctx, bp.ID, tc.capUSD)
			require.NoError(t, err)
			assert.InDelta(t, tc.stored, sess.CostCapUSD, 1e-9)

			arch.mu.Lock()
			sent := append([]sendArg(nil), arch.sendArgs...)
			arch.mu.Unlock()

			require.Len(t, sent, 1)
			assert.Equal(t, tc.content, sent[0].Content)

			got, err := mgr.GetSession(ctx, bp.ID)
			require.NoError(t, err)
			assert.InDelta(t, tc.stored, got.CostCapUSD, 1e-9)

			msgs, err := mgr.ListMessages(ctx, bp.ID, 0, 10)
			require.NoError(t, err)
			require.Len(t, msgs, 1)
			assert.Equal(t, chat.EventKindCommand, msgs[0].Kind)
			assert.Equal(t, "command", chat.EventKindCommand, "the kind is a wire contract")
			assert.Equal(t, tc.content, msgs[0].Content)
		})
	}
}

func TestManager_SetCostCap_AcceptsTheCeiling(t *testing.T) {
	mgr, _, _ := newManagerWithArchitectStub(t)
	bp := openArchitect(t, mgr)

	sess, err := mgr.SetCostCap(context.Background(), bp.ID, chat.MaxCostCapUSD)
	require.NoError(t, err)
	assert.InDelta(t, float64(chat.MaxCostCapUSD), sess.CostCapUSD, 1e-9)
}

func TestManager_SetCostCap_DoesNotArmTheWorkingIndicator(t *testing.T) {
	mgr, _, arch := newManagerWithArchitectStub(t)
	ctx := context.Background()
	bp := openArchitect(t, mgr)

	sess, err := mgr.SetCostCap(ctx, bp.ID, 4)
	require.NoError(t, err)
	assert.False(t, sess.AssistantWorking)

	arch.mu.Lock()
	arch.sendErr = fmt.Errorf("chat: /message: %w", chat.ErrBackendUnreachable)
	arch.mu.Unlock()

	_, err = mgr.SetCostCap(ctx, bp.ID, 5)
	require.Error(t, err)

	got, err := mgr.GetSession(ctx, bp.ID)
	require.NoError(t, err)
	assert.False(t, got.AssistantWorking)
}

func TestManager_SetCostCap_FailedSendLeavesTheCapUnchanged(t *testing.T) {
	mgr, _, arch := newManagerWithArchitectStub(t)
	ctx := context.Background()

	bp, err := mgr.CreateSession(ctx, chat.CreateInput{
		Kind: chat.KindArchitect, Projects: []string{"alpha"}, CostCapUSD: 2, CreatedBy: "human:web",
	})
	require.NoError(t, err)
	_, err = mgr.OpenSession(ctx, bp.ID)
	require.NoError(t, err)

	arch.mu.Lock()
	arch.sendErr = fmt.Errorf("chat: /message: %w", chat.ErrBackendUnreachable)
	arch.mu.Unlock()

	_, err = mgr.SetCostCap(ctx, bp.ID, 4)
	require.Error(t, err)

	got, err := mgr.GetSession(ctx, bp.ID)
	require.NoError(t, err)
	assert.InDelta(t, 2.0, got.CostCapUSD, 1e-9)

	msgs, err := mgr.ListMessages(ctx, bp.ID, 0, 10)
	require.NoError(t, err)
	assert.Empty(t, msgs)
}

func TestManager_SetCostCap_ColdSessionOpensAndApplies(t *testing.T) {
	mgr, _, arch := newManagerWithArchitectStub(t)
	ctx := context.Background()
	bp := openArchitect(t, mgr)

	require.NoError(t, mgr.EndSession(ctx, bp.ID))

	startsBefore := arch.startCalls.Load()

	_, err := mgr.SetCostCap(ctx, bp.ID, 6)
	require.NoError(t, err)
	assert.Greater(t, arch.startCalls.Load(), startsBefore, "the send cold-opens the session")

	got, err := mgr.GetSession(ctx, bp.ID)
	require.NoError(t, err)
	assert.InDelta(t, 6.0, got.CostCapUSD, 1e-9)
}

func TestManager_SetCostCap_Refusals(t *testing.T) {
	mgr, chatStub, arch := newManagerWithArchitectStub(t)
	ctx := context.Background()
	bp := openArchitect(t, mgr)

	chatSess, err := mgr.CreateSession(ctx, chat.CreateInput{CreatedBy: "human:web"})
	require.NoError(t, err)

	_, err = mgr.SetCostCap(ctx, chatSess.ID, 4)
	require.ErrorIs(t, err, chat.ErrInvalidSessionInput)
	assert.Zero(t, chatStub.sendCalls.Load())

	for name, v := range map[string]float64{
		"negative":       -1,
		"rounds to zero": 0.004,
		"above ceiling":  1_000_000.01,
		"huge":           1e307,
		"infinite":       math.Inf(1),
		"not a number":   math.NaN(),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := mgr.SetCostCap(ctx, bp.ID, v)
			require.ErrorIs(t, err, chat.ErrInvalidSessionInput)
		})
	}

	_, err = mgr.SetCostCap(ctx, "no-such-session", 4)
	require.ErrorIs(t, err, chat.ErrSessionNotFound)

	arch.mu.Lock()
	defer arch.mu.Unlock()

	assert.Empty(t, arch.sendArgs)
}

func TestManager_SetMode_SendsTheCommandAndUpdatesTheRow(t *testing.T) {
	ctx := context.Background()

	for _, mode := range []string{
		protocol.ArchitectModeAuto, protocol.ArchitectModeAutoEmit, protocol.ArchitectModeYolo, protocol.ArchitectModeDefault,
	} {
		t.Run(mode, func(t *testing.T) {
			mgr, _, arch := newManagerWithArchitectStub(t)
			bp := openArchitect(t, mgr)

			sess, err := mgr.SetMode(ctx, bp.ID, mode)
			require.NoError(t, err)
			assert.Equal(t, mode, sess.Mode)
			assert.False(t, sess.AssistantWorking, "a command starts no turn")

			arch.mu.Lock()
			sent := append([]sendArg(nil), arch.sendArgs...)
			arch.mu.Unlock()

			require.Len(t, sent, 1)
			assert.Equal(t, "mode "+mode, sent[0].Content, "the command is a wire contract")

			got, err := mgr.GetSession(ctx, bp.ID)
			require.NoError(t, err)
			assert.Equal(t, mode, got.Mode)

			msgs, err := mgr.ListMessages(ctx, bp.ID, 0, 10)
			require.NoError(t, err)
			require.Len(t, msgs, 1)
			assert.Equal(t, chat.EventKindCommand, msgs[0].Kind)
			assert.Equal(t, "mode "+mode, msgs[0].Content)
		})
	}
}

func TestManager_SetMode_EveryLaterStartCarriesTheSwitchedMode(t *testing.T) {
	mgr, _, arch := newManagerWithArchitectStub(t)
	ctx := context.Background()
	bp := openArchitect(t, mgr)

	startMode := func() string {
		t.Helper()
		arch.mu.Lock()
		defer arch.mu.Unlock()

		require.NotNil(t, arch.lastOpts.Architect)

		return arch.lastOpts.Architect.Mode
	}

	require.Equal(t, protocol.ArchitectModeDefault, startMode())

	_, err := mgr.SetMode(ctx, bp.ID, protocol.ArchitectModeAuto)
	require.NoError(t, err)

	// A cold open, as after a CM restart, starts from the session row.
	require.NoError(t, mgr.EndSession(ctx, bp.ID))
	_, err = mgr.OpenSession(ctx, bp.ID)
	require.NoError(t, err)
	require.Equal(t, int64(2), arch.startCalls.Load())
	assert.Equal(t, protocol.ArchitectModeAuto, startMode(), "a reopen never reverts the switch")

	// An architect that lost the session gets the start re-sent before the message.
	arch.mu.Lock()
	seq := make([]error, arch.sendCalls.Load()+1)
	seq[len(seq)-1] = errSessionUnknown()
	arch.sendErrSeq = seq
	arch.mu.Unlock()

	_, err = mgr.SendUserMessage(ctx, bp.ID, "approve")
	require.NoError(t, err)
	require.Equal(t, int64(3), arch.startCalls.Load())
	assert.Equal(t, protocol.ArchitectModeAuto, startMode(), "the re-sent start carries the switch")
}

func TestManager_SetMode_ColdSessionOpensAndApplies(t *testing.T) {
	mgr, _, arch := newManagerWithArchitectStub(t)
	ctx := context.Background()
	bp := openArchitect(t, mgr)

	require.NoError(t, mgr.EndSession(ctx, bp.ID))

	startsBefore := arch.startCalls.Load()

	_, err := mgr.SetMode(ctx, bp.ID, protocol.ArchitectModeYolo)
	require.NoError(t, err)
	assert.Greater(t, arch.startCalls.Load(), startsBefore, "the send cold-opens the session")

	got, err := mgr.GetSession(ctx, bp.ID)
	require.NoError(t, err)
	assert.Equal(t, protocol.ArchitectModeYolo, got.Mode)
}

func TestManager_SetMode_FailedSendLeavesTheModeUnchanged(t *testing.T) {
	mgr, _, arch := newManagerWithArchitectStub(t)
	ctx := context.Background()
	bp := openArchitect(t, mgr)

	arch.mu.Lock()
	arch.sendErr = fmt.Errorf("chat: /message: %w", chat.ErrBackendUnreachable)
	arch.mu.Unlock()

	_, err := mgr.SetMode(ctx, bp.ID, protocol.ArchitectModeAuto)
	require.Error(t, err)

	got, err := mgr.GetSession(ctx, bp.ID)
	require.NoError(t, err)
	assert.Equal(t, protocol.ArchitectModeDefault, got.Mode)
	assert.False(t, got.AssistantWorking)

	msgs, err := mgr.ListMessages(ctx, bp.ID, 0, 10)
	require.NoError(t, err)
	assert.Empty(t, msgs)
}

func TestManager_SetMode_Refusals(t *testing.T) {
	mgr, chatStub, arch := newManagerWithArchitectStub(t)
	ctx := context.Background()
	bp := openArchitect(t, mgr)

	chatSess, err := mgr.CreateSession(ctx, chat.CreateInput{CreatedBy: "human:web"})
	require.NoError(t, err)

	_, err = mgr.SetMode(ctx, chatSess.ID, protocol.ArchitectModeAuto)
	require.ErrorIs(t, err, chat.ErrInvalidSessionInput)
	assert.Zero(t, chatStub.sendCalls.Load())

	got, err := mgr.GetSession(ctx, chatSess.ID)
	require.NoError(t, err)
	assert.Empty(t, got.Mode, "a chat session keeps no mode")

	for _, m := range []string{"", "AUTO", "turbo", "auto emit", "mode auto"} {
		t.Run(m, func(t *testing.T) {
			_, err := mgr.SetMode(ctx, bp.ID, m)
			require.ErrorIs(t, err, chat.ErrInvalidSessionInput)
		})
	}

	_, err = mgr.SetMode(ctx, "no-such-session", protocol.ArchitectModeAuto)
	require.ErrorIs(t, err, chat.ErrSessionNotFound)

	arch.mu.Lock()
	defer arch.mu.Unlock()

	assert.Empty(t, arch.sendArgs)
}

func TestManager_CommandRowDoesNotTitleAnUntitledSession(t *testing.T) {
	mgr, _, _ := newManagerWithArchitectStub(t)
	ctx := context.Background()
	bp := openArchitect(t, mgr)

	_, err := mgr.SetCostCap(ctx, bp.ID, 4)
	require.NoError(t, err)

	got, err := mgr.GetSession(ctx, bp.ID)
	require.NoError(t, err)
	require.Empty(t, got.Title)

	_, err = mgr.SendUserMessage(ctx, bp.ID, "build me a thing")
	require.NoError(t, err)

	got, err = mgr.GetSession(ctx, bp.ID)
	require.NoError(t, err)
	assert.Equal(t, "build me a thing", got.Title, "the first real message still titles the session")
}

func TestManager_ArchitectStartCarriesContextWindow(t *testing.T) {
	catalog := func(_ context.Context, model string) int {
		return map[string]int{"arch/default": 200000, "arch/pinned": 1000000}[model]
	}

	tests := []struct {
		name   string
		model  string
		lookup func(context.Context, string) int
		want   int
	}{
		{name: "the default model's window", lookup: catalog, want: 200000},
		{name: "the session's own model", model: "arch/pinned", lookup: catalog, want: 1000000},
		{name: "0 for a model the catalog does not list", model: "vendor/unlisted", lookup: catalog, want: 0},
		{name: "0 without a catalog", want: 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mgr, _, arch := newManagerWithArchitectStub(t, func(c *chat.Config) { c.ArchitectContextWindow = tt.lookup })
			ctx := context.Background()

			window := func() int {
				t.Helper()
				arch.mu.Lock()
				defer arch.mu.Unlock()

				require.NotNil(t, arch.lastOpts.Architect)

				return arch.lastOpts.Architect.ContextWindow
			}

			bp, err := mgr.CreateSession(ctx, chat.CreateInput{
				Kind: chat.KindArchitect, Projects: []string{"alpha"}, CreatedBy: "human:web", Model: tt.model,
			})
			require.NoError(t, err)
			_, err = mgr.OpenSession(ctx, bp.ID)
			require.NoError(t, err)
			assert.Equal(t, tt.want, window())

			require.NoError(t, mgr.EndSession(ctx, bp.ID))
			_, err = mgr.OpenSession(ctx, bp.ID)
			require.NoError(t, err)
			require.Equal(t, int64(2), arch.startCalls.Load())
			assert.Equal(t, tt.want, window(), "a cold open of the existing blueprint sends it again")
		})
	}
}

func sentContents(b *stubBackend) []string {
	b.mu.Lock()
	defer b.mu.Unlock()

	out := []string{}
	for _, a := range b.sendArgs {
		out = append(out, a.Content)
	}

	return out
}

func userRowContents(t *testing.T, mgr *chat.Manager, id string) []string {
	t.Helper()

	msgs, err := mgr.ListMessages(context.Background(), id, 0, 100)
	require.NoError(t, err)

	out := []string{}

	for _, m := range msgs {
		if m.Role == chat.RoleUser {
			out = append(out, m.Content)
		}
	}

	return out
}

func TestSendMessage_BlueprintLimitCountsBytes(t *testing.T) {
	mgr, _, arch := newManagerWithArchitectStub(t)
	ctx := context.Background()
	bp, err := mgr.CreateSession(ctx, chat.CreateInput{Kind: chat.KindArchitect, Projects: []string{"alpha"}, CreatedBy: "x"})
	require.NoError(t, err)

	fits := strings.Repeat("€", 21845) // 65535 bytes
	_, err = mgr.SendUserMessage(ctx, bp.ID, fits)
	require.NoError(t, err)

	_, err = mgr.SendUserMessage(ctx, bp.ID, fits+"€") // 65538 bytes
	require.ErrorIs(t, err, chat.ErrMessageTooLarge)

	assert.Equal(t, []string{fits}, sentContents(arch))
	assert.Equal(t, []string{fits}, userRowContents(t, mgr, bp.ID))
}

func TestSendMessage_ChatKeeps8192(t *testing.T) {
	mgr, chatStub, _ := newManagerWithArchitectStub(t)
	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx, chat.CreateInput{CreatedBy: "x"})
	require.NoError(t, err)

	fits := strings.Repeat("a", chat.MaxChatMessageBytes)
	_, err = mgr.SendUserMessage(ctx, sess.ID, fits)
	require.NoError(t, err)

	_, err = mgr.SendUserMessage(ctx, sess.ID, fits+"a")
	require.ErrorIs(t, err, chat.ErrMessageTooLarge)

	assert.Equal(t, []string{fits}, sentContents(chatStub))
}

// viewCalls records the session ids a stub ArchitectView was asked for.
type viewCalls struct {
	mu  sync.Mutex
	ids []string
}

func (c *viewCalls) add(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.ids = append(c.ids, id)
}

func (c *viewCalls) seen() []string {
	c.mu.Lock()
	defer c.mu.Unlock()

	return append([]string(nil), c.ids...)
}

// viewSpy wraps the store: it counts spend writes, including any a cancelled
// ctx would fail, signals each waiting clear once written, and counts the
// manager's WaitingChanged calls.
type viewSpy struct {
	chat.Store

	writes   atomic.Int64
	clears   chan struct{}
	notified atomic.Int64
}

func (s *viewSpy) UpdateSessionSpend(ctx context.Context, sessionID string, spentUSD float64) error {
	s.writes.Add(1)

	return s.Store.UpdateSessionSpend(ctx, sessionID, spentUSD)
}

func (s *viewSpy) UpdateSessionWaiting(ctx context.Context, sessionID, kind string, at time.Time) (bool, error) {
	changed, err := s.Store.UpdateSessionWaiting(ctx, sessionID, kind, at)

	if kind == "" {
		select {
		case s.clears <- struct{}{}:
		default:
		}
	}

	return changed, err
}

// newViewManager builds a manager whose chat and architect backends both
// replay entries, with view as its ArchitectView.
func newViewManager(t *testing.T, entries []chat.LogEntry,
	view func(ctx context.Context, sessionID string) (chat.BlueprintStatus, error),
) (*chat.Manager, *viewSpy) {
	t.Helper()

	store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	spy := &viewSpy{Store: store, clears: make(chan struct{}, 1)}
	streaming := &usageStreamingBackend{entries: entries}

	mgr := newManager(t, chat.Config{
		Store:            spy,
		Backend:          streaming,
		ArchitectBackend: streaming,
		ArchitectView:    view,
		WaitingChanged:   func() { spy.notified.Add(1) },
		Clock:            clock.Real(),
		IdleTTL:          time.Hour,
		ResolveProjectExec: func(context.Context, string) (chat.ProjectExecInfo, error) {
			return chat.ProjectExecInfo{}, nil
		},
	})

	return mgr, spy
}

func createKind(t *testing.T, mgr *chat.Manager, kind chat.SessionKind) chat.Session {
	t.Helper()

	in := chat.CreateInput{Kind: kind, Title: "t", CreatedBy: "x"}
	if kind == chat.KindArchitect {
		in.Projects = []string{"alpha"}
	}

	sess, err := mgr.CreateSession(t.Context(), in)
	require.NoError(t, err)

	return sess
}

func spentUSD(t *testing.T, mgr *chat.Manager, sessionID string) *float64 {
	t.Helper()

	sess, err := mgr.GetSession(context.Background(), sessionID)
	require.NoError(t, err)

	return sess.SpentUSD
}

// waitingKind reads the stored wait without failing the test, so a
// require.Eventually or require.Never condition can call it.
func waitingKind(mgr *chat.Manager, sessionID string) string {
	sess, err := mgr.GetSession(context.Background(), sessionID)
	if err != nil {
		return "error: " + err.Error()
	}

	return sess.WaitingKind
}

// seedWait stores a wait directly, past the spy, so it is never counted.
func seedWait(t *testing.T, spy *viewSpy, sessionID, kind string) {
	t.Helper()

	changed, err := spy.Store.UpdateSessionWaiting(context.Background(), sessionID, kind, time.Now())
	require.NoError(t, err)
	require.True(t, changed)
}

func TestManager_IdleFrameRecordsBlueprintSpend(t *testing.T) {
	var calls viewCalls

	mgr, _ := newViewManager(t, []chat.LogEntry{{Type: "status", Content: "idle"}},
		func(_ context.Context, id string) (chat.BlueprintStatus, error) {
			calls.add(id)

			return chat.BlueprintStatus{SpentUSD: new(3.25)}, nil
		})
	bp := createKind(t, mgr, chat.KindArchitect)

	_, err := mgr.OpenSession(context.Background(), bp.ID)
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		got, err := mgr.GetSession(context.Background(), bp.ID)

		return err == nil && got.SpentUSD != nil && *got.SpentUSD == 3.25
	}, 2*time.Second, 10*time.Millisecond)
	assert.Equal(t, []string{bp.ID}, calls.seen())
}

func TestManager_IdleFrameSpendFetch_Rows(t *testing.T) {
	entries := []chat.LogEntry{
		{Type: "status", Content: "idle"},
		{Type: "text", Content: "after idle"},
	}

	tests := []struct {
		name      string
		kind      chat.SessionKind
		status    chat.BlueprintStatus
		err       error
		wantCalls int
	}{
		{"chat session idle frame never fetches", chat.KindChat, chat.BlueprintStatus{SpentUSD: new(9.0), Waiting: "question"}, nil, 0},
		{"fetch error leaves the spend unrecorded", chat.KindArchitect, chat.BlueprintStatus{SpentUSD: new(7.0), Waiting: "question"}, errors.New("architect down"), 1},
		{"no spend in the view", chat.KindArchitect, chat.BlueprintStatus{}, nil, 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls viewCalls

			release := make(chan struct{})

			mgr, spy := newViewManager(t, entries, func(ctx context.Context, id string) (chat.BlueprintStatus, error) {
				calls.add(id)

				select {
				case <-release:
				case <-ctx.Done():
				}

				return tt.status, tt.err
			})
			sess := createKind(t, mgr, tt.kind)

			_, err := mgr.OpenSession(context.Background(), sess.ID)
			require.NoError(t, err)

			// The frame after the idle one lands while the fetch is held: the consumer never waits on it.
			require.Eventually(t, func() bool {
				msgs, err := mgr.ListMessages(context.Background(), sess.ID, 0, 100)

				return err == nil && len(msgs) > 0 && msgs[len(msgs)-1].Content == "after idle"
			}, 2*time.Second, 10*time.Millisecond)

			require.Eventually(t, func() bool { return len(calls.seen()) == tt.wantCalls }, 2*time.Second, 10*time.Millisecond)
			close(release)

			// Close waits out every fetch, so nothing can land after the checks below.
			require.NoError(t, mgr.Close(context.Background()))

			assert.Len(t, calls.seen(), tt.wantCalls)
			assert.Zero(t, spy.writes.Load())
			assert.Nil(t, spentUSD(t, mgr, sess.ID))
			assert.Empty(t, waitingKind(mgr, sess.ID))
		})
	}
}

func TestManager_IdleFrameRecordsBlueprintWait(t *testing.T) {
	mgr, spy := newViewManager(t, []chat.LogEntry{{Type: "status", Content: "idle"}},
		func(context.Context, string) (chat.BlueprintStatus, error) {
			return chat.BlueprintStatus{Waiting: "gate"}, nil
		})
	bp := createKind(t, mgr, chat.KindArchitect)

	_, err := mgr.OpenSession(context.Background(), bp.ID)
	require.NoError(t, err)

	require.Eventually(t, func() bool { return waitingKind(mgr, bp.ID) == "gate" }, 2*time.Second, 10*time.Millisecond)
	require.NoError(t, mgr.Close(context.Background()))

	got, err := mgr.GetSession(context.Background(), bp.ID)
	require.NoError(t, err)
	assert.NotNil(t, got.WaitingSince)
	assert.Equal(t, int64(1), spy.notified.Load())
}

func TestManager_WorkingFrameClearsWait(t *testing.T) {
	mgr, spy := newViewManager(t, []chat.LogEntry{{Type: "status", Content: "working"}},
		func(context.Context, string) (chat.BlueprintStatus, error) {
			return chat.BlueprintStatus{Waiting: "question"}, nil
		})
	bp := createKind(t, mgr, chat.KindArchitect)
	seedWait(t, spy, bp.ID, "question")

	_, err := mgr.OpenSession(context.Background(), bp.ID)
	require.NoError(t, err)

	require.Eventually(t, func() bool { return waitingKind(mgr, bp.ID) == "" }, 2*time.Second, 10*time.Millisecond)
	require.NoError(t, mgr.Close(context.Background()))

	got, err := mgr.GetSession(context.Background(), bp.ID)
	require.NoError(t, err)
	assert.Nil(t, got.WaitingSince)
	assert.Equal(t, int64(1), spy.notified.Load())
}

func TestManager_StaleViewReadDoesNotResurrectWait(t *testing.T) {
	answered := make(chan struct{})

	var (
		mgr *chat.Manager
		spy *viewSpy
	)

	// The idle frame's read answers "waiting" only after the working frame
	// that follows it has cleared the wait: the answer is stale on arrival.
	mgr, spy = newViewManager(t, []chat.LogEntry{
		{Type: "status", Content: "idle"},
		{Type: "status", Content: "working"},
	}, func(ctx context.Context, _ string) (chat.BlueprintStatus, error) {
		select {
		case <-spy.clears:
		case <-ctx.Done():
			return chat.BlueprintStatus{}, ctx.Err()
		}

		defer close(answered)

		return chat.BlueprintStatus{Waiting: "question"}, nil
	})
	bp := createKind(t, mgr, chat.KindArchitect)

	_, err := mgr.OpenSession(context.Background(), bp.ID)
	require.NoError(t, err)

	select {
	case <-answered:
	case <-time.After(2 * time.Second):
		t.Fatal("the idle frame's view read never answered")
	}

	require.Never(t, func() bool { return waitingKind(mgr, bp.ID) != "" }, 200*time.Millisecond, 10*time.Millisecond)
	require.NoError(t, mgr.Close(context.Background()))
	assert.Empty(t, waitingKind(mgr, bp.ID))
	assert.Zero(t, spy.notified.Load())
}

func TestManager_EndAndDeleteClearWait(t *testing.T) {
	tests := []struct {
		name         string
		open         bool
		waiting      bool
		del          bool
		wantNotified int64
	}{
		{"end clears the wait", true, true, false, 1},
		{"delete of an open waiting blueprint", true, true, true, 1},
		{"delete of a cold waiting blueprint", false, true, true, 1},
		{"delete of a blueprint with no wait", true, false, true, 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mgr, spy := newViewManager(t, nil, nil)
			bp := createKind(t, mgr, chat.KindArchitect)

			if tt.open {
				_, err := mgr.OpenSession(context.Background(), bp.ID)
				require.NoError(t, err)
			}

			if tt.waiting {
				seedWait(t, spy, bp.ID, "question")
			}

			if tt.del {
				require.NoError(t, mgr.DeleteSession(context.Background(), bp.ID))
			} else {
				require.NoError(t, mgr.EndSession(context.Background(), bp.ID))
			}

			require.NoError(t, mgr.Close(context.Background()))
			assert.Equal(t, tt.wantNotified, spy.notified.Load())

			got, err := mgr.GetSession(context.Background(), bp.ID)
			if tt.del {
				assert.ErrorIs(t, err, chat.ErrSessionNotFound)

				return
			}

			require.NoError(t, err)
			assert.Empty(t, got.WaitingKind)
			assert.Nil(t, got.WaitingSince)
		})
	}
}

func TestManager_BackfillClearsAnEndedWait(t *testing.T) {
	var calls viewCalls

	views := map[string]chat.BlueprintStatus{}

	mgr, spy := newViewManager(t, nil, func(_ context.Context, id string) (chat.BlueprintStatus, error) {
		calls.add(id)

		return views[id], nil
	})

	ended := createKind(t, mgr, chat.KindArchitect)
	fresh := createKind(t, mgr, chat.KindArchitect)
	settled := createKind(t, mgr, chat.KindArchitect)

	for _, id := range []string{ended.ID, fresh.ID, settled.ID} {
		_, err := mgr.OpenSession(context.Background(), id)
		require.NoError(t, err)
	}

	require.NoError(t, mgr.RecordBlueprintSpend(context.Background(), ended.ID, 2.0))
	seedWait(t, spy, ended.ID, "question")
	require.NoError(t, mgr.RecordBlueprintSpend(context.Background(), settled.ID, 3.0))

	views[ended.ID] = chat.BlueprintStatus{SpentUSD: new(2.5)}
	views[fresh.ID] = chat.BlueprintStatus{SpentUSD: new(1.0), Waiting: "gate"}

	mgr.BackfillBlueprintViews(context.Background())

	assert.Empty(t, waitingKind(mgr, ended.ID), "a wait that ended while CM was down clears")
	assert.Equal(t, "gate", waitingKind(mgr, fresh.ID), "the startup read records a wait")
	assert.Empty(t, waitingKind(mgr, settled.ID))
	assert.ElementsMatch(t, []string{ended.ID, fresh.ID}, calls.seen(), "a blueprint with a spend and no wait is never re-read")
	assert.Equal(t, int64(2), spy.notified.Load())
}

// A cold blueprint was ended or never opened, and a wait clears when the
// session ends: the backfill records its spend but never a wait.
func TestManager_BackfillNeverRecordsAWaitOnAnEndedBlueprint(t *testing.T) {
	waiting := chat.BlueprintStatus{SpentUSD: new(1.5), Waiting: "gate"}

	mgr, spy := newViewManager(t, nil, func(context.Context, string) (chat.BlueprintStatus, error) {
		return waiting, nil
	})

	unspent := createKind(t, mgr, chat.KindArchitect)
	stored := createKind(t, mgr, chat.KindArchitect)

	require.NoError(t, mgr.RecordBlueprintSpend(context.Background(), stored.ID, 1.0))
	seedWait(t, spy, stored.ID, "question")

	mgr.BackfillBlueprintViews(context.Background())

	require.NotNil(t, spentUSD(t, mgr, unspent.ID))
	assert.InDelta(t, 1.5, *spentUSD(t, mgr, unspent.ID), 1e-9)
	assert.Empty(t, waitingKind(mgr, unspent.ID))
	assert.Empty(t, waitingKind(mgr, stored.ID), "a stored wait on a cold row clears")
	assert.Equal(t, int64(1), spy.notified.Load())
}

// Six candidates fill the four read slots: the fifth waits for a slot and the
// loop reaches the sixth only once one frees. An End or an Open of either
// meanwhile must win over the pass's stale snapshot.
func TestManager_BackfillLosesToAnEndOrOpenWhileWaitingForASlot(t *testing.T) {
	const blueprints = 6

	// startBackfill starts the pass and, once four reads are held, returns the
	// blueprints not yet read plus a func that waits the pass out.
	startBackfill := func(t *testing.T, mgr *chat.Manager, calls *viewCalls, inFlight *atomic.Int64, ids []string) ([]string, func()) {
		t.Helper()

		done := make(chan struct{})

		go func() {
			defer close(done)

			mgr.BackfillBlueprintViews(context.Background())
		}()

		require.Eventually(t, func() bool { return inFlight.Load() == 4 }, 2*time.Second, 5*time.Millisecond)

		var unread []string

		for _, id := range ids {
			if !slices.Contains(calls.seen(), id) {
				unread = append(unread, id)
			}
		}

		require.Len(t, unread, 2)

		return unread, func() {
			t.Helper()

			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("backfill did not return")
			}
		}
	}

	t.Run("an end leaves no wait on the cold row", func(t *testing.T) {
		var (
			calls    viewCalls
			inFlight atomic.Int64
		)

		release := make(chan struct{})

		mgr, _ := newViewManager(t, nil, func(ctx context.Context, id string) (chat.BlueprintStatus, error) {
			calls.add(id)

			inFlight.Add(1)
			defer inFlight.Add(-1)

			select {
			case <-release:
			case <-ctx.Done():
			}

			return chat.BlueprintStatus{SpentUSD: new(1.0), Waiting: "gate"}, nil
		})

		ids := make([]string, 0, blueprints)

		for range blueprints {
			bp := createKind(t, mgr, chat.KindArchitect)
			_, err := mgr.OpenSession(context.Background(), bp.ID)
			require.NoError(t, err)

			ids = append(ids, bp.ID)
		}

		targets, wait := startBackfill(t, mgr, &calls, &inFlight, ids)
		for _, id := range targets {
			require.NoError(t, mgr.EndSession(context.Background(), id))
		}

		close(release)
		wait()

		for _, id := range targets {
			assert.Empty(t, waitingKind(mgr, id), id)
		}

		assert.ElementsMatch(t, ids, calls.seen(), "every candidate was still read")
	})

	t.Run("an open keeps the live wait", func(t *testing.T) {
		var (
			calls    viewCalls
			inFlight atomic.Int64
			n        atomic.Int64
		)

		release := make(chan struct{})

		// The first four reads are the backfill's held ones; any later read
		// (an opened blueprint's idle frame, then its backfill read) answers at once.
		mgr, _ := newViewManager(t, []chat.LogEntry{{Type: "status", Content: "idle"}},
			func(ctx context.Context, id string) (chat.BlueprintStatus, error) {
				calls.add(id)

				if n.Add(1) <= 4 {
					inFlight.Add(1)
					defer inFlight.Add(-1)

					select {
					case <-release:
					case <-ctx.Done():
					}
				}

				return chat.BlueprintStatus{SpentUSD: new(1.0), Waiting: "gate"}, nil
			})

		ids := make([]string, 0, blueprints)
		for range blueprints {
			ids = append(ids, createKind(t, mgr, chat.KindArchitect).ID)
		}

		targets, wait := startBackfill(t, mgr, &calls, &inFlight, ids)
		for _, id := range targets {
			_, err := mgr.OpenSession(context.Background(), id)
			require.NoError(t, err)
			require.Eventually(t, func() bool { return waitingKind(mgr, id) == "gate" }, 2*time.Second, 5*time.Millisecond)
		}

		close(release)
		wait()

		for _, id := range targets {
			assert.Equal(t, "gate", waitingKind(mgr, id), id)
		}

		assert.Len(t, calls.seen(), blueprints+len(targets), "each opened blueprint was read by its idle frame and by the backfill")
	})
}

func TestManager_BackfillBlueprintViews(t *testing.T) {
	type result struct {
		status chat.BlueprintStatus
		err    error
	}

	t.Run("records each blueprint without a spend", func(t *testing.T) {
		var calls viewCalls

		results := map[string]result{}

		mgr, _ := newViewManager(t, nil, func(_ context.Context, id string) (chat.BlueprintStatus, error) {
			calls.add(id)

			r, found := results[id]
			if !found {
				return chat.BlueprintStatus{SpentUSD: new(99.0)}, nil
			}

			return r.status, r.err
		})

		a := createKind(t, mgr, chat.KindArchitect)
		b := createKind(t, mgr, chat.KindArchitect)
		c := createKind(t, mgr, chat.KindArchitect)
		d := createKind(t, mgr, chat.KindChat)

		results[a.ID] = result{status: chat.BlueprintStatus{SpentUSD: new(1.5)}}
		results[b.ID] = result{status: chat.BlueprintStatus{SpentUSD: new(7.0)}, err: errors.New("architect no longer holds it")}

		require.NoError(t, mgr.RecordBlueprintSpend(context.Background(), c.ID, 4.0))

		mgr.BackfillBlueprintViews(context.Background())

		require.NotNil(t, spentUSD(t, mgr, a.ID))
		assert.InDelta(t, 1.5, *spentUSD(t, mgr, a.ID), 1e-9)
		assert.Nil(t, spentUSD(t, mgr, b.ID), "a failed read leaves the spend unrecorded")
		require.NotNil(t, spentUSD(t, mgr, c.ID))
		assert.InDelta(t, 4.0, *spentUSD(t, mgr, c.ID), 1e-9, "a recorded spend is never re-read")
		assert.Nil(t, spentUSD(t, mgr, d.ID))
		assert.ElementsMatch(t, []string{a.ID, b.ID}, calls.seen())
	})

	t.Run("cancelled ctx starts no read", func(t *testing.T) {
		var calls viewCalls

		mgr, _ := newViewManager(t, nil, func(_ context.Context, id string) (chat.BlueprintStatus, error) {
			calls.add(id)

			return chat.BlueprintStatus{SpentUSD: new(1.0)}, nil
		})
		a := createKind(t, mgr, chat.KindArchitect)

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		mgr.BackfillBlueprintViews(ctx)

		assert.Empty(t, calls.seen())
		assert.Nil(t, spentUSD(t, mgr, a.ID))
	})

	t.Run("no reader configured", func(t *testing.T) {
		mgr, spy := newViewManager(t, nil, nil)
		a := createKind(t, mgr, chat.KindArchitect)

		mgr.BackfillBlueprintViews(context.Background())

		assert.Zero(t, spy.writes.Load())
		assert.Nil(t, spentUSD(t, mgr, a.ID))
	})

	t.Run("at most four reads in flight", func(t *testing.T) {
		const blueprints = 7

		var inFlight, peak atomic.Int64

		release := make(chan struct{})

		mgr, _ := newViewManager(t, nil, func(ctx context.Context, _ string) (chat.BlueprintStatus, error) {
			n := inFlight.Add(1)
			defer inFlight.Add(-1)

			for {
				p := peak.Load()
				if n <= p || peak.CompareAndSwap(p, n) {
					break
				}
			}

			select {
			case <-release:
			case <-ctx.Done():
			}

			return chat.BlueprintStatus{SpentUSD: new(2.0)}, nil
		})

		ids := make([]string, 0, blueprints)
		for range blueprints {
			ids = append(ids, createKind(t, mgr, chat.KindArchitect).ID)
		}

		done := make(chan struct{})

		go func() {
			defer close(done)

			mgr.BackfillBlueprintViews(context.Background())
		}()

		require.Eventually(t, func() bool { return inFlight.Load() >= 4 }, 2*time.Second, 5*time.Millisecond)
		time.Sleep(50 * time.Millisecond)
		assert.Equal(t, int64(4), peak.Load())

		close(release)

		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("backfill did not return")
		}

		for _, id := range ids {
			got := spentUSD(t, mgr, id)
			require.NotNil(t, got, id)
			assert.InDelta(t, 2.0, *got, 1e-9, id)
		}
	})
}

// TestHandleUsageEntry_GatewayCost verifies a frame's gateway-reported cost
// wins over the pricer, and that the pricer (and its unknown-model signal) is
// used only for frames without one.
func TestHandleUsageEntry_GatewayCost(t *testing.T) {
	tests := []struct {
		name        string
		model       string
		known       bool
		noPricer    bool
		frameCost   float64
		wantCost    float64
		wantUnknown float64
	}{
		{name: "gateway cost wins over the table", model: "gw-cost-known-a", known: true, frameCost: 0.5, wantCost: 0.5},
		{name: "no gateway cost uses the table", model: "gw-cost-known-b", known: true, frameCost: 0, wantCost: 0.02},
		{name: "unknown model with gateway cost", model: "gw-cost-unknown", known: false, frameCost: 0.3, wantCost: 0.3},
		{name: "unknown model without gateway cost", model: "gw-cost-unknown-table", known: false, frameCost: 0, wantCost: 0, wantUnknown: 1},
		{name: "negative gateway cost is treated as absent", model: "gw-cost-negative", known: true, frameCost: -0.4, wantCost: 0.02},
		{name: "gateway cost without a pricer", model: "gw-cost-no-pricer", noPricer: true, frameCost: 0.5, wantCost: 0.5},
		{name: "negative gateway cost without a pricer records 0", model: "gw-cost-no-pricer-negative", noPricer: true, frameCost: -0.4, wantCost: 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hub := chat.NewSSEHub(64)

			store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
			require.NoError(t, err)
			t.Cleanup(func() { _ = store.Close() })

			known := map[string]float64{}
			if tt.known {
				known[tt.model] = 0.02
			}

			// A nil interface, not a typed nil *stubPricer, so the manager sees no pricer.
			var pricer chat.Pricer
			if !tt.noPricer {
				pricer = newStubPricer(known)
			}

			backend := &usageStreamingBackend{
				entries: []chat.LogEntry{
					{Type: "usage", Usage: &chat.TokenUsage{InputTokens: 100, OutputTokens: 50, CostUSD: tt.frameCost}, Model: tt.model},
				},
			}

			mgr := newManager(t, chat.Config{
				Store:        store,
				Backend:      backend,
				Clock:        clock.Real(),
				IdleTTL:      time.Hour,
				Hub:          hub,
				DefaultModel: tt.model,
				Pricer:       pricer,
			})

			const project = "gw-cost-project"

			costBase := testutil.ToFloat64(metrics.ChatCostUSDTotal.WithLabelValues(project, tt.model))
			unknownBase := testutil.ToFloat64(metrics.ChatUsageUnknownModelTotal.WithLabelValues(tt.model))

			ctx := context.Background()
			sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", Project: project, CreatedBy: "x"})
			require.NoError(t, err)

			ev := openAndWaitForUsageEvent(t, mgr, hub, sess.ID)

			assert.InDelta(t, tt.wantCost, ev.SessionUpdate.EstimatedCostUSD, 1e-9)

			got, err := store.GetSession(ctx, sess.ID)
			require.NoError(t, err)
			assert.InDelta(t, tt.wantCost, got.EstimatedCostUSD, 1e-9)

			assert.InDelta(t, costBase+tt.wantCost,
				testutil.ToFloat64(metrics.ChatCostUSDTotal.WithLabelValues(project, tt.model)), 1e-9)
			assert.InDelta(t, unknownBase+tt.wantUnknown,
				testutil.ToFloat64(metrics.ChatUsageUnknownModelTotal.WithLabelValues(tt.model)), 1e-9)
		})
	}
}

func TestManager_CreateSession_UnattendedIsForBlueprintsOnly(t *testing.T) {
	mgr, _, _ := newManagerWithArchitectStub(t)
	ctx := context.Background()

	bp, err := mgr.CreateSession(ctx, chat.CreateInput{
		Kind: chat.KindArchitect, Projects: []string{"alpha"}, Unattended: true, CreatedBy: "human:web",
	})
	require.NoError(t, err)
	assert.True(t, bp.Unattended)

	c, err := mgr.CreateSession(ctx, chat.CreateInput{Unattended: true, CreatedBy: "human:web"})
	require.NoError(t, err)

	got, err := mgr.GetSession(ctx, c.ID)
	require.NoError(t, err)
	assert.False(t, got.Unattended, "a chat session keeps no unattended flag")
}

func TestManager_EveryArchitectStartCarriesUnattended(t *testing.T) {
	mgr, _, arch := newManagerWithArchitectStub(t)
	ctx := context.Background()

	startUnattended := func() bool {
		t.Helper()
		arch.mu.Lock()
		defer arch.mu.Unlock()

		require.NotNil(t, arch.lastOpts.Architect)

		return arch.lastOpts.Architect.Unattended
	}

	bp, err := mgr.CreateSession(ctx, chat.CreateInput{
		Kind: chat.KindArchitect, Projects: []string{"alpha"}, Unattended: true, CreatedBy: "human:web",
	})
	require.NoError(t, err)
	_, err = mgr.OpenSession(ctx, bp.ID)
	require.NoError(t, err)
	assert.True(t, startUnattended(), "the first start")

	// A cold open, as after a CM restart, starts from the session row.
	require.NoError(t, mgr.EndSession(ctx, bp.ID))
	_, err = mgr.OpenSession(ctx, bp.ID)
	require.NoError(t, err)
	require.Equal(t, int64(2), arch.startCalls.Load())
	assert.True(t, startUnattended(), "a cold reopen")

	// An architect that lost the session gets the start re-sent before the message.
	arch.mu.Lock()
	seq := make([]error, arch.sendCalls.Load()+1)
	seq[len(seq)-1] = errSessionUnknown()
	arch.sendErrSeq = seq
	arch.mu.Unlock()

	_, err = mgr.SendUserMessage(ctx, bp.ID, "approve")
	require.NoError(t, err)
	require.Equal(t, int64(3), arch.startCalls.Load())
	assert.True(t, startUnattended(), "the re-sent start")

	openArchitect(t, mgr)
	assert.False(t, startUnattended(), "a blueprint created without it")
}

func channelEndpoint() *protocol.LLMEndpoint {
	return &protocol.LLMEndpoint{Type: "openai", BaseURL: "https://gw.example/v1", APIKey: "k"}
}

func claudeCodeEndpoint() *protocol.LLMEndpoint {
	return &protocol.LLMEndpoint{Type: protocol.LLMEndpointTypeClaudeCode, OAuthToken: "tok"}
}

// newChannel builds an LLM channel with both sides configured, switched to
// mode, that runs claude_code for the supported backend kinds.
func newChannel(t *testing.T, mode llmchannel.Mode, supported ...string) *llmchannel.Holder {
	t.Helper()

	h, err := llmchannel.New(context.Background(), llmchannel.Config{
		Endpoint:     channelEndpoint(),
		OAuthToken:   "tok",
		Supported:    supported,
		DefaultModel: "claude-sonnet-5-5",
	}, llmchanneltest.Store{}, events.NewBus())
	require.NoError(t, err)
	require.NoError(t, h.Set(context.Background(), mode, "human:test"))

	return h
}

func (s *stubBackend) startOpts() chat.StartChatOpts {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.lastOpts
}

func TestOpenCold_AdoptsCurrentMode(t *testing.T) {
	tests := []struct {
		name              string
		createdIn, openIn llmchannel.Mode
		model             string
		wantEndpoint      *protocol.LLMEndpoint
		wantModel         string
	}{
		{
			name: "endpoint row opens on claude_code", createdIn: llmchannel.ModeEndpoint, openIn: llmchannel.ModeClaudeCode,
			model: "deepseek/deepseek-v4-flash", wantEndpoint: claudeCodeEndpoint(), wantModel: "claude-sonnet-5-5",
		},
		{
			name: "claude_code row opens on the endpoint", createdIn: llmchannel.ModeClaudeCode, openIn: llmchannel.ModeEndpoint,
			model: "claude-opus-5-5", wantEndpoint: channelEndpoint(), wantModel: "chat/default",
		},
		{
			// An endpoint that serves bare Claude IDs keeps them.
			name: "endpoint row keeps a bare Claude ID", createdIn: llmchannel.ModeEndpoint, openIn: llmchannel.ModeEndpoint,
			model: "claude-opus-5-5", wantEndpoint: channelEndpoint(), wantModel: "claude-opus-5-5",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			ch := newChannel(t, tt.createdIn, config.BackendNameChat)
			mgr, backend, _ := newManagerWithStubsAndConfig(t, chat.Config{
				IdleTTL: time.Hour, DefaultModel: "chat/default", LLMChannel: ch,
			})

			sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "human:web", Model: tt.model})
			require.NoError(t, err)

			created, err := mgr.GetSession(ctx, sess.ID)
			require.NoError(t, err)
			require.Equal(t, string(tt.createdIn), created.LLMChannel)

			require.NoError(t, ch.Set(ctx, tt.openIn, "human:test"))

			_, err = mgr.OpenSession(ctx, sess.ID)
			require.NoError(t, err)

			opts := backend.startOpts()
			assert.Equal(t, tt.wantEndpoint, opts.LLMEndpoint)
			assert.Equal(t, tt.wantModel, opts.Model)

			row, err := mgr.GetSession(ctx, sess.ID)
			require.NoError(t, err)
			assert.Equal(t, string(tt.openIn), row.LLMChannel)
			assert.Equal(t, tt.wantModel, row.Model)
		})
	}
}

func TestOpenCold_ArchitectUnsupported(t *testing.T) {
	ch := newChannel(t, llmchannel.ModeClaudeCode, config.BackendNameChat)
	mgr, _, arch := newManagerWithArchitectStub(t, func(c *chat.Config) { c.LLMChannel = ch })

	bp := openArchitect(t, mgr)

	opts := arch.startOpts()
	assert.Equal(t, channelEndpoint(), opts.LLMEndpoint)
	assert.Equal(t, "arch/default", opts.Model)

	row, err := mgr.GetSession(context.Background(), bp.ID)
	require.NoError(t, err)
	assert.Equal(t, string(llmchannel.ModeEndpoint), row.LLMChannel)
}

// A live blueprint the architect lost is restarted on the mode it started in,
// whatever the switch says now.
func TestRestartArchitect_KeepsRecordedMode(t *testing.T) {
	tests := []struct {
		name          string
		startIn, now  llmchannel.Mode
		wantEndpoint  *protocol.LLMEndpoint
		wantStartedOn string
	}{
		{"endpoint run", llmchannel.ModeEndpoint, llmchannel.ModeClaudeCode, channelEndpoint(), "arch/default"},
		{"claude_code run", llmchannel.ModeClaudeCode, llmchannel.ModeEndpoint, claudeCodeEndpoint(), "claude-sonnet-5-5"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			ch := newChannel(t, tt.startIn, config.BackendNameChat, config.BackendNameArchitect)
			mgr, _, arch := newManagerWithArchitectStub(t, func(c *chat.Config) { c.LLMChannel = ch })

			bp := openArchitect(t, mgr)
			require.Equal(t, tt.wantEndpoint, arch.startOpts().LLMEndpoint)

			require.NoError(t, ch.Set(ctx, tt.now, "human:test"))

			arch.mu.Lock()
			arch.sendErrSeq = []error{errSessionUnknown(), nil}
			arch.mu.Unlock()

			_, err := mgr.SendUserMessage(ctx, bp.ID, "approve")
			require.NoError(t, err)
			require.Equal(t, int64(2), arch.startCalls.Load(), "one re-sent start")

			opts := arch.startOpts()
			assert.Equal(t, tt.wantEndpoint, opts.LLMEndpoint)
			assert.Equal(t, tt.wantStartedOn, opts.Model)

			row, err := mgr.GetSession(ctx, bp.ID)
			require.NoError(t, err)
			assert.Equal(t, string(tt.startIn), row.LLMChannel, "the restart keeps the row's mode")
			assert.Equal(t, tt.wantStartedOn, row.Model)
		})
	}
}

// A live blueprint whose recorded mode is no longer usable restarts on the
// fallback, and the row records the mode and model that run.
func TestRestartArchitect_FallbackRecordsResolvedMode(t *testing.T) {
	ctx := context.Background()
	ch := newChannel(t, llmchannel.ModeClaudeCode, config.BackendNameChat)

	var store chat.Store

	mgr, _, arch := newManagerWithArchitectStub(t, func(c *chat.Config) {
		c.LLMChannel = ch
		store = c.Store
	})

	bp := openArchitect(t, mgr)

	// Recorded on claude_code under a config that still listed the architect.
	row, err := store.GetSession(ctx, bp.ID)
	require.NoError(t, err)

	row.LLMChannel, row.Model = string(llmchannel.ModeClaudeCode), "claude-opus-5-5"
	require.NoError(t, store.UpdateSession(ctx, row))

	arch.mu.Lock()
	arch.sendErrSeq = []error{errSessionUnknown(), nil}
	arch.mu.Unlock()

	_, err = mgr.SendUserMessage(ctx, bp.ID, "approve")
	require.NoError(t, err)
	require.Equal(t, int64(2), arch.startCalls.Load(), "one re-sent start")

	opts := arch.startOpts()
	assert.Equal(t, channelEndpoint(), opts.LLMEndpoint)
	assert.Equal(t, "arch/default", opts.Model)

	got, err := mgr.GetSession(ctx, bp.ID)
	require.NoError(t, err)
	assert.Equal(t, string(llmchannel.ModeEndpoint), got.LLMChannel)
	assert.Equal(t, "arch/default", got.Model)
}

// A chat backend that lost a live session reopens it cold, and a cold open
// adopts the current mode.
func TestReopenCold_AdoptsCurrentMode(t *testing.T) {
	ctx := context.Background()
	ch := newChannel(t, llmchannel.ModeEndpoint, config.BackendNameChat)
	mgr, backend, _ := newManagerWithStubsAndConfig(t, chat.Config{
		IdleTTL: time.Hour, DefaultModel: "chat/default", LLMChannel: ch,
	})

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "human:web", Model: "deepseek/deepseek-v4-flash"})
	require.NoError(t, err)
	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)
	require.Equal(t, channelEndpoint(), backend.startOpts().LLMEndpoint)

	require.NoError(t, ch.Set(ctx, llmchannel.ModeClaudeCode, "human:test"))

	backend.mu.Lock()
	backend.sendErrSeq = []error{errSessionUnknown(), nil}
	backend.mu.Unlock()

	_, err = mgr.SendUserMessage(ctx, sess.ID, "hello")
	require.NoError(t, err)
	require.Equal(t, int64(2), backend.startCalls.Load())

	opts := backend.startOpts()
	assert.Equal(t, claudeCodeEndpoint(), opts.LLMEndpoint)
	assert.Equal(t, "claude-sonnet-5-5", opts.Model)

	row, err := mgr.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	assert.Equal(t, string(llmchannel.ModeClaudeCode), row.LLMChannel)
}

func TestColdPrep_ArchitectModelInClaudeCode(t *testing.T) {
	ctx := context.Background()
	ch := newChannel(t, llmchannel.ModeClaudeCode, config.BackendNameChat, config.BackendNameArchitect)

	var noCatalog *modelcatalog.Builder

	mgr, _, arch := newManagerWithArchitectStub(t, func(c *chat.Config) {
		c.LLMChannel = ch
		c.ArchitectContextWindow = noCatalog.ContextWindow
	})

	bp, err := mgr.CreateSession(ctx, chat.CreateInput{
		Kind: chat.KindArchitect, Projects: []string{"alpha"}, Model: "anthropic/claude-sonnet-5.5", CreatedBy: "human:web",
	})
	require.NoError(t, err)
	_, err = mgr.OpenSession(ctx, bp.ID)
	require.NoError(t, err)

	opts := arch.startOpts()
	assert.Equal(t, "claude-sonnet-5-5", opts.Model)
	assert.Equal(t, claudeCodeEndpoint(), opts.LLMEndpoint)
	require.NotNil(t, opts.Architect)
	assert.Equal(t, 1_000_000, opts.Architect.ContextWindow)
}

type recordedUsage struct {
	mu      sync.Mutex
	windows [][]protocol.SubscriptionUsage
}

func (r *recordedUsage) RecordUsage(_ context.Context, u []protocol.SubscriptionUsage) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.windows = append(r.windows, u)
}

func (r *recordedUsage) calls() [][]protocol.SubscriptionUsage {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([][]protocol.SubscriptionUsage(nil), r.windows...)
}

// subscriptionFrame is a Claude Code usage frame: a per-call frame carries
// tokens and no cost, a turn's closing frame carries the turn's figure.
func subscriptionFrame(model string, at time.Time, in, out, cacheRead, cacheCreate int64, cost float64) chat.LogEntry {
	return chat.LogEntry{
		Type: "usage", Model: model, Timestamp: at,
		Usage: &chat.TokenUsage{
			InputTokens: in, OutputTokens: out, CacheReadTokens: cacheRead, CacheCreateTokens: cacheCreate,
			CostUSD: cost, CostBasis: protocol.CostBasisSubscription,
		},
	}
}

var usageKinds = []chat.SessionKind{chat.KindChat, chat.KindArchitect}

// runUsageFrames opens a session of kind whose worker streams frames and
// returns the session_updated event of each frame, in order, and the stored
// session after the last one. Metrics carry the project label "none".
func runUsageFrames(t *testing.T, kind chat.SessionKind, pricer chat.Pricer, rec chat.UsageRecorder, model string, frames ...chat.LogEntry) ([]chat.SessionUpdate, chat.Session) {
	t.Helper()

	ctx := context.Background()
	hub := chat.NewSSEHub(64)

	store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	var (
		mgr *chat.Manager
		in  chat.CreateInput
	)

	if kind == chat.KindArchitect {
		var arch *stubBackend

		mgr, _, arch = newManagerWithArchitectStub(t, func(c *chat.Config) {
			c.Store = store
			c.Hub = hub
			c.Pricer = pricer
			c.UsageRecorder = rec
		})
		arch.streamLogsFn = streamEntries(frames...)
		in = chat.CreateInput{Kind: chat.KindArchitect, Projects: []string{"alpha"}, CreatedBy: "human:web"}
	} else {
		mgr = newManager(t, chat.Config{
			Store: store, Backend: &usageStreamingBackend{entries: frames}, Clock: clock.Real(), IdleTTL: time.Hour,
			Hub: hub, DefaultModel: model, Pricer: pricer, UsageRecorder: rec,
		})
		in = chat.CreateInput{Title: "t", CreatedBy: "human:web"}
	}

	sess, err := mgr.CreateSession(ctx, in)
	require.NoError(t, err)

	events, _, err := hub.Subscribe(sess.ID, 0)
	require.NoError(t, err)

	_, err = mgr.OpenSession(ctx, sess.ID)
	require.NoError(t, err)

	// Only a usage frame's update carries token totals; every caller's first
	// frame has prompt tokens.
	var updates []chat.SessionUpdate

	deadline := time.After(2 * time.Second)

	for len(updates) < len(frames) {
		select {
		case e := <-events:
			if e.Kind == chat.SSEKindSessionUpdate && e.SessionUpdate != nil && e.SessionUpdate.PromptTokens > 0 {
				updates = append(updates, *e.SessionUpdate)
			}
		case <-deadline:
			t.Fatalf("timed out after %d of %d usage updates", len(updates), len(frames))
		}
	}

	got, err := store.GetSession(ctx, sess.ID)
	require.NoError(t, err)

	return updates, got
}

// updateWire returns u's JSON keys as a client merging it sees them.
func updateWire(t *testing.T, u chat.SessionUpdate) map[string]any {
	t.Helper()

	raw, err := json.Marshal(u)
	require.NoError(t, err)

	var m map[string]any
	require.NoError(t, json.Unmarshal(raw, &m))

	return m
}

// TestHandleUsage_SubscriptionCostIsTheFrameFigure: a subscription frame books
// its own cost_usd as the subscription share and is never priced, even when
// the pricer knows the model.
func TestHandleUsage_SubscriptionCostIsTheFrameFigure(t *testing.T) {
	windows := []protocol.SubscriptionUsage{
		{Window: "five_hour", Utilization: 0.4, Status: "allowed", ResetsAt: time.Date(2026, 1, 2, 8, 0, 0, 0, time.UTC)},
	}

	tests := []struct {
		name string
		cost float64
		want float64
	}{
		{"a figure adds exactly it", 0.4, 0.4},
		{"no figure adds nothing", 0, 0},
		{"a negative figure adds nothing", -1, 0},
	}

	for _, kind := range usageKinds {
		for i, tt := range tests {
			t.Run(fmt.Sprintf("%s/%s", kind, tt.name), func(t *testing.T) {
				model := fmt.Sprintf("sub-figure-%s-%d", kind, i)
				frame := subscriptionFrame(model, time.Time{}, 100, 50, 0, 0, tt.cost)
				frame.Usage.Subscription = windows
				rec := &recordedUsage{}

				billedBase := testutil.ToFloat64(metrics.ChatCostUSDTotal.WithLabelValues("none", model))
				subBase := testutil.ToFloat64(metrics.ChatSubscriptionCostUSDTotal.WithLabelValues("none", model))
				unknownBase := testutil.ToFloat64(metrics.ChatUsageUnknownModelTotal.WithLabelValues(model))

				updates, got := runUsageFrames(t, kind, newStubPricer(map[string]float64{model: 0.02}), rec, model, frame)

				assert.InDelta(t, tt.want, got.SubscriptionCostUSD, 1e-9)
				assert.InDelta(t, tt.want, got.EstimatedCostUSD, 1e-9, "the billed part stays 0")
				assert.False(t, got.HasUnpriced)
				assert.InDelta(t, tt.want, updates[0].SubscriptionCostUSD, 1e-9)
				assert.InDelta(t, tt.want, updates[0].EstimatedCostUSD, 1e-9)
				assert.False(t, updates[0].HasUnpriced)

				assert.InDelta(t, billedBase, testutil.ToFloat64(metrics.ChatCostUSDTotal.WithLabelValues("none", model)), 1e-9)
				assert.InDelta(t, subBase+tt.want, testutil.ToFloat64(metrics.ChatSubscriptionCostUSDTotal.WithLabelValues("none", model)), 1e-9)
				assert.InDelta(t, unknownBase, testutil.ToFloat64(metrics.ChatUsageUnknownModelTotal.WithLabelValues(model)), 1e-9)
				assert.Equal(t, [][]protocol.SubscriptionUsage{windows}, rec.calls())
			})
		}
	}
}

// TestHandleUsage_SubscriptionTurnTotalsTheFigure: a turn's per-call frames and
// its closing frames, one per model, add up to the figure and every token, and
// no closing frame moves the context gauge or the session's model: not the main
// model's tokenless one, nor a side model's carrying tokens Claude Code never
// streamed, whichever sorts last.
func TestHandleUsage_SubscriptionTurnTotalsTheFigure(t *testing.T) {
	at := time.Date(2026, 1, 2, 8, 0, 0, 0, time.UTC)
	windows := []protocol.SubscriptionUsage{
		{Window: "five_hour", Utilization: 0.4, Status: "allowed", ResetsAt: at.Add(5 * time.Hour)},
	}

	for _, kind := range usageKinds {
		t.Run(string(kind), func(t *testing.T) {
			model := "sub-turn-" + string(kind)
			early := "sub-turn-early-" + string(kind)
			late := "sub-turn-late-" + string(kind)
			frames := []chat.LogEntry{
				subscriptionFrame(model, at, 100, 50, 1000, 200, 0),
				subscriptionFrame(model, at.Add(time.Second), 20, 30, 1300, 0, 0),
				subscriptionFrame(early, at.Add(2*time.Second), 350, 12, 0, 0, 0.125),
				subscriptionFrame(model, at.Add(2*time.Second), 0, 0, 0, 0, 0.5),
				subscriptionFrame(late, at.Add(2*time.Second), 0, 0, 0, 0, 0.25),
			}

			for i := range frames {
				frames[i].Usage.Subscription = windows
			}

			bases := map[string]float64{}
			for _, m := range []string{model, early, late} {
				bases[m] = testutil.ToFloat64(metrics.ChatSubscriptionCostUSDTotal.WithLabelValues("none", m))
			}

			rec := &recordedUsage{}
			updates, got := runUsageFrames(t, kind, newStubPricer(map[string]float64{model: 0.02, early: 0.02}), rec, model, frames...)

			assert.InDelta(t, 0.875, got.SubscriptionCostUSD, 1e-9)
			assert.InDelta(t, 0.875, got.EstimatedCostUSD, 1e-9)

			for m, want := range map[string]float64{model: 0.5, early: 0.125, late: 0.25} {
				assert.InDelta(t, bases[m]+want, testutil.ToFloat64(metrics.ChatSubscriptionCostUSDTotal.WithLabelValues("none", m)), 1e-9, m)
			}

			assert.Len(t, rec.calls(), len(frames), "every frame records its windows")

			// The closing frame's leftover tokens count in the totals.
			assert.Equal(t, int64(470), got.PromptTokens)
			assert.Equal(t, int64(92), got.CompletionTokens)
			assert.Equal(t, int64(2300), got.CacheReadTokens)
			assert.Equal(t, int64(200), got.CacheCreationTokens)

			if kind == chat.KindChat {
				assert.Equal(t, model, got.Model, "a closing frame must not move the chat's model")
			} else {
				assert.NotContains(t, []string{early, late}, got.Model)
			}

			// The gauge keeps the last per-call frame: 20 + 1300 + 0.
			assert.Equal(t, int64(1320), got.ContextTokens)
			assert.True(t, got.ContextTokensUpdatedAt.Equal(at.Add(time.Second)), "updated at %v", got.ContextTokensUpdatedAt)

			perCall := updateWire(t, updates[1])
			assert.InDelta(t, 1320, perCall["context_tokens"], 1e-9)
			assert.Contains(t, perCall, "context_tokens_updated_at")
			assert.Equal(t, model, perCall["model"])

			// A client merging the closing updates keeps its gauge and the main model.
			for _, u := range updates[2:] {
				closing := updateWire(t, u)
				assert.NotContains(t, closing, "context_tokens")
				assert.NotContains(t, closing, "context_tokens_updated_at")
				assert.NotContains(t, closing, "model")
			}

			assert.InDelta(t, 0.875, updates[4].SubscriptionCostUSD, 1e-9)
		})
	}
}

// TestHandleUsage_ZeroTokenFrameKeepsGauge: a frame whose four token counts are
// all zero, from another model and with no subscription figure, leaves the
// context gauge, its timestamp and the row and live model as the last per-call
// frame set them; its cost still counts.
func TestHandleUsage_ZeroTokenFrameKeepsGauge(t *testing.T) {
	at := time.Date(2026, 1, 2, 8, 0, 0, 0, time.UTC)

	tests := []struct {
		name        string
		first, zero chat.TokenUsage
		wantCost    float64
	}{
		{
			name:     "metered frame with a gateway cost",
			first:    chat.TokenUsage{InputTokens: 100, OutputTokens: 5, CacheReadTokens: 900, CostUSD: 0.01},
			zero:     chat.TokenUsage{CostUSD: 0.02},
			wantCost: 0.03,
		},
		{
			name:  "subscription frame with no figure",
			first: chat.TokenUsage{InputTokens: 100, OutputTokens: 5, CacheReadTokens: 900, CostBasis: protocol.CostBasisSubscription},
			zero:  chat.TokenUsage{CostBasis: protocol.CostBasisSubscription},
		},
	}

	for _, kind := range usageKinds {
		for i, tt := range tests {
			t.Run(fmt.Sprintf("%s/%s", kind, tt.name), func(t *testing.T) {
				model := fmt.Sprintf("zero-gauge-%s-%d", kind, i)
				side := fmt.Sprintf("zero-gauge-side-%s-%d", kind, i)
				first, zero := tt.first, tt.zero
				frames := []chat.LogEntry{
					{Type: "usage", Model: model, Timestamp: at, Usage: &first},
					{Type: "usage", Model: side, Timestamp: at.Add(time.Second), Usage: &zero},
				}

				updates, got := runUsageFrames(t, kind, newStubPricer(map[string]float64{model: 0.02, side: 0.02}), nil, model, frames...)

				// The gauge keeps the per-call frame: 100 + 900 + 0.
				assert.Equal(t, int64(1000), got.ContextTokens)
				assert.True(t, got.ContextTokensUpdatedAt.Equal(at), "updated at %v", got.ContextTokensUpdatedAt)
				assert.InDelta(t, tt.wantCost, got.EstimatedCostUSD, 1e-9)

				if kind == chat.KindChat {
					assert.Equal(t, model, got.Model, "a zero-token frame must not move the chat's model")
				} else {
					assert.NotEqual(t, side, got.Model)
				}

				zeroWire := updateWire(t, updates[1])
				assert.NotContains(t, zeroWire, "context_tokens")
				assert.NotContains(t, zeroWire, "context_tokens_updated_at")
				assert.NotContains(t, zeroWire, "model")
			})
		}
	}
}

func TestHandleUsage_MeteredUnchanged(t *testing.T) {
	hub := chat.NewSSEHub(64)

	store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	const (
		model   = "metered-unchanged"
		project = "metered-project"
	)

	rec := &recordedUsage{}
	backend := &usageStreamingBackend{
		entries: []chat.LogEntry{{
			Type: "usage", Model: model,
			Usage: &chat.TokenUsage{InputTokens: 100, OutputTokens: 50, CostUSD: 0.5},
		}},
	}
	mgr := newManager(t, chat.Config{
		Store: store, Backend: backend, Clock: clock.Real(), IdleTTL: time.Hour, Hub: hub,
		DefaultModel: model, Pricer: newStubPricer(map[string]float64{model: 0.02}), UsageRecorder: rec,
	})

	chatBase := testutil.ToFloat64(metrics.ChatCostUSDTotal.WithLabelValues(project, model))
	subBase := testutil.ToFloat64(metrics.ChatSubscriptionCostUSDTotal.WithLabelValues(project, model))

	sess, err := mgr.CreateSession(context.Background(), chat.CreateInput{Title: "t", Project: project, CreatedBy: "x"})
	require.NoError(t, err)

	ev := openAndWaitForUsageEvent(t, mgr, hub, sess.ID)
	assert.InDelta(t, 0.5, ev.SessionUpdate.EstimatedCostUSD, 1e-9)
	assert.Zero(t, ev.SessionUpdate.SubscriptionCostUSD)

	got, err := store.GetSession(context.Background(), sess.ID)
	require.NoError(t, err)
	assert.Zero(t, got.SubscriptionCostUSD)

	assert.InDelta(t, chatBase+0.5, testutil.ToFloat64(metrics.ChatCostUSDTotal.WithLabelValues(project, model)), 1e-9)
	assert.InDelta(t, subBase, testutil.ToFloat64(metrics.ChatSubscriptionCostUSDTotal.WithLabelValues(project, model)), 1e-9)
	assert.Empty(t, rec.calls())
}

// TestHandleUsage_UnpricedFlag covers when a usage frame flags its session as
// holding usage the session cost leaves out.
func TestHandleUsage_UnpricedFlag(t *testing.T) {
	usage := func(model string, u chat.TokenUsage) chat.LogEntry {
		return chat.LogEntry{Type: "usage", Model: model, Usage: &u}
	}

	tests := []struct {
		name        string
		model       string // the model whose unknown-model counter is checked
		prices      map[string]float64
		noPricer    bool
		frames      []chat.LogEntry
		want        bool
		wantUnknown float64
	}{
		{
			name: "metered frame with no gateway cost and no price", model: "unpriced-flag-unknown",
			prices: map[string]float64{},
			frames: []chat.LogEntry{usage("unpriced-flag-unknown", chat.TokenUsage{InputTokens: 100, OutputTokens: 50})},
			want:   true, wantUnknown: 1,
		},
		{
			name: "metered frame without a pricer", model: "unpriced-flag-no-pricer",
			noPricer: true,
			frames:   []chat.LogEntry{usage("unpriced-flag-no-pricer", chat.TokenUsage{InputTokens: 100, OutputTokens: 50})},
			want:     true,
		},
		{
			name: "gateway cost", model: "unpriced-flag-gateway",
			prices: map[string]float64{},
			frames: []chat.LogEntry{usage("unpriced-flag-gateway", chat.TokenUsage{InputTokens: 100, OutputTokens: 50, CostUSD: 0.3})},
		},
		{
			name: "free model", model: "unpriced-flag-free",
			prices: map[string]float64{"unpriced-flag-free": 0},
			frames: []chat.LogEntry{usage("unpriced-flag-free", chat.TokenUsage{InputTokens: 100, OutputTokens: 50})},
		},
		{
			name: "subscription frame for a model with no price", model: "unpriced-flag-subscription",
			prices: map[string]float64{},
			frames: []chat.LogEntry{usage("unpriced-flag-subscription", chat.TokenUsage{
				InputTokens: 100, OutputTokens: 50, CostBasis: protocol.CostBasisSubscription,
			})},
		},
		{
			name: "frame without tokens", model: "unpriced-flag-no-tokens",
			prices: map[string]float64{"unpriced-flag-priced": 0.01},
			frames: []chat.LogEntry{
				usage("unpriced-flag-no-tokens", chat.TokenUsage{}),
				usage("unpriced-flag-priced", chat.TokenUsage{InputTokens: 100, OutputTokens: 50}),
			},
			wantUnknown: 1,
		},
		{
			name: "a later priced frame keeps the flag", model: "unpriced-flag-sticky",
			prices: map[string]float64{},
			frames: []chat.LogEntry{
				usage("unpriced-flag-sticky", chat.TokenUsage{InputTokens: 100, OutputTokens: 50}),
				usage("unpriced-flag-sticky", chat.TokenUsage{InputTokens: 10, CostUSD: 0.2}),
			},
			want: true, wantUnknown: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hub := chat.NewSSEHub(64)

			store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
			require.NoError(t, err)
			t.Cleanup(func() { _ = store.Close() })

			// A nil interface, not a typed nil *stubPricer, so the manager sees no pricer.
			var pricer chat.Pricer
			if !tt.noPricer {
				pricer = newStubPricer(tt.prices)
			}

			mgr := newManager(t, chat.Config{
				Store: store, Backend: &usageStreamingBackend{entries: tt.frames}, Clock: clock.Real(),
				IdleTTL: time.Hour, Hub: hub, DefaultModel: tt.model, Pricer: pricer,
			})

			unknownBase := testutil.ToFloat64(metrics.ChatUsageUnknownModelTotal.WithLabelValues(tt.model))

			sess, err := mgr.CreateSession(context.Background(), chat.CreateInput{Title: "t", CreatedBy: "x"})
			require.NoError(t, err)

			ev := waitForLastUsageUpdate(t, mgr, hub, sess.ID, tt.frames)
			assert.Equal(t, tt.want, ev.SessionUpdate.HasUnpriced)

			raw, err := json.Marshal(ev.SessionUpdate)
			require.NoError(t, err)

			var wire map[string]any
			require.NoError(t, json.Unmarshal(raw, &wire))

			if tt.want {
				assert.Equal(t, true, wire["has_unpriced"])
			} else {
				assert.NotContains(t, wire, "has_unpriced")
			}

			got, err := store.GetSession(context.Background(), sess.ID)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got.HasUnpriced)

			assert.InDelta(t, unknownBase+tt.wantUnknown,
				testutil.ToFloat64(metrics.ChatUsageUnknownModelTotal.WithLabelValues(tt.model)), 1e-9)
		})
	}
}

func TestHandleUsage_ArchitectUnpricedFlag(t *testing.T) {
	hub := chat.NewSSEHub(64)

	store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	mgr, _, arch := newManagerWithArchitectStub(t, func(c *chat.Config) {
		c.Store = store
		c.Hub = hub
		c.Pricer = newStubPricer(map[string]float64{})
	})
	arch.streamLogsFn = streamEntries(chat.LogEntry{
		Type: "usage", Model: "arch-unpriced",
		Usage: &chat.TokenUsage{InputTokens: 100, OutputTokens: 50},
	})

	sess, err := mgr.CreateSession(context.Background(), chat.CreateInput{
		Kind: chat.KindArchitect, Projects: []string{"alpha"}, CreatedBy: "human:web",
	})
	require.NoError(t, err)

	ev := openAndWaitForUsageEvent(t, mgr, hub, sess.ID)
	assert.True(t, ev.SessionUpdate.HasUnpriced)

	got, err := store.GetSession(context.Background(), sess.ID)
	require.NoError(t, err)
	assert.True(t, got.HasUnpriced)
}

// waitForLastUsageUpdate opens the session and returns the first
// session_updated event whose prompt total covers every frame's prompt tokens:
// the update of the last frame that carries any.
func waitForLastUsageUpdate(t *testing.T, mgr *chat.Manager, hub *chat.SSEHub, sessionID string, frames []chat.LogEntry) chat.SSEEvent {
	t.Helper()

	var wantPrompt int64
	for _, f := range frames {
		wantPrompt += f.Usage.InputTokens
	}

	events, _, err := hub.Subscribe(sessionID, 0)
	require.NoError(t, err)

	_, err = mgr.OpenSession(context.Background(), sessionID)
	require.NoError(t, err)

	deadline := time.After(2 * time.Second)

	for {
		select {
		case e := <-events:
			if e.Kind == chat.SSEKindSessionUpdate && e.SessionUpdate != nil && e.SessionUpdate.PromptTokens == wantPrompt {
				return e
			}
		case <-deadline:
			t.Fatalf("timed out waiting for a usage update with %d prompt tokens", wantPrompt)
		}
	}
}

func TestUsageLimitFrame_PublishesState(t *testing.T) {
	reset := time.Date(2026, 1, 2, 8, 0, 0, 0, time.UTC)

	tests := []struct {
		name  string
		limit protocol.UsageLimit
		want  string
	}{
		{"with reset", protocol.UsageLimit{Window: "five_hour", ResetsAt: reset}, `{"window":"five_hour","resets_at":"2026-01-02T08:00:00Z"}`},
		{"without reset", protocol.UsageLimit{Window: "seven_day"}, `{"window":"seven_day"}`},
		{"without window", protocol.UsageLimit{ResetsAt: reset}, `{"resets_at":"2026-01-02T08:00:00Z"}`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hub := chat.NewSSEHub(64)

			store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
			require.NoError(t, err)
			t.Cleanup(func() { _ = store.Close() })

			backend := &usageStreamingBackend{
				entries: []chat.LogEntry{{Type: "system", Content: "Usage limit reached", UsageLimit: &tt.limit}},
			}
			rec := &recordedUsage{}
			mgr := newManager(t, chat.Config{
				Store: store, Backend: backend, Clock: clock.Real(), IdleTTL: time.Hour, Hub: hub, DefaultModel: "m",
				UsageRecorder: rec,
			})

			sess, err := mgr.CreateSession(context.Background(), chat.CreateInput{Title: "t", CreatedBy: "x"})
			require.NoError(t, err)

			events, _, err := hub.Subscribe(sess.ID, 0)
			require.NoError(t, err)

			_, err = mgr.OpenSession(context.Background(), sess.ID)
			require.NoError(t, err)

			var (
				sawRow bool
				update *chat.SessionUpdate
			)

			deadline := time.After(2 * time.Second)

			for update == nil {
				select {
				case e := <-events:
					if e.Role == chat.RoleSystem && e.Content == "Usage limit reached" {
						sawRow = true
					}

					if e.Kind == chat.SSEKindSessionUpdate && e.SessionUpdate != nil && e.SessionUpdate.UsageLimit != nil {
						update = e.SessionUpdate
					}
				case <-deadline:
					t.Fatal("timed out waiting for the usage-limit session update")
				}
			}

			assert.True(t, sawRow, "the plain system row is still appended")

			raw, err := json.Marshal(update.UsageLimit)
			require.NoError(t, err)
			assert.JSONEq(t, tt.want, string(raw))

			if tt.limit.Window == "" || tt.limit.ResetsAt.IsZero() {
				assert.Empty(t, rec.calls(), "a limit without a window or reset records nothing")

				return
			}

			assert.Equal(t, [][]protocol.SubscriptionUsage{{
				{Window: tt.limit.Window, Utilization: 1, Status: "rejected", ResetsAt: tt.limit.ResetsAt},
			}}, rec.calls())
		})
	}
}

func TestUsageLimitFrame_ArchitectPublishesStateAfterRow(t *testing.T) {
	reset := time.Date(2026, 1, 2, 8, 0, 0, 0, time.UTC)
	limit := protocol.UsageLimit{Window: "five_hour", ResetsAt: reset}

	hub := chat.NewSSEHub(64)
	rec := &recordedUsage{}
	mgr, _, arch := newManagerWithArchitectStub(t, func(c *chat.Config) { c.Hub = hub; c.UsageRecorder = rec })
	arch.streamLogsFn = streamEntries(chat.LogEntry{Type: "system", Content: "Usage limit reached", UsageLimit: &limit})

	sess, err := mgr.CreateSession(context.Background(), chat.CreateInput{
		Kind: chat.KindArchitect, Projects: []string{"alpha"}, CreatedBy: "human:web",
	})
	require.NoError(t, err)

	events, _, err := hub.Subscribe(sess.ID, 0)
	require.NoError(t, err)

	_, err = mgr.OpenSession(context.Background(), sess.ID)
	require.NoError(t, err)

	var (
		sawRow bool
		update *chat.SessionUpdate
	)

	deadline := time.After(2 * time.Second)

	for update == nil {
		select {
		case e := <-events:
			if e.Role == chat.RoleSystem && e.Content == "Usage limit reached" {
				sawRow = true
			}

			if e.Kind == chat.SSEKindSessionUpdate && e.SessionUpdate != nil && e.SessionUpdate.UsageLimit != nil {
				update = e.SessionUpdate
			}
		case <-deadline:
			t.Fatal("timed out waiting for the usage-limit session update")
		}
	}

	assert.True(t, sawRow, "the system row arrives before the update")

	raw, err := json.Marshal(update.UsageLimit)
	require.NoError(t, err)
	assert.JSONEq(t, `{"window":"five_hour","resets_at":"2026-01-02T08:00:00Z"}`, string(raw))
	assert.Equal(t, [][]protocol.SubscriptionUsage{{
		{Window: "five_hour", Utilization: 1, Status: "rejected", ResetsAt: reset},
	}}, rec.calls())

	msgs, err := mgr.ListMessages(context.Background(), sess.ID, 0, 10)
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	assert.Equal(t, "Usage limit reached", msgs[0].Content)
	assert.Empty(t, msgs[0].Kind)
}
