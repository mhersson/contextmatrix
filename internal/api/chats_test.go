package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	protocol "github.com/mhersson/contextmatrix-protocol"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mhersson/contextmatrix/internal/chat"
	"github.com/mhersson/contextmatrix/internal/clock"
	"github.com/mhersson/contextmatrix/internal/config"
	"github.com/mhersson/contextmatrix/internal/events"
	"github.com/mhersson/contextmatrix/internal/llmchannel"
	"github.com/mhersson/contextmatrix/internal/llmchannel/llmchanneltest"
	"github.com/mhersson/contextmatrix/internal/modelcatalog"
	"github.com/mhersson/contextmatrix/internal/opstore/sqlite"
)

type chatStubBackend struct {
	sendErr    error
	sendErrSeq []error
	mu         sync.Mutex
	sendCalls  int64
	sent       []protocol.MessagePayload
}

func (r *chatStubBackend) StartChat(_ context.Context, opts chat.StartChatOpts) (string, error) {
	return "container-" + opts.SessionID, nil
}

func (r *chatStubBackend) EndChat(_ context.Context, _ string) error { return nil }
func (r *chatStubBackend) SendChatMessage(_ context.Context, msg protocol.MessagePayload) error {
	r.mu.Lock()
	r.sent = append(r.sent, msg)
	idx := r.sendCalls
	r.sendCalls++
	seq := r.sendErrSeq
	r.mu.Unlock()

	if idx >= 0 && int(idx) < len(seq) {
		return seq[idx]
	}

	return r.sendErr
}

func (r *chatStubBackend) sentPayloads() []protocol.MessagePayload {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]protocol.MessagePayload(nil), r.sent...)
}

func (r *chatStubBackend) StreamLogs(ctx context.Context, _ string, _ func(chat.LogEntry)) error {
	<-ctx.Done()

	return ctx.Err()
}

type fixtureOpts struct {
	// chatBackendCfg is the dedicated "chat" backend entry. nil (the
	// default) means no chat backend is configured. Its DefaultModel seeds
	// the picker and defaults a new chat while modelSource is set.
	chatBackendCfg *config.ChatBackendConfig
	// models is the handlers' model lister; nil is no catalog, so the
	// endpoint list cannot be loaded.
	models modelLister
	// modelSource is the catalog's label ("openrouter" or "endpoint"); set, it
	// puts the picker and the create-time check on the list, as a configured
	// llm_endpoint.type does. "" is no catalog.
	modelSource string
	// architectBackendCfg, when non-nil, wires an architect stub backend and
	// its default model into the manager, so kind=architect creates succeed.
	architectBackendCfg *config.ArchitectBackendConfig
	// architectReadTimeout, when non-zero, replaces the blueprint read
	// timeout on the wired architect client.
	architectReadTimeout time.Duration
	// liveLinger and liveBackoff, when non-zero, replace the blueprint live
	// relay's linger and its reconnect backoff (base and cap).
	liveLinger  time.Duration
	liveBackoff time.Duration
	// onLive, when set, receives the built relay before the mux serves.
	onLive func(*blueprintLive)
	// onArchitect receives the architect stub when architectBackendCfg is set.
	onArchitect func(*chatStubBackend)
	// wrapStore, when set, wraps the store the manager uses.
	wrapStore func(chat.Store) chat.Store
	// onHub receives the handlers' SSE hub.
	onHub func(*chat.SSEHub)
	// managerHub wires that hub into the manager; otherwise the manager
	// publishes nothing to it.
	managerHub bool
	// llmChannel drives both the manager's starts and the handlers' model
	// list and create-time check; unset is an endpoint-only channel with no
	// endpoint.
	llmChannel LLMChannelResolver
}

// defaultFixtureOpts is the no-backend topology: no chat backend configured
// and no endpoint picker wired.
func defaultFixtureOpts() fixtureOpts {
	return fixtureOpts{}
}

func jsonReq(t *testing.T, method, path, body string) *http.Request {
	t.Helper()

	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	req.Header.Set("X-Agent-ID", "human:web-x")
	req.Header.Set("Content-Type", "application/json")

	return req
}

func newChatFixture(t *testing.T, opts fixtureOpts) (*http.ServeMux, *chat.Manager) {
	t.Helper()
	mux, mgr, _ := newChatFixtureWithBackend(t, opts)

	return mux, mgr
}

func newChatFixtureWithBackend(t *testing.T, opts fixtureOpts) (*http.ServeMux, *chat.Manager, *chatStubBackend) {
	t.Helper()
	store, err := sqlite.Open(filepath.Join(t.TempDir(), "chats.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	// Mirrors production wiring: the manager's cold-open fallback is the
	// chat backend entry's default_model (empty when no backend).
	defaultModel := ""
	if opts.chatBackendCfg != nil {
		defaultModel = opts.chatBackendCfg.DefaultModel
	}

	var (
		archBackend chat.Backend
		archDefault string
	)

	if opts.architectBackendCfg != nil {
		stub := &chatStubBackend{}
		archBackend = stub

		if opts.onArchitect != nil {
			opts.onArchitect(stub)
		}

		archDefault = opts.architectBackendCfg.DefaultModel
	}

	if opts.llmChannel == nil {
		opts.llmChannel = llmchanneltest.EndpointOnly(nil)
	}

	var mgrStore chat.Store = store
	if opts.wrapStore != nil {
		mgrStore = opts.wrapStore(store)
	}

	hub := chat.NewSSEHub(64)
	if opts.onHub != nil {
		opts.onHub(hub)
	}

	var mgrHub *chat.SSEHub
	if opts.managerHub {
		mgrHub = hub
	}

	backend := &chatStubBackend{}
	mgr := chat.NewManager(chat.Config{
		Store:                 mgrStore,
		Hub:                   mgrHub,
		Backend:               backend,
		Clock:                 clock.Real(),
		IdleTTL:               time.Hour,
		DefaultModel:          defaultModel,
		ArchitectBackend:      archBackend,
		ArchitectDefaultModel: archDefault,
		LLMChannel:            opts.llmChannel,
		ResolveProjectExec: func(_ context.Context, project string) (chat.ProjectExecInfo, error) {
			if project != "alpha" && project != "beta" {
				return chat.ProjectExecInfo{}, errors.New("no such project")
			}

			return chat.ProjectExecInfo{}, nil
		},
	})
	// Cancel the manager's consumer goroutines before the store and t.TempDir
	// go away: they hold a checked-out sqlite connection that store.Close does
	// not reach, which otherwise recreates the WAL sidecars mid-cleanup.
	t.Cleanup(func() { _ = mgr.Close(context.Background()) })

	mux := http.NewServeMux()

	chh := newChatHandlers(mgr, hub, opts.chatBackendCfg)
	chh.architectDefault = archDefault
	chh.llmChannel = opts.llmChannel
	chh.models = opts.models
	chh.modelSource = opts.modelSource

	if opts.architectBackendCfg != nil && opts.architectBackendCfg.URL != "" {
		chh.architect = newArchitectUpstream(opts.architectBackendCfg.URL, opts.architectBackendCfg.APIKey)
		if opts.architectReadTimeout > 0 {
			chh.architect.readTimeout = opts.architectReadTimeout
		}

		chh.live = newBlueprintLive(chh.architect, hub)

		t.Cleanup(func() { stopRelays(chh.live) })

		if opts.liveLinger > 0 {
			chh.live.linger = opts.liveLinger
		}

		if opts.liveBackoff > 0 {
			chh.live.backoffBase, chh.live.backoffCap = opts.liveBackoff, opts.liveBackoff
		}

		if opts.onLive != nil {
			opts.onLive(chh.live)
		}
	}

	mux.HandleFunc("GET /api/chats/models", chh.listModels)
	mux.HandleFunc("GET /api/chats", chh.listChats)
	mux.HandleFunc("POST /api/chats", chh.createChat)
	mux.HandleFunc("GET /api/chats/{id}", chh.getChat)
	mux.HandleFunc("DELETE /api/chats/{id}", chh.deleteChat)
	mux.HandleFunc("PATCH /api/chats/{id}", chh.patchChat)
	mux.HandleFunc("POST /api/chats/{id}/open", chh.openChat)
	mux.HandleFunc("POST /api/chats/{id}/end", chh.endChat)
	mux.HandleFunc("POST /api/chats/{id}/clear", chh.clearChat)
	mux.HandleFunc("POST /api/chats/{id}/messages", chh.sendMessage)
	mux.HandleFunc("POST /api/chats/{id}/cap", chh.setCostCap)
	mux.HandleFunc("POST /api/chats/{id}/mode", chh.setMode)
	mux.HandleFunc("GET /api/chats/{id}/messages", chh.listMessages)
	mux.HandleFunc("GET /api/chats/{id}/stream", chh.streamChat)
	mux.HandleFunc("GET /api/chats/{id}/blueprint", chh.getBlueprint)
	mux.HandleFunc("GET /api/chats/{id}/blueprint/artifacts/{stage}/{version}", chh.getBlueprintArtifact)

	return mux, mgr, backend
}

func TestCreateChat_Success(t *testing.T) {
	mux, _ := newChatFixture(t, defaultFixtureOpts())
	req := httptest.NewRequest(http.MethodPost, "/api/chats",
		bytes.NewBufferString(`{"title":"t","project":"alpha"}`))
	req.Header.Set("X-Agent-ID", "human:web-x")

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	require.Equal(t, http.StatusCreated, w.Code)

	var sess chat.Session
	require.NoError(t, json.NewDecoder(w.Body).Decode(&sess))
	assert.Equal(t, "t", sess.Title)
	assert.Equal(t, "alpha", sess.Project)
	assert.Equal(t, chat.StatusCold, sess.Status)
}

func TestGetChat_NotFound(t *testing.T) {
	mux, _ := newChatFixture(t, defaultFixtureOpts())
	req := httptest.NewRequest(http.MethodGet, "/api/chats/missing", nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestListChats_EmptyReturnsArray(t *testing.T) {
	mux, _ := newChatFixture(t, defaultFixtureOpts())
	req := httptest.NewRequest(http.MethodGet, "/api/chats", nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "[]\n", w.Body.String())
}

func TestSendMessage_OpensColdSession(t *testing.T) {
	mux, mgr := newChatFixture(t, defaultFixtureOpts())
	sess, err := mgr.CreateSession(context.Background(),
		chat.CreateInput{Title: "", CreatedBy: "human:web-x"})
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodPost, "/api/chats/"+sess.ID+"/messages",
		bytes.NewBufferString(`{"content":"hello"}`))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	assert.Equal(t, http.StatusAccepted, w.Code)
}

func TestDeleteChat_Success(t *testing.T) {
	mux, mgr := newChatFixture(t, defaultFixtureOpts())
	sess, err := mgr.CreateSession(context.Background(),
		chat.CreateInput{Title: "to-del", CreatedBy: "human:web-x"})
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodDelete, "/api/chats/"+sess.ID, nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	assert.Equal(t, http.StatusNoContent, w.Code)
}

// TestEndChat_ReturnsColdSession verifies that POST /api/chats/{id}/end
// returns 200 with the fresh (cold) session body. The frontend depends on
// this body to update its local state without an extra getChat call; an
// empty 2xx response would also have made the client's response.json()
// call throw and surface as "Failed to end session" in the UI.
func TestEndChat_ReturnsColdSession(t *testing.T) {
	mux, mgr := newChatFixture(t, defaultFixtureOpts())

	sess, err := mgr.CreateSession(context.Background(),
		chat.CreateInput{Title: "to-end", CreatedBy: "human:web-x"})
	require.NoError(t, err)

	// Drive the session active so EndSession has work to do.
	_, err = mgr.OpenSession(context.Background(), sess.ID)
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodPost, "/api/chats/"+sess.ID+"/end", nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code, "body=%s", w.Body.String())

	var got chat.Session

	require.NoError(t, json.NewDecoder(w.Body).Decode(&got))
	assert.Equal(t, sess.ID, got.ID)
	assert.Equal(t, chat.StatusCold, got.Status)
	assert.Empty(t, got.ContainerID, "ended session must not carry a container_id")
}

func TestPatchChat_UpdatesTitle(t *testing.T) {
	mux, mgr := newChatFixture(t, defaultFixtureOpts())
	sess, err := mgr.CreateSession(context.Background(),
		chat.CreateInput{Title: "old", CreatedBy: "human:web-x"})
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodPatch, "/api/chats/"+sess.ID,
		bytes.NewBufferString(`{"title":"new"}`))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var got chat.Session
	require.NoError(t, json.NewDecoder(w.Body).Decode(&got))
	assert.Equal(t, "new", got.Title)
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

func TestPatchChat_RenameRacingEndSessionKeepsTheSessionCold(t *testing.T) {
	var store *staleReadStore

	opts := defaultFixtureOpts()
	opts.wrapStore = func(s chat.Store) chat.Store {
		store = &staleReadStore{Store: s}

		return store
	}

	mux, mgr := newChatFixture(t, opts)
	ctx := t.Context()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "old", Project: "alpha", CreatedBy: "human:web-x"})
	require.NoError(t, err)

	// Active without a consumer, whose own read could take the armed hook.
	sess.Status = chat.StatusActive
	sess.ContainerID = "container-x"
	require.NoError(t, store.UpdateSession(ctx, sess))

	// EndSession commits between the handler's read and its write.
	end := func() { require.NoError(t, mgr.EndSession(ctx, sess.ID)) }
	store.during.Store(&end)

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, jsonReq(t, http.MethodPatch, "/api/chats/"+sess.ID, `{"title":"new"}`))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	stored, err := mgr.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	assert.Equal(t, "new", stored.Title)
	assert.Equal(t, chat.StatusCold, stored.Status, "the stale read does not restore the old status")
	assert.Empty(t, stored.ContainerID)
}

