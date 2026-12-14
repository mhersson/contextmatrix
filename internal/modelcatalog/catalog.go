package modelcatalog

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"
)

// refreshFailureCooldown is how long the Builder waits after a refresh attempt
// before allowing another one once the cache is stale. Between attempts,
// callers are served the last list it loaded (or nothing if no refresh has
// ever succeeded), so a gateway outage costs one 30s request per window
// instead of one per call.
const refreshFailureCooldown = 60 * time.Second

// Builder fetches the gateway's model list on a TTL and answers price, window
// and the tool-capable list from it. Safe for concurrent use; serves the last
// list it loaded when a refresh fails.
type Builder struct {
	orEndpoint string
	ttl        time.Duration

	// Endpoint leg (openai type). When endpointBaseURL != "", refresh fetches
	// the endpoint's /models instead of the OpenRouter list.
	endpointBaseURL string
	endpointAPIKey  string

	mu sync.Mutex
	// lastCatalog is every model the most recent successful refresh loaded,
	// keyed by served id; cachedAt is when it loaded. Guarded by mu.
	lastCatalog map[string]orEntry
	cachedAt    time.Time
	// names and snapshots resolve the model name a usage report carries to
	// a served id when it is not one itself: names holds the gateway's other
	// names for each model (vendor-stripped id, alias_names), snapshots the
	// snapshotKey of each served id and alias. Both are unique-match only.
	// Guarded by mu; rebuilt by setCatalog with lastCatalog.
	names     map[string]string
	snapshots map[string]string
	// lastRefreshAttempt is when refresh() was last invoked, success or
	// failure. Guarded by mu. Gates re-attempts on a stale cache so a failing
	// gateway is retried at most once per refreshFailureCooldown.
	lastRefreshAttempt time.Time
	// lastRefreshErr is the error of the most recent refresh, nil after a
	// successful one. Guarded by mu.
	lastRefreshErr error
}

// BuilderOption configures a Builder after construction.
type BuilderOption func(*Builder)

// WithEndpoint switches the Builder to the openai endpoint leg: it fetches the
// endpoint's /models, authenticated with apiKey.
func WithEndpoint(baseURL, apiKey string) BuilderOption {
	return func(b *Builder) {
		b.endpointBaseURL = baseURL
		b.endpointAPIKey = apiKey
	}
}

// WithOpenRouterURL overrides the OpenRouter models URL, for a test server.
// An empty value keeps the default.
func WithOpenRouterURL(url string) BuilderOption {
	return func(b *Builder) {
		if url != "" {
			b.orEndpoint = url
		}
	}
}

// NewBuilder constructs a Builder on the OpenRouter leg unless WithEndpoint
// says otherwise. ttl<=0 defaults to 6h.
func NewBuilder(ttl time.Duration, opts ...BuilderOption) *Builder {
	if ttl <= 0 {
		ttl = 6 * time.Hour
	}

	b := &Builder{orEndpoint: ORDefaultEndpoint, ttl: ttl}

	for _, opt := range opts {
		opt(b)
	}

	return b
}

// refreshIfStaleLocked checks whether the cache is stale and refreshes it if
// so. Must be called with b.mu held. On refresh failure it logs, leaves
// lastCatalog unchanged (last-good), and backs off: no re-attempt happens
// until refreshFailureCooldown has elapsed since the last attempt. A
// successful refresh also stamps lastRefreshAttempt, which is harmless
// because the TTL check short-circuits until expiry and every realistic TTL
// far exceeds the cooldown.
func (b *Builder) refreshIfStaleLocked(ctx context.Context) {
	if b.lastCatalog != nil && time.Since(b.cachedAt) < b.ttl {
		return
	}

	if time.Since(b.lastRefreshAttempt) < refreshFailureCooldown {
		return
	}

	b.lastRefreshAttempt = time.Now()

	err := b.refresh(ctx)
	b.lastRefreshErr = err

	if err != nil {
		slog.Warn("model catalog refresh failed; using last-good and backing off",
			"error", err, "have", b.lastCatalog != nil, "cooldown", refreshFailureCooldown)

		return
	}

	b.cachedAt = time.Now()
}

// refresh fetches the gateway's list on the configured leg and installs it.
// Caller holds b.mu.
func (b *Builder) refresh(ctx context.Context) error {
	var (
		cat map[string]orEntry
		err error
	)

	if b.endpointBaseURL != "" {
		cat, err = fetchEndpointCatalog(ctx, b.endpointBaseURL, b.endpointAPIKey)
	} else {
		cat, err = fetchORCatalog(ctx, b.orEndpoint)
	}

	if err != nil {
		return err
	}

	b.setCatalog(cat)

	return nil
}

// ModelPrice is the per-token price set for one served model. CacheRead and
// CacheWrite are zero when the gateway publishes no cache pricing; callers
// fall back to multiplier-derived rates.
type ModelPrice struct {
	Prompt, Completion, CacheRead, CacheWrite float64
}

