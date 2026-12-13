package sentinel

import protocol "github.com/mhersson/contextmatrix-protocol"

// Pricer estimates a model's cost from CM's model catalog (the gateway's
// published price, else the Artificial Analysis list price); false when the
// model has no price.
type Pricer interface {
	PriceTokens(model string, prompt, cacheRead, cacheCreation, completion int64) (float64, bool)
}

// priceUsage charges each row its gateway cost, else the catalog estimate. A
// row priced neither way charges nothing; unpriced reports an endpoint row
// among them that had tokens. A subscription row is never unpriced: it charges
// the claude_code ledger, which the daily cap does not read.
func priceUsage(rows []protocol.RunUsage, p Pricer) (usd float64, unpriced bool) {
	for _, r := range rows {
		if r.CostUSD > 0 {
			usd += r.CostUSD

			continue
		}

		if est, ok := p.PriceTokens(r.Model, r.InputTokens, r.CacheReadTokens, r.CacheCreateTokens, r.OutputTokens); ok {
			usd += est

			continue
		}

		if r.CostBasis != protocol.CostBasisSubscription && hasTokens(r.LogTokenUsage) {
			unpriced = true
		}
	}

	return usd, unpriced
}

func hasTokens(u protocol.LogTokenUsage) bool {
	return u.InputTokens > 0 || u.OutputTokens > 0 || u.CacheReadTokens > 0 || u.CacheCreateTokens > 0
}

// usageWindows collects the subscription windows the usage rows carry.
func usageWindows(rows []protocol.RunUsage) []protocol.SubscriptionUsage {
	var windows []protocol.SubscriptionUsage

	for _, r := range rows {
		windows = append(windows, r.Subscription...)
	}

	return windows
}
