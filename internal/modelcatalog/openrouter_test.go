package modelcatalog

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFetchORCatalogParsesPriceWindowTools(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[
			{"id":"z-ai/glm-5.2","context_length":1048576,
			 "pricing":{"prompt":"0.0000012","completion":"0.0000041","input_cache_read":"0.0000005","input_cache_write":"0.00000625"},
			 "supported_parameters":["tools","temperature"]},
			{"id":"some/no-tools","context_length":8192,
			 "pricing":{"prompt":"0.000001","completion":"0.000002"},
			 "supported_parameters":["temperature"]}
		]}`))
	}))
	defer srv.Close()

	cat, err := fetchORCatalog(context.Background(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}

	e, ok := cat["z-ai/glm-5.2"]
	if !ok {
		t.Fatal("glm-5.2 missing")
	}

	if !e.Tools || e.ContextWindow != 1048576 || e.PromptPrice != 0.0000012 || e.CompletionPrice != 0.0000041 {
		t.Errorf("bad OR parse: %+v", e)
	}

	if e.CacheReadPrice != 0.0000005 || e.CacheWritePrice != 0.00000625 {
		t.Errorf("bad OR cache price parse: %+v", e)
	}

	if cat["some/no-tools"].Tools {
		t.Error("no-tools model marked tools-capable")
	}
}

// TestFetchORCatalogPricedFlag: a published price, 0 included, prices the
// model; a missing, negative (OpenRouter's -1 for dynamically priced routers)
// or non-finite price is no price and is stored as 0.
func TestFetchORCatalogPricedFlag(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[
			{"id":"vendor/paid","pricing":{"prompt":"0.000001","completion":"0.000002"},"supported_parameters":["tools"]},
			{"id":"vendor/model:free","pricing":{"prompt":"0","completion":"0"},"supported_parameters":["tools"]},
			{"id":"vendor/no-pricing","supported_parameters":["tools"]},
			{"id":"vendor/prompt-only","pricing":{"prompt":"0.000001"},"supported_parameters":["tools"]},
			{"id":"openrouter/auto","pricing":{"prompt":"-1","completion":"-1","input_cache_read":"-1"},"supported_parameters":["tools"]},
			{"id":"vendor/nan","pricing":{"prompt":"NaN","completion":"0"},"supported_parameters":["tools"]},
			{"id":"vendor/inf","pricing":{"prompt":"0","completion":"+Inf"},"supported_parameters":["tools"]}
		]}`))
	}))
	defer srv.Close()

	cat, err := fetchORCatalog(context.Background(), srv.URL)
	require.NoError(t, err)

	tests := []struct {
		slug       string
		priced     bool
		prompt     float64
		completion float64
	}{
		{slug: "vendor/paid", priced: true, prompt: 1e-6, completion: 2e-6},
		{slug: "vendor/model:free", priced: true},
		{slug: "vendor/no-pricing"},
		{slug: "vendor/prompt-only", prompt: 1e-6},
		{slug: "openrouter/auto"},
		{slug: "vendor/nan"},
		{slug: "vendor/inf"},
	}

	for _, tt := range tests {
		t.Run(tt.slug, func(t *testing.T) {
			e, ok := cat[tt.slug]
			require.True(t, ok)
			assert.Equal(t, tt.priced, e.Priced)
			assert.InDelta(t, tt.prompt, e.PromptPrice, 1e-15)
			assert.InDelta(t, tt.completion, e.CompletionPrice, 1e-15)
			assert.Zero(t, e.CacheReadPrice)
		})
	}
}
