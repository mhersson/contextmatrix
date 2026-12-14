package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mhersson/contextmatrix/internal/config"
	"github.com/mhersson/contextmatrix/internal/modelcatalog"
	"github.com/mhersson/contextmatrix/internal/service"
)

// stubModels serves a /models list holding one tool-capable model, id.
func stubModels(t *testing.T, id string) *httptest.Server {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"` + id + `","context_length":1000,
			"pricing":{"prompt":"0.000001","completion":"0.000002"},
			"supported_parameters":["tools"],"capabilities":{"features":["tools"]}}]}`))
	}))
	t.Cleanup(srv.Close)

	return srv
}

// TestNewCatalogBuilder: a Builder exists exactly when llm_endpoint.type is
// set and a backend is configured, and it reads the list of that type's leg.
func TestNewCatalogBuilder(t *testing.T) {
	orSrv := stubModels(t, "or/model")
	endpointSrv := stubModels(t, "endpoint/model")

	disabled := false

	tests := []struct {
		name      string
		llmType   string
		agent     *config.AgentBackendConfig
		chat      *config.ChatBackendConfig
		architect *config.ArchitectBackendConfig
		// wantModel is the model the Builder lists; "" means no Builder.
		wantModel string
	}{
		{name: "no backend, openrouter", llmType: config.LLMEndpointTypeOpenRouter},
		{name: "no backend, openai", llmType: config.LLMEndpointTypeOpenAI},
		{name: "no llm_endpoint, agent", agent: &config.AgentBackendConfig{}},
		{name: "no llm_endpoint, chat", chat: &config.ChatBackendConfig{}},
		{name: "no llm_endpoint, architect", architect: &config.ArchitectBackendConfig{}},
		{name: "openrouter, disabled architect only", llmType: config.LLMEndpointTypeOpenRouter, architect: &config.ArchitectBackendConfig{Enabled: &disabled}},
		{name: "openrouter, agent", llmType: config.LLMEndpointTypeOpenRouter, agent: &config.AgentBackendConfig{}, wantModel: "or/model"},
		{name: "openrouter, chat only", llmType: config.LLMEndpointTypeOpenRouter, chat: &config.ChatBackendConfig{}, wantModel: "or/model"},
		{name: "openrouter, architect only", llmType: config.LLMEndpointTypeOpenRouter, architect: &config.ArchitectBackendConfig{}, wantModel: "or/model"},
		{name: "openai, agent", llmType: config.LLMEndpointTypeOpenAI, agent: &config.AgentBackendConfig{}, wantModel: "endpoint/model"},
		{name: "openai, chat only", llmType: config.LLMEndpointTypeOpenAI, chat: &config.ChatBackendConfig{}, wantModel: "endpoint/model"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.Config{}
			cfg.LLMEndpoint.Type = tt.llmType
			cfg.LLMEndpoint.BaseURL = endpointSrv.URL
			cfg.LLMEndpoint.APIKey = "made-up"
			cfg.Backends.Agent = tt.agent
			cfg.Backends.Chat = tt.chat
			cfg.Backends.Architect = tt.architect

			b := newCatalogBuilder(cfg, modelcatalog.WithOpenRouterURL(orSrv.URL))

			if tt.wantModel == "" {
				assert.Nil(t, b)

				return
			}

			require.NotNil(t, b)

			models, err := b.Models(t.Context())
			require.NoError(t, err)
			require.Len(t, models, 1)
			assert.Equal(t, tt.wantModel, models[0].ID)
		})
	}
}

// TestCatalogRateLookup_PublishedPrice: a served endpoint model without a
// published price has no rate, and a model published at 0 has a zero rate.
func TestCatalogRateLookup_PublishedPrice(t *testing.T) {
	endpointSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[
			{"id":"vendor/unpriced","capabilities":{"features":["tools"]}},
			{"id":"vendor/free","pricing":{"prompt":"0","completion":"0"},"capabilities":{"features":["tools"]}}
		]}`))
	}))
	t.Cleanup(endpointSrv.Close)

	lookup := catalogRateLookup(t.Context(), modelcatalog.NewBuilder(time.Hour,
		modelcatalog.WithEndpoint(endpointSrv.URL, "secret")))

	_, ok := lookup("vendor/unpriced")
	assert.False(t, ok)

	rate, ok := lookup("vendor/free")
	require.True(t, ok)
	assert.Equal(t, service.ModelRate{}, rate)
}
