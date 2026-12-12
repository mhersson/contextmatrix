package modelcatalog

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestApplyTokenCostsResolutionOrder(t *testing.T) {
	costs := map[string]ModelPrice{
		"vendor/exact-slug":      {Prompt: 1e-6, Completion: 2e-6},
		"bare-name":              {Prompt: 3e-6, Completion: 4e-6, CacheRead: 5e-7, CacheWrite: 6e-6},
		"dated-alias-20250101":   {Prompt: 7e-6, Completion: 8e-6},
		"vendor/endpoint-priced": {Prompt: 9e-6, Completion: 9e-6},
		"vendor/gateway-free":    {Prompt: 9e-6, Completion: 9e-6},
		"vendor/partial":         {Prompt: 2e-6, Completion: 3e-6},
		"free-row":               {},
	}

	cat := map[string]orEntry{
		"vendor/exact-slug": {Tools: true},
		"vendor/bare-name":  {Tools: true},
		"vendor/dated":      {Tools: true, Aliases: []string{"unknown-alias", "dated-alias-20250101"}},
		// The gateway priced these, a published 0 included: token_costs must
		// not touch them.
		"vendor/endpoint-priced": {Tools: true, PromptPrice: 1e-9, CompletionPrice: 2e-9, Priced: true},
		"vendor/gateway-free":    {Tools: true, Priced: true},
		// A prompt price alone is no price: token_costs fills it, or it is
		// reported unpriced.
		"vendor/partial":         {Tools: true, PromptPrice: 1e-9},
		"vendor/partial-unknown": {Tools: true, PromptPrice: 1e-9},
		// A rate row that prices nothing is treated as absent.
		"vendor/free-row": {Tools: true, Aliases: []string{"free-row"}},
		"vendor/unknown":  {Tools: true},
		// Not tool-capable: unpriced, but never reported (embeddings and the like
		// are not selection candidates).
		"vendor/embed": {},
	}

	filled, unpriced := applyTokenCosts(cat, costs)

	assert.Equal(t, 4, filled)
	assert.Equal(t, []string{"vendor/free-row", "vendor/partial-unknown", "vendor/unknown"}, unpriced)

	assert.InDelta(t, 1e-6, cat["vendor/exact-slug"].PromptPrice, 1e-15)
	assert.InDelta(t, 3e-6, cat["vendor/bare-name"].PromptPrice, 1e-15)
	assert.InDelta(t, 4e-6, cat["vendor/bare-name"].CompletionPrice, 1e-15)
	assert.InDelta(t, 5e-7, cat["vendor/bare-name"].CacheReadPrice, 1e-15)
	assert.InDelta(t, 6e-6, cat["vendor/bare-name"].CacheWritePrice, 1e-15)
	assert.InDelta(t, 7e-6, cat["vendor/dated"].PromptPrice, 1e-15)
	assert.InDelta(t, 1e-9, cat["vendor/endpoint-priced"].PromptPrice, 1e-15)
	assert.Zero(t, cat["vendor/unknown"].PromptPrice)
	assert.Zero(t, cat["vendor/gateway-free"].PromptPrice)
	assert.InDelta(t, 2e-6, cat["vendor/partial"].PromptPrice, 1e-15)
	assert.InDelta(t, 3e-6, cat["vendor/partial"].CompletionPrice, 1e-15)
	assert.True(t, cat["vendor/partial"].Priced)
	assert.False(t, cat["vendor/partial-unknown"].Priced)

	assert.Equal(t, priceSourceGateway, cat["vendor/endpoint-priced"].PriceSource)
	assert.Equal(t, priceSourceGateway, cat["vendor/gateway-free"].PriceSource)
	assert.Equal(t, priceSourceTokenCosts, cat["vendor/partial"].PriceSource)
	assert.Equal(t, priceSourceTokenCosts, cat["vendor/exact-slug"].PriceSource)
	assert.Equal(t, priceSourceTokenCosts, cat["vendor/bare-name"].PriceSource)
	assert.Equal(t, priceSourceTokenCosts, cat["vendor/dated"].PriceSource)
	assert.Empty(t, cat["vendor/unknown"].PriceSource, "nothing priced it")
	assert.Empty(t, cat["vendor/free-row"].PriceSource, "a rate row pricing nothing is absent")
}