func TestPatchChat_EmptyBodyLeavesSessionUnchanged(t *testing.T) {
	mux, mgr := newChatFixture(t, defaultFixtureOpts())
	sess, err := mgr.CreateSession(t.Context(), chat.CreateInput{Title: "keep", CreatedBy: "human:web-x"})
	require.NoError(t, err)
	require.NoError(t, mgr.SetPinned(t.Context(), sess.ID, true))

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, jsonReq(t, http.MethodPatch, "/api/chats/"+sess.ID, `{}`))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	var got chat.Session
	require.NoError(t, json.NewDecoder(w.Body).Decode(&got))

	stored, err := mgr.GetSession(t.Context(), sess.ID)
	require.NoError(t, err)

	for _, s := range []chat.Session{got, stored} {
		assert.Equal(t, sess.ID, s.ID)
		assert.Equal(t, "keep", s.Title)
		assert.True(t, s.Pinned)
		assert.Equal(t, sess.Status, s.Status)
		assert.True(t, s.LastActive.Equal(sess.LastActive))
	}
}

func TestListChats_InvalidStatusBadRequest(t *testing.T) {
	mux, _ := newChatFixture(t, defaultFixtureOpts())
	req := httptest.NewRequest(http.MethodGet, "/api/chats?status=bogus", nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	assert.Equal(t, http.StatusBadRequest, w.Code)
}

// TestStreamChat_ConnectedBeforeAnyEvent verifies that the SSE handler
// flushes a ": connected\n\n" comment immediately on subscribe so browsers
// (and proxies that buffer until first body byte) see onopen fire even
// when no events are pending. Without this, the chat status dot stays grey
// and the UI thinks the stream is disconnected.
func TestStreamChat_ConnectedBeforeAnyEvent(t *testing.T) {
	mux, mgr := newChatFixture(t, defaultFixtureOpts())
	sess, err := mgr.CreateSession(context.Background(),
		chat.CreateInput{Title: "", CreatedBy: "human:web-x"})
	require.NoError(t, err)

	srv := httptest.NewServer(mux)
	defer srv.Close()

	ctx := t.Context()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		srv.URL+"/api/chats/"+sess.ID+"/stream", nil)
	require.NoError(t, err)

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)

	defer resp.Body.Close()

	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))

	done := make(chan string, 1)

	go func() {
		reader := bufio.NewReader(resp.Body)

		line, err := reader.ReadString('\n')
		if err != nil {
			done <- ""

			return
		}

		done <- line
	}()

	select {
	case line := <-done:
		assert.True(t, strings.HasPrefix(line, ": connected"),
			"expected first SSE line to be `: connected`, got %q", line)
	case <-time.After(500 * time.Millisecond):
		t.Fatal("did not receive `: connected` within 500ms - handler is not flushing before blocking")
	}
}

// streamSeqs subscribes to the session's stream from sinceSeq, publishes a
// marker once the handler has subscribed, and returns the seqs of the
// transcript events written before the marker.
func streamSeqs(t *testing.T, srvURL string, hub *chat.SSEHub, sessionID string, sinceSeq int64) []int64 {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		fmt.Sprintf("%s/api/chats/%s/stream?since_seq=%d", srvURL, sessionID, sinceSeq), nil)
	require.NoError(t, err)

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)

	defer resp.Body.Close()

	reader := bufio.NewReader(resp.Body)

	line, err := reader.ReadString('\n')
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(line, ":"), "the stream opens with an SSE comment frame: %q", line)

	const marker = int64(1) << 40

	hub.Publish(sessionID, chat.SSEEvent{Seq: marker, Role: chat.RoleSystem, Content: "marker"})

	var seqs []int64

	for {
		line, err := reader.ReadString('\n')
		require.NoError(t, err)

		data, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			continue
		}

		var e struct {
			Seq int64 `json:"seq"`
		}
		require.NoError(t, json.Unmarshal([]byte(data), &e))

		if e.Seq == marker {
			return seqs
		}

		seqs = append(seqs, e.Seq)
	}
}

// countingStore counts ListMessages calls, the store read a replay backfill makes.
type countingStore struct {
	chat.Store
	lists atomic.Int64
}

func (c *countingStore) ListMessages(ctx context.Context, sessionID string, sinceSeq int64, limit int) ([]chat.Message, error) {
	c.lists.Add(1)

	return c.Store.ListMessages(ctx, sessionID, sinceSeq, limit)
}

// backfillFixture serves a session whose manager published three user rows
// (seq 1-3) into the handlers' hub.
func backfillFixture(t *testing.T) (*httptest.Server, *chat.Manager, *chat.SSEHub, *countingStore, chat.Session) {
	t.Helper()

	var (
		hub   *chat.SSEHub
		store *countingStore
	)

	opts := defaultFixtureOpts()
	opts.managerHub = true
	opts.onHub = func(h *chat.SSEHub) { hub = h }
	opts.wrapStore = func(s chat.Store) chat.Store {
		store = &countingStore{Store: s}

		return store
	}

	mux, mgr := newChatFixture(t, opts)
	ctx := t.Context()

	sess, err := mgr.CreateSession(ctx, chat.CreateInput{Title: "t", CreatedBy: "human:web-x"})
	require.NoError(t, err)

	for _, content := range []string{"one", "two", "three"} {
		_, err := mgr.SendUserMessage(ctx, sess.ID, content)
		require.NoError(t, err)
	}

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	return srv, mgr, hub, store, sess
}

// A client that saw seq 1, lost its stream and reconnects after the session
// went cold gets the rows it missed from the store, each once and in order.
func TestStreamChat_ReconnectAfterEndSessionGetsTheMissedRowsOnce(t *testing.T) {
	srv, mgr, hub, _, sess := backfillFixture(t)

	require.NoError(t, mgr.EndSession(t.Context(), sess.ID))

	assert.Equal(t, []int64{2, 3}, streamSeqs(t, srv.URL, hub, sess.ID, 1))
}

func TestStreamChat_CoveredReconnectSkipsTheStore(t *testing.T) {
	srv, _, hub, store, sess := backfillFixture(t)

	before := store.lists.Load()

	assert.Equal(t, []int64{2, 3}, streamSeqs(t, srv.URL, hub, sess.ID, 1))
	assert.Equal(t, before, store.lists.Load(), "the ring covers the reconnect; the store is not read")
}

// The store fills in only the missed rows below the ring's lowest seq, so no
// row is sent twice.
func TestStreamChat_RingBackfillsOnlyWhatItLacks(t *testing.T) {
	tests := []struct {
		name string
		ring []int64 // seqs published into the emptied ring, in order
		want []int64
	}{
		{"ring holds only the newest", []int64{3}, []int64{2, 3}},
		// Publishes follow the append lock's release, so two appenders can
		// publish in the reverse of their seq order.
		{"ring out of order", []int64{3, 2}, []int64{3, 2}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, mgr, hub, _, sess := backfillFixture(t)

			require.NoError(t, mgr.EndSession(t.Context(), sess.ID))

			for _, seq := range tt.ring {
				hub.Publish(sess.ID, chat.SSEEvent{Seq: seq, Role: chat.RoleUser, Content: "ring"})
			}

			assert.Equal(t, tt.want, streamSeqs(t, srv.URL, hub, sess.ID, 1))
		})
	}
}

// TestStreamChat_XAccelBufferingHeader asserts that the chat SSE response
// carries X-Accel-Buffering: no, like /api/events and /api/worker/logs, so a
// buffering reverse proxy passes events through immediately.
func TestStreamChat_XAccelBufferingHeader(t *testing.T) {
	mux, mgr := newChatFixture(t, defaultFixtureOpts())
	sess, err := mgr.CreateSession(context.Background(),
		chat.CreateInput{Title: "", CreatedBy: "human:web-x"})
	require.NoError(t, err)

	srv := httptest.NewServer(mux)
	defer srv.Close()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
		srv.URL+"/api/chats/"+sess.ID+"/stream", nil)
	require.NoError(t, err)

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)

	defer resp.Body.Close()

	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "no", resp.Header.Get("X-Accel-Buffering"))
}

// TestStreamChat_UnknownSession_404 verifies that GET .../stream against a
// session that does not exist returns 404 without creating a hub entry.
// Without the existence check, subscribing would lazily create a per-session
// ring buffer and any GET against an unknown id would grow perSess
// permanently, so the handler validates the session exists before subscribing.
func TestStreamChat_UnknownSession_404(t *testing.T) {
	mux, _ := newChatFixture(t, defaultFixtureOpts())

	// Bounded deadline so the test fails fast if the handler subscribes and
	// blocks instead of returning 404 immediately.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	req := httptest.NewRequest(http.MethodGet, "/api/chats/never-existed/stream", nil).WithContext(ctx)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	assert.Equal(t, http.StatusNotFound, w.Code,
		"streamChat must 404 on unknown session, not silently create a hub entry")
}

func TestListMessages_EmptyEnvelope(t *testing.T) {
	mux, mgr := newChatFixture(t, defaultFixtureOpts())

	sess, err := mgr.CreateSession(context.Background(),
		chat.CreateInput{Title: "t", CreatedBy: "human:web-x"})
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodGet, "/api/chats/"+sess.ID+"/messages", nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var body struct {
		Messages []chat.Message `json:"messages"`
	}
	require.NoError(t, json.NewDecoder(w.Body).Decode(&body))
	assert.NotNil(t, body.Messages, "messages must be [] not null")
	assert.Empty(t, body.Messages)
}

func TestListMessages_FiltersSinceSeqExclusively(t *testing.T) {
	mux, mgr := newChatFixture(t, defaultFixtureOpts())

	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx,
		chat.CreateInput{Title: "t", CreatedBy: "human:web-x"})
	require.NoError(t, err)

	for i := range 5 {
		_, err := mgr.AppendMessage(ctx, sess.ID, chat.RoleAssistantText,
			`{"text":"m`+strconv.Itoa(i)+`"}`)
		require.NoError(t, err)
	}

	req := httptest.NewRequest(http.MethodGet,
		"/api/chats/"+sess.ID+"/messages?since_seq=2", nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var body struct {
		Messages []chat.Message `json:"messages"`
	}
	require.NoError(t, json.NewDecoder(w.Body).Decode(&body))
	require.Len(t, body.Messages, 3)
	assert.Equal(t, int64(3), body.Messages[0].Seq)
	assert.Equal(t, int64(5), body.Messages[2].Seq)
}

func TestListMessages_RespectsLimit(t *testing.T) {
	mux, mgr := newChatFixture(t, defaultFixtureOpts())

	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx,
		chat.CreateInput{Title: "t", CreatedBy: "human:web-x"})
	require.NoError(t, err)

	for i := range 5 {
		_, err := mgr.AppendMessage(ctx, sess.ID, chat.RoleAssistantText,
			`{"text":"m`+strconv.Itoa(i)+`"}`)
		require.NoError(t, err)
	}

	req := httptest.NewRequest(http.MethodGet,
		"/api/chats/"+sess.ID+"/messages?limit=3", nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var body struct {
		Messages []chat.Message `json:"messages"`
	}
	require.NoError(t, json.NewDecoder(w.Body).Decode(&body))
	require.Len(t, body.Messages, 3)
	assert.Equal(t, int64(1), body.Messages[0].Seq, "oldest-first ordering")
	assert.Equal(t, int64(3), body.Messages[2].Seq)
}

