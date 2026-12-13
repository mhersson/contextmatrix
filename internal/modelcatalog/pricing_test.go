package modelcatalog

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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