func TestApplyTokenCostsNoTable(t *testing.T) {
	cat := map[string]orEntry{"vendor/a": {Tools: true}}

	filled, unpriced := applyTokenCosts(cat, nil)

	assert.Zero(t, filled)
	assert.Equal(t, []string{"vendor/a"}, unpriced)
}

// TestBuilderPricesEndpointCandidatesFromTokenCosts is the regression guard for
// the whole point of the fallback: a gateway that publishes no pricing block
// must still hand the agent priced candidates, or the selector's price band
// collapses to zero and every pick goes to the highest prior.
func TestBuilderPricesEndpointCandidatesFromTokenCosts(t *testing.T) {
	endpointSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"vendor/model-a","context_length":200000,
			"alias_names":["model-a","eu-model-a"],
			"capabilities":{"features":["tools"]}}]}`))
	}))
	defer endpointSrv.Close()

	aaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"slug":"model-a","model_creator":{"name":"vendor"},
			"evaluations":{"artificial_analysis_coding_index":null,"artificial_analysis_intelligence_index":80}}]}`))
	}))
	defer aaSrv.Close()

	b := NewBuilder("aa-key", 0.5, []string{"vendor"}, time.Hour,
		WithEndpoint(endpointSrv.URL, "secret", nil),
		WithTokenCosts(map[string]ModelPrice{"model-a": {Prompt: 3e-6, Completion: 15e-6}}))
	b.aaEndpoint = aaSrv.URL

	cands := b.Candidates(context.Background())
	require.Len(t, cands, 1)
	assert.InDelta(t, 3e-6, cands[0].PromptPricePerTok, 1e-15)
	assert.InDelta(t, 15e-6, cands[0].CompletionPricePerTok, 1e-15)

	// The same fill feeds the cost paths through Rate.
	price, ok := b.Rate(context.Background(), "vendor/model-a")
	require.True(t, ok)
	assert.InDelta(t, 3e-6, price.Prompt, 1e-15)
}