func TestListMessages_ClampsLimitToMax(t *testing.T) {
	mux, mgr := newChatFixture(t, defaultFixtureOpts())

	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx,
		chat.CreateInput{Title: "t", CreatedBy: "human:web-x"})
	require.NoError(t, err)

	for range 1001 {
		_, err := mgr.AppendMessage(ctx, sess.ID, chat.RoleAssistantText, `{"text":"m"}`)
		require.NoError(t, err)
	}

	req := httptest.NewRequest(http.MethodGet,
		"/api/chats/"+sess.ID+"/messages?limit=99999", nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var body struct {
		Messages []chat.Message `json:"messages"`
	}
	require.NoError(t, json.NewDecoder(w.Body).Decode(&body))
	assert.Len(t, body.Messages, 1000, "limit must be clamped to maxLimit")
}

func TestListMessages_UnknownSessionReturns404(t *testing.T) {
	mux, _ := newChatFixture(t, defaultFixtureOpts())

	req := httptest.NewRequest(http.MethodGet, "/api/chats/no-such/messages", nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	assert.Equal(t, http.StatusNotFound, w.Code)
}

// seedMessages creates a session with n sequential assistant messages and
// returns its ID.
func seedMessages(t *testing.T, mgr *chat.Manager, n int) string {
	t.Helper()

	ctx := context.Background()
	sess, err := mgr.CreateSession(ctx,
		chat.CreateInput{Title: "t", CreatedBy: "human:web-x"})
	require.NoError(t, err)

	for i := range n {
		_, err := mgr.AppendMessage(ctx, sess.ID, chat.RoleAssistantText,
			`{"text":"m`+strconv.Itoa(i)+`"}`)
		require.NoError(t, err)
	}

	return sess.ID
}

func listMessagesSeqs(t *testing.T, mux http.Handler, path string) []int64 {
	t.Helper()

	req := httptest.NewRequest(http.MethodGet, path, nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, "body: %s", w.Body.String())

	var body struct {
		Messages []chat.Message `json:"messages"`
	}
	require.NoError(t, json.NewDecoder(w.Body).Decode(&body))
	require.NotNil(t, body.Messages, "messages must be [] not null")

	seqs := make([]int64, len(body.Messages))
	for i, m := range body.Messages {
		seqs[i] = m.Seq
	}

	return seqs
}

func TestListMessages_TailReturnsNewestN(t *testing.T) {
	mux, mgr := newChatFixture(t, defaultFixtureOpts())
	id := seedMessages(t, mgr, 30)

	seqs := listMessagesSeqs(t, mux, "/api/chats/"+id+"/messages?tail=1&limit=10")
	assert.Equal(t, []int64{21, 22, 23, 24, 25, 26, 27, 28, 29, 30}, seqs)
}

func TestListMessages_BeforeSeqPagesBackward(t *testing.T) {
	mux, mgr := newChatFixture(t, defaultFixtureOpts())
	id := seedMessages(t, mgr, 30)

	page2 := listMessagesSeqs(t, mux, "/api/chats/"+id+"/messages?before_seq=21&limit=10")
	assert.Equal(t, []int64{11, 12, 13, 14, 15, 16, 17, 18, 19, 20}, page2)

	page3 := listMessagesSeqs(t, mux, "/api/chats/"+id+"/messages?before_seq=11&limit=10")
	assert.Equal(t, []int64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}, page3)

	empty := listMessagesSeqs(t, mux, "/api/chats/"+id+"/messages?before_seq=1&limit=10")
	assert.Empty(t, empty)
}

func TestListMessages_BeforeSeqInvalid(t *testing.T) {
	mux, mgr := newChatFixture(t, defaultFixtureOpts())
	id := seedMessages(t, mgr, 1)

	for _, v := range []string{"0", "-1", "abc", "9223372036854775808"} {
		req := httptest.NewRequest(http.MethodGet,
			"/api/chats/"+id+"/messages?before_seq="+v, nil)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		assert.Equal(t, http.StatusBadRequest, w.Code, "before_seq=%s", v)
	}
}

func TestListMessages_TailInvalid(t *testing.T) {
	mux, mgr := newChatFixture(t, defaultFixtureOpts())
	id := seedMessages(t, mgr, 1)

	for _, v := range []string{"0", "true", "2", "yes"} {
		req := httptest.NewRequest(http.MethodGet,
			"/api/chats/"+id+"/messages?tail="+v, nil)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		assert.Equal(t, http.StatusBadRequest, w.Code, "tail=%s", v)
	}
}

func TestListMessages_ModesMutuallyExclusive(t *testing.T) {
	mux, mgr := newChatFixture(t, defaultFixtureOpts())
	id := seedMessages(t, mgr, 1)

	queries := []string{
		"since_seq=1&before_seq=5",
		"tail=1&since_seq=0",
		"tail=1&before_seq=5",
		"since_seq=1&before_seq=5&tail=1",
	}
	for _, q := range queries {
		req := httptest.NewRequest(http.MethodGet,
			"/api/chats/"+id+"/messages?"+q, nil)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		assert.Equal(t, http.StatusBadRequest, w.Code, "query: %s", q)
	}
}

func TestListMessages_TailClampsLimitToMax(t *testing.T) {
	mux, mgr := newChatFixture(t, defaultFixtureOpts())
	id := seedMessages(t, mgr, 1001)

	seqs := listMessagesSeqs(t, mux, "/api/chats/"+id+"/messages?tail=1&limit=99999")
	require.Len(t, seqs, 1000, "limit must be clamped to maxLimit")
	assert.Equal(t, int64(2), seqs[0], "tail keeps the NEWEST rows when clamped")
	assert.Equal(t, int64(1001), seqs[999])
}

func TestListMessages_TailAndBeforeSeqUnknownSession404(t *testing.T) {
	mux, _ := newChatFixture(t, defaultFixtureOpts())

	for _, q := range []string{"tail=1", "before_seq=5"} {
		req := httptest.NewRequest(http.MethodGet, "/api/chats/no-such/messages?"+q, nil)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		assert.Equal(t, http.StatusNotFound, w.Code, "query: %s", q)
	}
}

func TestSendMessage_TooLong(t *testing.T) {
	mux, mgr := newChatFixture(t, defaultFixtureOpts())
	sess, err := mgr.CreateSession(context.Background(),
		chat.CreateInput{Title: "", CreatedBy: "human:web-x"})
	require.NoError(t, err)

	long := make([]byte, 8193)
	for i := range long {
		long[i] = 'x'
	}

	body, _ := json.Marshal(map[string]string{"content": string(long)})
	req := httptest.NewRequest(http.MethodPost, "/api/chats/"+sess.ID+"/messages",
		bytes.NewReader(body))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	assert.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
}

func TestCreateChat_Model_RoundTrip(t *testing.T) {
	t.Parallel()
	mux, _ := newChatFixture(t, defaultFixtureOpts())
	body := `{"title":"x","project":"p","model":"claude-sonnet-4-6"}`
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, jsonReq(t, "POST", "/api/chats", body))
	require.Equal(t, 201, rec.Code)

	var sess chat.Session
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &sess))
	require.Equal(t, "claude-sonnet-4-6", sess.Model)
}

// TestCreateChat_NoBackend_AcceptsAnyModel verifies that with no chat backend
// configured there is no catalog to validate against: any model slug is
// accepted at create time and stored verbatim. Sends fail at open time via
// the disabled-backend stub instead.
func TestCreateChat_NoBackend_AcceptsAnyModel(t *testing.T) {
	t.Parallel()
	mux, _ := newChatFixture(t, defaultFixtureOpts())
	body := `{"title":"x","project":"p","model":"gpt-5"}`
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, jsonReq(t, "POST", "/api/chats", body))
	require.Equal(t, 201, rec.Code, "body=%s", rec.Body.String())

	var sess chat.Session
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &sess))
	require.Equal(t, "gpt-5", sess.Model)
}

// openRouterFixtureOpts builds fixtureOpts with the dedicated chat backend
// enabled + keyed, a default OpenRouter slug and the catalog labelled
// "openrouter", as llm_endpoint.type "openrouter" with a chat backend wires
// it. Without opts.models the list cannot be loaded.
func openRouterFixtureOpts() fixtureOpts {
	return fixtureOpts{
		chatBackendCfg: &config.ChatBackendConfig{
			APIKey:       "chat-backend-hmac-key-0123456789ab",
			DefaultModel: "anthropic/claude-sonnet-4",
		},
		modelSource: "openrouter",
	}
}

// TestListModels_NoBackendFallsBackToEndpointSource verifies the no-backend
// fallback: with no chat backend configured (nil entry) and no endpoint
// picker wired, listModels serves an empty endpoint-source response so the
// picker renders nothing.
func TestListModels_NoBackendFallsBackToEndpointSource(t *testing.T) {
	t.Parallel()
	mux, _ := newChatFixture(t, defaultFixtureOpts())
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/chats/models", nil))
	require.Equal(t, 200, rec.Code)

	var body struct {
		Source  string            `json:"source"`
		Models  []json.RawMessage `json:"models"`
		Default string            `json:"default"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, "endpoint", body.Source)
	require.Empty(t, body.Default)
	require.NotNil(t, body.Models, "models must be [] not null")
	require.Empty(t, body.Models)
}

// TestListModels_ChatBackendWithoutCatalog: an enabled chat backend with no
// model catalog (llm_endpoint.type unset) has no list, so the picker gets the
// empty endpoint answer and create accepts a model without checking it.
func TestListModels_ChatBackendWithoutCatalog(t *testing.T) {
	t.Parallel()

	opts := openRouterFixtureOpts()
	opts.modelSource = ""
	mux, _ := newChatFixture(t, opts)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/chats/models", nil))
	require.Equal(t, 200, rec.Code)

	var body struct {
		Source     string            `json:"source"`
		Models     []json.RawMessage `json:"models"`
		Default    string            `json:"default"`
		FetchError string            `json:"fetch_error"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, "endpoint", body.Source)
	assert.Empty(t, body.Default)
	assert.Empty(t, body.FetchError)
	assert.NotNil(t, body.Models, "models must be [] not null")
	assert.Empty(t, body.Models)

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, jsonReq(t, "POST", "/api/chats", `{"title":"x","project":"p","model":"vendor/unlisted"}`))
	require.Equal(t, http.StatusCreated, rec.Code, "body=%s", rec.Body.String())

	var sess chat.Session
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &sess))
	assert.Equal(t, "vendor/unlisted", sess.Model)
}

// openRouterListBody is an OpenRouter /models answer: a model the old vendor
// screen dropped (qwen), the openrouter/auto router at OpenRouter's -1 price,
// and a model without tool support.
const openRouterListBody = `{"data":[
	{"id":"qwen/qwen3-coder","context_length":262144,
	 "pricing":{"prompt":"0.0000002","completion":"0.0000008"},"supported_parameters":["tools","temperature"]},
	{"id":"openrouter/auto","context_length":2000000,
	 "pricing":{"prompt":"-1","completion":"-1"},"supported_parameters":["tools"]},
	{"id":"anthropic/claude-sonnet-5.5","context_length":1000000,
	 "pricing":{"prompt":"0.000003","completion":"0.000015"},"supported_parameters":["tools"]},
	{"id":"openai/gpt-image-2","context_length":32000,
	 "pricing":{"prompt":"0.00001","completion":"0.00004"},"supported_parameters":["temperature"]}
]}`

// openRouterBuilder is a catalog Builder on a stub OpenRouter /models that
// answers body, or 502 when body is empty.
func openRouterBuilder(t *testing.T, body string) *modelcatalog.Builder {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if body == "" {
			w.WriteHeader(http.StatusBadGateway)

			return
		}

		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)

	return modelcatalog.NewBuilder(time.Hour, modelcatalog.WithOpenRouterURL(srv.URL))
}

// The picker offers every tool-capable model the gateway serves, unscreened,
// and the create-time check accepts exactly those.
func TestListModels_OpenRouterServesTheToolCapableList(t *testing.T) {
	t.Parallel()

	opts := openRouterFixtureOpts()
	opts.models = openRouterBuilder(t, openRouterListBody)
	mux, _ := newChatFixture(t, opts)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/chats/models", nil))
	require.Equal(t, http.StatusOK, rec.Code)

	var resp struct {
		Source     string           `json:"source"`
		Models     []chatModelEntry `json:"models"`
		Default    string           `json:"default"`
		FetchError string           `json:"fetch_error"`
	}
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&resp))
	assert.Equal(t, "openrouter", resp.Source)
	assert.Equal(t, "anthropic/claude-sonnet-4", resp.Default)
	assert.Empty(t, resp.FetchError)
	assert.Equal(t, []chatModelEntry{
		{ID: "anthropic/claude-sonnet-5.5", Label: "anthropic/claude-sonnet-5.5", MaxTokens: 1_000_000},
		{ID: "openrouter/auto", Label: "openrouter/auto", MaxTokens: 2_000_000},
		{ID: "qwen/qwen3-coder", Label: "qwen/qwen3-coder", MaxTokens: 262144},
	}, resp.Models)

	tests := []struct {
		model    string
		wantCode int
	}{
		{"qwen/qwen3-coder", http.StatusCreated},
		{"openrouter/auto", http.StatusCreated},
		{"openai/gpt-image-2", http.StatusBadRequest},
		{"anthropic/claude-sonet-4.5", http.StatusBadRequest},
	}

	for _, tt := range tests {
		t.Run(tt.model, func(t *testing.T) {
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, jsonReq(t, http.MethodPost, "/api/chats",
				`{"title":"t","project":"alpha","model":"`+tt.model+`"}`))
			require.Equal(t, tt.wantCode, rec.Code, rec.Body.String())

			if tt.wantCode != http.StatusCreated {
				assert.Contains(t, rec.Body.String(), ErrCodeInvalidModel)
			}
		})
	}
}

