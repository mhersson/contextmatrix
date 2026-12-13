package modelcatalog

import (
	"log/slog"
	"sort"
)

// priceSource names where a price came from, for the refresh log and the
// admin selector views. tagGatewayPrices tags catalog entries with gateway and
// applyAAListPrices with aa; candidatePrice (catalog.go) adds none for
// candidates.
type priceSource string

const (
	priceSourceGateway priceSource = "gateway"
	priceSourceAA      priceSource = "aa"
	priceSourceNone    priceSource = "none"
)

// tagGatewayPrices tags each endpoint entry the gateway priced, at 0 included,
// with the gateway source, so the AA fill leaves it alone. It returns the
// tool-capable slugs the gateway left without a price, sorted, for
// warnUnpriced.
func tagGatewayPrices(cat map[string]orEntry) (unpriced []string) {
	for slug, e := range cat {
		if e.Priced {
			e.PriceSource = priceSourceGateway
			cat[slug] = e

			continue
		}

		if e.Tools {
			unpriced = append(unpriced, slug)
		}
	}

	// Map iteration order is random; sort so refresh-to-refresh logs are
	// diffable (Served() sorts the same way).
	sort.Strings(unpriced)

	return unpriced
}

// applyAAListPrices writes the AA list price the join captured for each
// served slug onto its catalog entry, all four rates, tagging it aa, so
// Rate() prices card costs the way the selector priced the candidate. An
// entry the gateway priced is skipped: a model published at 0 keeps its $0
// card price, though the selector ranks it on the list price. Returns how
// many entries it priced.
func applyAAListPrices(cat map[string]orEntry, prices map[string]ModelPrice) (filled int) {
	for slug, p := range prices {
		e, ok := cat[slug]
		if !ok || e.PriceSource == priceSourceGateway {
			continue
		}

		e.PromptPrice = p.Prompt
		e.CompletionPrice = p.Completion
		e.CacheReadPrice = p.CacheRead
		e.CacheWritePrice = p.CacheWrite
		e.PriceSource = priceSourceAA
		e.Priced = true
		cat[slug] = e
		filled++
	}

	return filled
}

// warnUnpriced logs, once per refresh, each tool-capable served slug that no
// source priced. slugs is the list tagGatewayPrices returned; entries priced
// since (by the AA fill) are skipped.
func warnUnpriced(cat map[string]orEntry, slugs []string) {
	for _, slug := range slugs {
		if cat[slug].Priced {
			continue
		}

		slog.Warn("endpoint model has no gateway or Artificial Analysis price; its card usage will be stored unpriced",
			"slug", slug)
	}
}
