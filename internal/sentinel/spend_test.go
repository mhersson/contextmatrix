package sentinel

import (
	"testing"

	protocol "github.com/mhersson/contextmatrix-protocol"
	"github.com/stretchr/testify/assert"
)

// ratePricer prices its models per token kind: prompt, cache read, cache
// creation, completion.
type ratePricer map[string][4]float64

func (r ratePricer) PriceTokens(model string, prompt, cacheRead, cacheCreation, completion int64) (float64, bool) {
	rate, ok := r[model]
	if !ok {
		return 0, false
	}

	return float64(prompt)*rate[0] + float64(cacheRead)*rate[1] + float64(cacheCreation)*rate[2] + float64(completion)*rate[3], true
}

func TestPriceUsage(t *testing.T) {
	pricer := ratePricer{"vendor/model-a": {1e-5, 1e-6, 2e-5, 4e-5}, "vendor/free": {}}
	// 1000*1e-5 + 2000*1e-6 + 100*2e-5 + 150*4e-5 = 0.02
	tokens := protocol.LogTokenUsage{InputTokens: 1000, CacheReadTokens: 2000, CacheCreateTokens: 100, OutputTokens: 150}

	withCost := func(model string, usd float64) protocol.RunUsage {
		u := protocol.RunUsage{Model: model, LogTokenUsage: tokens}
		u.CostUSD = usd

		return u
	}
	subscription := func(model string, usd float64) protocol.RunUsage {
		u := withCost(model, usd)
		u.CostBasis = protocol.CostBasisSubscription

		return u
	}

	tests := []struct {
		name         string
		rows         []protocol.RunUsage
		want         float64
		wantUnpriced bool
	}{
		{"no rows", nil, 0, false},
		{"gateway cost wins", []protocol.RunUsage{withCost("vendor/model-a", 0.15)}, 0.15, false},
		{"gateway cost on a model with no price", []protocol.RunUsage{withCost("vendor/unknown", 0.15)}, 0.15, false},
		{"catalog estimate without a cost", []protocol.RunUsage{withCost("vendor/model-a", 0)}, 0.02, false},
		{"a free model is priced at zero", []protocol.RunUsage{withCost("vendor/free", 0)}, 0, false},
		{"tokens without a cost or a price", []protocol.RunUsage{withCost("vendor/unknown", 0)}, 0, true},
		{"cache reads alone without a price", []protocol.RunUsage{{Model: "vendor/unknown", LogTokenUsage: protocol.LogTokenUsage{CacheReadTokens: 10}}}, 0, true},
		{"no tokens and no price", []protocol.RunUsage{{Model: "vendor/unknown"}}, 0, false},
		{"subscription row with its figure", []protocol.RunUsage{subscription("claude-sonnet-5-5", 0.3)}, 0.3, false},
		{"subscription row without a figure or a price", []protocol.RunUsage{subscription("claude-sonnet-5-5", 0)}, 0, false},
		{"rows add up", []protocol.RunUsage{
			withCost("vendor/model-a", 0.15), withCost("vendor/model-a", 0), withCost("vendor/unknown", 0),
		}, 0.17, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			usd, unpriced := priceUsage(tt.rows, pricer)
			assert.InDelta(t, tt.want, usd, 1e-12)
			assert.Equal(t, tt.wantUnpriced, unpriced)
		})
	}
}

// recordingPricer prices like ratePricer and records each model it is asked
// for.
type recordingPricer struct {
	ratePricer
	asked []string
}

func (r *recordingPricer) PriceTokens(model string, prompt, cacheRead, cacheCreation, completion int64) (float64, bool) {
	r.asked = append(r.asked, model)

	return r.ratePricer.PriceTokens(model, prompt, cacheRead, cacheCreation, completion)
}

// A Claude Code row charges Claude Code's own figure and is never priced from
// a rate, even for a model the pricer knows; only endpoint rows reach it.
func TestPriceUsage_SubscriptionRowsChargeTheFigure(t *testing.T) {
	tokens := protocol.LogTokenUsage{InputTokens: 1000, CacheReadTokens: 2000, CacheCreateTokens: 100, OutputTokens: 150}

	subscription := func(usd float64) protocol.RunUsage {
		u := protocol.RunUsage{Model: "claude-sonnet-5-5", LogTokenUsage: tokens}
		u.CostUSD = usd
		u.CostBasis = protocol.CostBasisSubscription

		return u
	}
	endpoint := protocol.RunUsage{Model: "vendor/model-a", LogTokenUsage: tokens}

	tests := []struct {
		name      string
		rows      []protocol.RunUsage
		want      float64
		wantAsked []string
	}{
		{"the figure, not the rate", []protocol.RunUsage{subscription(0.3)}, 0.3, nil},
		{"no figure charges nothing", []protocol.RunUsage{subscription(0)}, 0, nil},
		{"a negative figure counts 0", []protocol.RunUsage{subscription(-1)}, 0, nil},
		{"only the endpoint row is priced", []protocol.RunUsage{subscription(0), endpoint}, 0.02, []string{"vendor/model-a"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := &recordingPricer{ratePricer: ratePricer{
				"claude-sonnet-5-5": {1e-3, 1e-3, 1e-3, 1e-3},
				"vendor/model-a":    {1e-5, 1e-6, 2e-5, 4e-5},
			}}

			usd, unpriced := priceUsage(tt.rows, p)
			assert.InDelta(t, tt.want, usd, 1e-12)
			assert.False(t, unpriced)
			assert.Equal(t, tt.wantAsked, p.asked)
		})
	}
}
