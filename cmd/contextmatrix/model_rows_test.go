package main

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/mhersson/contextmatrix/internal/config"
)

func TestModelRowsConfig(t *testing.T) {
	off := false

	tests := []struct {
		name         string
		agent        *config.AgentBackendConfig
		wantEndpoint string
	}{
		{name: "no agent backend", agent: nil, wantEndpoint: ""},
		{name: "agent disabled", agent: &config.AgentBackendConfig{Enabled: &off, DefaultModel: "x/y"}, wantEndpoint: ""},
		{name: "agent default model", agent: &config.AgentBackendConfig{DefaultModel: "x/y"}, wantEndpoint: "x/y"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.Config{
				LLMEndpoint: config.LLMEndpointConfig{Type: config.LLMEndpointTypeOpenRouter},
				ClaudeCode: config.ClaudeCodeConfig{
					Backends: []string{config.BackendNameAgent}, DefaultModel: "opus", Effort: "high",
				},
				Backends: config.Backends{Agent: tt.agent},
			}

			got := modelRowsConfig(cfg)

			assert.Equal(t, tt.wantEndpoint, got.EndpointDefaultModel)
			assert.Equal(t, config.LLMEndpointTypeOpenRouter, got.EndpointType)
			assert.Equal(t, []string{config.BackendNameAgent}, got.ClaudeCodeBackends)
			assert.Equal(t, "opus", got.ClaudeCodeDefaultModel)
			assert.Equal(t, "high", got.ClaudeCodeEffort)
		})
	}
}
