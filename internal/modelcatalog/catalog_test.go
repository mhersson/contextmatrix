package modelcatalog

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// seedCatalog primes a Builder with a served catalog and a fresh cache stamp
// so no call attempts a live refresh.
func seedCatalog(t *testing.T, b *Builder, catalog map[string]orEntry) {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()

	b.setCatalog(catalog)
	b.cachedAt = time.Now()
}

// stubList serves body on every request and counts the requests.
func stubList(t *testing.T, body string) (*httptest.Server, *atomic.Int32) {
	t.Helper()

	var hits atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)

		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)

	return srv, &hits
}

// expire makes the next call refresh: the TTL has passed and no attempt is
// within the cooldown.
func expire(b *Builder) {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.cachedAt = time.Now().Add(-2 * b.ttl)
	b.lastRefreshAttempt = time.Time{}
}

// TestBuilderRatePricesAnyServedModel: Rate prices every model the gateway
// serves, tool-capable or not, and nothing it does not serve.
func TestBuilderRatePricesAnyServedModel(t *testing.T) {
	srv, _ := stubList(t, `{"data":[
		{"id":"model-a","context_length":200000,"pricing":{"prompt":"0.000003","completion":"0.000015"},"capabilities":{"features":["tools"]}},
		{"id":"no-tools","context_length":128000,"pricing":{"prompt":"0.000001","completion":"0.000005"},"capabilities":{"features":[]}}
	]}`)

	b := NewBuilder(time.Hour, WithEndpoint(srv.URL, "secret"))
	ctx := context.Background()

	price, ok := b.Rate(ctx, "model-a")
	require.True(t, ok)
	assert.InDelta(t, 0.000003, price.Prompt, 1e-12)

	price, ok = b.Rate(ctx, "no-tools")
	require.True(t, ok, "a model without tool support is still priced")
	assert.InDelta(t, 0.000001, price.Prompt, 1e-12)
	assert.InDelta(t, 0.000005, price.Completion, 1e-12)

	_, ok = b.Rate(ctx, "not-served")
	assert.False(t, ok)
}

// TestBuilderRateEndpointLeg: the endpoint leg prices from the endpoint's own
// list, cache rates included, and sends the configured key.
func TestBuilderRateEndpointLeg(t *testing.T) {
	var auth atomic.Value

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth.Store(r.Header.Get("Authorization"))

		_, _ = w.Write([]byte(`{"data":[{"id":"model-a","context_length":200000,
			"pricing":{"prompt":"0.000003","completion":"0.000015","input_cache_read":"0.0000005","input_cache_write":"0.00000625"},
			"capabilities":{"features":["tools"]}}]}`))
	}))
	t.Cleanup(srv.Close)

	b := NewBuilder(time.Hour, WithEndpoint(srv.URL, "secret"))

	price, ok := b.Rate(context.Background(), "model-a")
	require.True(t, ok)
	assert.Equal(t, ModelPrice{Prompt: 0.000003, Completion: 0.000015, CacheRead: 0.0000005, CacheWrite: 0.00000625}, price)
	assert.Equal(t, "Bearer secret", auth.Load())
}

// TestBuilderRateOpenRouterLeg: the OpenRouter leg prices by the exact served
// slug only, since OpenRouter echoes the served slug in every completion.
func TestBuilderRateOpenRouterLeg(t *testing.T) {
	srv, _ := stubList(t, `{"data":[
		{"id":"anthropic/claude-sonnet-4.5","context_length":200000,
		 "pricing":{"prompt":"0.000003","completion":"0.000015"},
		 "supported_parameters":["tools"]}]}`)

	b := NewBuilder(0, WithOpenRouterURL(srv.URL))
	ctx := context.Background()

	price, ok := b.Rate(ctx, "anthropic/claude-sonnet-4.5")
	require.True(t, ok)
	assert.InDelta(t, 0.000003, price.Prompt, 1e-12)
	assert.InDelta(t, 0.000015, price.Completion, 1e-12)

	_, ok = b.Rate(ctx, "claude-sonnet-4.5")
	assert.False(t, ok)
}

func TestBuilderRateNilReceiver(t *testing.T) {
	var b *Builder

	_, ok := b.Rate(context.Background(), "any-model")
	assert.False(t, ok)
}

