package sentinel

import protocol "github.com/mhersson/contextmatrix-protocol"

// Pricer estimates a model's cost from the gateway's published price in CM's
// model catalog; false when the model has no price.
type Pricer interface {
	PriceTokens(model string, prompt, cacheRead, cacheCreation, completion int64) (float64, bool)
}

// priceUsage charges each Claude Code row Claude Code's own figure, never a
// rate: it charges the claude_code ledger, which the daily cap does not read,
// so it is never unpriced. An endpoint row charges its gateway cost, else the
// catalog estimate; unpriced reports an endpoint row priced neither way that
// had tokens.
func priceUsage(rows []protocol.RunUsage, p Pricer) (usd float64, unpriced bool) {
	for _, r := range rows {
		if r.CostBasis == protocol.CostBasisSubscription {
			usd += max(r.CostUSD, 0)

			continue
		}

		if r.CostUSD > 0 {
			usd += r.CostUSD

			continue
		}

		if est, ok := p.PriceTokens(r.Model, r.InputTokens, r.CacheReadTokens, r.CacheCreateTokens, r.OutputTokens); ok {
			usd += est

			continue
		}

		if hasTokens(r.LogTokenUsage) {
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