func TestCreateChat_OpenRouter_EmptyModelFallsBackToBackendDefault(t *testing.T) {
	t.Parallel()
	mux, _ := newChatFixture(t, openRouterFixtureOpts())
	body := `{"title":"x","project":"p"}`
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, jsonReq(t, "POST", "/api/chats", body))
	require.Equal(t, 201, rec.Code, "body=%s", rec.Body.String())

	var sess chat.Session
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &sess))
	require.Equal(t, "anthropic/claude-sonnet-4", sess.Model)
}

// endpointList is a stub endpoint list holding the given models.
func endpointList(ids ...string) *stubModelLister {
	models := make([]modelcatalog.Model, len(ids))
	for i, id := range ids {
		models[i] = modelcatalog.Model{ID: id, Priced: true}
	}

	return &stubModelLister{models: models}
}

// Both endpoint-side sources check a new chat's model against the list.
func TestCreateChat_ChecksTheEndpointList(t *testing.T) {
	t.Parallel()

	sources := []struct {
		name string
		opts func() fixtureOpts
	}{
		{"openrouter", openRouterFixtureOpts},
		{"endpoint", func() fixtureOpts { return fixtureOpts{modelSource: "endpoint"} }},
	}

	tests := []struct {
		name     string
		model    string
		wantCode int
	}{
		{"listed model", "model-a", http.StatusCreated},
		{"unlisted model", "model-b", http.StatusBadRequest},
	}

	for _, src := range sources {
		for _, tt := range tests {
			t.Run(src.name+"/"+tt.name, func(t *testing.T) {
				t.Parallel()

				opts := src.opts()
				opts.models = endpointList("model-a")
				mux, _ := newChatFixture(t, opts)

				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, jsonReq(t, http.MethodPost, "/api/chats",
					`{"title":"t","project":"alpha","model":"`+tt.model+`"}`))
				require.Equal(t, tt.wantCode, rec.Code, rec.Body.String())

				if tt.wantCode != http.StatusCreated {
					assert.Contains(t, rec.Body.String(), ErrCodeInvalidModel)
					assert.Contains(t, rec.Body.String(), tt.model)

					return
				}

				var sess chat.Session
				require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &sess))
				assert.Equal(t, tt.model, sess.Model)
			})
		}
	}
}

func TestCreateChat_ArchitectDefaultSkipsCatalogValidation(t *testing.T) {
	t.Parallel()

	opts := architectFixtureOpts()
	opts.modelSource = "endpoint"
	opts.models = endpointList("model-a")

	tests := []struct {
		name     string
		model    string
		wantCode int
	}{
		{"architect default absent from the catalog", "arch/default", http.StatusCreated},
		{"other model absent from the catalog", "arch/other", http.StatusBadRequest},
		{"other model in the catalog", "model-a", http.StatusCreated},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			mux, _ := newChatFixture(t, opts)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, jsonReq(t, http.MethodPost, "/api/chats",
				`{"kind":"architect","projects":["alpha"],"model":"`+tt.model+`"}`))
			assert.Equal(t, tt.wantCode, rec.Code, rec.Body.String())
		})
	}

	t.Run("a chat session still validates the architect default", func(t *testing.T) {
		t.Parallel()

		mux, _ := newChatFixture(t, opts)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, jsonReq(t, http.MethodPost, "/api/chats",
			`{"project":"alpha","model":"arch/default"}`))
		assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	})
}

// An install without a chat backend still lists and checks the catalog for
// blueprints, on either gateway.
func TestChatsModels_ArchitectOnlyInstallUsesTheCatalog(t *testing.T) {
	t.Parallel()

	for _, source := range []string{"openrouter", "endpoint"} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()

			opts := architectFixtureOpts()
			opts.modelSource = source
			opts.models = endpointList("model-a")
			mux, _ := newChatFixture(t, opts)

			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/chats/models?kind=architect", nil))
			require.Equal(t, http.StatusOK, rec.Code)

			var body modelsBody
			require.NoError(t, json.NewDecoder(rec.Body).Decode(&body))
			assert.Equal(t, source, body.Source)
			assert.Equal(t, "arch/default", body.ArchitectDefault)
			assert.Equal(t, []chatModelEntry{{ID: "model-a", Label: "model-a"}}, body.Models)

			for model, wantCode := range map[string]int{"model-a": http.StatusCreated, "arch/other": http.StatusBadRequest} {
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, jsonReq(t, http.MethodPost, "/api/chats",
					`{"kind":"architect","projects":["alpha"],"model":"`+model+`"}`))
				assert.Equal(t, wantCode, rec.Code, "%s: %s", model, rec.Body.String())
			}
		})
	}
}

// A list that is empty or cannot be loaded (cold start, gateway outage, no
// catalog) never blocks a new chat.
func TestCreateChat_NoListFailsOpen(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		source string
		models modelLister
	}{
		{"endpoint: empty list", "endpoint", &stubModelLister{models: []modelcatalog.Model{}}},
		{"endpoint: list cannot be loaded", "endpoint", &stubModelLister{err: errors.New("endpoint unexpected status 502")}},
		{"openrouter: list cannot be loaded", "", openRouterBuilder(t, "")},
		{"openrouter: no catalog", "", nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			opts := openRouterFixtureOpts()
			opts.modelSource = tt.source
			opts.models = tt.models
			mux, _ := newChatFixture(t, opts)

			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, jsonReq(t, http.MethodPost, "/api/chats", `{"title":"t","project":"alpha","model":"model-b"}`))
			require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())

			var sess chat.Session
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &sess))
			assert.Equal(t, "model-b", sess.Model)
		})
	}
}

func TestClearChat_Success(t *testing.T) {
	mux, mgr, _ := newChatFixtureWithBackend(t, defaultFixtureOpts())
	// Wrap with csrfGuard so the success path exercises the same gate the
	// production router uses; the bare mux would otherwise skip it.
	h := csrfGuard(mux)

	sess, err := mgr.CreateSession(context.Background(),
		chat.CreateInput{Title: "t", CreatedBy: "human:web-x"})
	require.NoError(t, err)

	// Open the session so the backend container is active. ClearContext now
	// requires an active or warm-idle session.
	_, err = mgr.OpenSession(context.Background(), sess.ID)
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodPost, "/api/chats/"+sess.ID+"/clear",
		bytes.NewBufferString(`{}`))
	req.Header.Set("X-Requested-With", "contextmatrix")

	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	require.Equal(t, http.StatusAccepted, w.Code, "body=%s", w.Body.String())

	// Divider row was persisted with kind=divider and the canonical marker.
	msgs, err := mgr.ListMessages(context.Background(), sess.ID, 0, 100)
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	assert.Equal(t, chat.RoleSystem, msgs[0].Role)
	assert.Equal(t, chat.ContextClearedMarker, msgs[0].Content)
	assert.Equal(t, chat.EventKindDivider, msgs[0].Kind,
		"persisted divider row must carry kind so REST bootstrap renders the rule on reload")
}

func TestClearChat_MissingCSRF(t *testing.T) {
	mux, mgr, _ := newChatFixtureWithBackend(t, defaultFixtureOpts())
	h := csrfGuard(mux)

	sess, err := mgr.CreateSession(context.Background(),
		chat.CreateInput{Title: "t", CreatedBy: "human:web-x"})
	require.NoError(t, err)

	// CSRF check runs before the handler body, so the session state does not
	// matter for this test. Open anyway to be consistent with the happy path.
	_, err = mgr.OpenSession(context.Background(), sess.ID)
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodPost, "/api/chats/"+sess.ID+"/clear",
		bytes.NewBufferString(`{}`))
	// Intentionally omit X-Requested-With.

	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	assert.Equal(t, http.StatusForbidden, w.Code)
}

func TestClearChat_NotFound(t *testing.T) {
	mux, _, _ := newChatFixtureWithBackend(t, defaultFixtureOpts())

	req := httptest.NewRequest(http.MethodPost, "/api/chats/no-such/clear",
		bytes.NewBufferString(`{}`))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestClearChat_BackendFailure(t *testing.T) {
	mux, mgr, backend := newChatFixtureWithBackend(t, defaultFixtureOpts())

	sess, err := mgr.CreateSession(context.Background(),
		chat.CreateInput{Title: "t", CreatedBy: "human:web-x"})
	require.NoError(t, err)

	// Open the session so it is active, then arm the send error for /clear.
	_, err = mgr.OpenSession(context.Background(), sess.ID)
	require.NoError(t, err)

	backend.sendErr = errors.New("backend unreachable")

	req := httptest.NewRequest(http.MethodPost, "/api/chats/"+sess.ID+"/clear",
		bytes.NewBufferString(`{}`))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadGateway, w.Code, "body=%s", w.Body.String())

	var apiErr APIError

	require.NoError(t, json.NewDecoder(w.Body).Decode(&apiErr))
	assert.Equal(t, ErrCodeBackendUnavailable, apiErr.Code)
	assert.Equal(t, "clear_failed", apiErr.Details, "body must carry detail=clear_failed for /clear step failure")
}

// TestClearChat_ColdSession asserts that POST .../clear returns 409
// WORKER_NOT_RUNNING when the target session is cold (no running container).
func TestClearChat_ColdSession(t *testing.T) {
	mux, mgr, _ := newChatFixtureWithBackend(t, defaultFixtureOpts())

	sess, err := mgr.CreateSession(context.Background(),
		chat.CreateInput{Title: "t", CreatedBy: "human:web-x"})
	require.NoError(t, err)

	// Session is cold - do NOT open it.
	req := httptest.NewRequest(http.MethodPost, "/api/chats/"+sess.ID+"/clear",
		bytes.NewBufferString(`{}`))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	require.Equal(t, http.StatusConflict, w.Code, "body=%s", w.Body.String())

	var apiErr APIError
	require.NoError(t, json.NewDecoder(w.Body).Decode(&apiErr))
	assert.Equal(t, ErrCodeWorkerNotRunning, apiErr.Code)
}

// TestClearChat_BackendFailure_TranscriptUntouched asserts that when the backend
// /clear call fails (502 path) the transcript remains empty - no rows were
// persisted and no divider was inserted.
func TestClearChat_BackendFailure_TranscriptUntouched(t *testing.T) {
	mux, mgr, backend := newChatFixtureWithBackend(t, defaultFixtureOpts())

	sess, err := mgr.CreateSession(context.Background(),
		chat.CreateInput{Title: "t", CreatedBy: "human:web-x"})
	require.NoError(t, err)

	// Open the session so it is active.
	_, err = mgr.OpenSession(context.Background(), sess.ID)
	require.NoError(t, err)

	// Arm the backend to fail on /clear.
	backend.sendErr = errors.New("backend unreachable")

	req := httptest.NewRequest(http.MethodPost, "/api/chats/"+sess.ID+"/clear",
		bytes.NewBufferString(`{}`))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadGateway, w.Code, "body=%s", w.Body.String())

	// Transcript must be completely untouched: no rows, no phase flips.
	msgs, err := mgr.ListMessages(context.Background(), sess.ID, 0, 100)
	require.NoError(t, err)
	assert.Empty(t, msgs,
		"transcript must remain empty when the backend /clear call fails")
}

func TestListModelsEndpointSource(t *testing.T) {
	t.Parallel()

	h := &chatHandlers{
		modelSource: "endpoint",
		models:      &stubModelLister{models: []modelcatalog.Model{{ID: "model-a", ContextWindow: 200000, Priced: true}}},
		orDefault:   "model-a",
		llmChannel:  llmchanneltest.EndpointOnly(nil),
	}

	rec := httptest.NewRecorder()
	h.listModels(rec, httptest.NewRequest(http.MethodGet, "/api/chats/models", nil))

	var resp struct {
		Source  string           `json:"source"`
		Models  []chatModelEntry `json:"models"`
		Default string           `json:"default"`
	}
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&resp))
	assert.Equal(t, "endpoint", resp.Source)
	assert.Equal(t, "model-a", resp.Default)
	assert.Equal(t, []chatModelEntry{{ID: "model-a", Label: "model-a", MaxTokens: 200000}}, resp.Models)
}

