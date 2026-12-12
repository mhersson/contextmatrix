package modelcatalog

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
)

// EndpointModel is a picker-facing projection of a served, tool-capable model.
type EndpointModel struct {
	ID        string
	Label     string
	MaxTokens int
}

// EndpointModels projects the Builder's cached catalog to the picker's
// tool-capable model list, reusing the single cached /models fetch that Rate
// and Candidates already share instead of a second independent fetch. Nil
// receiver yields nil (same footgun guard as Candidates/Rate).
func (b *Builder) EndpointModels(ctx context.Context) []EndpointModel {
	if b == nil {
		return nil
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	b.refreshIfStaleLocked(ctx)

	out := make([]EndpointModel, 0, len(b.lastCatalog))

	for id, e := range b.lastCatalog {
		if !e.Tools {
			continue
		}

		out = append(out, EndpointModel{ID: id, Label: id, MaxTokens: e.ContextWindow})
	}

	return out
}

// endpointPricing is the pricing block of an OpenAI-compatible /models entry.
// Two dialects are in the wild and the key sets do not overlap, so both are
// decoded and whichever one the gateway populated is used:
//
//   - OpenRouter's: USD per *token*, as decimal strings.
//   - per-million: USD per 1M tokens, as JSON numbers.
//
// A gateway switching dialects (or dropping the block) silently zeroes every
// price, which is why endpointPricing.rate falls back across both and
// applyTokenCosts covers the remainder.
//
// Long-context step pricing (`tiers`) is deliberately not read: CM prices a
// model with one rate pair, and the base tier is the honest choice for the
// selector's price band. Cost accounting of a run that crosses a tier boundary
// therefore understates it - `token_costs` is the lever if that matters.
type endpointPricing struct {
	// OpenRouter dialect: USD per token, as strings.
	Prompt          string `json:"prompt"`
	Completion      string `json:"completion"`
	InputCacheRead  string `json:"input_cache_read"`
	InputCacheWrite string `json:"input_cache_write"`
	// Per-million dialect: USD per 1M tokens, as numbers. Pointers tell a
	// published 0 from a missing key.
	InputPer1M      *float64 `json:"input_per_1m"`
	OutputPer1M     *float64 `json:"output_per_1m"`
	CacheReadPer1M  *float64 `json:"cache_read_per_1m"`
	CacheWritePer1M *float64 `json:"cache_write_per_1m"`
}

// rate resolves the block to per-token USD. The per-token dialect wins when it
// prices anything at all; otherwise the per-million numbers are scaled down.
// priced is true when the per-token dialect publishes both a prompt and a
// completion price (0 included), or when its prompt and completion read as 0
// and the per-million dialect publishes both; a missing or negative price is
// no price and reads as 0.
// Cache rates resolve independently of the prompt/completion pair, so a gateway
// that omits them still yields usable input/output rates (0 leaves the
// multiplier convention in PriceTokens to derive them).
func (p endpointPricing) rate() (ModelPrice, bool) {
	prompt, promptOK := parsePrice(p.Prompt)
	completion, completionOK := parsePrice(p.Completion)
	cacheRead, _ := parsePrice(p.InputCacheRead)
	cacheWrite, _ := parsePrice(p.InputCacheWrite)

	out := ModelPrice{Prompt: prompt, Completion: completion, CacheRead: cacheRead, CacheWrite: cacheWrite}
	priced := promptOK && completionOK

	if out.Prompt == 0 && out.Completion == 0 {
		in, inOK := perMillionPrice(p.InputPer1M)
		output, outputOK := perMillionPrice(p.OutputPer1M)
		out.Prompt, out.Completion = in, output
		priced = priced || (inOK && outputOK)
	}

	if out.CacheRead == 0 {
		out.CacheRead, _ = perMillionPrice(p.CacheReadPer1M)
	}

	if out.CacheWrite == 0 {
		out.CacheWrite, _ = perMillionPrice(p.CacheWritePer1M)
	}

	return out, priced
}

// perMillionPrice scales a per-million price to per-token USD. ok is false for
// a missing or negative value, which reads as 0.
func perMillionPrice(v *float64) (float64, bool) {
	if v == nil || *v < 0 {
		return 0, false
	}

	return *v / 1e6, true
}

// fetchEndpointCatalog GETs an OpenAI-compatible /models listing (authenticated)
// and flattens it to the same orEntry shape used by the OpenRouter leg, so the
// fusion and cost code are leg-agnostic. Tool capability is read from
// capabilities.features, pricing from either dialect endpointPricing supports.
// A gateway that publishes no pricing at all yields unpriced entries;
// alias_names is carried so applyTokenCosts can resolve those against the
// operator's rate table.
func fetchEndpointCatalog(ctx context.Context, endpoint, apiKey string) (map[string]orEntry, error) {
	url := strings.TrimRight(endpoint, "/") + "/models"

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("build endpoint request: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Accept", "application/json")

	client := &http.Client{Timeout: 30 * time.Second}

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("endpoint request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("endpoint unexpected status %d", resp.StatusCode)
	}

	var raw struct {
		Data []struct {
			ID            string          `json:"id"`
			ContextLength int             `json:"context_length"`
			Pricing       endpointPricing `json:"pricing"`
			Capabilities  struct {
				Features []string `json:"features"`
			} `json:"capabilities"`
			AliasNames []string `json:"alias_names"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return nil, fmt.Errorf("decode endpoint response: %w", err)
	}

	out := make(map[string]orEntry, len(raw.Data))
	for _, d := range raw.Data {
		p, priced := d.Pricing.rate()

		out[d.ID] = orEntry{
			PromptPrice:     p.Prompt,
			CompletionPrice: p.Completion,
			CacheReadPrice:  p.CacheRead,
			CacheWritePrice: p.CacheWrite,
			ContextWindow:   d.ContextLength,
			Tools:           slices.Contains(d.Capabilities.Features, "tools"),
			Aliases:         d.AliasNames,
			Priced:          priced,
		}
	}

	return out, nil
}