// Rate returns the per-token price set for slug from the most recent gateway
// list (every served model, tool-capable or not, refreshing if stale). ok is
// false when the slug is not served, names two served models at once, or
// names a served model without a published price; a model published at 0 is
// ok at 0. slug may be the name the gateway echoed in a completion rather
// than the served id (claude-opus-5 for anthropic/claude-opus-5, or a dated
// snapshot); see entryFor.
func (b *Builder) Rate(ctx context.Context, slug string) (ModelPrice, bool) {
	if b == nil {
		return ModelPrice{}, false
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	b.refreshIfStaleLocked(ctx)

	e, found := b.entryFor(slug)
	if !found || !e.Priced {
		return ModelPrice{}, false
	}

	return ModelPrice{
		Prompt:     e.PromptPrice,
		Completion: e.CompletionPrice,
		CacheRead:  e.CacheReadPrice,
		CacheWrite: e.CacheWritePrice,
	}, true
}

// ContextWindow returns the context length in tokens of the model a name
// resolves to, by the same lookup as Rate: the exact slug on the OpenRouter
// leg, plus the gateway's other names on the endpoint leg. A name the list
// does not serve takes the default Claude Code window when it is a Claude
// Code alias or a well-formed ID. Otherwise 0 on an unknown name or an entry
// without a context length. A nil receiver answers from the Claude Code rule
// alone.
func (b *Builder) ContextWindow(ctx context.Context, name string) int {
	if b == nil {
		return claudeCodeContextWindow(name)
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	b.refreshIfStaleLocked(ctx)

	if e, found := b.entryFor(name); found {
		return e.ContextWindow
	}

	return claudeCodeContextWindow(name)
}

// entryFor resolves a model name to its catalog entry. A usage report
// carries the name the gateway echoed in the completion, which on an
// endpoint gateway that serves vendor-prefixed ids is the bare name
// (claude-opus-5) or a dated snapshot (gpt-5.4-2026-03-05), so the served
// id is tried first, then (endpoint leg only, see setCatalog) the gateway's
// other names for the model, then the served model that differs from the
// name only by a date token. Effort words are never
// stripped: sonar is not sonar-reasoning. A name two served models could
// claim resolves to neither. The first two tiers match the gateway's own
// spelling exactly; only the snapshot tier is case-insensitive. Caller
// holds b.mu.
func (b *Builder) entryFor(name string) (orEntry, bool) {
	if e, ok := b.lastCatalog[name]; ok {
		return e, true
	}

	if slug, ok := b.names[name]; ok {
		return b.lastCatalog[slug], true
	}

	if slug, ok := b.snapshots[snapshotKey(name)]; ok {
		return b.lastCatalog[slug], true
	}

	return orEntry{}, false
}

// setCatalog installs cat as the served catalog behind Rate, ContextWindow
// and Models and rebuilds the name index entryFor reads. The index is built
// on the endpoint leg only: OpenRouter echoes the served slug in every
// completion, so a usage report there always hits the catalog directly and
// that leg keeps its exact-only lookup. Caller holds b.mu.
func (b *Builder) setCatalog(cat map[string]orEntry) {
	b.lastCatalog = cat
	b.names, b.snapshots = nil, nil

	if b.endpointBaseURL != "" {
		b.names, b.snapshots = indexCatalogNames(cat)
	}
}

// indexCatalogNames builds the two lookup maps entryFor falls back to,
// keyed on the names a gateway may echo for a served model: names by the
// vendor-stripped id and each alias, snapshots by the snapshotKey of the id
// and each alias. A name that is itself a served id is never indexed (the
// catalog is looked up directly), and a key two served models would claim
// is dropped from that map rather than guessed: an exact hit still prices
// those.
func indexCatalogNames(cat map[string]orEntry) (names, snapshots map[string]string) {
	names = make(map[string]string)
	snapshots = make(map[string]string)
	ambiguousName := map[string]bool{}
	ambiguousSnapshot := map[string]bool{}

	add := func(idx map[string]string, ambiguous map[string]bool, key, slug string) {
		if key == "" || ambiguous[key] {
			return
		}

		if prev, seen := idx[key]; seen && prev != slug {
			delete(idx, key)
			ambiguous[key] = true

			return
		}

		idx[key] = slug
	}

	addName := func(name, slug string) {
		if _, served := cat[name]; served {
			return
		}

		add(names, ambiguousName, name, slug)
	}

	for slug, e := range cat {
		if _, name, found := strings.Cut(slug, "/"); found && name != "" {
			addName(name, slug)
		}

		add(snapshots, ambiguousSnapshot, snapshotKey(slug), slug)

		for _, a := range e.Aliases {
			addName(a, slug)
			add(snapshots, ambiguousSnapshot, snapshotKey(a), slug)
		}
	}

	return names, snapshots
}

// ErrNoCatalog is what Models reports on a nil Builder: no model catalog is
// configured, so the list cannot be loaded.
var ErrNoCatalog = errors.New("no model catalog configured")

// errNoSnapshot covers a Builder with neither a served catalog nor a recorded
// refresh error, which no refresh path leaves behind.
var errNoSnapshot = errors.New("model list not loaded")

// Model is one entry of a channel's model list. Priced is false when nothing
// priced the entry, and Price is then zero.
type Model struct {
	ID            string
	ContextWindow int
	Price         ModelPrice
	Priced        bool
}

// Models returns the gateway's tool-capable models, sorted by ID, refreshing
// if stale. Until a refresh has loaded the gateway list it returns the last
// refresh error; after that it serves the last list it loaded, even when a
// later refresh fails.
func (b *Builder) Models(ctx context.Context) ([]Model, error) {
	if b == nil {
		return nil, ErrNoCatalog
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	b.refreshIfStaleLocked(ctx)

	if b.lastCatalog == nil {
		if b.lastRefreshErr != nil {
			return nil, b.lastRefreshErr
		}

		return nil, errNoSnapshot
	}

	out := make([]Model, 0, len(b.lastCatalog))

	for id, e := range b.lastCatalog {
		if !e.Tools {
			continue
		}

		m := Model{ID: id, ContextWindow: e.ContextWindow, Priced: e.Priced}
		if e.Priced {
			m.Price = ModelPrice{
				Prompt:     e.PromptPrice,
				Completion: e.CompletionPrice,
				CacheRead:  e.CacheReadPrice,
				CacheWrite: e.CacheWritePrice,
			}
		}

		out = append(out, m)
	}

	slices.SortFunc(out, func(a, c Model) int { return strings.Compare(a.ID, c.ID) })

	return out, nil
}