// A list that cannot be loaded is reported in fetch_error, not as a bare
// empty list.
func TestListModelsSurfacesFetchError(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		source     string
		models     modelLister
		wantSource string
	}{
		{"endpoint", "endpoint", &stubModelLister{err: errors.New("upstream unavailable")}, "endpoint"},
		{"openrouter", "openrouter", openRouterBuilder(t, ""), "openrouter"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			opts := openRouterFixtureOpts()
			opts.modelSource = tt.source
			opts.models = tt.models
			mux, _ := newChatFixture(t, opts)

			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/chats/models", nil))
			require.Equal(t, 200, rec.Code)

			var body struct {
				Source     string            `json:"source"`
				Models     []json.RawMessage `json:"models"`
				Default    string            `json:"default"`
				FetchError string            `json:"fetch_error"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
			assert.Equal(t, tt.wantSource, body.Source)
			assert.Equal(t, "anthropic/claude-sonnet-4", body.Default)
			assert.NotEmpty(t, body.FetchError)
			assert.NotNil(t, body.Models, "models must be [] not null")
			assert.Empty(t, body.Models)
		})
	}
}

func architectFixtureOpts() fixtureOpts {
	return fixtureOpts{architectBackendCfg: &config.ArchitectBackendConfig{
		URL: "http://architect:9094", APIKey: strings.Repeat("a", 32), DefaultModel: "arch/default",
	}}
}

func TestCreateChat_ArchitectKind(t *testing.T) {
	mux, _ := newChatFixture(t, architectFixtureOpts())

	req := jsonReq(t, http.MethodPost, "/api/chats",
		`{"kind":"architect","projects":["alpha","beta"],"mode":"auto","cost_cap_usd":4.5}`)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())

	var sess chat.Session
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &sess))
	assert.Equal(t, chat.KindArchitect, sess.Kind)
	assert.Equal(t, "auto", sess.Mode)
	assert.Equal(t, []string{"alpha", "beta"}, sess.Workspace)
	assert.InDelta(t, 4.5, sess.CostCapUSD, 1e-9)
	assert.Empty(t, sess.Model, "architect model defaults at cold open, not at create")
}

func TestCreateChat_PlainLanguage(t *testing.T) {
	mux, _ := newChatFixture(t, architectFixtureOpts())

	for name, tc := range map[string]struct {
		body string
		want bool
	}{
		"blueprint on":  {`{"kind":"architect","projects":["alpha"],"plain_language":true}`, true},
		"blueprint off": {`{"kind":"architect","projects":["alpha"]}`, false},
		"chat":          {`{"plain_language":true}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, jsonReq(t, http.MethodPost, "/api/chats", tc.body))
			require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())

			var sess chat.Session
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &sess))
			assert.Equal(t, tc.want, sess.PlainLanguage)
		})
	}
}

func TestCreateChat_ArchitectInvalidInput(t *testing.T) {
	mux, _ := newChatFixture(t, architectFixtureOpts())

	for name, body := range map[string]string{
		"no projects":     `{"kind":"architect"}`,
		"unknown project": `{"kind":"architect","projects":["nope"]}`,
		"bad mode":        `{"kind":"architect","projects":["alpha"],"mode":"turbo"}`,
		"unknown kind":    `{"kind":"planner"}`,
	} {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, jsonReq(t, http.MethodPost, "/api/chats", body))
			assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
			assert.Contains(t, rec.Body.String(), "INVALID_CHAT_INPUT")
			assert.NotContains(t, rec.Body.String(), "no such project", "the store's lookup error stays out of the response")
		})
	}
}

func TestCreateChat_ArchitectUnavailable(t *testing.T) {
	mux, _ := newChatFixture(t, defaultFixtureOpts())

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, jsonReq(t, http.MethodPost, "/api/chats", `{"kind":"architect","projects":["alpha"]}`))
	assert.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "CHAT_KIND_UNAVAILABLE")
}

func TestListChats_FilterByKind(t *testing.T) {
	mux, _ := newChatFixture(t, architectFixtureOpts())

	for _, body := range []string{`{"title":"c"}`, `{"kind":"architect","projects":["alpha"]}`} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, jsonReq(t, http.MethodPost, "/api/chats", body))
		require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	}

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, jsonReq(t, http.MethodGet, "/api/chats?kind=architect", ""))
	require.Equal(t, http.StatusOK, rec.Code)

	var got []chat.Session
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.Len(t, got, 1)
	assert.Equal(t, chat.KindArchitect, got[0].Kind)
}

func TestSendMessage_RoundReplyReachesTheArchitect(t *testing.T) {
	var arch *chatStubBackend

	opts := architectFixtureOpts()
	opts.onArchitect = func(s *chatStubBackend) { arch = s }
	mux, mgr := newChatFixture(t, opts)

	bp, err := mgr.CreateSession(context.Background(),
		chat.CreateInput{Kind: chat.KindArchitect, Projects: []string{"alpha"}, CreatedBy: "human:web-x"})
	require.NoError(t, err)

	body := `{"content":"Sent 2 of 3 answers; the rest later.","round":{"prompt_id":"round:1",` +
		`"answers":[{"number":1,"option":2},{"number":2,"text":"Loki only"}],"decisions":[{"id":"A1","accept":false}]}}`
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, jsonReq(t, http.MethodPost, "/api/chats/"+bp.ID+"/messages", body))
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())

	sent := arch.sentPayloads()
	require.Len(t, sent, 1)
	assert.Equal(t, "Sent 2 of 3 answers; the rest later.", sent[0].Content)
	assert.Equal(t, &protocol.RoundReply{
		PromptID:  "round:1",
		Answers:   []protocol.RoundAnswer{{Number: 1, Option: 2}, {Number: 2, Text: "Loki only"}},
		Decisions: []protocol.AssumptionDecision{{ID: "A1", Accept: false}},
	}, sent[0].Round)
}

func TestSendMessage_RoundReplyOnAChatSessionIsRefused(t *testing.T) {
	mux, mgr, backend := newChatFixtureWithBackend(t, defaultFixtureOpts())

	sess, err := mgr.CreateSession(context.Background(), chat.CreateInput{CreatedBy: "human:web-x"})
	require.NoError(t, err)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, jsonReq(t, http.MethodPost, "/api/chats/"+sess.ID+"/messages",
		`{"content":"x","round":{"prompt_id":"round:1","answers":[{"number":1,"option":1}]}}`))
	assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	assert.Empty(t, backend.sentPayloads())
}

func TestSendMessage_MalformedRoundIsRefusedBeforeSending(t *testing.T) {
	var arch *chatStubBackend

	opts := architectFixtureOpts()
	opts.onArchitect = func(s *chatStubBackend) { arch = s }
	mux, mgr := newChatFixture(t, opts)

	bp, err := mgr.CreateSession(context.Background(),
		chat.CreateInput{Kind: chat.KindArchitect, Projects: []string{"alpha"}, CreatedBy: "human:web-x"})
	require.NoError(t, err)

	for name, round := range map[string]string{
		"no prompt id":         `{"answers":[{"number":1,"option":1}]}`,
		"zero question":        `{"prompt_id":"round:1","answers":[{"number":0,"option":1}]}`,
		"negative option":      `{"prompt_id":"round:1","answers":[{"number":1,"option":-1}]}`,
		"blank own answer":     `{"prompt_id":"round:1","answers":[{"number":1,"text":"  "}]}`,
		"oversized own answer": `{"prompt_id":"round:1","answers":[{"number":1,"text":"` + strings.Repeat("x", 32*1024+1) + `"}]}`,
		"decision without id":  `{"prompt_id":"round:1","decisions":[{"accept":true}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, jsonReq(t, http.MethodPost, "/api/chats/"+bp.ID+"/messages",
				`{"content":"x","round":`+round+`}`))
			assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
		})
	}

	assert.Empty(t, arch.sentPayloads())
}

func TestSendMessage_RoundChatReachesTheArchitectAsAPlainMessage(t *testing.T) {
	var arch *chatStubBackend

	opts := architectFixtureOpts()
	opts.onArchitect = func(s *chatStubBackend) { arch = s }
	mux, mgr := newChatFixture(t, opts)

	bp, err := mgr.CreateSession(context.Background(),
		chat.CreateInput{Kind: chat.KindArchitect, Projects: []string{"alpha"}, CreatedBy: "human:web-x"})
	require.NoError(t, err)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, jsonReq(t, http.MethodPost, "/api/chats/"+bp.ID+"/messages",
		`{"content":"Why not Helm?","round_chat":"round:2"}`))
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())

	sent := arch.sentPayloads()
	require.Len(t, sent, 1)
	assert.Equal(t, "Why not Helm?", sent[0].Content)
	assert.Nil(t, sent[0].Round, "the architect takes a plain message while a round is open as chat about it")

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, jsonReq(t, http.MethodGet, "/api/chats/"+bp.ID+"/messages", ""))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var got struct {
		Messages []chat.Message `json:"messages"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.Len(t, got.Messages, 1)
	assert.Equal(t, chat.RoleUser, got.Messages[0].Role)
	assert.Equal(t, "Why not Helm?", got.Messages[0].Content)
	assert.Equal(t, chat.EventKindRoundChat, got.Messages[0].Kind)
}

func TestSendMessage_MalformedRoundChatIsRefusedBeforeSending(t *testing.T) {
	var arch *chatStubBackend

	opts := architectFixtureOpts()
	opts.onArchitect = func(s *chatStubBackend) { arch = s }
	mux, mgr := newChatFixture(t, opts)

	bp, err := mgr.CreateSession(context.Background(),
		chat.CreateInput{Kind: chat.KindArchitect, Projects: []string{"alpha"}, CreatedBy: "human:web-x"})
	require.NoError(t, err)

	for name, body := range map[string]string{
		"beside a round": `{"content":"x","round_chat":"round:1",` +
			`"round":{"prompt_id":"round:1","answers":[{"number":1,"option":1}]}}`,
		"a gate id":       `{"content":"x","round_chat":"gate:sign-off:v2"}`,
		"no round number": `{"content":"x","round_chat":"round:"}`,
		"round zero":      `{"content":"x","round_chat":"round:0"}`,
		"padded number":   `{"content":"x","round_chat":"round:01"}`,
	} {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, jsonReq(t, http.MethodPost, "/api/chats/"+bp.ID+"/messages", body))
			assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
		})
	}

	assert.Empty(t, arch.sentPayloads())
}

func TestSendMessage_RoundChatOnAChatSessionIsRefused(t *testing.T) {
	mux, mgr, backend := newChatFixtureWithBackend(t, defaultFixtureOpts())

	sess, err := mgr.CreateSession(context.Background(), chat.CreateInput{CreatedBy: "human:web-x"})
	require.NoError(t, err)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, jsonReq(t, http.MethodPost, "/api/chats/"+sess.ID+"/messages",
		`{"content":"x","round_chat":"round:1"}`))
	assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	assert.Empty(t, backend.sentPayloads())
}

func TestSendMessage_MockupReplyReachesTheArchitect(t *testing.T) {
	var arch *chatStubBackend

	opts := architectFixtureOpts()
	opts.onArchitect = func(s *chatStubBackend) { arch = s }
	mux, mgr := newChatFixture(t, opts)

	bp, err := mgr.CreateSession(context.Background(),
		chat.CreateInput{Kind: chat.KindArchitect, Projects: []string{"alpha"}, CreatedBy: "human:web-x"})
	require.NoError(t, err)

	body := `{"content":"Use this design (rev 2)","mockup":{"prompt_id":"mockup:1","revision":2,` +
		`"action":"use","settings":{"layout":"cards","group":"on"}}}`
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, jsonReq(t, http.MethodPost, "/api/chats/"+bp.ID+"/messages", body))
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())

	sent := arch.sentPayloads()
	require.Len(t, sent, 1)
	assert.Equal(t, &protocol.MockupReply{
		PromptID: "mockup:1", Revision: 2, Action: protocol.MockupUse,
		Settings: map[string]string{"layout": "cards", "group": "on"},
	}, sent[0].Mockup)
	assert.Nil(t, sent[0].Round)
}