// TestBuilderCachesWithinTTL: a loaded list, an empty one included, is served
// from the cache until the TTL passes; then the next call refetches.
func TestBuilderCachesWithinTTL(t *testing.T) {
	for name, body := range map[string]string{
		"a list":      `{"data":[{"id":"vendor/model-a","context_length":1000,"supported_parameters":["tools"]}]}`,
		"empty list":  `{"data":[]}`,
		"no tool use": `{"data":[{"id":"vendor/model-a","context_length":1000,"supported_parameters":[]}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			srv, hits := stubList(t, body)
			b := NewBuilder(time.Hour, WithOpenRouterURL(srv.URL))
			ctx := context.Background()

			_, err := b.Models(ctx)
			require.NoError(t, err)

			// Past the failure cooldown, so only the TTL can stop a refetch.
			b.mu.Lock()
			b.lastRefreshAttempt = time.Now().Add(-2 * refreshFailureCooldown)
			b.mu.Unlock()

			_, _ = b.Rate(ctx, "vendor/model-a")
			_ = b.ContextWindow(ctx, "vendor/model-a")

			assert.EqualValues(t, 1, hits.Load(), "calls within the TTL must not refetch")

			expire(b)

			_, err = b.Models(ctx)
			require.NoError(t, err)
			assert.EqualValues(t, 2, hits.Load(), "a call after the TTL refetches")
		})
	}
}

// TestBuilderRefreshFailureBackoff pins the failure backoff: a failed catalog
// refresh must not be re-attempted on every call. During a gateway outage
// callers get the last-good state (or nothing) without paying the fetch
// timeout, until the cooldown elapses.
func TestBuilderRefreshFailureBackoff(t *testing.T) {
	var hits atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)

	for name, b := range map[string]*Builder{
		"endpoint leg":   NewBuilder(time.Hour, WithEndpoint(srv.URL, "secret")),
		"openrouter leg": NewBuilder(time.Hour, WithOpenRouterURL(srv.URL)),
	} {
		t.Run(name, func(t *testing.T) {
			hits.Store(0)

			ctx := context.Background()

			_, ok := b.Rate(ctx, "model-a")
			assert.False(t, ok)
			require.EqualValues(t, 1, hits.Load(), "first call must attempt a refresh")

			_, ok = b.Rate(ctx, "model-a")
			assert.False(t, ok)
			assert.EqualValues(t, 1, hits.Load(), "call within cooldown must not refetch")

			// Backdate the last attempt past the cooldown: the next call retries.
			b.mu.Lock()
			b.lastRefreshAttempt = time.Now().Add(-2 * refreshFailureCooldown)
			b.mu.Unlock()

			_, _ = b.Rate(ctx, "model-a")

			assert.EqualValues(t, 2, hits.Load(), "call after cooldown must retry")
		})
	}
}

// TestBuilderRefreshFailureServesLastGood verifies that a failed refresh after
// a successful one keeps serving the last-good catalog and still backs off.
func TestBuilderRefreshFailureServesLastGood(t *testing.T) {
	var (
		fail atomic.Bool
		hits atomic.Int32
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)

		if fail.Load() {
			w.WriteHeader(http.StatusInternalServerError)

			return
		}

		_, _ = w.Write([]byte(`{"data":[{"id":"model-a","context_length":200000,
			"pricing":{"prompt":"0.000003","completion":"0.000015"},
			"capabilities":{"features":["tools"]}}]}`))
	}))
	t.Cleanup(srv.Close)

	b := NewBuilder(time.Hour, WithEndpoint(srv.URL, "secret"))
	ctx := context.Background()

	_, ok := b.Rate(ctx, "model-a")
	require.True(t, ok)

	// Expire the TTL and make the endpoint fail: Rate must serve last-good.
	fail.Store(true)
	expire(b)

	price, ok := b.Rate(ctx, "model-a")
	require.True(t, ok, "failed refresh must serve last-good")
	assert.InDelta(t, 0.000003, price.Prompt, 1e-12)
	assert.Equal(t, 200000, b.ContextWindow(ctx, "model-a"))
	require.EqualValues(t, 2, hits.Load())

	_, ok = b.Rate(ctx, "model-a")
	require.True(t, ok)
	assert.EqualValues(t, 2, hits.Load(), "failed refresh must back off, not retry per call")
}

// TestBuilderRateResolvesGatewayEchoedName: a usage report carries the
// model name the gateway echoed in the completion, not the served id, so
// Rate() resolves a name by served id, then by vendor-stripped id or
// gateway alias, then by the name with its date token removed (a snapshot
// the gateway did not list as an alias). The Bedrock form
// (<vendor>.<model>-v<digits>:<digits>) is also stripped to the bare name.
// Effort words are never stripped, and a name two served ids could claim
// is not guessed.
func TestBuilderRateResolvesGatewayEchoedName(t *testing.T) {
	srv, _ := stubList(t, `{"data":[
		{"id":"vendor/model-a","context_length":200000,"alias_names":["model-a","model-a-20260101"],"pricing":{"prompt":"0.000002","completion":"0.000008"},"capabilities":{"features":["tools"]}},
		{"id":"vendor/model-b","context_length":200000,"pricing":{"prompt":"0.000001","completion":"0.000002"},"capabilities":{"features":["tools"]}},
		{"id":"other/model-b","context_length":200000,"pricing":{"prompt":"0.000003","completion":"0.000004"},"capabilities":{"features":["tools"]}},
		{"id":"model-d","context_length":200000,"pricing":{"prompt":"0.000005","completion":"0.000006"},"capabilities":{"features":["tools"]}},
		{"id":"vendor/model-e-reasoning","context_length":200000,"pricing":{"prompt":"0.000007","completion":"0.000008"},"capabilities":{"features":["tools"]}},
		{"id":"vendor/model-f-20250929","context_length":200000,"pricing":{"prompt":"0.000009","completion":"0.000010"},"capabilities":{"features":["tools"]}}
	]}`)

	b := NewBuilder(time.Hour, WithEndpoint(srv.URL, "secret"))

	for _, tc := range []struct {
		name   string
		ok     bool
		prompt float64
	}{
		{name: "vendor/model-a", ok: true, prompt: 2e-6},               // served id
		{name: "model-a", ok: true, prompt: 2e-6},                      // vendor-stripped id, also an alias
		{name: "model-a-20260101", ok: true, prompt: 2e-6},             // gateway alias
		{name: "model-a-2026-03-05", ok: true, prompt: 2e-6},           // dated echo, same model, not an alias
		{name: "vendor/model-b", ok: true, prompt: 1e-6},               // served id, exact wins over the name index
		{name: "model-b", ok: false},                                   // two served ids claim it
		{name: "model-d-20260301", ok: true, prompt: 5e-6},             // dated echo of a bare served id
		{name: "model-e-reasoning-20260301", ok: true, prompt: 7e-6},   // dated echo of an effort variant
		{name: "model-e", ok: false},                                   // a different product, not the served effort variant
		{name: "model-e-20260301", ok: false},                          // nor its snapshot
		{name: "model-f", ok: true, prompt: 9e-6},                      // undated echo of a dated served id
		{name: "model-c", ok: false},                                   // not served
		{name: "vendor.model-a-20260101-v1:0", ok: true, prompt: 2e-6}, // Bedrock echo->snapshotKey model-a->vendor/model-a
		{name: "vendor.model-b-v1:0", ok: false},                       // Bedrock echo->model-b, two served ids claim it
	} {
		t.Run(tc.name, func(t *testing.T) {
			price, ok := b.Rate(context.Background(), tc.name)
			require.Equal(t, tc.ok, ok)

			if tc.ok {
				assert.InDelta(t, tc.prompt, price.Prompt, 1e-15)
			}
		})
	}
}

// TestBuilderContextWindowOpenRouterExactOnly pins the OpenRouter leg: the
// window resolves by the exact served slug only, as Rate does.
func TestBuilderContextWindowOpenRouterExactOnly(t *testing.T) {
	srv, _ := stubList(t, `{"data":[
		{"id":"anthropic/claude-sonnet-5.5","context_length":1000000,
		 "pricing":{"prompt":"0.000003","completion":"0.000015"},
		 "supported_parameters":["tools"]}]}`)

	b := NewBuilder(0, WithOpenRouterURL(srv.URL))
	ctx := context.Background()

	assert.Equal(t, 1000000, b.ContextWindow(ctx, "anthropic/claude-sonnet-5.5"))
	assert.Zero(t, b.ContextWindow(ctx, "claude-sonnet-5.5"), "no name resolution on the OpenRouter leg")
	assert.Zero(t, b.ContextWindow(ctx, "anthropic/claude-sonnet-5.5-20261001"), "no snapshot resolution on the OpenRouter leg")
	assert.Zero(t, b.ContextWindow(ctx, "anthropic/unknown"))

	_, priced := b.Rate(ctx, "claude-sonnet-5.5")
	assert.False(t, priced, "Rate stays exact-slug on the OpenRouter leg")
}

// TestBuilderContextWindowEndpointResolvesLikeRate: on the endpoint leg the
// window is found for every name Rate prices, through the same alias and
// snapshot fallbacks.
func TestBuilderContextWindowEndpointResolvesLikeRate(t *testing.T) {
	srv, _ := stubList(t, `{"data":[
		{"id":"vendor/model-a","context_length":200000,"alias_names":["eu-model-a"],
		 "pricing":{"prompt":"0.000003","completion":"0.000015"},
		 "capabilities":{"features":["tools"]}},
		{"id":"vendor/model-b","pricing":{"prompt":"0.000003","completion":"0.000015"},
		 "capabilities":{"features":["tools"]}}]}`)

	b := NewBuilder(0, WithEndpoint(srv.URL, "secret"))
	ctx := context.Background()

	tests := []struct {
		name   string
		want   int
		listed bool
	}{
		{name: "vendor/model-a", want: 200000, listed: true},
		{name: "model-a", want: 200000, listed: true},
		{name: "eu-model-a", want: 200000, listed: true},
		{name: "model-a-2026-01-01", want: 200000, listed: true},
		{name: "vendor/model-b", want: 0, listed: true},
		{name: "vendor/unknown", want: 0, listed: false},
	}

	for _, tt := range tests {
		assert.Equal(t, tt.want, b.ContextWindow(ctx, tt.name), tt.name)

		_, found := b.Rate(ctx, tt.name)
		assert.Equal(t, tt.listed, found, "Rate resolves %s the same way", tt.name)
	}
}

func TestBuilderContextWindowNilReceiver(t *testing.T) {
	var b *Builder

	assert.Zero(t, b.ContextWindow(context.Background(), "any-model"))
}

// TestBuilderRateNeedsAPublishedPrice: Rate has no rate for a served model
// without a published price, so no cost path books it at $0, while a model
// published at 0 is priced at $0. Both legs.
func TestBuilderRateNeedsAPublishedPrice(t *testing.T) {
	endpointSrv, _ := stubList(t, `{"data":[
		{"id":"vendor/unpriced","context_length":1000,"capabilities":{"features":["tools"]}},
		{"id":"vendor/free","context_length":1000,"pricing":{"prompt":"0","completion":"0"},"capabilities":{"features":["tools"]}}
	]}`)

	orSrv, _ := stubList(t, `{"data":[
		{"id":"openrouter/auto","context_length":1000,"pricing":{"prompt":"-1","completion":"-1"},"supported_parameters":["tools"]},
		{"id":"vendor/model:free","context_length":1000,"pricing":{"prompt":"0","completion":"0"},"supported_parameters":["tools"]}
	]}`)

	endpoint := NewBuilder(time.Hour, WithEndpoint(endpointSrv.URL, "secret"))
	openRouter := NewBuilder(time.Hour, WithOpenRouterURL(orSrv.URL))

	tests := []struct {
		name   string
		b      *Builder
		slug   string
		wantOK bool
	}{
		{name: "endpoint without a pricing block", b: endpoint, slug: "vendor/unpriced"},
		{name: "endpoint name echo of an unpriced model", b: endpoint, slug: "unpriced"},
		{name: "endpoint free model", b: endpoint, slug: "vendor/free", wantOK: true},
		{name: "OpenRouter negative price", b: openRouter, slug: "openrouter/auto"},
		{name: "OpenRouter free model", b: openRouter, slug: "vendor/model:free", wantOK: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()

			// Served: the same name lookup sizes it.
			require.Equal(t, 1000, tt.b.ContextWindow(ctx, tt.slug))

			price, ok := tt.b.Rate(ctx, tt.slug)
			assert.Equal(t, tt.wantOK, ok)
			assert.Equal(t, ModelPrice{}, price)
		})
	}
}

// TestBuilderModels: the endpoint list keeps the tool-capable entries only,
// sorted by ID, each with its price and whether the gateway priced it: a
// price of 0 is priced, a missing one is not.
func TestBuilderModels(t *testing.T) {
	srv, _ := stubList(t, `{"data":[
		{"id":"vendor/unpriced","context_length":64000,"capabilities":{"features":["tools"]}},
		{"id":"vendor/priced","context_length":200000,
		 "pricing":{"prompt":"0.000003","completion":"0.000015","input_cache_read":"0.0000003","input_cache_write":"0.00000375"},
		 "capabilities":{"features":["tools"]}},
		{"id":"vendor/no-tools","context_length":32000,"pricing":{"prompt":"0.000001","completion":"0.000002"},
		 "capabilities":{"features":[]}},
		{"id":"vendor/free","context_length":128000,"pricing":{"prompt":"0","completion":"0"},
		 "capabilities":{"features":["tools"]}},
		{"id":"vendor/half-priced","context_length":96000,"pricing":{"prompt":"0.000003"},
		 "capabilities":{"features":["tools"]}}
	]}`)

	b := NewBuilder(time.Hour, WithEndpoint(srv.URL, "secret"))

	got, err := b.Models(context.Background())
	require.NoError(t, err)

	assert.Equal(t, []Model{
		{ID: "vendor/free", ContextWindow: 128000, Priced: true},
		{ID: "vendor/half-priced", ContextWindow: 96000},
		{
			ID: "vendor/priced", ContextWindow: 200000, Priced: true,
			Price: ModelPrice{Prompt: 0.000003, Completion: 0.000015, CacheRead: 0.0000003, CacheWrite: 0.00000375},
		},
		{ID: "vendor/unpriced", ContextWindow: 64000},
	}, got)
}

// TestBuilderModelsOpenRouterLeg: on the OpenRouter leg the list holds every
// tool-capable model of every vendor.
func TestBuilderModelsOpenRouterLeg(t *testing.T) {
	srv, _ := stubList(t, `{"data":[
		{"id":"unlisted-vendor/model-x","context_length":8192,"pricing":{"prompt":"0.000001","completion":"0.000002"},"supported_parameters":["tools"]},
		{"id":"anthropic/claude-sonnet-4.5","context_length":200000,"pricing":{"prompt":"0.000003","completion":"0.000015"},"supported_parameters":["tools"]},
		{"id":"anthropic/claude-no-tools","context_length":200000,"pricing":{"prompt":"0.000003","completion":"0.000015"},"supported_parameters":[]}
	]}`)

	b := NewBuilder(time.Hour, WithOpenRouterURL(srv.URL))

	got, err := b.Models(context.Background())
	require.NoError(t, err)

	ids := make([]string, len(got))
	for i, m := range got {
		ids[i] = m.ID
	}

	assert.Equal(t, []string{"anthropic/claude-sonnet-4.5", "unlisted-vendor/model-x"}, ids)
}

// TestBuilderModelsEmptyList: a gateway that lists nothing tool-capable is a
// loaded, empty list, not a failure.
func TestBuilderModelsEmptyList(t *testing.T) {
	for name, body := range map[string]string{
		"no models":            `{"data":[]}`,
		"no tool-capable ones": `{"data":[{"id":"vendor/no-tools","capabilities":{"features":[]}}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			srv, _ := stubList(t, body)

			b := NewBuilder(time.Hour, WithEndpoint(srv.URL, "secret"))

			got, err := b.Models(context.Background())
			require.NoError(t, err)
			assert.NotNil(t, got)
			assert.Empty(t, got)
		})
	}
}