func TestFetchEndpointCatalogCapturesAliases(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"vendor/model-a","context_length":1000,
			"alias_names":["model-a","eu-model-a"],"capabilities":{"features":["tools"]}}]}`))
	}))
	defer srv.Close()

	out, err := fetchEndpointCatalog(context.Background(), srv.URL, "secret")
	require.NoError(t, err)
	assert.Equal(t, []string{"model-a", "eu-model-a"}, out["vendor/model-a"].Aliases)
}

// TestApplyAAListPricesFillsCapturedEntries: every captured list price lands
// on its entry with all four rates and the aa tag, replacing a token_costs
// fill; a slug the catalog no longer holds is skipped, and so is an entry the
// gateway priced, at 0 included.
func TestApplyAAListPricesFillsCapturedEntries(t *testing.T) {
	cat := map[string]orEntry{
		"vendor/filled":       {Tools: true, PromptPrice: 3e-6, CompletionPrice: 15e-6, PriceSource: priceSourceTokenCosts, Priced: true},
		"vendor/priced":       {Tools: true, PromptPrice: 1e-6, CompletionPrice: 2e-6, PriceSource: priceSourceGateway, Priced: true},
		"vendor/gateway-free": {Tools: true, PriceSource: priceSourceGateway, Priced: true},
	}
	prices := map[string]ModelPrice{
		"vendor/filled":       {Prompt: 2e-6, Completion: 8e-6, CacheRead: 0.2e-6, CacheWrite: 2.5e-6},
		"vendor/gateway-free": {Prompt: 2e-6, Completion: 8e-6},
		"vendor/gone":         {Prompt: 1e-6},
	}

	assert.Equal(t, 1, applyAAListPrices(cat, prices))

	assert.Equal(t, orEntry{
		Tools: true, PromptPrice: 2e-6, CompletionPrice: 8e-6,
		CacheReadPrice: 0.2e-6, CacheWritePrice: 2.5e-6, PriceSource: priceSourceAA, Priced: true,
	}, cat["vendor/filled"])
	assert.Equal(t, orEntry{Tools: true, PromptPrice: 1e-6, CompletionPrice: 2e-6, PriceSource: priceSourceGateway, Priced: true}, cat["vendor/priced"])
	assert.Equal(t, orEntry{Tools: true, PriceSource: priceSourceGateway, Priced: true}, cat["vendor/gateway-free"])
	assert.NotContains(t, cat, "vendor/gone")
}

// TestWarnUnpricedSkipsEntriesPricedSince: the unpriced list applyTokenCosts
// returned is warned about only for slugs still unpriced after the AA fill; a
// model the gateway published at 0 is priced.
func TestWarnUnpricedSkipsEntriesPricedSince(t *testing.T) {
	var buf bytes.Buffer

	prev := slog.Default()

	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	cat := map[string]orEntry{
		"vendor/aa-priced":      {Tools: true, PromptPrice: 2e-6, CompletionPrice: 8e-6, PriceSource: priceSourceAA, Priced: true},
		"vendor/gateway-free":   {Tools: true, Priced: true},
		"vendor/still-unpriced": {Tools: true},
	}

	warnUnpriced(cat, []string{"vendor/aa-priced", "vendor/gateway-free", "vendor/still-unpriced"})

	assert.Contains(t, buf.String(), "slug=vendor/still-unpriced")
	assert.NotContains(t, buf.String(), "slug=vendor/aa-priced")
	assert.NotContains(t, buf.String(), "slug=vendor/gateway-free")
}

// TestBuilderKeepsFreeGatewayPriceForCardCosts: a model the gateway publishes
// at 0 keeps its $0 card price against both an AA list price and a
// token_costs row, while a model with only a prompt price takes the
// token_costs fill.
func TestBuilderKeepsFreeGatewayPriceForCardCosts(t *testing.T) {
	endpointSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[
			{"id":"vendor/model-a","context_length":1000,"pricing":{"prompt":"0","completion":"0"},"capabilities":{"features":["tools"]}},
			{"id":"vendor/model-t","context_length":1000,"pricing":{"prompt":"0","completion":"0"},"capabilities":{"features":["tools"]}},
			{"id":"vendor/model-p","context_length":1000,"pricing":{"prompt":"0.000001"},"capabilities":{"features":["tools"]}}
		]}`))
	}))
	defer endpointSrv.Close()

	aaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"slug":"model-a","model_creator":{"name":"vendor"},
			"evaluations":{"artificial_analysis_coding_index":null,"artificial_analysis_intelligence_index":80},
			"pricing":{"price_1m_input_tokens":2,"price_1m_output_tokens":8}}]}`))
	}))
	defer aaSrv.Close()

	b := NewBuilder("aa-key", 0.5, []string{"vendor"}, time.Hour,
		WithEndpoint(endpointSrv.URL, "secret", nil),
		WithTokenCosts(map[string]ModelPrice{
			"vendor/model-t": {Prompt: 5e-6, Completion: 9e-6},
			"vendor/model-p": {Prompt: 3e-6, Completion: 15e-6},
		}))
	b.aaEndpoint = aaSrv.URL

	ctx := context.Background()

	for _, slug := range []string{"vendor/model-a", "vendor/model-t"} {
		price, ok := b.Rate(ctx, slug)
		require.True(t, ok, slug)
		assert.Equal(t, ModelPrice{}, price, slug)
	}

	price, ok := b.Rate(ctx, "vendor/model-p")
	require.True(t, ok)
	assert.InDelta(t, 3e-6, price.Prompt, 1e-15)
	assert.InDelta(t, 15e-6, price.Completion, 1e-15)
}