func TestSendMessage_MalformedMockupIsRefusedBeforeSending(t *testing.T) {
	var arch *chatStubBackend

	opts := architectFixtureOpts()
	opts.onArchitect = func(s *chatStubBackend) { arch = s }
	mux, mgr := newChatFixture(t, opts)

	bp, err := mgr.CreateSession(context.Background(),
		chat.CreateInput{Kind: chat.KindArchitect, Projects: []string{"alpha"}, CreatedBy: "human:web-x"})
	require.NoError(t, err)

	thirteen := make([]string, 0, 13)
	for i := range 13 {
		thirteen = append(thirteen, fmt.Sprintf(`"s%d":"on"`, i))
	}

	valid := `{"prompt_id":"mockup:1","revision":2,"action":"use"}`

	cases := map[string]string{
		"no prompt id":        `{"content":"x","mockup":{"revision":2,"action":"use"}}`,
		"blank prompt id":     `{"content":"x","mockup":{"prompt_id":"  ","revision":2,"action":"use"}}`,
		"zero revision":       `{"content":"x","mockup":{"prompt_id":"mockup:1","revision":0,"action":"use"}}`,
		"unknown action":      `{"content":"x","mockup":{"prompt_id":"mockup:1","revision":2,"action":"approve"}}`,
		"skip with settings":  `{"content":"x","mockup":{"prompt_id":"mockup:1","revision":2,"action":"skip","settings":{"layout":"rows"}}}`,
		"bad setting id":      `{"content":"x","mockup":{"prompt_id":"mockup:1","revision":2,"action":"use","settings":{"Layout":"rows"}}}`,
		"bad setting value":   `{"content":"x","mockup":{"prompt_id":"mockup:1","revision":2,"action":"use","settings":{"layout":"Rows!"}}}`,
		"thirteen settings":   `{"content":"x","mockup":{"prompt_id":"mockup:1","revision":2,"action":"use","settings":{` + strings.Join(thirteen, ",") + `}}}`,
		"beside a round":      `{"content":"x","mockup":` + valid + `,"round":{"prompt_id":"round:1"}}`,
		"beside a round chat": `{"content":"x","mockup":` + valid + `,"round_chat":"round:1"}`,
	}

	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, jsonReq(t, http.MethodPost, "/api/chats/"+bp.ID+"/messages", body))
			assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
		})
	}

	assert.Empty(t, arch.sentPayloads())
}

func TestSendMessage_MockupOnAChatSessionIsRefused(t *testing.T) {
	mux, mgr, backend := newChatFixtureWithBackend(t, defaultFixtureOpts())

	sess, err := mgr.CreateSession(context.Background(), chat.CreateInput{CreatedBy: "human:web-x"})
	require.NoError(t, err)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, jsonReq(t, http.MethodPost, "/api/chats/"+sess.ID+"/messages",
		`{"content":"x","mockup":{"prompt_id":"mockup:1","revision":1,"action":"chat"}}`))
	assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	assert.Empty(t, backend.sentPayloads())
}

func TestSetCostCap_SendsTheCommandAndReturnsTheSession(t *testing.T) {
	var arch *chatStubBackend

	opts := architectFixtureOpts()
	opts.onArchitect = func(s *chatStubBackend) { arch = s }
	mux, mgr := newChatFixture(t, opts)

	bp, err := mgr.CreateSession(context.Background(),
		chat.CreateInput{Kind: chat.KindArchitect, Projects: []string{"alpha"}, CostCapUSD: 2, CreatedBy: "human:web-x"})
	require.NoError(t, err)

	for _, tc := range []struct {
		body    string
		content string
		want    float64
	}{
		{`{"cost_cap_usd":4.5}`, "cap 4.5", 4.5},
		{`{"cost_cap_usd":0}`, "cap off", 0},
	} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, jsonReq(t, http.MethodPost, "/api/chats/"+bp.ID+"/cap", tc.body))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

		var got chat.Session
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
		assert.InDelta(t, tc.want, got.CostCapUSD, 1e-9)

		sent := arch.sentPayloads()
		assert.Equal(t, tc.content, sent[len(sent)-1].Content)
	}

	msgs, err := mgr.ListMessages(context.Background(), bp.ID, 0, 10)
	require.NoError(t, err)
	require.Len(t, msgs, 2)
	assert.Equal(t, chat.EventKindCommand, msgs[0].Kind)
}

func TestSetCostCap_Refusals(t *testing.T) {
	var arch *chatStubBackend

	opts := architectFixtureOpts()
	opts.onArchitect = func(s *chatStubBackend) { arch = s }
	mux, mgr, backend := newChatFixtureWithBackend(t, opts)

	bp, err := mgr.CreateSession(context.Background(),
		chat.CreateInput{Kind: chat.KindArchitect, Projects: []string{"alpha"}, CostCapUSD: 2, CreatedBy: "human:web-x"})
	require.NoError(t, err)

	plain, err := mgr.CreateSession(context.Background(), chat.CreateInput{CreatedBy: "human:web-x"})
	require.NoError(t, err)

	for name, tc := range map[string]struct {
		id, body string
		status   int
		code     string
	}{
		"field absent":   {bp.ID, `{}`, http.StatusBadRequest, ErrCodeBadRequest},
		"negative":       {bp.ID, `{"cost_cap_usd":-1}`, http.StatusBadRequest, ErrCodeInvalidChatInput},
		"rounds to zero": {bp.ID, `{"cost_cap_usd":0.004}`, http.StatusBadRequest, ErrCodeInvalidChatInput},
		"above ceiling":  {bp.ID, `{"cost_cap_usd":1000000.01}`, http.StatusBadRequest, ErrCodeInvalidChatInput},
		"huge":           {bp.ID, `{"cost_cap_usd":1e307}`, http.StatusBadRequest, ErrCodeInvalidChatInput},
		"chat session":   {plain.ID, `{"cost_cap_usd":4}`, http.StatusBadRequest, ErrCodeInvalidChatInput},
		"unknown id":     {"nope", `{"cost_cap_usd":4}`, http.StatusNotFound, ErrCodeChatNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, jsonReq(t, http.MethodPost, "/api/chats/"+tc.id+"/cap", tc.body))
			assert.Equal(t, tc.status, rec.Code, rec.Body.String())
			assert.Contains(t, rec.Body.String(), tc.code)
		})
	}

	assert.Empty(t, backend.sentPayloads())

	if arch != nil {
		assert.Empty(t, arch.sentPayloads())
	}

	got, err := mgr.GetSession(context.Background(), bp.ID)
	require.NoError(t, err)
	assert.InDelta(t, 2.0, got.CostCapUSD, 1e-9)
}

func TestSetCostCap_FailedSendReturnsTheSendErrorAndKeepsTheCap(t *testing.T) {
	var arch *chatStubBackend

	opts := architectFixtureOpts()
	opts.onArchitect = func(s *chatStubBackend) { arch = s }
	mux, mgr := newChatFixture(t, opts)

	bp, err := mgr.CreateSession(context.Background(),
		chat.CreateInput{Kind: chat.KindArchitect, Projects: []string{"alpha"}, CostCapUSD: 2, CreatedBy: "human:web-x"})
	require.NoError(t, err)

	arch.mu.Lock()
	arch.sendErr = errors.New("architect unreachable")
	arch.mu.Unlock()

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, jsonReq(t, http.MethodPost, "/api/chats/"+bp.ID+"/cap", `{"cost_cap_usd":4}`))
	assert.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())

	got, err := mgr.GetSession(context.Background(), bp.ID)
	require.NoError(t, err)
	assert.InDelta(t, 2.0, got.CostCapUSD, 1e-9)
}

func TestSetMode_SendsTheCommandAndReturnsTheSession(t *testing.T) {
	var arch *chatStubBackend

	opts := architectFixtureOpts()
	opts.onArchitect = func(s *chatStubBackend) { arch = s }
	mux, mgr := newChatFixture(t, opts)

	bp, err := mgr.CreateSession(context.Background(),
		chat.CreateInput{Kind: chat.KindArchitect, Projects: []string{"alpha"}, CreatedBy: "human:web-x"})
	require.NoError(t, err)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, jsonReq(t, http.MethodPost, "/api/chats/"+bp.ID+"/mode", `{"mode":"auto+emit"}`))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var got chat.Session
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	assert.Equal(t, "auto+emit", got.Mode)

	sent := arch.sentPayloads()
	require.Len(t, sent, 1)
	assert.Equal(t, "mode auto+emit", sent[0].Content)
}

func TestSetMode_Refusals(t *testing.T) {
	var arch *chatStubBackend

	opts := architectFixtureOpts()
	opts.onArchitect = func(s *chatStubBackend) { arch = s }
	mux, mgr, backend := newChatFixtureWithBackend(t, opts)

	bp, err := mgr.CreateSession(context.Background(),
		chat.CreateInput{Kind: chat.KindArchitect, Projects: []string{"alpha"}, Mode: "auto", CreatedBy: "human:web-x"})
	require.NoError(t, err)

	plain, err := mgr.CreateSession(context.Background(), chat.CreateInput{CreatedBy: "human:web-x"})
	require.NoError(t, err)

	for name, tc := range map[string]struct {
		id, body string
		status   int
		code     string
	}{
		"field absent": {bp.ID, `{}`, http.StatusBadRequest, ErrCodeBadRequest},
		"empty":        {bp.ID, `{"mode":""}`, http.StatusBadRequest, ErrCodeInvalidChatInput},
		"unknown mode": {bp.ID, `{"mode":"turbo"}`, http.StatusBadRequest, ErrCodeInvalidChatInput},
		"chat session": {plain.ID, `{"mode":"auto"}`, http.StatusBadRequest, ErrCodeInvalidChatInput},
		"unknown id":   {"nope", `{"mode":"auto"}`, http.StatusNotFound, ErrCodeChatNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, jsonReq(t, http.MethodPost, "/api/chats/"+tc.id+"/mode", tc.body))
			assert.Equal(t, tc.status, rec.Code, rec.Body.String())
			assert.Contains(t, rec.Body.String(), tc.code)
		})
	}

	assert.Empty(t, backend.sentPayloads())

	if arch != nil {
		assert.Empty(t, arch.sentPayloads())
	}

	got, err := mgr.GetSession(context.Background(), bp.ID)
	require.NoError(t, err)
	assert.Equal(t, "auto", got.Mode)
}

func TestSetMode_FailedSendReturnsTheSendErrorAndKeepsTheMode(t *testing.T) {
	var arch *chatStubBackend

	opts := architectFixtureOpts()
	opts.onArchitect = func(s *chatStubBackend) { arch = s }
	mux, mgr := newChatFixture(t, opts)

	bp, err := mgr.CreateSession(context.Background(),
		chat.CreateInput{Kind: chat.KindArchitect, Projects: []string{"alpha"}, CreatedBy: "human:web-x"})
	require.NoError(t, err)

	arch.mu.Lock()
	arch.sendErr = errors.New("architect unreachable")
	arch.mu.Unlock()

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, jsonReq(t, http.MethodPost, "/api/chats/"+bp.ID+"/mode", `{"mode":"yolo"}`))
	assert.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())

	got, err := mgr.GetSession(context.Background(), bp.ID)
	require.NoError(t, err)
	assert.Equal(t, "default", got.Mode)
}

type modelsBody struct {
	Source           string           `json:"source"`
	Models           []chatModelEntry `json:"models"`
	ArchitectDefault string           `json:"architect_default"`
}

func getModels(t *testing.T, h *chatHandlers) modelsBody {
	t.Helper()

	rec := httptest.NewRecorder()
	h.listModels(rec, httptest.NewRequest(http.MethodGet, "/api/chats/models", nil))
	require.Equal(t, http.StatusOK, rec.Code)

	var body modelsBody
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&body))

	return body
}

func TestListModels_ArchitectDefaultOnEveryBranch(t *testing.T) {
	t.Parallel()

	ok := endpointList("m")
	fail := &stubModelLister{err: fmt.Errorf("down")}
	ch := llmchanneltest.EndpointOnly(nil)

	tests := []struct {
		name string
		h    *chatHandlers
	}{
		{"endpoint", &chatHandlers{modelSource: "endpoint", models: ok, llmChannel: ch}},
		{"endpoint fetch error", &chatHandlers{modelSource: "endpoint", models: fail, llmChannel: ch}},
		{"openrouter", &chatHandlers{modelSource: "openrouter", models: ok, llmChannel: ch}},
		{"openrouter fetch error", &chatHandlers{modelSource: "openrouter", models: fail, llmChannel: ch}},
		{"no backend", &chatHandlers{llmChannel: ch}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			tt.h.architectDefault = "anthropic/claude-opus-4"
			assert.Equal(t, "anthropic/claude-opus-4", getModels(t, tt.h).ArchitectDefault)

			tt.h.architectDefault = ""
			assert.Empty(t, getModels(t, tt.h).ArchitectDefault)
		})
	}
}