// TestBuilderModelsRefreshFailure: before the gateway list ever loads, Models
// reports the refresh error; once it has loaded, a later failed refresh
// serves the last list without an error.
func TestBuilderModelsRefreshFailure(t *testing.T) {
	var (
		fail atomic.Bool
		hits atomic.Int32
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)

		if fail.Load() {
			w.WriteHeader(http.StatusInternalServerError)

			return
		}

		_, _ = w.Write([]byte(`{"data":[{"id":"model-a","context_length":200000,"capabilities":{"features":["tools"]}}]}`))
	}))
	t.Cleanup(srv.Close)

	b := NewBuilder(time.Hour, WithEndpoint(srv.URL, "secret"))
	ctx := context.Background()

	fail.Store(true)

	got, err := b.Models(ctx)
	require.Error(t, err)
	require.NotErrorIs(t, err, errNoSnapshot, "the refresh error is reported")
	assert.Nil(t, got)

	got, err = b.Models(ctx)
	require.Error(t, err, "within the cooldown the error stays")
	require.NotErrorIs(t, err, errNoSnapshot, "the refresh error is reported")
	assert.Nil(t, got)
	require.EqualValues(t, 1, hits.Load())

	fail.Store(false)
	expire(b)

	got, err = b.Models(ctx)
	require.NoError(t, err)
	require.Len(t, got, 1)

	fail.Store(true)
	expire(b)

	got, err = b.Models(ctx)
	require.NoError(t, err, "a snapshot exists, so a failed refresh is no error")
	require.Len(t, got, 1)
	assert.Equal(t, "model-a", got[0].ID)
	assert.EqualValues(t, 3, hits.Load())
}

func TestBuilderModelsNilReceiver(t *testing.T) {
	var b *Builder

	got, err := b.Models(context.Background())
	require.ErrorIs(t, err, ErrNoCatalog)
	assert.Nil(t, got)
}
