package modelcatalog

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"time"
)

// ORDefaultEndpoint is the OpenRouter models catalog (no auth required).
const ORDefaultEndpoint = "https://openrouter.ai/api/v1/models"

// orEntry is the OR catalog data the selector needs, keyed by OR slug.
// Aliases is populated by the endpoint leg only (OpenRouter publishes no
// aliases); it is the gateway's own alternate names for the model, used to
// resolve a token_costs row when the endpoint publishes no pricing.
type orEntry struct {
	PromptPrice     float64
	CompletionPrice float64
	CacheReadPrice  float64
	CacheWritePrice float64
	ContextWindow   int
	Tools           bool
	Aliases         []string
	// Priced is true when the gateway published both a prompt and a completion
	// price, 0 included, or a token_costs or AA fill priced the entry; Rate has
	// no rate for an entry without it.
	Priced bool
	// PriceSource is where PromptPrice and CompletionPrice came from, set on
	// the endpoint leg: gateway or token_costs by applyTokenCosts, aa by
	// applyAAListPrices. Zero when nothing priced the entry (and on the
	// OpenRouter leg, which never needs it).
	PriceSource priceSource
}

func fetchORCatalog(ctx context.Context, endpoint string) (map[string]orEntry, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("build OR request: %w", err)
	}

	client := &http.Client{Timeout: 30 * time.Second}

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("OR request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("OR unexpected status %d", resp.StatusCode)
	}

	var raw struct {
		Data []struct {
			ID            string `json:"id"`
			ContextLength int    `json:"context_length"`
			Pricing       struct {
				Prompt          string `json:"prompt"`
				Completion      string `json:"completion"`
				InputCacheRead  string `json:"input_cache_read"`
				InputCacheWrite string `json:"input_cache_write"`
			} `json:"pricing"`
			SupportedParameters []string `json:"supported_parameters"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return nil, fmt.Errorf("decode OR response: %w", err)
	}

	out := make(map[string]orEntry, len(raw.Data))
	for _, d := range raw.Data {
		pp, promptOK := parsePrice(d.Pricing.Prompt)
		cp, completionOK := parsePrice(d.Pricing.Completion)
		crp, _ := parsePrice(d.Pricing.InputCacheRead)
		cwp, _ := parsePrice(d.Pricing.InputCacheWrite)
		tools := slices.Contains(d.SupportedParameters, "tools")

		out[d.ID] = orEntry{
			PromptPrice:     pp,
			CompletionPrice: cp,
			CacheReadPrice:  crp,
			CacheWritePrice: cwp,
			ContextWindow:   d.ContextLength,
			Tools:           tools,
			Priced:          promptOK && completionOK,
		}
	}

	return out, nil
}

// parsePrice reads a per-token price string. ok is false for a missing,
// unparseable, non-finite or negative value (OpenRouter publishes -1 for
// dynamically priced routers), which reads as 0.
func parsePrice(s string) (float64, bool) {
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0, false
	}

	return v, true
}
