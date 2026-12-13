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

// TestTagGatewayPrices: an entry the gateway priced, a published 0 included,
// is tagged gateway; the tool-capable entries left without a price are
// returned sorted and stay untagged.
func TestTagGatewayPrices(t *testing.T) {
	cat := map[string]orEntry{
		"vendor/priced":       {Tools: true, PromptPrice: 1e-9, CompletionPrice: 2e-9, Priced: true},
		"vendor/gateway-free": {Tools: true, Priced: true},
		// A prompt price alone is no price.
		"vendor/partial": {Tools: true, PromptPrice: 1e-9},
		"vendor/unknown": {Tools: true},
		// Not tool-capable: unpriced, but never reported (embeddings and the like
		// are not selection candidates).
		"vendor/embed": {},
	}

	unpriced := tagGatewayPrices(cat)

	assert.Equal(t, []string{"vendor/partial", "vendor/unknown"}, unpriced)

	assert.Equal(t, priceSourceGateway, cat["vendor/priced"].PriceSource)
	assert.Equal(t, priceSourceGateway, cat["vendor/gateway-free"].PriceSource)
	assert.InDelta(t, 1e-9, cat["vendor/priced"].PromptPrice, 1e-15)

	for _, slug := range []string{"vendor/partial", "vendor/unknown", "vendor/embed"} {
		assert.Empty(t, cat[slug].PriceSource, slug)
		assert.False(t, cat[slug].Priced, slug)
	}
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
// on its unpriced entry with all four rates and the aa tag; a slug the
// catalog no longer holds is skipped, and so is an entry the gateway priced,
// at 0 included.
func TestApplyAAListPricesFillsCapturedEntries(t *testing.T) {
	cat := map[string]orEntry{
		"vendor/filled":       {Tools: true},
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

// TestWarnUnpricedSkipsEntriesPricedSince: the unpriced list tagGatewayPrices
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
// at 0 keeps its $0 card price against an AA list price.
func TestBuilderKeepsFreeGatewayPriceForCardCosts(t *testing.T) {
	endpointSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[
			{"id":"vendor/model-a","context_length":1000,"pricing":{"prompt":"0","completion":"0"},"capabilities":{"features":["tools"]}}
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
		WithEndpoint(endpointSrv.URL, "secret", nil))
	b.aaEndpoint = aaSrv.URL

	price, ok := b.Rate(context.Background(), "vendor/model-a")
	require.True(t, ok)
	assert.Equal(t, ModelPrice{}, price)
}