func TestListModels_FlagsUnpriced(t *testing.T) {
	t.Parallel()

	h := &chatHandlers{
		modelSource: "endpoint",
		models:      endpointList("priced", "free"),
		priced:      func(m string) bool { return m == "priced" },
		llmChannel:  llmchanneltest.EndpointOnly(nil),
	}

	body := getModels(t, h)
	require.Len(t, body.Models, 2)
	assert.False(t, body.Models[0].Unpriced)
	assert.True(t, body.Models[1].Unpriced)

	h.priced = nil
	for _, m := range getModels(t, h).Models {
		assert.False(t, m.Unpriced, "a nil predicate flags nothing")
	}

	// Claude Code caps a run itself, so its entries are never unpriced, for
	// chats and blueprints alike, whatever the predicate says.
	cc := &chatHandlers{
		llmChannel: chatChannel(t, llmchannel.ModeClaudeCode, config.BackendNameChat, config.BackendNameArchitect),
		priced:     func(string) bool { return false },
	}

	for _, kind := range []string{"chat", "architect"} {
		rec := httptest.NewRecorder()
		cc.listModels(rec, httptest.NewRequest(http.MethodGet, "/api/chats/models?kind="+kind, nil))
		require.Equal(t, http.StatusOK, rec.Code)

		var body modelsBody
		require.NoError(t, json.NewDecoder(rec.Body).Decode(&body))
		require.Equal(t, "claude_code", body.Source, kind)
		require.NotEmpty(t, body.Models, kind)

		for _, m := range body.Models {
			assert.False(t, m.Unpriced, "%s: %s", kind, m.ID)
		}
	}
}

// The blacklist is endpoint-only: a blacklisted alias or default stays
// unflagged on the Claude Code list.
func TestListModels_ClaudeCodeIgnoresTheBlacklist(t *testing.T) {
	t.Parallel()

	h := &chatHandlers{
		blacklist:  &stubBlacklist{slugs: []string{"opus", "claude-sonnet-5-5"}},
		llmChannel: chatChannel(t, llmchannel.ModeClaudeCode, config.BackendNameChat),
	}

	rec := httptest.NewRecorder()
	h.listModels(rec, httptest.NewRequest(http.MethodGet, "/api/chats/models", nil))
	require.Equal(t, http.StatusOK, rec.Code)

	var body modelsBody
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, "claude_code", body.Source)
	require.Contains(t, body.Models, claudeCodeEntry("opus"))
	assert.NotContains(t, rec.Body.String(), "blacklisted")
}

func TestListModels_UnpricedAbsentFromWireWhenPriced(t *testing.T) {
	t.Parallel()

	h := &chatHandlers{
		modelSource: "openrouter",
		models:      endpointList("a"),
		priced:      func(string) bool { return true },
		llmChannel:  llmchanneltest.EndpointOnly(nil),
	}

	rec := httptest.NewRecorder()
	h.listModels(rec, httptest.NewRequest(http.MethodGet, "/api/chats/models", nil))
	assert.NotContains(t, rec.Body.String(), "unpriced")
}

func TestSendMessage_BlueprintTakes64KiB(t *testing.T) {
	var arch *chatStubBackend

	opts := architectFixtureOpts()
	opts.onArchitect = func(s *chatStubBackend) { arch = s }
	mux, mgr := newChatFixture(t, opts)

	bp, err := mgr.CreateSession(context.Background(),
		chat.CreateInput{Kind: chat.KindArchitect, Projects: []string{"alpha"}, CreatedBy: "human:web-x"})
	require.NoError(t, err)

	post := func(n int) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]string{"content": strings.Repeat("a", n)})
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, jsonReq(t, http.MethodPost, "/api/chats/"+bp.ID+"/messages", string(body)))

		return rec
	}

	rec := post(chat.MaxBlueprintMessageBytes)
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())

	sent := arch.sentPayloads()
	require.Len(t, sent, 1)
	assert.Len(t, sent[0].Content, chat.MaxBlueprintMessageBytes)

	rec = post(chat.MaxBlueprintMessageBytes + 1)
	assert.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
	assert.Equal(t, ErrCodeContentTooLarge, recorderErrorCode(t, rec))
	assert.Len(t, arch.sentPayloads(), 1)
}

func TestCreateChat_FromAHandoff(t *testing.T) {
	mux, mgr := newChatFixture(t, architectFixtureOpts())
	origin := seedSession(t, mgr, "human:web")

	row, err := mgr.PostHandoff(t.Context(), origin.ID, chat.Handoff{
		Title: "Budgets", Need: "need", Projects: []string{"alpha"},
	})
	require.NoError(t, err)

	body := fmt.Sprintf(`{"kind":"architect","projects":["alpha"],"origin_chat":%q,"origin_seq":%d}`, origin.ID, row.Seq)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, jsonReq(t, http.MethodPost, "/api/chats", body))
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())

	var sess chat.Session
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &sess))
	assert.Equal(t, origin.ID, sess.OriginChat)
	assert.Equal(t, row.Seq, sess.OriginSeq)

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, jsonReq(t, http.MethodPost, "/api/chats", body))
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	assert.Equal(t, ErrCodeHandoffTaken, recorderErrorCode(t, rec))
}

func TestCreateChat_ReplacedHandoffIsConflict(t *testing.T) {
	mux, mgr := newChatFixture(t, architectFixtureOpts())
	origin := seedSession(t, mgr, "human:web")
	h := chat.Handoff{Title: "Budgets", Need: "need", Projects: []string{"alpha"}}

	first, err := mgr.PostHandoff(t.Context(), origin.ID, h)
	require.NoError(t, err)
	_, err = mgr.PostHandoff(t.Context(), origin.ID, h)
	require.NoError(t, err)

	body := fmt.Sprintf(`{"kind":"architect","projects":["alpha"],"origin_chat":%q,"origin_seq":%d}`, origin.ID, first.Seq)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, jsonReq(t, http.MethodPost, "/api/chats", body))
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	assert.Equal(t, ErrCodeHandoffReplaced, recorderErrorCode(t, rec))
}

func TestCreateChat_ForeignOriginIsNotFound(t *testing.T) {
	mux, mgr := newChatFixture(t, architectFixtureOpts())
	origin := seedSession(t, mgr, "human:alice")

	row, err := mgr.PostHandoff(t.Context(), origin.ID, chat.Handoff{
		Title: "Budgets", Need: "need", Projects: []string{"alpha"},
	})
	require.NoError(t, err)

	body := fmt.Sprintf(`{"kind":"architect","projects":["alpha"],"origin_chat":%q,"origin_seq":%d}`, origin.ID, row.Seq)

	rec := httptest.NewRecorder()
	asUser(mux, "bob", false).ServeHTTP(rec, jsonReq(t, http.MethodPost, "/api/chats", body))
	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	assert.Equal(t, ErrCodeChatNotFound, recorderErrorCode(t, rec))

	list, err := mgr.ListSessions(t.Context(), chat.SessionFilter{Kind: chat.KindArchitect})
	require.NoError(t, err)
	assert.Empty(t, list)
}

func TestCreateChat_OwnerStartsFromTheirOwnHandoff(t *testing.T) {
	mux, mgr := newChatFixture(t, architectFixtureOpts())
	origin := seedSession(t, mgr, "human:alice")

	row, err := mgr.PostHandoff(t.Context(), origin.ID, chat.Handoff{
		Title: "Budgets", Need: "need", Projects: []string{"alpha"},
	})
	require.NoError(t, err)

	body := fmt.Sprintf(`{"kind":"architect","projects":["alpha"],"origin_chat":%q,"origin_seq":%d}`, origin.ID, row.Seq)

	rec := httptest.NewRecorder()
	asUser(mux, "alice", false).ServeHTTP(rec, jsonReq(t, http.MethodPost, "/api/chats", body))
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())

	var sess chat.Session
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &sess))
	assert.Equal(t, origin.ID, sess.OriginChat)
	assert.Equal(t, row.Seq, sess.OriginSeq)
}

func TestSendMessage_HandoffNeed(t *testing.T) {
	var arch *chatStubBackend

	opts := architectFixtureOpts()
	opts.onArchitect = func(s *chatStubBackend) { arch = s }
	mux, mgr := newChatFixture(t, opts)
	origin := seedSession(t, mgr, "human:web")

	row, err := mgr.PostHandoff(t.Context(), origin.ID, chat.Handoff{
		Title: "Budgets", Need: "## Need\nbudgets", Projects: []string{"alpha"},
	})
	require.NoError(t, err)

	bp, err := mgr.CreateSession(t.Context(), chat.CreateInput{
		Kind: chat.KindArchitect, Projects: []string{"alpha"}, CreatedBy: "human:web",
		OriginChat: origin.ID, OriginSeq: row.Seq,
	})
	require.NoError(t, err)

	post := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, jsonReq(t, http.MethodPost, "/api/chats/"+bp.ID+"/messages", body))

		return rec
	}

	messageID := func(rec *httptest.ResponseRecorder) string {
		var got struct {
			OK        bool   `json:"ok"`
			MessageID string `json:"message_id"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
		assert.True(t, got.OK)

		return got.MessageID
	}

	need := `{"content":"## Need\nbudgets","handoff_need":true}`

	rec := post(need)
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	assert.NotEmpty(t, messageID(rec))

	rec = post(need)
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	assert.Empty(t, messageID(rec))

	require.Len(t, arch.sentPayloads(), 1)

	msgs, err := mgr.ListMessages(t.Context(), bp.ID, 0, 100)
	require.NoError(t, err)

	needs := 0

	for _, m := range msgs {
		if m.Kind == chat.EventKindHandoffNeed {
			needs++
		}
	}

	assert.Equal(t, 1, needs)

	for name, body := range map[string]string{
		"beside round_chat": `{"content":"x","handoff_need":true,"round_chat":"round:1"}`,
		"beside round": `{"content":"x","handoff_need":true,` +
			`"round":{"prompt_id":"round:1","answers":[{"number":1,"option":1}]}}`,
		"beside mockup": `{"content":"x","handoff_need":true,` +
			`"mockup":{"prompt_id":"mockup:1","revision":1,"action":"skip"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			rec := post(body)
			assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
			assert.Equal(t, ErrCodeBadRequest, recorderErrorCode(t, rec))
		})
	}

	assert.Len(t, arch.sentPayloads(), 1)
}

func TestPatchChat_PinnedRoundTrip(t *testing.T) {
	mux, mgr := newChatFixture(t, defaultFixtureOpts())
	sess, err := mgr.CreateSession(t.Context(), chat.CreateInput{Title: "old", CreatedBy: "human:web-x"})
	require.NoError(t, err)

	patch := func(body string) chat.Session {
		t.Helper()

		w := httptest.NewRecorder()
		mux.ServeHTTP(w, jsonReq(t, http.MethodPatch, "/api/chats/"+sess.ID, body))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())

		var got chat.Session
		require.NoError(t, json.NewDecoder(w.Body).Decode(&got))

		return got
	}

	stored := func() chat.Session {
		t.Helper()

		s, err := mgr.GetSession(t.Context(), sess.ID)
		require.NoError(t, err)

		return s
	}

	got := patch(`{"pinned":true}`)
	assert.True(t, got.Pinned)
	assert.True(t, got.LastActive.Equal(sess.LastActive), "pinning must not move last_active")
	assert.True(t, stored().Pinned)

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, jsonReq(t, http.MethodGet, "/api/chats", ""))
	require.Equal(t, http.StatusOK, w.Code)

	var list []chat.Session

	require.NoError(t, json.NewDecoder(w.Body).Decode(&list))
	require.Len(t, list, 1)
	assert.True(t, list[0].Pinned)

	assert.False(t, patch(`{"pinned":false}`).Pinned)
	assert.False(t, stored().Pinned)

	got = patch(`{"title":"T","pinned":true}`)
	assert.Equal(t, "T", got.Title)
	assert.True(t, got.Pinned)
	assert.Equal(t, "T", stored().Title)
	assert.True(t, stored().Pinned)

	got = patch(`{"title":"U"}`)
	assert.Equal(t, "U", got.Title)
	assert.True(t, got.Pinned)
	assert.True(t, stored().Pinned)
}

func TestCreateChat_Unattended(t *testing.T) {
	mux, _ := newChatFixture(t, architectFixtureOpts())

	for name, tc := range map[string]struct {
		body string
		want bool
	}{
		"blueprint on":  {`{"kind":"architect","projects":["alpha"],"unattended":true}`, true},
		"blueprint off": {`{"kind":"architect","projects":["alpha"]}`, false},
		"chat":          {`{"unattended":true}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, jsonReq(t, http.MethodPost, "/api/chats", tc.body))
			require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())

			var sess chat.Session
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &sess))
			assert.Equal(t, tc.want, sess.Unattended)
		})
	}
}

// chatChannel builds an LLM channel with both sides configured, switched to
// mode, that runs claude_code for the supported backend kinds. Its Claude
// Code default is claude-sonnet-5-5.
func chatChannel(t *testing.T, mode llmchannel.Mode, supported ...string) *llmchannel.Holder {
	t.Helper()

	return chatChannelWithDefault(t, "claude-sonnet-5-5", mode, supported...)
}

// chatChannelWithDefault is chatChannel with def as claude_code.default_model.
func chatChannelWithDefault(t *testing.T, def string, mode llmchannel.Mode, supported ...string) *llmchannel.Holder {
	t.Helper()

	h, err := llmchannel.New(context.Background(), llmchannel.Config{
		Endpoint:     gatewayEndpoint(),
		OAuthToken:   "tok",
		Supported:    supported,
		DefaultModel: def,
	}, llmchanneltest.Store{}, events.NewBus())
	require.NoError(t, err)
	require.NoError(t, h.Set(context.Background(), mode, "human:test"))

	return h
}

// claudeCodeEntry is a Claude Code picker entry: no catalog sizes it, so its
// window is the Claude Code default.
func claudeCodeEntry(id string) chatModelEntry {
	return chatModelEntry{ID: id, Label: id, MaxTokens: modelcatalog.DefaultClaudeCodeWindow}
}

func TestChatsModels_ClaudeCodeSource(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		supported       []string
		wantSource      string
		wantDefault     string
		wantArchDefault string
	}{
		{
			name: "chat and architect on claude_code", supported: []string{config.BackendNameChat, config.BackendNameArchitect},
			wantSource: "claude_code", wantDefault: "claude-sonnet-5-5", wantArchDefault: "claude-sonnet-5-5",
		},
		{
			name: "architect on the endpoint", supported: []string{config.BackendNameChat},
			wantSource: "claude_code", wantDefault: "claude-sonnet-5-5", wantArchDefault: "anthropic/claude-opus-5.5",
		},
		{
			name: "chat on the endpoint", supported: []string{config.BackendNameArchitect},
			wantSource: "openrouter", wantDefault: "anthropic/claude-opus-5.5", wantArchDefault: "anthropic/claude-opus-5.5",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h := &chatHandlers{
				modelSource:      "openrouter",
				orDefault:        "anthropic/claude-opus-5.5",
				architectDefault: "anthropic/claude-opus-5.5",
				models:           endpointList("deepseek/deepseek-v4-flash"),
				llmChannel:       chatChannel(t, llmchannel.ModeClaudeCode, tt.supported...),
			}

			rec := httptest.NewRecorder()
			h.listModels(rec, httptest.NewRequest(http.MethodGet, "/api/chats/models", nil))
			require.Equal(t, http.StatusOK, rec.Code)

			var body struct {
				Source           string           `json:"source"`
				Models           []chatModelEntry `json:"models"`
				Default          string           `json:"default"`
				ArchitectDefault string           `json:"architect_default"`
			}
			require.NoError(t, json.NewDecoder(rec.Body).Decode(&body))

			assert.Equal(t, tt.wantSource, body.Source)
			assert.Equal(t, tt.wantDefault, body.Default)
			assert.Equal(t, tt.wantArchDefault, body.ArchitectDefault)

			if tt.wantSource != "claude_code" {
				require.Len(t, body.Models, 1)
				assert.Equal(t, "deepseek/deepseek-v4-flash", body.Models[0].ID)

				return
			}

			assert.Equal(t, []chatModelEntry{
				claudeCodeEntry("opus"), claudeCodeEntry("sonnet"), claudeCodeEntry("haiku"), claudeCodeEntry("fable"),
				claudeCodeEntry("claude-sonnet-5-5"),
			}, body.Models)
		})
	}
}

// The Claude Code picker is the four aliases, then the default when it is not
// one of them, whatever the state of the endpoint list.
func TestChatsModels_ClaudeCodeListsAliasesAndDefault(t *testing.T) {
	t.Parallel()

	aliases := []string{"opus", "sonnet", "haiku", "fable"}

	tests := []struct {
		name    string
		def     string
		models  modelLister
		wantIDs []string
	}{
		{"an ID default follows the aliases", "claude-opus-5-5", nil, append(slices.Clone(aliases), "claude-opus-5-5")},
		{"an alias default is listed once", "sonnet", nil, aliases},
		{
			"the endpoint list is down", "claude-opus-5-5", &stubModelLister{err: errors.New("down")},
			append(slices.Clone(aliases), "claude-opus-5-5"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h := &chatHandlers{
				models:     tt.models,
				llmChannel: chatChannelWithDefault(t, tt.def, llmchannel.ModeClaudeCode, config.BackendNameChat),
			}

			body := getModels(t, h)

			want := make([]chatModelEntry, len(tt.wantIDs))
			for i, id := range tt.wantIDs {
				want[i] = claudeCodeEntry(id)
			}

			assert.Equal(t, want, body.Models)
		})
	}
}

// The blueprint picker asks for the architect's own list: during a rollout the
// chat kind can run on claude_code while the architect stays on the endpoint.
func TestChatsModels_KindArchitect(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		supported       []string
		query           string
		wantStatus      int
		wantSource      string
		wantDefault     string
		wantArchDefault string
	}{
		{
			name: "architect on the endpoint while chat runs claude_code", supported: []string{config.BackendNameChat},
			query: "?kind=architect", wantStatus: http.StatusOK,
			wantSource: "openrouter", wantDefault: "anthropic/claude-opus-5.5", wantArchDefault: "anthropic/claude-opus-5.5",
		},
		{
			name: "architect on claude_code while chat runs the endpoint", supported: []string{config.BackendNameArchitect},
			query: "?kind=architect", wantStatus: http.StatusOK,
			wantSource: "claude_code", wantDefault: "claude-sonnet-5-5", wantArchDefault: "claude-sonnet-5-5",
		},
		{
			name: "an explicit chat kind is the chat list", supported: []string{config.BackendNameChat},
			query: "?kind=chat", wantStatus: http.StatusOK,
			wantSource: "claude_code", wantDefault: "claude-sonnet-5-5", wantArchDefault: "anthropic/claude-opus-5.5",
		},
		{
			name: "an unknown kind is refused", supported: []string{config.BackendNameChat},
			query: "?kind=card", wantStatus: http.StatusBadRequest,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h := &chatHandlers{
				modelSource:      "openrouter",
				orDefault:        "anthropic/claude-opus-5.5",
				architectDefault: "anthropic/claude-opus-5.5",
				models:           endpointList("deepseek/deepseek-v4-flash"),
				llmChannel:       chatChannel(t, llmchannel.ModeClaudeCode, tt.supported...),
			}

			rec := httptest.NewRecorder()
			h.listModels(rec, httptest.NewRequest(http.MethodGet, "/api/chats/models"+tt.query, nil))
			require.Equal(t, tt.wantStatus, rec.Code, rec.Body.String())

			if tt.wantStatus != http.StatusOK {
				return
			}

			var body struct {
				Source           string           `json:"source"`
				Models           []chatModelEntry `json:"models"`
				Default          string           `json:"default"`
				ArchitectDefault string           `json:"architect_default"`
			}
			require.NoError(t, json.NewDecoder(rec.Body).Decode(&body))

			assert.Equal(t, tt.wantSource, body.Source)
			assert.Equal(t, tt.wantDefault, body.Default)
			assert.Equal(t, tt.wantArchDefault, body.ArchitectDefault)

			ids := make([]string, len(body.Models))
			for i, m := range body.Models {
				ids[i] = m.ID
			}

			if tt.wantSource == "claude_code" {
				assert.Equal(t, []string{"opus", "sonnet", "haiku", "fable", "claude-sonnet-5-5"}, ids)
			} else {
				assert.Equal(t, []string{"deepseek/deepseek-v4-flash"}, ids)
			}
		})
	}
}

func TestCreateChat_ValidatesClaudeCodeModelID(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		model     string
		wantCode  int
		wantModel string
	}{
		{name: "openrouter slug", model: "deepseek/deepseek-v4-flash", wantCode: http.StatusBadRequest},
		{name: "empty model", model: "", wantCode: http.StatusCreated, wantModel: "claude-sonnet-5-5"},
		{name: "canonical id", model: "claude-opus-5-5", wantCode: http.StatusCreated, wantModel: "claude-opus-5-5"},
		{name: "anthropic slug", model: "anthropic/claude-fable-5.2", wantCode: http.StatusCreated, wantModel: "claude-fable-5-2"},
		{name: "dotted id", model: "claude-haiku-5.5", wantCode: http.StatusCreated, wantModel: "claude-haiku-5-5"},
		{name: "alias opus", model: "opus", wantCode: http.StatusCreated, wantModel: "opus"},
		{name: "alias sonnet", model: "sonnet", wantCode: http.StatusCreated, wantModel: "sonnet"},
		{name: "alias haiku", model: "haiku", wantCode: http.StatusCreated, wantModel: "haiku"},
		{name: "alias fable", model: "fable", wantCode: http.StatusCreated, wantModel: "fable"},
		{name: "bare prefix", model: "claude-", wantCode: http.StatusBadRequest},
		{name: "capitalised alias", model: "Opus", wantCode: http.StatusBadRequest},
		{name: "slugged alias", model: "anthropic/opus", wantCode: http.StatusBadRequest},
		{name: "context suffix", model: "claude-opus-4-7[1m]", wantCode: http.StatusBadRequest},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			opts := openRouterFixtureOpts()
			opts.chatBackendCfg.DefaultModel = "anthropic/claude-opus-5.5"
			opts.models = endpointList("deepseek/deepseek-v4-flash")
			opts.llmChannel = chatChannel(t, llmchannel.ModeClaudeCode, config.BackendNameChat)
			mux, _ := newChatFixture(t, opts)

			body, err := json.Marshal(map[string]string{"title": "t", "project": "alpha", "model": tt.model})
			require.NoError(t, err)

			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, jsonReq(t, http.MethodPost, "/api/chats", string(body)))
			require.Equal(t, tt.wantCode, rec.Code, rec.Body.String())

			if tt.wantCode != http.StatusCreated {
				assert.Contains(t, rec.Body.String(), ErrCodeInvalidModel)
				assert.Contains(t, rec.Body.String(), tt.model)

				return
			}

			var sess chat.Session
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &sess))
			assert.Equal(t, tt.wantModel, sess.Model)
			assert.Equal(t, string(llmchannel.ModeClaudeCode), sess.LLMChannel)
		})
	}
}

// A blueprint follows its own kind's mode: with chat on claude_code and the
// architect on the endpoint, its model is checked against the endpoint side.
func TestCreateChat_ArchitectFollowsItsOwnMode(t *testing.T) {
	t.Parallel()

	opts := openRouterFixtureOpts()
	opts.architectBackendCfg = &config.ArchitectBackendConfig{DefaultModel: "z-ai/glm-5.2"}
	opts.models = endpointList("deepseek/deepseek-v4-flash")
	opts.llmChannel = chatChannel(t, llmchannel.ModeClaudeCode, config.BackendNameChat)
	mux, _ := newChatFixture(t, opts)

	tests := []struct {
		name      string
		model     string
		wantCode  int
		wantModel string
	}{
		{name: "openrouter slug", model: "deepseek/deepseek-v4-flash", wantCode: http.StatusCreated, wantModel: "deepseek/deepseek-v4-flash"},
		{name: "empty model stays empty", model: "", wantCode: http.StatusCreated, wantModel: ""},
		{name: "architect default is exempt", model: "z-ai/glm-5.2", wantCode: http.StatusCreated, wantModel: "z-ai/glm-5.2"},
		{name: "unknown slug", model: "nope/unknown", wantCode: http.StatusBadRequest},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			body, err := json.Marshal(map[string]any{"kind": "architect", "projects": []string{"alpha"}, "model": tt.model})
			require.NoError(t, err)

			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, jsonReq(t, http.MethodPost, "/api/chats", string(body)))
			require.Equal(t, tt.wantCode, rec.Code, rec.Body.String())

			if tt.wantCode != http.StatusCreated {
				assert.Contains(t, rec.Body.String(), ErrCodeInvalidModel)

				return
			}

			var sess chat.Session
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &sess))
			assert.Equal(t, tt.wantModel, sess.Model)
			assert.Equal(t, string(llmchannel.ModeEndpoint), sess.LLMChannel)
		})
	}
}
