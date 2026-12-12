package service

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	protocol "github.com/mhersson/contextmatrix-protocol"

	"github.com/mhersson/contextmatrix/internal/board"
	"github.com/mhersson/contextmatrix/internal/clock"
	"github.com/mhersson/contextmatrix/internal/events"
	"github.com/mhersson/contextmatrix/internal/gitops"
	"github.com/mhersson/contextmatrix/internal/lock"
	"github.com/mhersson/contextmatrix/internal/metrics"
	"github.com/mhersson/contextmatrix/internal/storage"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPriceTokensHelper verifies the cache-tier multiplier arithmetic for the
// package-level PriceTokens helper.
func TestPriceTokensHelper(t *testing.T) {
	t.Parallel()

	rate := ModelRate{Prompt: 0.000003, Completion: 0.000015}

	tests := []struct {
		name        string
		prompt      int64
		cacheRead   int64
		cacheCreate int64
		completion  int64
		wantApprox  float64
	}{
		{
			name:       "prompt only",
			prompt:     1000,
			wantApprox: 1000 * 0.000003,
		},
		{
			name:       "completion only",
			completion: 500,
			wantApprox: 500 * 0.000015,
		},
		{
			name:      "cache read discount",
			cacheRead: 1000,
			// cache_read is billed at 0.10× the prompt rate
			wantApprox: 1000 * 0.000003 * 0.10,
		},
		{
			name:        "cache creation surcharge",
			cacheCreate: 1000,
			// cache_creation is billed at 1.25× the prompt rate
			wantApprox: 1000 * 0.000003 * 1.25,
		},
		{
			name:        "all tiers combined",
			prompt:      1000,
			cacheRead:   2000,
			cacheCreate: 500,
			completion:  300,
			wantApprox: 1000*0.000003 +
				2000*0.000003*0.10 +
				500*0.000003*1.25 +
				300*0.000015,
		},
		{
			name:       "zero tokens",
			wantApprox: 0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := PriceTokens(rate, tc.prompt, tc.cacheRead, tc.cacheCreate, tc.completion)
			assert.InDelta(t, tc.wantApprox, got, 1e-12)
		})
	}
}

// TestPriceTokensCacheRates verifies that explicit CacheRead/CacheWrite rates
// take precedence over the Prompt-derived multipliers, and that zero cache
// rates fall back to the multipliers.
func TestPriceTokensCacheRates(t *testing.T) {
	tests := []struct {
		name string
		rate ModelRate
		want float64
	}{
		{
			name: "explicit cache rates win",
			rate: ModelRate{Prompt: 10, Completion: 20, CacheRead: 1, CacheWrite: 2},
			// 1*10 + 1*1 + 1*2 + 1*20
			want: 33,
		},
		{
			name: "zero cache rates fall back to multipliers",
			rate: ModelRate{Prompt: 10, Completion: 20},
			// 1*10 + 1*10*0.10 + 1*10*1.25 + 1*20
			want: 43.5,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.InDelta(t, tt.want, PriceTokens(tt.rate, 1, 1, 1, 1), 1e-9)
		})
	}
}

// TestCardServicePriceTokens verifies that the CardService.PriceTokens method
// returns (cost, true) for a known model and (0, false) for an unknown one.
func TestCardServicePriceTokens(t *testing.T) {
	t.Parallel()

	svc, _, cleanup := setupTest(t)
	defer cleanup()

	// Inject a known model into tokenCosts so we can assert correct delegation.
	svc.tokenCosts = map[string]ModelRate{
		"test-model": {Prompt: 0.000003, Completion: 0.000015},
	}

	t.Run("known model returns cost and true", func(t *testing.T) {
		t.Parallel()

		cost, ok := svc.PriceTokens("test-model", 1000, 0, 0, 500)
		require.True(t, ok)

		want := PriceTokens(ModelRate{Prompt: 0.000003, Completion: 0.000015}, 1000, 0, 0, 500)
		assert.InDelta(t, want, cost, 1e-12)
	})

	t.Run("unknown model returns zero and false", func(t *testing.T) {
		t.Parallel()

		cost, ok := svc.PriceTokens("not-a-real-model", 1000, 0, 0, 500)
		assert.False(t, ok)
		assert.InDelta(t, 0.0, cost, 1e-12)
	})
}

func TestModelRate_Resolved(t *testing.T) {
	tests := []struct {
		name string
		in   ModelRate
		want ModelRate
	}{
		{
			name: "cache rates default from the prompt rate",
			in:   ModelRate{Prompt: 2e-6, Completion: 8e-6},
			want: ModelRate{Prompt: 2e-6, Completion: 8e-6, CacheRead: 2e-7, CacheWrite: 2.5e-6},
		},
		{
			name: "explicit cache rates are kept",
			in:   ModelRate{Prompt: 2e-6, Completion: 8e-6, CacheRead: 1e-7, CacheWrite: 3e-6},
			want: ModelRate{Prompt: 2e-6, Completion: 8e-6, CacheRead: 1e-7, CacheWrite: 3e-6},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.in.Resolved()
			assert.InDelta(t, tt.want.Prompt, got.Prompt, 1e-15)
			assert.InDelta(t, tt.want.Completion, got.Completion, 1e-15)
			assert.InDelta(t, tt.want.CacheRead, got.CacheRead, 1e-15)
			assert.InDelta(t, tt.want.CacheWrite, got.CacheWrite, 1e-15)
		})
	}
}

func TestResolvedRate_PricesLikePriceTokens(t *testing.T) {
	t.Parallel()

	svc, _, cleanup := setupTest(t)
	defer cleanup()

	svc.tokenCosts = map[string]ModelRate{"priced": {Prompt: 2e-6, Completion: 8e-6}}

	rate, ok := svc.ResolvedRate("priced")
	require.True(t, ok)

	// The resolved rate multiplied by hand must equal PriceTokens on the raw rate.
	byHand := 100*rate.Prompt + 50*rate.CacheRead + 10*rate.CacheWrite + 20*rate.Completion
	viaService, known := svc.PriceTokens("priced", 100, 50, 10, 20)
	require.True(t, known)
	assert.InDelta(t, viaService, byHand, 1e-15)

	_, ok = svc.ResolvedRate("unknown")
	assert.False(t, ok)
}

// TestRateForFallsBackToCatalog verifies that rateFor (and the methods that
// route through it) uses the catalog fallback when a model is absent from the
// static tokenCosts map.
func TestRateForFallsBackToCatalog(t *testing.T) {
	svc, _, cleanup := setupTest(t)
	defer cleanup()

	svc.SetCatalogRateLookup(func(model string) (ModelRate, bool) {
		if model == "catalog-model" {
			return ModelRate{Prompt: 3e-6, Completion: 15e-6}, true
		}

		return ModelRate{}, false
	})

	cost, ok := svc.PriceTokens("catalog-model", 1_000_000, 0, 0, 0)
	require.True(t, ok)
	assert.InDelta(t, 3.0, cost, 1e-9)

	_, ok = svc.PriceTokens("unknown", 1, 0, 0, 0)
	assert.False(t, ok)
}

// TestRateForUnpricedAndFreeCatalogModels: the catalog answers no rate for a
// served model without a published price and a zero rate for a free one;
// every rate path reports the first as unknown and prices the second at $0.
func TestRateForUnpricedAndFreeCatalogModels(t *testing.T) {
	svc, _, cleanup := setupTest(t)
	defer cleanup()

	svc.SetCatalogRateLookup(func(model string) (ModelRate, bool) {
		if model == "vendor/model:free" {
			return ModelRate{}, true
		}

		return ModelRate{}, false
	})

	tests := []struct {
		name   string
		model  string
		wantOK bool
	}{
		{name: "served model without a published price", model: "vendor/unpriced"},
		{name: "free model", model: "vendor/model:free", wantOK: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, ok := svc.rateFor(tt.model)
			assert.Equal(t, tt.wantOK, ok)

			cost, ok := svc.PriceTokens(tt.model, 1_000_000, 1000, 1000, 1_000_000)
			assert.Equal(t, tt.wantOK, ok)
			assert.Zero(t, cost)

			rate, ok := svc.ResolvedRate(tt.model)
			assert.Equal(t, tt.wantOK, ok)
			assert.Equal(t, ModelRate{}, rate)
		})
	}
}

// TestStaticTokenCostsOverrideCatalog verifies that a static tokenCosts entry
// wins over a catalog fallback for the same model slug.
func TestStaticTokenCostsOverrideCatalog(t *testing.T) {
	svc, _, cleanup := setupTest(t)
	defer cleanup()

	svc.tokenCosts = map[string]ModelRate{"catalog-model": {Prompt: 1e-6, Completion: 1e-6}}
	svc.SetCatalogRateLookup(func(string) (ModelRate, bool) {
		return ModelRate{Prompt: 9e-6, Completion: 9e-6}, true
	})

	cost, ok := svc.PriceTokens("catalog-model", 1_000_000, 0, 0, 0)
	require.True(t, ok)
	assert.InDelta(t, 1.0, cost, 1e-9) // static override wins
}

// TestReportUsageCatalogFallbackRecordsNonZeroCost is the Blocker assertion:
// an agent calling ReportUsage without ActualCostUSD must record a non-zero cost
// when the model is priced only via the catalog fallback (not in static tokenCosts).
func TestReportUsageCatalogFallbackRecordsNonZeroCost(t *testing.T) {
	svc, _, cleanup := setupTest(t)
	defer cleanup()

	svc.SetCatalogRateLookup(func(model string) (ModelRate, bool) {
		if model == "catalog-model" {
			return ModelRate{Prompt: 3e-6, Completion: 15e-6}, true
		}

		return ModelRate{}, false
	})

	ctx := context.Background()

	card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
		Title:    "Catalog rate test",
		Type:     "task",
		Priority: "medium",
	})
	require.NoError(t, err)

	got, err := svc.ReportUsage(ctx, "test-project", card.ID, ReportUsageInput{
		AgentID:          "agent-catalog",
		Model:            "catalog-model",
		PromptTokens:     1_000_000,
		CompletionTokens: 0,
	})
	require.NoError(t, err)

	// Catalog-priced model without ActualCostUSD must record non-zero cost.
	assert.InDelta(t, 3.0, got.TokenUsage.EstimatedCostUSD, 1e-9)
}

// byModelOf returns a map from model name to UsageBucket for easy lookup in
// tests. It assumes all buckets belong to a single agent - with multiple
// agents reporting the same model, later buckets would overwrite earlier ones.
func byModelOf(card *board.Card) map[string]board.UsageBucket {
	m := make(map[string]board.UsageBucket, len(card.UsageBreakdown))
	for _, b := range card.UsageBreakdown {
		m[b.Model] = b
	}

	return m
}

// seedZeroCostEstimate stores u as the card's only bucket, a $0 estimate
// awaiting a rate, with the card's cumulative tokens equal to the bucket's.
func seedZeroCostEstimate(t *testing.T, svc *CardService, id, cardModel string, u board.UsageBucket) {
	t.Helper()

	ctx := context.Background()

	card, err := svc.GetCard(ctx, "test-project", id)
	require.NoError(t, err)

	u.CostUSD = 0
	u.CostSource = board.CostSourceEstimated

	card.TokenUsage = &board.TokenUsage{
		Model:               cardModel,
		PromptTokens:        u.PromptTokens,
		CompletionTokens:    u.CompletionTokens,
		CacheReadTokens:     u.CacheReadTokens,
		CacheCreationTokens: u.CacheCreationTokens,
	}
	card.UsageBreakdown = []board.UsageBucket{u}
	require.NoError(t, svc.store.UpdateCard(ctx, "test-project", card))
}

// bucketCostSum returns the sum of CostUSD across all UsageBreakdown buckets.
func bucketCostSum(card *board.Card) float64 {
	var total float64
	for _, b := range card.UsageBreakdown {
		total += b.CostUSD
	}

	return total
}

// TestReportUsageBreakdown verifies that report_usage accumulates per-(agent, model)
// buckets, respects actual_cost_usd when provided, and keeps EstimatedCostUSD
// equal to the bucket sum.
func TestReportUsageBreakdown(t *testing.T) {
	svc, _, cleanup := setupTestWithCosts(t)
	defer cleanup()

	ctx := context.Background()

	card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
		Title:    "Breakdown test",
		Type:     "task",
		Priority: "medium",
	})
	require.NoError(t, err)

	// First call: estimated (model in cost map, no actual cost).
	_, err = svc.ReportUsage(ctx, "test-project", card.ID, ReportUsageInput{
		AgentID:          "cmx-agent-x",
		Model:            "claude-sonnet-4-6",
		PromptTokens:     100,
		CompletionTokens: 50,
	})
	require.NoError(t, err)

	// Second call: actual cost provided, model also in cost map - actual wins.
	cost := 0.42
	got, err := svc.ReportUsage(ctx, "test-project", card.ID, ReportUsageInput{
		AgentID:          "cmx-agent-x",
		Model:            "openai/gpt-5.5",
		PromptTokens:     10,
		CompletionTokens: 5,
		ActualCostUSD:    &cost,
	})
	require.NoError(t, err)

	// Two distinct models → two buckets.
	require.Len(t, got.UsageBreakdown, 2)

	byModel := byModelOf(got)
	assert.Equal(t, "estimated", byModel["claude-sonnet-4-6"].CostSource)
	assert.Equal(t, "actual", byModel["openai/gpt-5.5"].CostSource)
	assert.InDelta(t, 0.42, byModel["openai/gpt-5.5"].CostUSD, 1e-9)
	assert.Equal(t, "cmx-agent-x", byModel["openai/gpt-5.5"].Agent)

	// Cumulative cost equals bucket sum.
	assert.InDelta(t, bucketCostSum(got), got.TokenUsage.EstimatedCostUSD, 1e-9)

	// Same (agent, model) again: merged into existing bucket, not appended.
	_, err = svc.ReportUsage(ctx, "test-project", card.ID, ReportUsageInput{
		AgentID:          "cmx-agent-x",
		Model:            "openai/gpt-5.5",
		PromptTokens:     1,
		CompletionTokens: 1,
		ActualCostUSD:    &cost,
	})
	require.NoError(t, err)

	got, err = svc.GetCard(ctx, "test-project", card.ID)
	require.NoError(t, err)

	require.Len(t, got.UsageBreakdown, 2, "same (agent, model) must merge, not append")
	assert.Equal(t, int64(11), byModelOf(got)["openai/gpt-5.5"].PromptTokens)

	// Cumulative TokenUsage cost still equals bucket sum after merge.
	assert.InDelta(t, bucketCostSum(got), got.TokenUsage.EstimatedCostUSD, 1e-9)
}

// TestReportUsageBreakdownStickyActual verifies that a bucket which starts as
// "estimated" flips to "actual" on an actual-cost report and stays "actual"
// on a subsequent estimated report - protecting real spend from rate-table
// recalculation.
func TestReportUsageBreakdownStickyActual(t *testing.T) {
	svc, _, cleanup := setupTestWithCosts(t)
	defer cleanup()

	ctx := context.Background()

	card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
		Title:    "Sticky actual test",
		Type:     "task",
		Priority: "medium",
	})
	require.NoError(t, err)

	// Estimated report first: bucket starts as "estimated".
	got, err := svc.ReportUsage(ctx, "test-project", card.ID, ReportUsageInput{
		AgentID:          "cmx-agent-z",
		Model:            "claude-sonnet-4-6",
		PromptTokens:     100,
		CompletionTokens: 50,
	})
	require.NoError(t, err)
	require.Len(t, got.UsageBreakdown, 1)
	assert.Equal(t, "estimated", got.UsageBreakdown[0].CostSource)

	// Actual-cost report on the same (agent, model): flips to "actual".
	cost := 0.10
	got, err = svc.ReportUsage(ctx, "test-project", card.ID, ReportUsageInput{
		AgentID:          "cmx-agent-z",
		Model:            "claude-sonnet-4-6",
		PromptTokens:     10,
		CompletionTokens: 5,
		ActualCostUSD:    &cost,
	})
	require.NoError(t, err)
	require.Len(t, got.UsageBreakdown, 1)
	assert.Equal(t, "actual", got.UsageBreakdown[0].CostSource)

	// Subsequent estimated report: stays "actual", tokens and cost still merge.
	got, err = svc.ReportUsage(ctx, "test-project", card.ID, ReportUsageInput{
		AgentID:          "cmx-agent-z",
		Model:            "claude-sonnet-4-6",
		PromptTokens:     20,
		CompletionTokens: 10,
	})
	require.NoError(t, err)
	require.Len(t, got.UsageBreakdown, 1)
	assert.Equal(t, "actual", got.UsageBreakdown[0].CostSource,
		"bucket must stay actual once any actual-cost report has landed")
	assert.Equal(t, int64(130), got.UsageBreakdown[0].PromptTokens)
	assert.InDelta(t, bucketCostSum(got), got.TokenUsage.EstimatedCostUSD, 1e-9)
}

// TestReportUsageBreakdownActualUnknownModel verifies that an actual-cost report
// for a model absent from tokenCosts still records the cost in the bucket.
func TestReportUsageBreakdownActualUnknownModel(t *testing.T) {
	svc, _, cleanup := setupTestWithCosts(t)
	defer cleanup()

	ctx := context.Background()

	card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
		Title:    "Unknown model actual cost",
		Type:     "task",
		Priority: "low",
	})
	require.NoError(t, err)

	cost := 1.23
	got, err := svc.ReportUsage(ctx, "test-project", card.ID, ReportUsageInput{
		AgentID:          "cmx-agent-y",
		Model:            "some/brand-new-model",
		PromptTokens:     500,
		CompletionTokens: 200,
		ActualCostUSD:    &cost,
	})
	require.NoError(t, err)

	require.Len(t, got.UsageBreakdown, 1)
	bucket := got.UsageBreakdown[0]
	assert.Equal(t, "actual", bucket.CostSource)
	assert.InDelta(t, 1.23, bucket.CostUSD, 1e-9)
	assert.InDelta(t, 1.23, got.TokenUsage.EstimatedCostUSD, 1e-9)
}

// TestReportUsageOnBehalfOf verifies that OnBehalfOf overrides the bucket
// identity while authorization stays keyed on AgentID: the claiming agent
// (e.g. an orchestrator) can attribute usage to a different identity (e.g. a
// sub-agent reached through the skills route) without the claim check
// rejecting the call, and an empty OnBehalfOf keeps the existing
// AgentID-keyed behavior.
func TestReportUsageOnBehalfOf(t *testing.T) {
	svc, _, cleanup := setupTestWithCosts(t)
	defer cleanup()

	ctx := context.Background()

	card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
		Title:    "On-behalf-of test",
		Type:     "task",
		Priority: "medium",
	})
	require.NoError(t, err)

	_, err = svc.ClaimCard(ctx, "test-project", card.ID, "orchestrator-1")
	require.NoError(t, err)

	// Claiming agent reports on behalf of a sub-agent: ownership check passes
	// on AgentID (orchestrator-1 holds the claim), bucket keyed on OnBehalfOf.
	got, err := svc.ReportUsage(ctx, "test-project", card.ID, ReportUsageInput{
		AgentID:          "orchestrator-1",
		OnBehalfOf:       "exec-114",
		Model:            "claude-sonnet-4-6",
		PromptTokens:     100,
		CompletionTokens: 50,
	})
	require.NoError(t, err)

	require.Len(t, got.UsageBreakdown, 1)
	assert.Equal(t, "exec-114", got.UsageBreakdown[0].Agent,
		"bucket must be keyed on OnBehalfOf, not the reporting AgentID")

	// Same claiming agent, no OnBehalfOf: falls back to the existing
	// AgentID-keyed bucket, distinct from the sub-agent bucket above.
	got, err = svc.ReportUsage(ctx, "test-project", card.ID, ReportUsageInput{
		AgentID:          "orchestrator-1",
		Model:            "claude-sonnet-4-6",
		PromptTokens:     10,
		CompletionTokens: 5,
	})
	require.NoError(t, err)

	require.Len(t, got.UsageBreakdown, 2, "on-behalf-of and self buckets must stay separate")

	byAgent := make(map[string]board.UsageBucket, len(got.UsageBreakdown))
	for _, b := range got.UsageBreakdown {
		byAgent[b.Agent] = b
	}

	assert.Contains(t, byAgent, "exec-114")
	assert.Contains(t, byAgent, "orchestrator-1")
}

// TestReportUsageOnBehalfOfDoesNotBypassOwnership verifies that OnBehalfOf is
// attribution only, never authorization: a caller whose AgentID does not hold
// the claim is still rejected with lock.ErrAgentMismatch even when it sets
// OnBehalfOf to the claiming agent's own identity, and no bucket is created
// by the rejected call. Without this, on_behalf_of would let any agent write
// usage onto a card it does not own by simply claiming to act "on behalf of"
// whoever does.
func TestReportUsageOnBehalfOfDoesNotBypassOwnership(t *testing.T) {
	svc, _, cleanup := setupTestWithCosts(t)
	defer cleanup()

	ctx := context.Background()

	card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
		Title:    "On-behalf-of ownership test",
		Type:     "task",
		Priority: "medium",
	})
	require.NoError(t, err)

	_, err = svc.ClaimCard(ctx, "test-project", card.ID, "rightful-owner")
	require.NoError(t, err)

	// AgentID does not match AssignedAgent; OnBehalfOf targets the claim
	// holder's own identity. The claim check must still fail on AgentID.
	got, err := svc.ReportUsage(ctx, "test-project", card.ID, ReportUsageInput{
		AgentID:          "impostor",
		OnBehalfOf:       "rightful-owner",
		Model:            "claude-sonnet-4-6",
		PromptTokens:     100,
		CompletionTokens: 50,
	})
	require.ErrorIs(t, err, lock.ErrAgentMismatch)
	assert.Nil(t, got)

	final, err := svc.GetCard(ctx, "test-project", card.ID)
	require.NoError(t, err)
	assert.Empty(t, final.UsageBreakdown, "rejected report must not create a bucket")
}

// TestReportUsageCountsSourceSticky verifies that Source "collector" marks the
// bucket's CountsSource and that a later source-less report to the same
// bucket does not clear it - mirroring the sticky "actual" cost_source flag,
// so a collector-measured bucket is never silently downgraded to
// self-reported by a subsequent estimate.
func TestReportUsageCountsSourceSticky(t *testing.T) {
	svc, _, cleanup := setupTestWithCosts(t)
	defer cleanup()

	ctx := context.Background()

	card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
		Title:    "Counts source sticky test",
		Type:     "task",
		Priority: "medium",
	})
	require.NoError(t, err)

	got, err := svc.ReportUsage(ctx, "test-project", card.ID, ReportUsageInput{
		AgentID:          "collector-agent",
		Model:            "claude-sonnet-4-6",
		PromptTokens:     100,
		CompletionTokens: 50,
		Source:           "collector",
	})
	require.NoError(t, err)
	require.Len(t, got.UsageBreakdown, 1)
	assert.Equal(t, "collector", got.UsageBreakdown[0].CountsSource)

	// Source-less report to the same bucket must not clear the flag.
	got, err = svc.ReportUsage(ctx, "test-project", card.ID, ReportUsageInput{
		AgentID:          "collector-agent",
		Model:            "claude-sonnet-4-6",
		PromptTokens:     10,
		CompletionTokens: 5,
	})
	require.NoError(t, err)
	require.Len(t, got.UsageBreakdown, 1)
	assert.Equal(t, "collector", got.UsageBreakdown[0].CountsSource,
		"bucket must stay collector-sourced once any collector report has landed")
	assert.Equal(t, int64(110), got.UsageBreakdown[0].PromptTokens)
}

// TestReportUsageCountsSourceUpgradesToCollector mirrors
// TestReportUsageBreakdownStickyActual's shape for the upgrade direction: a
// bucket that starts self-reported (empty CountsSource) flips to "collector"
// the moment any report on it carries Source "collector", same as an
// "estimated" cost bucket flips to "actual" on its first actual-cost report.
func TestReportUsageCountsSourceUpgradesToCollector(t *testing.T) {
	svc, _, cleanup := setupTestWithCosts(t)
	defer cleanup()

	ctx := context.Background()

	card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
		Title:    "Counts source upgrade test",
		Type:     "task",
		Priority: "medium",
	})
	require.NoError(t, err)

	// Self-reported first: bucket starts with an empty CountsSource.
	got, err := svc.ReportUsage(ctx, "test-project", card.ID, ReportUsageInput{
		AgentID:          "cmx-agent-w",
		Model:            "claude-sonnet-4-6",
		PromptTokens:     100,
		CompletionTokens: 50,
	})
	require.NoError(t, err)
	require.Len(t, got.UsageBreakdown, 1)
	assert.Empty(t, got.UsageBreakdown[0].CountsSource)

	// Collector-sourced report on the same (agent, model): flips to "collector".
	got, err = svc.ReportUsage(ctx, "test-project", card.ID, ReportUsageInput{
		AgentID:          "cmx-agent-w",
		Model:            "claude-sonnet-4-6",
		PromptTokens:     10,
		CompletionTokens: 5,
		Source:           "collector",
	})
	require.NoError(t, err)
	require.Len(t, got.UsageBreakdown, 1)
	assert.Equal(t, "collector", got.UsageBreakdown[0].CountsSource)
	assert.Equal(t, int64(110), got.UsageBreakdown[0].PromptTokens)
}

// TestReportUsageSourceDefaultsToSelfReported verifies that an empty Source
// (the contextmatrix-agent's existing calling pattern) leaves CountsSource
// empty rather than defaulting it to some non-empty "self" marker - byte-
// identical to pre-existing behavior for callers that never pass Source.
func TestReportUsageSourceDefaultsToSelfReported(t *testing.T) {
	svc, _, cleanup := setupTestWithCosts(t)
	defer cleanup()

	ctx := context.Background()

	card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
		Title:    "Source default test",
		Type:     "task",
		Priority: "medium",
	})
	require.NoError(t, err)

	got, err := svc.ReportUsage(ctx, "test-project", card.ID, ReportUsageInput{
		AgentID:          "agent-plain",
		Model:            "claude-sonnet-4-6",
		PromptTokens:     100,
		CompletionTokens: 50,
	})
	require.NoError(t, err)
	require.Len(t, got.UsageBreakdown, 1)
	assert.Empty(t, got.UsageBreakdown[0].CountsSource,
		"empty source must not mark the bucket collector-sourced")
}

// TestReportUsageSeedsMigrationBucketForLegacyCost verifies that the first
// bucketed report on a legacy card (cumulative cost, no buckets) seeds a
// migration bucket carrying the pre-existing cumulative spend. This preserves
// the bucket-sum invariant and keeps dashboard rollups complete: the legacy
// spend stays attributed (to "unassigned" when AssignedAgent is empty) instead
// of being dropped when the dashboard switches to the breakdown path.
func TestReportUsageSeedsMigrationBucketForLegacyCost(t *testing.T) {
	svc, _, cleanup := setupTestWithCosts(t)
	defer cleanup()

	ctx := context.Background()

	card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
		Title:    "Legacy cost migration",
		Type:     "task",
		Priority: "medium",
	})
	require.NoError(t, err)

	// Seed a legacy card directly: cumulative $5.00 of estimated spend, an
	// existing model, and NO usage breakdown. AssignedAgent is empty, matching
	// a released legacy card - the migration bucket inherits it.
	refreshed, err := svc.GetCard(ctx, "test-project", card.ID)
	require.NoError(t, err)

	refreshed.AssignedAgent = ""
	refreshed.TokenUsage = &board.TokenUsage{
		Model:            "claude-sonnet-4-6",
		PromptTokens:     1000,
		CompletionTokens: 500,
		EstimatedCostUSD: 5.0,
	}
	refreshed.UsageBreakdown = nil
	require.NoError(t, svc.store.UpdateCard(ctx, "test-project", refreshed))

	// A new agent reports a $1.00 delta - the first bucketed report.
	delta := 1.0
	got, err := svc.ReportUsage(ctx, "test-project", card.ID, ReportUsageInput{
		AgentID:          "cmx-agent-new",
		Model:            "openai/gpt-5.5",
		PromptTokens:     50,
		CompletionTokens: 25,
		ActualCostUSD:    &delta,
	})
	require.NoError(t, err)

	// Two buckets: the seeded migration bucket plus the new agent's delta.
	require.Len(t, got.UsageBreakdown, 2)

	// Bucket sum equals cumulative ($6.00).
	assert.InDelta(t, 6.0, bucketCostSum(got), 1e-9)
	assert.InDelta(t, 6.0, got.TokenUsage.EstimatedCostUSD, 1e-9)
	assert.InDelta(t, bucketCostSum(got), got.TokenUsage.EstimatedCostUSD, 1e-9)

	// The migration bucket carries the legacy cumulative ($5) under the legacy
	// model and an empty agent; the new bucket carries the $1 delta.
	var migration, fresh board.UsageBucket

	for _, b := range got.UsageBreakdown {
		if b.Model == "claude-sonnet-4-6" {
			migration = b
		} else {
			fresh = b
		}
	}

	assert.Empty(t, migration.Agent, "migration bucket inherits the empty AssignedAgent")
	assert.InDelta(t, 5.0, migration.CostUSD, 1e-9)
	assert.Equal(t, "estimated", migration.CostSource)
	assert.Equal(t, int64(1000), migration.PromptTokens)
	assert.Equal(t, int64(500), migration.CompletionTokens)

	assert.Equal(t, "cmx-agent-new", fresh.Agent)
	assert.InDelta(t, 1.0, fresh.CostUSD, 1e-9)

	// Dashboard rollups: grand total still $6.
	cards, err := svc.store.ListCards(ctx, "test-project", storage.CardFilter{})
	require.NoError(t, err)

	_, _, total, _ := aggregateCostsWithParentIndex(cards, buildCardIndex(cards))
	assert.InDelta(t, 6.0, total, 1e-9, "grand total preserved")
}

// TestReportUsageSeedsMigrationBucketForLegacyTokensZeroCost verifies the seed
// also fires for the fill-missing legacy population: tokens accrued but $0
// cost. Without it, the legacy tokens never reach a bucket - token rollups
// under-count and RecalculateCosts loses the chance to price them once the
// dashboard switches to the breakdown path.
func TestReportUsageSeedsMigrationBucketForLegacyTokensZeroCost(t *testing.T) {
	svc, _, cleanup := setupTestWithCosts(t)
	defer cleanup()

	ctx := context.Background()

	card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
		Title:    "Legacy tokens zero cost migration",
		Type:     "task",
		Priority: "medium",
	})
	require.NoError(t, err)

	// Seed a legacy card: tokens but no cost (the old fill-missing
	// population), model in the rate table, NO usage breakdown.
	refreshed, err := svc.GetCard(ctx, "test-project", card.ID)
	require.NoError(t, err)

	refreshed.AssignedAgent = ""
	refreshed.TokenUsage = &board.TokenUsage{
		Model:            "claude-sonnet-4-6",
		PromptTokens:     1000,
		CompletionTokens: 500,
		EstimatedCostUSD: 0,
	}
	refreshed.UsageBreakdown = nil
	require.NoError(t, svc.store.UpdateCard(ctx, "test-project", refreshed))

	// First bucketed report: $1.00 actual-cost delta from a new agent.
	delta := 1.0
	got, err := svc.ReportUsage(ctx, "test-project", card.ID, ReportUsageInput{
		AgentID:          "cmx-agent-new",
		Model:            "openai/gpt-5.5",
		PromptTokens:     50,
		CompletionTokens: 25,
		ActualCostUSD:    &delta,
	})
	require.NoError(t, err)

	// Two buckets: the zero-cost migration bucket plus the delta.
	require.Len(t, got.UsageBreakdown, 2)

	var migration board.UsageBucket

	for _, b := range got.UsageBreakdown {
		if b.Model == "claude-sonnet-4-6" {
			migration = b
		}
	}

	assert.Empty(t, migration.Agent)
	assert.InDelta(t, 0.0, migration.CostUSD, 1e-12, "migration bucket carries the zero legacy cost")
	assert.Equal(t, "estimated", migration.CostSource)
	assert.Equal(t, int64(1000), migration.PromptTokens)
	assert.Equal(t, int64(500), migration.CompletionTokens)

	// Token rollups are complete: the legacy tokens land under the migrated
	// model, the delta under the reporting model.
	cards, err := svc.store.ListCards(ctx, "test-project", storage.CardFilter{})
	require.NoError(t, err)

	modelCosts, _, _, _ := aggregateCostsWithParentIndex(cards, buildCardIndex(cards))

	byModel := make(map[string]ModelCost, len(modelCosts))
	for _, mc := range modelCosts {
		byModel[mc.Model] = mc
	}

	assert.Equal(t, int64(1000), byModel["claude-sonnet-4-6"].PromptTokens)
	assert.Equal(t, int64(500), byModel["claude-sonnet-4-6"].CompletionTokens)
	assert.Equal(t, int64(50), byModel["openai/gpt-5.5"].PromptTokens)

	// RecalculateCosts prices the migrated bucket from the rate table;
	// the actual-cost delta bucket stays untouched.
	_, err = svc.RecalculateCosts(ctx, "test-project", "")
	require.NoError(t, err)

	after, err := svc.GetCard(ctx, "test-project", card.ID)
	require.NoError(t, err)

	wantMigration := PriceTokens(
		ModelRate{Prompt: 0.000003, Completion: 0.000015},
		1000, 0, 0, 500,
	)

	for _, b := range after.UsageBreakdown {
		switch b.Model {
		case "claude-sonnet-4-6":
			assert.InDelta(t, wantMigration, b.CostUSD, 1e-9, "migrated bucket re-priced from rate table")
		case "openai/gpt-5.5":
			assert.InDelta(t, 1.0, b.CostUSD, 1e-9, "actual bucket untouched")
		}
	}

	assert.InDelta(t, bucketCostSum(after), after.TokenUsage.EstimatedCostUSD, 1e-9,
		"cumulative equals bucket sum after recalculation")
	assert.InDelta(t, 1.0+wantMigration, after.TokenUsage.EstimatedCostUSD, 1e-9)
}

// TestRecalculateCostsSkipsActualBuckets verifies that RecalculateCosts re-prices
// estimated buckets from the rate table but leaves actual buckets byte-identical.
// The cumulative EstimatedCostUSD must equal the bucket sum after recalculation.
func TestRecalculateCostsSkipsActualBuckets(t *testing.T) {
	svc, _, cleanup := setupTestWithCosts(t)
	defer cleanup()

	ctx := context.Background()

	card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
		Title:    "Recalc bucket test",
		Type:     "task",
		Priority: "medium",
	})
	require.NoError(t, err)

	// Seed the card directly: bucket A estimated (model in rate table, cost 0),
	// bucket B actual (cost 0.42). The estimated bucket at CostUSD=0 is what
	// gets re-priced - the breakdown path processes the card regardless of the
	// cumulative EstimatedCostUSD.
	refreshed, err := svc.GetCard(ctx, "test-project", card.ID)
	require.NoError(t, err)

	refreshed.TokenUsage = &board.TokenUsage{
		Model:            "claude-sonnet-4-6",
		PromptTokens:     1000,
		CompletionTokens: 500,
		EstimatedCostUSD: 0,
	}
	refreshed.UsageBreakdown = []board.UsageBucket{
		{
			Agent:            "cmx-agent-x",
			Model:            "claude-sonnet-4-6",
			PromptTokens:     1000,
			CompletionTokens: 500,
			CostUSD:          0,
			CostSource:       "estimated",
		},
		{
			Agent:            "cmx-agent-x",
			Model:            "openai/gpt-5.5",
			PromptTokens:     100,
			CompletionTokens: 50,
			CostUSD:          0.42,
			CostSource:       "actual",
		},
	}
	require.NoError(t, svc.store.UpdateCard(ctx, "test-project", refreshed))

	result, err := svc.RecalculateCosts(ctx, "test-project", "claude-sonnet-4-6")
	require.NoError(t, err)
	assert.Equal(t, 1, result.CardsUpdated)

	after, err := svc.GetCard(ctx, "test-project", card.ID)
	require.NoError(t, err)

	// Bucket A (estimated) must be re-priced from the rate table.
	// claude-sonnet-4-6: Prompt=0.000003, Completion=0.000015
	// 1000*0.000003 + 500*0.000015 = 0.003 + 0.0075 = 0.0105
	wantA := PriceTokens(
		ModelRate{Prompt: 0.000003, Completion: 0.000015},
		1000, 0, 0, 500,
	)

	var bucketA, bucketB board.UsageBucket

	for _, b := range after.UsageBreakdown {
		switch b.CostSource {
		case "estimated":
			bucketA = b
		case "actual":
			bucketB = b
		}
	}

	assert.InDelta(t, wantA, bucketA.CostUSD, 1e-9, "estimated bucket must be re-priced")
	// Bucket B (actual) must remain byte-identical.
	assert.InDelta(t, 0.42, bucketB.CostUSD, 1e-9, "actual bucket must not be modified")

	// Cumulative EstimatedCostUSD must equal the bucket sum.
	wantTotal := bucketA.CostUSD + bucketB.CostUSD
	assert.InDelta(t, wantTotal, after.TokenUsage.EstimatedCostUSD, 1e-9,
		"EstimatedCostUSD must equal bucket sum after recalculation")
}

// TestRecalculateCostsRepricesStaleEstimatedBuckets verifies that an estimated
// bucket with a NON-zero cost is re-priced when the rate table gives a
// different price (e.g. rates were corrected after the usage was reported).
// The actual bucket stays untouched and the cumulative cost equals the bucket
// sum. This also exercises the breakdown path on a card whose cumulative
// EstimatedCostUSD is already non-zero - the legacy "skip costed cards" gate
// must not apply to breakdown cards.
func TestRecalculateCostsRepricesStaleEstimatedBuckets(t *testing.T) {
	svc, _, cleanup := setupTestWithCosts(t)
	defer cleanup()

	ctx := context.Background()

	card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
		Title:    "Stale estimate test",
		Type:     "task",
		Priority: "medium",
	})
	require.NoError(t, err)

	// Seed directly: bucket A estimated with a stale non-zero price, bucket B
	// actual with 0.42. Cumulative cost is non-zero.
	refreshed, err := svc.GetCard(ctx, "test-project", card.ID)
	require.NoError(t, err)

	refreshed.TokenUsage = &board.TokenUsage{
		Model:            "claude-sonnet-4-6",
		PromptTokens:     1000,
		CompletionTokens: 500,
		EstimatedCostUSD: 0.999 + 0.42,
	}
	refreshed.UsageBreakdown = []board.UsageBucket{
		{
			Agent:            "cmx-agent-x",
			Model:            "claude-sonnet-4-6",
			PromptTokens:     1000,
			CompletionTokens: 500,
			CostUSD:          0.999, // stale price from an outdated rate table
			CostSource:       "estimated",
		},
		{
			Agent:            "cmx-agent-x",
			Model:            "openai/gpt-5.5",
			PromptTokens:     100,
			CompletionTokens: 50,
			CostUSD:          0.42,
			CostSource:       "actual",
		},
	}
	require.NoError(t, svc.store.UpdateCard(ctx, "test-project", refreshed))

	result, err := svc.RecalculateCosts(ctx, "test-project", "claude-sonnet-4-6")
	require.NoError(t, err)
	assert.Equal(t, 1, result.CardsUpdated)

	after, err := svc.GetCard(ctx, "test-project", card.ID)
	require.NoError(t, err)

	// claude-sonnet-4-6: 1000*0.000003 + 500*0.000015 = 0.0105
	wantA := PriceTokens(
		ModelRate{Prompt: 0.000003, Completion: 0.000015},
		1000, 0, 0, 500,
	)

	var bucketA, bucketB board.UsageBucket

	for _, b := range after.UsageBreakdown {
		switch b.CostSource {
		case "estimated":
			bucketA = b
		case "actual":
			bucketB = b
		}
	}

	assert.InDelta(t, wantA, bucketA.CostUSD, 1e-9,
		"stale estimated bucket must be re-priced from the current rate table")
	assert.InDelta(t, 0.42, bucketB.CostUSD, 1e-9, "actual bucket must not be modified")
	assert.InDelta(t, bucketA.CostUSD+bucketB.CostUSD, after.TokenUsage.EstimatedCostUSD, 1e-9,
		"EstimatedCostUSD must equal bucket sum after recalculation")
}

// TestReportUsageResolvesRateOutsideWriteMu pins the lock ordering: the
// catalog rate lookup can block on network I/O (stale-cache refresh under the
// Builder's own mutex), so it must never run while writeMu is held - otherwise
// a catalog-provider outage serializes every card mutation behind the fetch
// timeout. The lookup probes writeMu with TryLock: a failed TryLock means the
// lookup ran inside the critical section.
func TestReportUsageResolvesRateOutsideWriteMu(t *testing.T) {
	svc, _, cleanup := setupTest(t)
	defer cleanup()

	var underLock atomic.Bool

	svc.SetCatalogRateLookup(func(_ string) (ModelRate, bool) {
		if svc.writeMu.TryLock() {
			svc.writeMu.Unlock()
		} else {
			underLock.Store(true)
		}

		return ModelRate{Prompt: 3e-6, Completion: 15e-6}, true
	})

	ctx := context.Background()

	card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
		Title:    "Rate outside lock",
		Type:     "task",
		Priority: "medium",
	})
	require.NoError(t, err)

	got, err := svc.ReportUsage(ctx, "test-project", card.ID, ReportUsageInput{
		AgentID:      "agent-1",
		Model:        "catalog-model",
		PromptTokens: 1_000_000,
	})
	require.NoError(t, err)

	assert.False(t, underLock.Load(), "catalog rate lookup must not run under writeMu")
	// Cost semantics preserved: same result as the pre-fix under-lock lookup.
	assert.InDelta(t, 3.0, got.TokenUsage.EstimatedCostUSD, 1e-9)
}

// TestRecalculateCostsResolvesRatesOutsideWriteMu pins the same ordering for
// the recalculation pass: every model present when the pass starts is
// pre-resolved before writeMu is taken, for estimated and unpriced buckets.
func TestRecalculateCostsResolvesRatesOutsideWriteMu(t *testing.T) {
	svc, _, cleanup := setupTest(t)
	defer cleanup()

	ctx := context.Background()

	card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
		Title:    "Recalc outside lock",
		Type:     "task",
		Priority: "medium",
	})
	require.NoError(t, err)

	seedZeroCostEstimate(t, svc, card.ID, "catalog-model", board.UsageBucket{
		Agent: "agent-1", Model: "catalog-model", PromptTokens: 1_000_000,
	})

	unpricedCard, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
		Title:    "Recalc unpriced outside lock",
		Type:     "task",
		Priority: "medium",
	})
	require.NoError(t, err)

	seedBreakdown(t, svc, unpricedCard.ID, "late-model", board.UsageBucket{
		Agent: "agent-1", Model: "late-model", PromptTokens: 1_000_000,
		CostSource: board.CostSourceNone, CostBasis: board.CostBasisUnpriced,
	})

	var underLock atomic.Bool

	svc.SetCatalogRateLookup(func(_ string) (ModelRate, bool) {
		if svc.writeMu.TryLock() {
			svc.writeMu.Unlock()
		} else {
			underLock.Store(true)
		}

		return ModelRate{Prompt: 3e-6, Completion: 15e-6}, true
	})

	res, err := svc.RecalculateCosts(ctx, "test-project", "")
	require.NoError(t, err)

	assert.False(t, underLock.Load(), "catalog rate lookups must be pre-resolved outside writeMu")
	assert.Equal(t, 2, res.CardsUpdated)
	assert.InDelta(t, 6.0, res.TotalCostRecalculated, 1e-9)
}

// histogramSampleCount returns the observation count for one label combination
// of a HistogramVec. testutil.ToFloat64 does not support histograms.
func histogramSampleCount(t *testing.T, vec *prometheus.HistogramVec, lvs ...string) uint64 {
	t.Helper()

	h, err := vec.GetMetricWithLabelValues(lvs...)
	require.NoError(t, err)

	m := &dto.Metric{}
	require.NoError(t, h.(prometheus.Metric).Write(m))

	return m.GetHistogram().GetSampleCount()
}

func TestReportUsageEmitsLLMMetrics(t *testing.T) {
	svc, _, cleanup := setupTestWithCosts(t)
	defer cleanup()

	ctx := context.Background()

	card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
		Title: "LLM metrics test", Type: "task", Priority: "medium",
	})
	require.NoError(t, err)

	const model = "claude-sonnet-4-6"

	costBase := testutil.ToFloat64(metrics.LLMCostUSDTotal.WithLabelValues("test-project", model, "execute", "normal", "estimated"))
	promptBase := testutil.ToFloat64(metrics.LLMTokensTotal.WithLabelValues("test-project", model, "execute", "prompt"))
	completionBase := testutil.ToFloat64(metrics.LLMTokensTotal.WithLabelValues("test-project", model, "execute", "completion"))
	cacheReadBase := testutil.ToFloat64(metrics.LLMTokensTotal.WithLabelValues("test-project", model, "execute", "cache_read"))
	callsBase := testutil.ToFloat64(metrics.LLMCallsTotal.WithLabelValues("test-project", model, "execute", "normal"))
	stepBase := histogramSampleCount(t, metrics.LLMStepDuration, model, "execute", "main")

	got, err := svc.ReportUsage(ctx, "test-project", card.ID, ReportUsageInput{
		AgentID:          "agent-metrics",
		Model:            model,
		PromptTokens:     100,
		CompletionTokens: 50,
		Phase:            "execute",
		Step:             "main",
		DurationMS:       5000,
	})
	require.NoError(t, err)

	deltaCost := got.TokenUsage.EstimatedCostUSD

	assert.InDelta(t, costBase+deltaCost,
		testutil.ToFloat64(metrics.LLMCostUSDTotal.WithLabelValues("test-project", model, "execute", "normal", "estimated")), 1e-9)
	assert.InDelta(t, promptBase+100,
		testutil.ToFloat64(metrics.LLMTokensTotal.WithLabelValues("test-project", model, "execute", "prompt")), 1e-9)
	assert.InDelta(t, completionBase+50,
		testutil.ToFloat64(metrics.LLMTokensTotal.WithLabelValues("test-project", model, "execute", "completion")), 1e-9)
	assert.InDelta(t, cacheReadBase,
		testutil.ToFloat64(metrics.LLMTokensTotal.WithLabelValues("test-project", model, "execute", "cache_read")), 1e-9,
		"zero-valued token kinds must not be added")
	assert.InDelta(t, callsBase+1,
		testutil.ToFloat64(metrics.LLMCallsTotal.WithLabelValues("test-project", model, "execute", "normal")), 1e-9)
	assert.Equal(t, stepBase+1, histogramSampleCount(t, metrics.LLMStepDuration, model, "execute", "main"))
}

// TestReportUsageLLMMetricsPhaseFallbackActualSource verifies that an old
// agent omitting the phase field still gets correct attribution from the
// card's current phase, and that a provider-authoritative cost lands under
// source="actual".
func TestReportUsageLLMMetricsPhaseFallbackActualSource(t *testing.T) {
	svc, _, cleanup := setupTestWithCosts(t)
	defer cleanup()

	ctx := context.Background()

	card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
		Title: "Phase fallback test", Type: "task", Priority: "medium",
	})
	require.NoError(t, err)

	phase := "review"
	_, err = svc.PatchCard(ctx, "test-project", card.ID, PatchCardInput{Phase: &phase})
	require.NoError(t, err)

	const model = "claude-sonnet-4-6"

	costBase := testutil.ToFloat64(metrics.LLMCostUSDTotal.WithLabelValues("test-project", model, "review", "normal", "actual"))

	actual := 0.37
	_, err = svc.ReportUsage(ctx, "test-project", card.ID, ReportUsageInput{
		AgentID:          "agent-metrics",
		Model:            model,
		PromptTokens:     10,
		CompletionTokens: 5,
		ActualCostUSD:    &actual,
	})
	require.NoError(t, err)

	assert.InDelta(t, costBase+actual,
		testutil.ToFloat64(metrics.LLMCostUSDTotal.WithLabelValues("test-project", model, "review", "normal", "actual")), 1e-9)
}

// TestReportUsageLLMMetricsRunModeFromParent verifies the subtask fallback:
// execute-phase usage is reported on subtask cards, which carry no run-mode
// fields - the parent's frontmatter must supply the run_mode label.
func TestReportUsageLLMMetricsRunModeFromParent(t *testing.T) {
	svc, _, cleanup := setupTestWithCosts(t)
	defer cleanup()

	ctx := context.Background()

	parent, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
		Title: "Mob parent", Type: "task", Priority: "medium", MobParticipants: new(3),
	})
	require.NoError(t, err)

	sub, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
		Title: "Mob subtask", Type: "task", Priority: "medium", Parent: parent.ID,
	})
	require.NoError(t, err)

	const model = "claude-sonnet-4-6"

	mobBase := testutil.ToFloat64(metrics.LLMCallsTotal.WithLabelValues("test-project", model, "execute", "mob"))

	_, err = svc.ReportUsage(ctx, "test-project", sub.ID, ReportUsageInput{
		AgentID:          "agent-metrics",
		Model:            model,
		PromptTokens:     10,
		CompletionTokens: 5,
		Phase:            "execute",
	})
	require.NoError(t, err)

	assert.InDelta(t, mobBase+1,
		testutil.ToFloat64(metrics.LLMCallsTotal.WithLabelValues("test-project", model, "execute", "mob")), 1e-9)
}

// TestReportUsageNoModelSkipsLLMMetrics verifies that model-less health
// reports (heartbeat pattern) create no LLM metric series.
func TestReportUsageNoModelSkipsLLMMetrics(t *testing.T) {
	svc, _, cleanup := setupTestWithCosts(t)
	defer cleanup()

	ctx := context.Background()

	card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
		Title: "No model test", Type: "task", Priority: "medium",
	})
	require.NoError(t, err)

	seriesBase := testutil.CollectAndCount(metrics.LLMCallsTotal)

	_, err = svc.ReportUsage(ctx, "test-project", card.ID, ReportUsageInput{
		AgentID: "agent-metrics",
	})
	require.NoError(t, err)

	assert.Equal(t, seriesBase, testutil.CollectAndCount(metrics.LLMCallsTotal),
		"model-less usage reports must not create LLM metric series")
}

// createSubtaskWithUsage creates a subtask under parent with the given legacy
// TokenUsage. Titles must be unique per parent: CreateCard dedupes subtasks by
// title, so idHint keeps siblings distinct.
func createSubtaskWithUsage(
	ctx context.Context, t *testing.T, svc *CardService, project, parent, idHint, model string,
	promptTokens, completionTokens int64, costUSD float64,
) string {
	t.Helper()

	card, err := svc.CreateCard(ctx, project, CreateCardInput{
		Title:    "subtask " + idHint,
		Type:     "task",
		Priority: "medium",
		Parent:   parent,
	})
	require.NoError(t, err)

	refreshed, err := svc.GetCard(ctx, project, card.ID)
	require.NoError(t, err)

	refreshed.TokenUsage = &board.TokenUsage{
		Model:            model,
		PromptTokens:     promptTokens,
		CompletionTokens: completionTokens,
		EstimatedCostUSD: costUSD,
	}
	require.NoError(t, svc.store.UpdateCard(ctx, project, refreshed))

	return card.ID
}

func TestGetCard_SubtaskCostRollup(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	svc, project, cleanup := setupDashboardServiceAt(t, now)
	t.Cleanup(cleanup)

	parentID := createCardWithUsage(ctx, t, svc, project, "parent", "model-a", 100, 50, 4.42)
	createSubtaskWithUsage(ctx, t, svc, project, parentID, "s1", "model-b", 10, 5, 0.30)
	subID := createSubtaskWithUsage(ctx, t, svc, project, parentID, "s2", "model-b", 20, 8, 0.27)

	// A subtask with no usage contributes nothing.
	noUsage, err := svc.CreateCard(ctx, project, CreateCardInput{
		Title: "subtask s3", Type: "task", Priority: "medium", Parent: parentID,
	})
	require.NoError(t, err)

	parent, err := svc.GetCard(ctx, project, parentID)
	require.NoError(t, err)
	assert.InDelta(t, 0.57, parent.SubtaskCostUSD, 1e-9)
	// Own usage is untouched by the rollup.
	assert.InDelta(t, 4.42, parent.TokenUsage.EstimatedCostUSD, 1e-9)

	// Subtasks themselves are never enriched.
	sub, err := svc.GetCard(ctx, project, subID)
	require.NoError(t, err)
	assert.Zero(t, sub.SubtaskCostUSD)

	_, err = svc.GetCard(ctx, project, noUsage.ID)
	require.NoError(t, err)
}

func TestGetCard_SubtaskCostRollup_NoSubtasks(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	svc, project, cleanup := setupDashboardServiceAt(t, now)
	t.Cleanup(cleanup)

	cardID := createCardWithUsage(ctx, t, svc, project, "solo", "model-a", 100, 50, 1.00)

	card, err := svc.GetCard(ctx, project, cardID)
	require.NoError(t, err)
	assert.Zero(t, card.SubtaskCostUSD)
}

// failingListStore satisfies storage.Store for the enrichment failure path:
// GetCard succeeds, every ListCards call fails, and the nil embedded Store
// panics on anything else - so the test also pins that the GetCard read path
// touches no other store methods for a dependency-free card.
type failingListStore struct {
	storage.Store
	card *board.Card
}

func (s failingListStore) GetCard(context.Context, string, string) (*board.Card, error) {
	return s.card, nil
}

func (failingListStore) ListCards(context.Context, string, storage.CardFilter) ([]*board.Card, error) {
	return nil, errors.New("boom")
}

// createSubtaskWithBreakdown creates a subtask under parent carrying a single
// UsageBreakdown bucket with the given CostSource, alongside matching legacy
// TokenUsage so costHasEstimates has both shapes to look at.
func createSubtaskWithBreakdown(
	ctx context.Context, t *testing.T, svc *CardService, project, parent, idHint, model string,
	costUSD float64, costSource string,
) string {
	t.Helper()

	card, err := svc.CreateCard(ctx, project, CreateCardInput{
		Title:    "subtask " + idHint,
		Type:     "task",
		Priority: "medium",
		Parent:   parent,
	})
	require.NoError(t, err)

	refreshed, err := svc.GetCard(ctx, project, card.ID)
	require.NoError(t, err)

	refreshed.TokenUsage = &board.TokenUsage{
		Model:            model,
		EstimatedCostUSD: costUSD,
	}
	refreshed.UsageBreakdown = []board.UsageBucket{
		{Agent: "w1", Model: model, CostUSD: costUSD, CostSource: costSource},
	}
	require.NoError(t, svc.store.UpdateCard(ctx, project, refreshed))

	return card.ID
}

func TestGetCard_SubtaskCostRollup_HasEstimates(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	svc, project, cleanup := setupDashboardServiceAt(t, now)
	t.Cleanup(cleanup)

	parentID := createCardWithUsage(ctx, t, svc, project, "parent", "model-a", 100, 50, 4.42)
	createSubtaskWithBreakdown(ctx, t, svc, project, parentID, "s1", "model-b", 0.30, "estimated")

	parent, err := svc.GetCard(ctx, project, parentID)
	require.NoError(t, err)
	assert.True(t, parent.SubtaskCostHasEstimates, "subtask with an estimated bucket must flag the parent")
}

func TestGetCard_SubtaskCostRollup_AllActualNoEstimates(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	svc, project, cleanup := setupDashboardServiceAt(t, now)
	t.Cleanup(cleanup)

	parentID := createCardWithUsage(ctx, t, svc, project, "parent", "model-a", 100, 50, 4.42)
	createSubtaskWithBreakdown(ctx, t, svc, project, parentID, "s1", "model-b", 0.30, "actual")

	parent, err := svc.GetCard(ctx, project, parentID)
	require.NoError(t, err)
	assert.False(t, parent.SubtaskCostHasEstimates, "all-actual subtasks must not flag the parent")
}

func TestGetCard_SubtaskCostRollup_HasUnpriced(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	svc, project, cleanup := setupDashboardServiceAt(t, now)
	t.Cleanup(cleanup)

	parentID := createCardWithUsage(ctx, t, svc, project, "parent", "model-a", 100, 50, 4.42)
	pricedID := newDashboardCard(ctx, t, svc, project, "priced subtask", parentID)
	setCardBuckets(ctx, t, svc, project, pricedID, time.Time{}, actualBucket("model-b", 10, 5, 0.30))

	unpricedID := newDashboardCard(ctx, t, svc, project, "unpriced subtask", parentID)
	setCardBuckets(ctx, t, svc, project, unpricedID, time.Time{}, unpricedBucket("model-c", 20, 8))

	parent, err := svc.GetCard(ctx, project, parentID)
	require.NoError(t, err)
	assert.True(t, parent.SubtaskCostHasUnpriced, "a subtask with unpriced usage must flag the parent")
	assert.False(t, parent.SubtaskCostHasEstimates, "unpriced usage is not an estimate")
	assert.InDelta(t, 0.30, parent.SubtaskCostUSD, 1e-9)
}

func TestGetCard_SubtaskCostRollup_PricedSubtasksNoUnpriced(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	svc, project, cleanup := setupDashboardServiceAt(t, now)
	t.Cleanup(cleanup)

	parentID := createCardWithUsage(ctx, t, svc, project, "parent", "model-a", 100, 50, 4.42)
	subID := newDashboardCard(ctx, t, svc, project, "subtask", parentID)
	setCardBuckets(ctx, t, svc, project, subID, time.Time{},
		actualBucket("model-b", 10, 5, 0.30),
		unpricedBucket("model-b", 0, 0),
	)

	parent, err := svc.GetCard(ctx, project, parentID)
	require.NoError(t, err)
	assert.False(t, parent.SubtaskCostHasUnpriced, "priced subtasks must not flag the parent")

	// The rollup assigns the flag, so a value carried in is overwritten.
	parent.SubtaskCostHasUnpriced = true
	svc.enrichSubtaskCost(ctx, parent)
	assert.False(t, parent.SubtaskCostHasUnpriced)
}

func TestGetCard_SubtaskCostListFailureDoesNotFailRead(t *testing.T) {
	card := &board.Card{
		ID: "CMX-001", Title: "t", Project: "p", Type: "task",
		State: "todo", Priority: "medium",
	}

	f := newRepoFixture(t, DefaultRepoName, "p", "P")

	composite, err := storage.NewComposite(storage.NamedStore{Name: DefaultRepoName, Store: f.store})
	require.NoError(t, err)

	view, err := composite.View(DefaultRepoName)
	require.NoError(t, err)

	clk := clock.Fake(time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC))

	repo := &BoardsRepo{
		Name: DefaultRepoName, Store: view, Git: f.git, Dir: f.dir, GitAutoCommit: true,
		Lock:  lock.NewManagerWithClock(view, 30*time.Minute, clk),
		Queue: gitops.NewCommitQueue(f.git, 0),
	}

	svc, err := NewCardServiceRepos(composite, events.NewBus(), nil, repo)
	require.NoError(t, err)
	t.Cleanup(func() { _ = repo.Queue.Close(context.Background()) })

	svc.store = failingListStore{card: card}

	got, err := svc.GetCard(context.Background(), "p", "CMX-001")

	require.NoError(t, err)
	assert.Zero(t, got.SubtaskCostUSD)
}

func TestAggregateCostsFlagsEstimates(t *testing.T) {
	cards := []*board.Card{
		{
			ID: "A-001", Title: "actual only",
			TokenUsage: &board.TokenUsage{EstimatedCostUSD: 5},
			UsageBreakdown: []board.UsageBucket{
				{Agent: "w1", Model: "m1", CostUSD: 5, CostSource: "actual"},
			},
		},
		{
			ID: "A-002", Title: "mixed",
			TokenUsage: &board.TokenUsage{EstimatedCostUSD: 3},
			UsageBreakdown: []board.UsageBucket{
				{Agent: "w1", Model: "m2", CostUSD: 3, CostSource: "estimated"},
			},
		},
		{
			ID: "A-003", Title: "legacy no breakdown",
			TokenUsage: &board.TokenUsage{EstimatedCostUSD: 1},
		},
	}

	modelCosts, cardCosts, _, _ := aggregateCostsWithParentIndex(cards, buildCardIndex(cards))

	byCard := map[string]bool{}
	for _, c := range cardCosts {
		byCard[c.CardID] = c.HasEstimates
	}

	assert.False(t, byCard["A-001"])
	assert.True(t, byCard["A-002"])
	assert.True(t, byCard["A-003"], "legacy cards without breakdown are estimates")

	byModel := map[string]bool{}
	for _, m := range modelCosts {
		byModel[m.Model] = m.HasEstimates
	}

	assert.False(t, byModel["m1"])
	assert.True(t, byModel["m2"])
}

func bucketByRole(card *board.Card, role string) board.UsageBucket {
	for _, b := range card.UsageBreakdown {
		if b.Role == role {
			return b
		}
	}

	return board.UsageBucket{}
}

func TestReportUsageBucketRoleAndSteps(t *testing.T) {
	svc, _, cleanup := setupTestWithCosts(t)
	defer cleanup()

	ctx := context.Background()

	card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
		Title: "Role test", Type: "task", Priority: "medium",
	})
	require.NoError(t, err)

	phase := "execute"
	_, err = svc.PatchCard(ctx, "test-project", card.ID, PatchCardInput{Phase: &phase})
	require.NoError(t, err)

	report := func(phase, step string) *board.Card {
		t.Helper()

		got, err := svc.ReportUsage(ctx, "test-project", card.ID, ReportUsageInput{
			AgentID: "cmx-agent-x", Model: "claude-sonnet-4-6",
			PromptTokens: 10, CompletionTokens: 5, Phase: phase, Step: step,
		})
		require.NoError(t, err)

		return got
	}

	// No phase on the report: the card's current phase names the role.
	got := report("", "")
	require.Len(t, got.UsageBreakdown, 1)
	assert.Equal(t, "execute", got.UsageBreakdown[0].Role)
	assert.Empty(t, got.UsageBreakdown[0].Steps, "the primary call records no step")

	// Same model in another phase is a second bucket, keyed on role.
	got = report("review", "mob_seat")
	require.Len(t, got.UsageBreakdown, 2)

	// Same role with another step merges; steps are unioned and sorted.
	got = report("review", "mob_moderator")
	require.Len(t, got.UsageBreakdown, 2)
	review := bucketByRole(got, "review")
	assert.Equal(t, int64(20), review.PromptTokens)
	assert.Equal(t, []string{"mob_moderator", "mob_seat"}, review.Steps)

	// pr_gates and integrate share the gates role.
	report("pr_gates", "gate")
	got = report("integrate", "")
	require.Len(t, got.UsageBreakdown, 3)
	gates := bucketByRole(got, "gates")
	assert.Equal(t, int64(20), gates.PromptTokens)
	assert.Equal(t, []string{"gate"}, gates.Steps)

	// Unknown step words are dropped, not persisted.
	got = report("review", "bogus")
	assert.Equal(t, []string{"mob_moderator", "mob_seat"}, bucketByRole(got, "review").Steps)

	assert.InDelta(t, bucketCostSum(got), got.TokenUsage.EstimatedCostUSD, 1e-9)
}

// TestReportUsageLegacySeedStaysUnroled pins the upgrade decision: the
// migration bucket seeded from pre-role cumulative spend keeps an empty role,
// and a roled report for the same agent and model opens a second bucket
// rather than folding the legacy spend into a role it never had.
func TestReportUsageLegacySeedStaysUnroled(t *testing.T) {
	svc, _, cleanup := setupTestWithCosts(t)
	defer cleanup()

	ctx := context.Background()

	card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
		Title: "Legacy seed", Type: "task", Priority: "medium",
	})
	require.NoError(t, err)

	refreshed, err := svc.GetCard(ctx, "test-project", card.ID)
	require.NoError(t, err)

	refreshed.AssignedAgent = "cmx-agent-x"
	refreshed.TokenUsage = &board.TokenUsage{
		Model: "claude-sonnet-4-6", PromptTokens: 1000, CompletionTokens: 500, EstimatedCostUSD: 5.0,
	}
	refreshed.UsageBreakdown = nil
	require.NoError(t, svc.store.UpdateCard(ctx, "test-project", refreshed))

	got, err := svc.ReportUsage(ctx, "test-project", card.ID, ReportUsageInput{
		AgentID: "cmx-agent-x", Model: "claude-sonnet-4-6",
		PromptTokens: 10, CompletionTokens: 5, Phase: "execute",
	})
	require.NoError(t, err)

	require.Len(t, got.UsageBreakdown, 2, "same agent and model, different role: two buckets")
	assert.Equal(t, int64(1000), bucketByRole(got, "").PromptTokens)
	assert.Equal(t, int64(10), bucketByRole(got, "execute").PromptTokens)
	assert.InDelta(t, bucketCostSum(got), got.TokenUsage.EstimatedCostUSD, 1e-9)
}

// TestReportUsageUnknownPhaseIsUnattributed pins that only the documented
// phases name a role: "done", a mistyped phase, and a report with no phase
// on a card that has none all land in the empty-role bucket.
func TestReportUsageUnknownPhaseIsUnattributed(t *testing.T) {
	svc, _, cleanup := setupTestWithCosts(t)
	defer cleanup()

	ctx := context.Background()

	card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{
		Title: "Unattributed", Type: "task", Priority: "medium",
	})
	require.NoError(t, err)
	require.Empty(t, card.Phase)

	for _, phase := range []string{"", "done", "bogus"} {
		_, err := svc.ReportUsage(ctx, "test-project", card.ID, ReportUsageInput{
			AgentID: "cmx-agent-x", Model: "claude-sonnet-4-6",
			PromptTokens: 10, CompletionTokens: 5, Phase: phase,
		})
		require.NoError(t, err, "phase %q", phase)
	}

	got, err := svc.GetCard(ctx, "test-project", card.ID)
	require.NoError(t, err)
	require.Len(t, got.UsageBreakdown, 1, "all three reports share the empty-role bucket")
	assert.Empty(t, got.UsageBreakdown[0].Role)
	assert.Equal(t, int64(30), got.UsageBreakdown[0].PromptTokens)
}

func TestGetCard_SubtaskUsage(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	svc, project, cleanup := setupDashboardServiceAt(t, now)
	t.Cleanup(cleanup)

	parentID := createCardWithUsage(ctx, t, svc, project, "parent", "model-a", 100, 50, 4.42)
	legacyID := createSubtaskWithUsage(ctx, t, svc, project, parentID, "s1", "model-b", 10, 5, 0.30)
	bucketedID := createSubtaskWithUsage(ctx, t, svc, project, parentID, "s2", "model-c", 20, 8, 0.27)

	bucketed, err := svc.GetCard(ctx, project, bucketedID)
	require.NoError(t, err)

	bucketed.UsageBreakdown = []board.UsageBucket{{
		Agent: "cmx-agent-s2", Model: "model-c", Role: "execute", Steps: []string{"verify_propose"},
		PromptTokens: 20, CompletionTokens: 8, CostUSD: 0.27, CostSource: "actual",
	}}
	require.NoError(t, svc.store.UpdateCard(ctx, project, bucketed))

	_, err = svc.CreateCard(ctx, project, CreateCardInput{
		Title: "subtask s3", Type: "task", Priority: "medium", Parent: parentID,
	})
	require.NoError(t, err)

	parent, err := svc.GetCard(ctx, project, parentID)
	require.NoError(t, err)
	require.Len(t, parent.SubtaskUsage, 2, "a subtask without usage is not listed")

	// Ordered by card ID; a legacy subtask without buckets gets one
	// synthesized from its cumulative usage, flagged as an estimate.
	assert.Equal(t, legacyID, parent.SubtaskUsage[0].CardID)
	require.Len(t, parent.SubtaskUsage[0].Buckets, 1)
	legacyBucket := parent.SubtaskUsage[0].Buckets[0]
	assert.Equal(t, "model-b", legacyBucket.Model)
	assert.Equal(t, int64(10), legacyBucket.PromptTokens)
	assert.Equal(t, int64(5), legacyBucket.CompletionTokens)
	assert.InDelta(t, 0.30, legacyBucket.CostUSD, 1e-9)
	assert.Equal(t, "estimated", legacyBucket.CostSource)

	assert.Equal(t, bucketedID, parent.SubtaskUsage[1].CardID)
	assert.Equal(t, bucketed.UsageBreakdown, parent.SubtaskUsage[1].Buckets)

	sub, err := svc.GetCard(ctx, project, bucketedID)
	require.NoError(t, err)
	assert.Nil(t, sub.SubtaskUsage)
}

const subscriptionModel = "claude-opus-5-5"

func withSubscriptionRate(svc *CardService) ModelRate {
	rate := ModelRate{Prompt: 0.00001, Completion: 0.00005}

	svc.SetCatalogRateLookup(func(model string) (ModelRate, bool) {
		if model == subscriptionModel {
			return rate, true
		}

		return ModelRate{}, false
	})

	return rate
}

// countingSubscriptionRate prices subscriptionModel at a catalog rate and
// counts every catalog lookup, so a test can prove a report was never priced.
func countingSubscriptionRate(svc *CardService) *atomic.Int64 {
	var lookups atomic.Int64

	svc.SetCatalogRateLookup(func(model string) (ModelRate, bool) {
		lookups.Add(1)

		if model == subscriptionModel {
			return ModelRate{Prompt: 0.00001, Completion: 0.00005}, true
		}

		return ModelRate{}, false
	})

	return &lookups
}

func TestReportUsage_SubscriptionBasis(t *testing.T) {
	svc, _, cleanup := setupTestWithCosts(t)
	defer cleanup()

	lookups := countingSubscriptionRate(svc)
	ctx := context.Background()

	card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{Title: "sub", Type: "task", Priority: "medium"})
	require.NoError(t, err)

	// Claude Code's own figure is stored as reported, never re-priced from
	// the rate the catalog has for the model.
	figure := 0.42
	got, err := svc.ReportUsage(ctx, "test-project", card.ID, ReportUsageInput{
		AgentID: "agent-sub", Model: subscriptionModel,
		PromptTokens: 1000, CompletionTokens: 500,
		CostBasis: protocol.CostBasisSubscription, ActualCostUSD: &figure,
	})
	require.NoError(t, err)

	require.Len(t, got.UsageBreakdown, 1)

	b := got.UsageBreakdown[0]
	assert.Equal(t, protocol.CostBasisSubscription, b.CostBasis)
	assert.Equal(t, board.CostSourceActual, b.CostSource)
	assert.InDelta(t, figure, b.CostUSD, 1e-9)
	assert.Equal(t, int64(1000), b.PromptTokens)
	assert.Equal(t, int64(500), b.CompletionTokens)
	assert.InDelta(t, figure, got.TokenUsage.EstimatedCostUSD, 1e-9)
	assert.Zero(t, lookups.Load(), "a subscription report is never priced from a rate table")

	// A metered report for the same agent/model/role is a separate bucket.
	got, err = svc.ReportUsage(ctx, "test-project", card.ID, ReportUsageInput{
		AgentID: "agent-sub", Model: subscriptionModel,
		PromptTokens: 10, CompletionTokens: 10,
	})
	require.NoError(t, err)
	require.Len(t, got.UsageBreakdown, 2)
	assert.Equal(t, protocol.CostBasisSubscription, got.UsageBreakdown[0].CostBasis)
	assert.Empty(t, got.UsageBreakdown[1].CostBasis)
	assert.Equal(t, board.CostSourceEstimated, got.UsageBreakdown[1].CostSource)
	assert.Equal(t, int64(1000), got.UsageBreakdown[0].PromptTokens)
}

func TestReportUsage_SubscriptionWithoutFigure(t *testing.T) {
	svc, _, cleanup := setupTestWithCosts(t)
	defer cleanup()

	lookups := countingSubscriptionRate(svc)
	ctx := context.Background()

	card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{Title: "sub no figure", Type: "task", Priority: "medium"})
	require.NoError(t, err)

	unknownBase := testutil.ToFloat64(metrics.ReportUsageUnknownModelTotal.WithLabelValues(subscriptionModel))

	got, err := svc.ReportUsage(ctx, "test-project", card.ID, ReportUsageInput{
		AgentID: "agent-sub", Model: subscriptionModel,
		PromptTokens: 1000, CompletionTokens: 500,
		CostBasis: protocol.CostBasisSubscription,
	})
	require.NoError(t, err)

	require.Len(t, got.UsageBreakdown, 1)

	b := got.UsageBreakdown[0]
	assert.Equal(t, protocol.CostBasisSubscription, b.CostBasis)
	assert.Equal(t, board.CostSourceNone, b.CostSource)
	assert.Zero(t, b.CostUSD)
	assert.Equal(t, int64(1000), b.PromptTokens)
	assert.Equal(t, int64(500), b.CompletionTokens)
	assert.Zero(t, got.TokenUsage.EstimatedCostUSD)
	assert.Zero(t, lookups.Load(), "a subscription report is never priced from a rate table")
	assert.InDelta(t, unknownBase,
		testutil.ToFloat64(metrics.ReportUsageUnknownModelTotal.WithLabelValues(subscriptionModel)), 1e-9)

	// A later figure lands in the same bucket and makes it actual.
	figure := 0.3
	got, err = svc.ReportUsage(ctx, "test-project", card.ID, ReportUsageInput{
		AgentID: "agent-sub", Model: subscriptionModel,
		PromptTokens: 200, CompletionTokens: 100,
		CostBasis: protocol.CostBasisSubscription, ActualCostUSD: &figure,
	})
	require.NoError(t, err)

	require.Len(t, got.UsageBreakdown, 1)

	b = got.UsageBreakdown[0]
	assert.Equal(t, board.CostSourceActual, b.CostSource)
	assert.InDelta(t, figure, b.CostUSD, 1e-9)
	assert.Equal(t, int64(1200), b.PromptTokens)
	assert.InDelta(t, figure, got.TokenUsage.EstimatedCostUSD, 1e-9)
}

func TestReportUsage_SubscriptionWithoutFigureKeepsBucketSource(t *testing.T) {
	svc, _, cleanup := setupTestWithCosts(t)
	defer cleanup()

	lookups := countingSubscriptionRate(svc)
	ctx := context.Background()

	card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{Title: "sub legacy", Type: "task", Priority: "medium"})
	require.NoError(t, err)

	cur, err := svc.GetCard(ctx, "test-project", card.ID)
	require.NoError(t, err)

	cur.TokenUsage = &board.TokenUsage{Model: subscriptionModel, PromptTokens: 100, CompletionTokens: 50, EstimatedCostUSD: 0.05}
	cur.UsageBreakdown = []board.UsageBucket{{
		Agent: "agent-sub", Model: subscriptionModel, PromptTokens: 100, CompletionTokens: 50,
		CostUSD: 0.05, CostSource: board.CostSourceEstimated, CostBasis: protocol.CostBasisSubscription,
	}}
	require.NoError(t, svc.store.UpdateCard(ctx, "test-project", cur))

	got, err := svc.ReportUsage(ctx, "test-project", card.ID, ReportUsageInput{
		AgentID: "agent-sub", Model: subscriptionModel,
		PromptTokens: 1000, CompletionTokens: 500,
		CostBasis: protocol.CostBasisSubscription,
	})
	require.NoError(t, err)

	require.Len(t, got.UsageBreakdown, 1)

	b := got.UsageBreakdown[0]
	assert.Equal(t, board.CostSourceEstimated, b.CostSource)
	assert.InDelta(t, 0.05, b.CostUSD, 1e-9)
	assert.Equal(t, int64(1100), b.PromptTokens)
	assert.InDelta(t, 0.05, got.TokenUsage.EstimatedCostUSD, 1e-9)
	assert.Zero(t, lookups.Load())
}

func TestReportUsage_SubscriptionMetrics(t *testing.T) {
	svc, _, cleanup := setupTestWithCosts(t)
	defer cleanup()

	withSubscriptionRate(svc)

	ctx := context.Background()

	card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{Title: "sub metrics", Type: "task", Priority: "medium"})
	require.NoError(t, err)

	subBase := testutil.ToFloat64(metrics.LLMSubscriptionCostUSDTotal.WithLabelValues("test-project", subscriptionModel, "execute", "normal"))
	estBase := testutil.ToFloat64(metrics.LLMCostUSDTotal.WithLabelValues("test-project", subscriptionModel, "execute", "normal", "estimated"))
	actBase := testutil.ToFloat64(metrics.LLMCostUSDTotal.WithLabelValues("test-project", subscriptionModel, "execute", "normal", "actual"))

	figure := 0.25
	_, err = svc.ReportUsage(ctx, "test-project", card.ID, ReportUsageInput{
		AgentID: "agent-sub", Model: subscriptionModel, Phase: "execute",
		PromptTokens: 1000, CompletionTokens: 500, CostBasis: protocol.CostBasisSubscription,
		ActualCostUSD: &figure,
	})
	require.NoError(t, err)

	// A report without a figure adds nothing.
	_, err = svc.ReportUsage(ctx, "test-project", card.ID, ReportUsageInput{
		AgentID: "agent-sub", Model: subscriptionModel, Phase: "execute",
		PromptTokens: 1000, CompletionTokens: 500, CostBasis: protocol.CostBasisSubscription,
	})
	require.NoError(t, err)

	assert.InDelta(t, subBase+figure,
		testutil.ToFloat64(metrics.LLMSubscriptionCostUSDTotal.WithLabelValues("test-project", subscriptionModel, "execute", "normal")), 1e-9)
	assert.InDelta(t, estBase,
		testutil.ToFloat64(metrics.LLMCostUSDTotal.WithLabelValues("test-project", subscriptionModel, "execute", "normal", "estimated")), 1e-9)
	assert.InDelta(t, actBase,
		testutil.ToFloat64(metrics.LLMCostUSDTotal.WithLabelValues("test-project", subscriptionModel, "execute", "normal", "actual")), 1e-9)
}

// unpricedLookup serves "vendor/model:free" at a published price of 0 and
// answers no rate for every other model, as the catalog does for a served
// model without a published price.
func unpricedLookup(model string) (ModelRate, bool) {
	if model == "vendor/model:free" {
		return ModelRate{}, true
	}

	return ModelRate{}, false
}

func TestReportUsage_MeteredWithoutPriceIsUnpriced(t *testing.T) {
	tests := []struct {
		name  string
		model string
	}{
		{name: "served model without a published price", model: "vendor/unpriced"},
		{name: "no model named"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, _, cleanup := setupTestWithCosts(t)
			defer cleanup()

			svc.SetCatalogRateLookup(unpricedLookup)

			ctx := context.Background()

			card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{Title: "unpriced", Type: "task", Priority: "medium"})
			require.NoError(t, err)

			unknownBase := testutil.ToFloat64(metrics.ReportUsageUnknownModelTotal.WithLabelValues(tt.model))

			got, err := svc.ReportUsage(ctx, "test-project", card.ID, ReportUsageInput{
				AgentID: "agent-u", Model: tt.model,
				PromptTokens: 1000, CompletionTokens: 500, CacheReadTokens: 300,
			})
			require.NoError(t, err)

			require.Len(t, got.UsageBreakdown, 1)

			b := got.UsageBreakdown[0]
			assert.Equal(t, board.CostBasisUnpriced, b.CostBasis)
			assert.Equal(t, board.CostSourceNone, b.CostSource)
			assert.Zero(t, b.CostUSD)
			assert.Equal(t, tt.model, b.Model)
			assert.Equal(t, int64(1000), b.PromptTokens)
			assert.Equal(t, int64(500), b.CompletionTokens)
			assert.Equal(t, int64(300), b.CacheReadTokens)
			assert.Zero(t, got.TokenUsage.EstimatedCostUSD)

			wantUnknown := unknownBase
			if tt.model != "" {
				wantUnknown++
			}

			assert.InDelta(t, wantUnknown,
				testutil.ToFloat64(metrics.ReportUsageUnknownModelTotal.WithLabelValues(tt.model)), 1e-9)
		})
	}
}

func TestReportUsage_FreeModelIsPricedAtZero(t *testing.T) {
	svc, _, cleanup := setupTestWithCosts(t)
	defer cleanup()

	svc.SetCatalogRateLookup(unpricedLookup)

	ctx := context.Background()

	card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{Title: "free", Type: "task", Priority: "medium"})
	require.NoError(t, err)

	const model = "vendor/model:free"

	unknownBase := testutil.ToFloat64(metrics.ReportUsageUnknownModelTotal.WithLabelValues(model))

	got, err := svc.ReportUsage(ctx, "test-project", card.ID, ReportUsageInput{
		AgentID: "agent-f", Model: model, PromptTokens: 1000, CompletionTokens: 500,
	})
	require.NoError(t, err)

	require.Len(t, got.UsageBreakdown, 1)

	b := got.UsageBreakdown[0]
	assert.Empty(t, b.CostBasis)
	assert.Equal(t, board.CostSourceEstimated, b.CostSource)
	assert.Zero(t, b.CostUSD)
	assert.Equal(t, int64(1000), b.PromptTokens)
	assert.Zero(t, got.TokenUsage.EstimatedCostUSD)
	assert.InDelta(t, unknownBase,
		testutil.ToFloat64(metrics.ReportUsageUnknownModelTotal.WithLabelValues(model)), 1e-9)
}

func TestReportUsage_PricedAndUnpricedUsageOfOneModelAreTwoBuckets(t *testing.T) {
	svc, _, cleanup := setupTestWithCosts(t)
	defer cleanup()

	const model = "vendor/flaky-price"

	var priced atomic.Bool

	priced.Store(true)
	svc.SetCatalogRateLookup(func(m string) (ModelRate, bool) {
		if m == model && priced.Load() {
			return ModelRate{Prompt: 1e-6, Completion: 2e-6}, true
		}

		return ModelRate{}, false
	})

	ctx := context.Background()

	card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{Title: "two buckets", Type: "task", Priority: "medium"})
	require.NoError(t, err)

	_, err = svc.ReportUsage(ctx, "test-project", card.ID, ReportUsageInput{
		AgentID: "agent-t", Model: model, PromptTokens: 1000, CompletionTokens: 500,
	})
	require.NoError(t, err)

	priced.Store(false)

	got, err := svc.ReportUsage(ctx, "test-project", card.ID, ReportUsageInput{
		AgentID: "agent-t", Model: model, PromptTokens: 300, CompletionTokens: 100,
	})
	require.NoError(t, err)

	require.Len(t, got.UsageBreakdown, 2)

	want := PriceTokens(ModelRate{Prompt: 1e-6, Completion: 2e-6}, 1000, 0, 0, 500)

	metered, unpriced := got.UsageBreakdown[0], got.UsageBreakdown[1]
	assert.Empty(t, metered.CostBasis)
	assert.Equal(t, board.CostSourceEstimated, metered.CostSource)
	assert.InDelta(t, want, metered.CostUSD, 1e-12)
	assert.Equal(t, int64(1000), metered.PromptTokens)

	assert.Equal(t, board.CostBasisUnpriced, unpriced.CostBasis)
	assert.Equal(t, board.CostSourceNone, unpriced.CostSource)
	assert.Zero(t, unpriced.CostUSD)
	assert.Equal(t, int64(300), unpriced.PromptTokens)
	assert.Equal(t, metered.Agent, unpriced.Agent)
	assert.Equal(t, metered.Role, unpriced.Role)

	assert.InDelta(t, want, got.TokenUsage.EstimatedCostUSD, 1e-12)
	assert.Equal(t, int64(1300), got.TokenUsage.PromptTokens)
}

func TestReportUsage_ZeroTokenReportOpensNoBucket(t *testing.T) {
	zero := 0.0

	tests := []struct {
		name  string
		input ReportUsageInput
	}{
		{name: "no model", input: ReportUsageInput{}},
		{name: "priced model", input: ReportUsageInput{Model: "claude-sonnet-4-6"}},
		{name: "model without a price", input: ReportUsageInput{Model: "vendor/unpriced-idle"}},
		{name: "subscription without a figure", input: ReportUsageInput{Model: subscriptionModel, CostBasis: protocol.CostBasisSubscription}},
		{name: "actual cost of zero", input: ReportUsageInput{Model: "claude-sonnet-4-6", ActualCostUSD: &zero}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, _, cleanup := setupTestWithCosts(t)
			defer cleanup()

			svc.SetCatalogRateLookup(unpricedLookup)

			ctx := context.Background()

			card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{Title: "idle", Type: "task", Priority: "medium"})
			require.NoError(t, err)

			unknownBase := testutil.ToFloat64(metrics.ReportUsageUnknownModelTotal.WithLabelValues(tt.input.Model))

			in := tt.input
			in.AgentID = "agent-idle"

			got, err := svc.ReportUsage(ctx, "test-project", card.ID, in)
			require.NoError(t, err)

			require.NotNil(t, got.TokenUsage)
			assert.Equal(t, tt.input.Model, got.TokenUsage.Model)
			assert.Empty(t, got.UsageBreakdown)
			assert.Zero(t, got.TokenUsage.EstimatedCostUSD)
			assert.InDelta(t, unknownBase,
				testutil.ToFloat64(metrics.ReportUsageUnknownModelTotal.WithLabelValues(tt.input.Model)), 1e-9)
		})
	}

	t.Run("a positive cost opens a bucket", func(t *testing.T) {
		svc, _, cleanup := setupTestWithCosts(t)
		defer cleanup()

		ctx := context.Background()

		card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{Title: "cost only", Type: "task", Priority: "medium"})
		require.NoError(t, err)

		cost := 0.07
		got, err := svc.ReportUsage(ctx, "test-project", card.ID, ReportUsageInput{
			AgentID: "agent-idle", Model: "openai/gpt-5.5", ActualCostUSD: &cost,
		})
		require.NoError(t, err)

		require.Len(t, got.UsageBreakdown, 1)
		assert.Equal(t, board.CostSourceActual, got.UsageBreakdown[0].CostSource)
		assert.InDelta(t, cost, got.UsageBreakdown[0].CostUSD, 1e-9)
		assert.InDelta(t, cost, got.TokenUsage.EstimatedCostUSD, 1e-9)
	})
}

// costSeriesFor counts the contextmatrix_llm_cost_usd_total series that carry
// the given model label.
func costSeriesFor(t *testing.T, model string) int {
	t.Helper()

	ch := make(chan prometheus.Metric)

	go func() {
		metrics.LLMCostUSDTotal.Collect(ch)
		close(ch)
	}()

	n := 0

	for m := range ch {
		pb := &dto.Metric{}
		require.NoError(t, m.Write(pb))

		for _, l := range pb.GetLabel() {
			if l.GetName() == "model" && l.GetValue() == model {
				n++
			}
		}
	}

	return n
}

func TestReportUsage_UnpricedAddsNothingToCostCounter(t *testing.T) {
	svc, _, cleanup := setupTestWithCosts(t)
	defer cleanup()

	svc.SetCatalogRateLookup(unpricedLookup)

	ctx := context.Background()

	card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{Title: "unpriced metrics", Type: "task", Priority: "medium"})
	require.NoError(t, err)

	const model = "vendor/unpriced-metrics"

	promptBase := testutil.ToFloat64(metrics.LLMTokensTotal.WithLabelValues("test-project", model, "execute", "prompt"))
	callsBase := testutil.ToFloat64(metrics.LLMCallsTotal.WithLabelValues("test-project", model, "execute", "normal"))

	_, err = svc.ReportUsage(ctx, "test-project", card.ID, ReportUsageInput{
		AgentID: "agent-m", Model: model, Phase: "execute", PromptTokens: 100, CompletionTokens: 50,
	})
	require.NoError(t, err)

	assert.Zero(t, costSeriesFor(t, model), "unpriced usage adds no cost series")
	assert.InDelta(t, promptBase+100,
		testutil.ToFloat64(metrics.LLMTokensTotal.WithLabelValues("test-project", model, "execute", "prompt")), 1e-9)
	assert.InDelta(t, callsBase+1,
		testutil.ToFloat64(metrics.LLMCallsTotal.WithLabelValues("test-project", model, "execute", "normal")), 1e-9)
}

// seedBreakdown replaces the card's usage with the given buckets; the card
// totals are their sums, as report_usage keeps them.
func seedBreakdown(t *testing.T, svc *CardService, id, cardModel string, buckets ...board.UsageBucket) {
	t.Helper()

	ctx := context.Background()

	card, err := svc.GetCard(ctx, "test-project", id)
	require.NoError(t, err)

	usage := &board.TokenUsage{Model: cardModel}
	for _, b := range buckets {
		usage.PromptTokens += b.PromptTokens
		usage.CompletionTokens += b.CompletionTokens
		usage.CacheReadTokens += b.CacheReadTokens
		usage.CacheCreationTokens += b.CacheCreationTokens
		usage.EstimatedCostUSD += b.CostUSD
	}

	card.TokenUsage = usage
	card.UsageBreakdown = buckets
	require.NoError(t, svc.store.UpdateCard(ctx, "test-project", card))
}

// assertBuckets compares buckets field by field, costs within a tolerance.
func assertBuckets(t *testing.T, want, got []board.UsageBucket) {
	t.Helper()

	require.Len(t, got, len(want))

	for i := range want {
		w, g := want[i], got[i]
		assert.InDelta(t, w.CostUSD, g.CostUSD, 1e-12, "bucket %d cost", i)

		w.CostUSD, g.CostUSD = 0, 0
		assert.Equal(t, w, g, "bucket %d", i)
	}
}

func TestRecalculateCosts_LeavesSubscriptionBuckets(t *testing.T) {
	svc, _, cleanup := setupTestWithCosts(t)
	defer cleanup()

	const metered = "vendor/priced"

	meteredRate := ModelRate{Prompt: 2e-6, Completion: 8e-6}

	var subscriptionLookups atomic.Int64

	svc.SetCatalogRateLookup(func(model string) (ModelRate, bool) {
		switch model {
		case subscriptionModel:
			subscriptionLookups.Add(1)

			return ModelRate{Prompt: 0.00001, Completion: 0.00005}, true
		case metered:
			return meteredRate, true
		}

		return ModelRate{}, false
	})

	ctx := context.Background()

	card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{Title: "recalc subscription", Type: "task", Priority: "medium"})
	require.NoError(t, err)

	subscription := []board.UsageBucket{
		// A legacy subscription estimate keeps its stored price.
		{Agent: "a", Model: subscriptionModel, PromptTokens: 1000, CompletionTokens: 500, CostUSD: 0.07, CostSource: board.CostSourceEstimated, CostBasis: protocol.CostBasisSubscription},
		{Agent: "b", Model: subscriptionModel, PromptTokens: 2000, CostSource: board.CostSourceNone, CostBasis: protocol.CostBasisSubscription},
		{Agent: "c", Model: subscriptionModel, PromptTokens: 3000, CostUSD: 0.3, CostSource: board.CostSourceActual, CostBasis: protocol.CostBasisSubscription},
	}
	stale := board.UsageBucket{Agent: "a", Model: metered, PromptTokens: 1000, CompletionTokens: 500, CostUSD: 0.5, CostSource: board.CostSourceEstimated}

	seedBreakdown(t, svc, card.ID, subscriptionModel, append(slices.Clone(subscription), stale)...)

	res, err := svc.RecalculateCosts(ctx, "test-project", subscriptionModel)
	require.NoError(t, err)
	assert.Equal(t, 1, res.CardsUpdated)

	after, err := svc.GetCard(ctx, "test-project", card.ID)
	require.NoError(t, err)

	repriced := stale
	repriced.CostUSD = PriceTokens(meteredRate, 1000, 0, 0, 500)

	assertBuckets(t, append(slices.Clone(subscription), repriced), after.UsageBreakdown)
	assert.InDelta(t, 0.07+0.3+repriced.CostUSD, after.TokenUsage.EstimatedCostUSD, 1e-12)
	assert.Zero(t, subscriptionLookups.Load(), "a subscription bucket is never priced")
}

func TestRecalculateCosts_UnpricedBuckets(t *testing.T) {
	const (
		priced       = "vendor/priced"
		defaultModel = "vendor/default"
		stillNoPrice = "vendor/unpriced"
		lostPrice    = "vendor/lost-price"
	)

	pricedRate := ModelRate{Prompt: 2e-6, Completion: 8e-6}
	defaultRate := ModelRate{Prompt: 1e-6, Completion: 4e-6}

	lookup := func(model string) (ModelRate, bool) {
		switch model {
		case priced:
			return pricedRate, true
		case defaultModel:
			return defaultRate, true
		}

		return ModelRate{}, false
	}

	unpriced := func(b board.UsageBucket) board.UsageBucket {
		b.CostBasis = board.CostBasisUnpriced
		b.CostSource = board.CostSourceNone

		return b
	}

	tests := []struct {
		name      string
		cardModel string
		seed      []board.UsageBucket
		want      []board.UsageBucket
		wantModel string
		updated   bool
	}{
		{
			name:      "moves into the metered bucket of the same agent, model and role",
			cardModel: priced,
			seed: []board.UsageBucket{
				{
					Agent: "a", Model: priced, Role: "execute", Steps: []string{"gate"},
					PromptTokens: 1000, CompletionTokens: 500, CacheReadTokens: 200,
					CostUSD: PriceTokens(pricedRate, 1000, 200, 0, 500), CostSource: board.CostSourceEstimated, CountsSource: "collector",
				},
				unpriced(board.UsageBucket{
					Agent: "a", Model: priced, Role: "execute", Steps: []string{"mob_seat"},
					PromptTokens: 300, CompletionTokens: 100, CacheCreationTokens: 50,
				}),
			},
			want: []board.UsageBucket{{
				Agent: "a", Model: priced, Role: "execute", Steps: []string{"gate", "mob_seat"},
				PromptTokens: 1300, CompletionTokens: 600, CacheReadTokens: 200, CacheCreationTokens: 50,
				CostUSD: PriceTokens(pricedRate, 1300, 200, 50, 600), CostSource: board.CostSourceEstimated, CountsSource: "collector",
			}},
			wantModel: priced,
			updated:   true,
		},
		{
			name:      "moves into a metered bucket listed after it",
			cardModel: priced,
			seed: []board.UsageBucket{
				unpriced(board.UsageBucket{Agent: "a", Model: priced, Role: "execute", PromptTokens: 300}),
				{Agent: "a", Model: priced, Role: "execute", PromptTokens: 1000, CostUSD: PriceTokens(pricedRate, 1000, 0, 0, 0), CostSource: board.CostSourceEstimated},
			},
			want: []board.UsageBucket{
				{Agent: "a", Model: priced, Role: "execute", PromptTokens: 1300, CostUSD: PriceTokens(pricedRate, 1300, 0, 0, 0), CostSource: board.CostSourceEstimated},
			},
			wantModel: priced,
			updated:   true,
		},
		{
			name:      "an actual target stays actual",
			cardModel: priced,
			seed: []board.UsageBucket{
				{Agent: "a", Model: priced, Role: "execute", PromptTokens: 100, CostUSD: 0.42, CostSource: board.CostSourceActual},
				unpriced(board.UsageBucket{Agent: "a", Model: priced, Role: "execute", PromptTokens: 1000, CompletionTokens: 500, CountsSource: "collector"}),
			},
			want: []board.UsageBucket{{
				Agent: "a", Model: priced, Role: "execute", PromptTokens: 1100, CompletionTokens: 500,
				CostUSD: 0.42 + PriceTokens(pricedRate, 1000, 0, 0, 500), CostSource: board.CostSourceActual, CountsSource: "collector",
			}},
			wantModel: priced,
			updated:   true,
		},
		{
			name:      "rewritten in place when no metered bucket matches",
			cardModel: priced,
			seed: []board.UsageBucket{
				{Agent: "a", Model: priced, Role: "execute", PromptTokens: 100, CostUSD: PriceTokens(pricedRate, 100, 0, 0, 0), CostSource: board.CostSourceEstimated},
				unpriced(board.UsageBucket{Agent: "a", Model: priced, Role: "review", Steps: []string{"gate"}, PromptTokens: 1000, CompletionTokens: 500, CountsSource: "collector"}),
			},
			want: []board.UsageBucket{
				{Agent: "a", Model: priced, Role: "execute", PromptTokens: 100, CostUSD: PriceTokens(pricedRate, 100, 0, 0, 0), CostSource: board.CostSourceEstimated},
				{
					Agent: "a", Model: priced, Role: "review", Steps: []string{"gate"}, PromptTokens: 1000, CompletionTokens: 500,
					CostUSD: PriceTokens(pricedRate, 1000, 0, 0, 500), CostSource: board.CostSourceEstimated, CountsSource: "collector",
				},
			},
			wantModel: priced,
			updated:   true,
		},
		{
			name:      "a model-less bucket is priced by the card's model",
			cardModel: priced,
			seed:      []board.UsageBucket{unpriced(board.UsageBucket{Agent: "a", PromptTokens: 1000, CompletionTokens: 500})},
			want: []board.UsageBucket{
				{Agent: "a", PromptTokens: 1000, CompletionTokens: 500, CostUSD: PriceTokens(pricedRate, 1000, 0, 0, 500), CostSource: board.CostSourceEstimated},
			},
			wantModel: priced,
			updated:   true,
		},
		{
			name: "a model-less bucket on a model-less card is priced by the default model",
			seed: []board.UsageBucket{unpriced(board.UsageBucket{Agent: "a", PromptTokens: 1000, CompletionTokens: 500})},
			want: []board.UsageBucket{
				{Agent: "a", PromptTokens: 1000, CompletionTokens: 500, CostUSD: PriceTokens(defaultRate, 1000, 0, 0, 500), CostSource: board.CostSourceEstimated},
			},
			wantModel: defaultModel,
			updated:   true,
		},
		{
			name: "a model-less bucket priced by the default model merges into the model-less bucket",
			seed: []board.UsageBucket{
				{Agent: "a", Model: defaultModel, Role: "execute", PromptTokens: 100, CostUSD: PriceTokens(defaultRate, 100, 0, 0, 0), CostSource: board.CostSourceEstimated},
				{Agent: "a", Role: "execute", PromptTokens: 50, CostUSD: 0.1, CostSource: board.CostSourceActual},
				unpriced(board.UsageBucket{Agent: "a", Role: "execute", PromptTokens: 1000, CompletionTokens: 500}),
			},
			want: []board.UsageBucket{
				{Agent: "a", Model: defaultModel, Role: "execute", PromptTokens: 100, CostUSD: PriceTokens(defaultRate, 100, 0, 0, 0), CostSource: board.CostSourceEstimated},
				{
					Agent: "a", Role: "execute", PromptTokens: 1050, CompletionTokens: 500,
					CostUSD: 0.1 + PriceTokens(defaultRate, 1000, 0, 0, 500), CostSource: board.CostSourceActual,
				},
			},
			wantModel: defaultModel,
			updated:   true,
		},
		{
			name:      "stays when the model is still unpriced",
			cardModel: stillNoPrice,
			seed:      []board.UsageBucket{unpriced(board.UsageBucket{Agent: "a", Model: stillNoPrice, PromptTokens: 1000})},
			want:      []board.UsageBucket{unpriced(board.UsageBucket{Agent: "a", Model: stillNoPrice, PromptTokens: 1000})},
			wantModel: stillNoPrice,
		},
		{
			name:      "zero-token unpriced buckets are dropped",
			cardModel: priced,
			seed: []board.UsageBucket{
				unpriced(board.UsageBucket{Agent: "a", Model: stillNoPrice, Role: "execute"}),
				{Agent: "a", Model: priced, Role: "execute", PromptTokens: 100, CostUSD: PriceTokens(pricedRate, 100, 0, 0, 0), CostSource: board.CostSourceEstimated},
				unpriced(board.UsageBucket{Agent: "a", Model: priced, Role: "execute"}),
			},
			want: []board.UsageBucket{
				{Agent: "a", Model: priced, Role: "execute", PromptTokens: 100, CostUSD: PriceTokens(pricedRate, 100, 0, 0, 0), CostSource: board.CostSourceEstimated},
			},
			wantModel: priced,
			updated:   true,
		},
		{
			name:      "an estimated bucket whose model lost its price is left as stored",
			cardModel: lostPrice,
			seed:      []board.UsageBucket{{Agent: "a", Model: lostPrice, PromptTokens: 1000, CostUSD: 0.5, CostSource: board.CostSourceEstimated}},
			want:      []board.UsageBucket{{Agent: "a", Model: lostPrice, PromptTokens: 1000, CostUSD: 0.5, CostSource: board.CostSourceEstimated}},
			wantModel: lostPrice,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, _, cleanup := setupTest(t)
			defer cleanup()

			svc.SetCatalogRateLookup(lookup)

			ctx := context.Background()

			card, err := svc.CreateCard(ctx, "test-project", CreateCardInput{Title: "recalc unpriced", Type: "task", Priority: "medium"})
			require.NoError(t, err)

			seedBreakdown(t, svc, card.ID, tt.cardModel, tt.seed...)

			before, err := svc.GetCard(ctx, "test-project", card.ID)
			require.NoError(t, err)

			res, err := svc.RecalculateCosts(ctx, "test-project", defaultModel)
			require.NoError(t, err)

			after, err := svc.GetCard(ctx, "test-project", card.ID)
			require.NoError(t, err)

			assertBuckets(t, tt.want, after.UsageBreakdown)

			var wantTotal float64
			for _, b := range tt.want {
				wantTotal += b.CostUSD
			}

			assert.InDelta(t, wantTotal, after.TokenUsage.EstimatedCostUSD, 1e-12, "the card total is the bucket sum")
			assert.Equal(t, tt.wantModel, after.TokenUsage.Model)
			assert.Equal(t, before.TokenUsage.PromptTokens, after.TokenUsage.PromptTokens, "card token totals are unchanged")
			assert.Equal(t, before.TokenUsage.CompletionTokens, after.TokenUsage.CompletionTokens)
			assert.Equal(t, before.TokenUsage.CacheReadTokens, after.TokenUsage.CacheReadTokens)
			assert.Equal(t, before.TokenUsage.CacheCreationTokens, after.TokenUsage.CacheCreationTokens)

			if tt.updated {
				assert.Equal(t, 1, res.CardsUpdated)
				assert.InDelta(t, wantTotal, res.TotalCostRecalculated, 1e-12)
			} else {
				assert.Zero(t, res.CardsUpdated)
				assert.Equal(t, before.Updated, after.Updated, "an unchanged card is not written")
			}
		})
	}
}

// TestRecalculateCosts_PricesUsageReportedBeforeItsPrice reports usage for
// models without a price, then publishes the price and recalculates: the
// usage moves into metered buckets and the card totals follow.
func TestRecalculateCosts_PricesUsageReportedBeforeItsPrice(t *testing.T) {
	svc, _, cleanup := setupTest(t)
	defer cleanup()

	const (
		lateModel    = "vendor/late-price"
		defaultModel = "vendor/default"
	)

	lateRate := ModelRate{Prompt: 2e-6, Completion: 8e-6}
	defaultRate := ModelRate{Prompt: 1e-6, Completion: 4e-6}

	var published atomic.Bool

	svc.SetCatalogRateLookup(func(model string) (ModelRate, bool) {
		if !published.Load() {
			return ModelRate{}, false
		}

		switch model {
		case lateModel:
			return lateRate, true
		case defaultModel:
			return defaultRate, true
		}

		return ModelRate{}, false
	})

	ctx := context.Background()

	named, err := svc.CreateCard(ctx, "test-project", CreateCardInput{Title: "named model", Type: "task", Priority: "medium"})
	require.NoError(t, err)

	modelless, err := svc.CreateCard(ctx, "test-project", CreateCardInput{Title: "no model", Type: "task", Priority: "medium"})
	require.NoError(t, err)

	got, err := svc.ReportUsage(ctx, "test-project", named.ID, ReportUsageInput{
		AgentID: "agent-1", Model: lateModel, Phase: "execute", PromptTokens: 5000, CompletionTokens: 1000,
	})
	require.NoError(t, err)
	require.Len(t, got.UsageBreakdown, 1)
	assert.Equal(t, board.CostBasisUnpriced, got.UsageBreakdown[0].CostBasis)
	assert.Zero(t, got.TokenUsage.EstimatedCostUSD)

	got, err = svc.ReportUsage(ctx, "test-project", modelless.ID, ReportUsageInput{
		AgentID: "agent-1", Phase: "execute", PromptTokens: 3000, CompletionTokens: 600,
	})
	require.NoError(t, err)
	require.Len(t, got.UsageBreakdown, 1)
	assert.Equal(t, board.CostBasisUnpriced, got.UsageBreakdown[0].CostBasis)

	published.Store(true)

	res, err := svc.RecalculateCosts(ctx, "test-project", defaultModel)
	require.NoError(t, err)

	wantNamed := PriceTokens(lateRate, 5000, 0, 0, 1000)
	wantModelless := PriceTokens(defaultRate, 3000, 0, 0, 600)

	assert.Equal(t, 2, res.CardsUpdated)
	assert.InDelta(t, wantNamed+wantModelless, res.TotalCostRecalculated, 1e-12)

	afterNamed, err := svc.GetCard(ctx, "test-project", named.ID)
	require.NoError(t, err)
	assertBuckets(t, []board.UsageBucket{{
		Agent: "agent-1", Model: lateModel, Role: "execute", PromptTokens: 5000, CompletionTokens: 1000,
		CostUSD: wantNamed, CostSource: board.CostSourceEstimated,
	}}, afterNamed.UsageBreakdown)
	assert.InDelta(t, wantNamed, afterNamed.TokenUsage.EstimatedCostUSD, 1e-12)

	afterModelless, err := svc.GetCard(ctx, "test-project", modelless.ID)
	require.NoError(t, err)
	assertBuckets(t, []board.UsageBucket{{
		Agent: "agent-1", Role: "execute", PromptTokens: 3000, CompletionTokens: 600,
		CostUSD: wantModelless, CostSource: board.CostSourceEstimated,
	}}, afterModelless.UsageBreakdown)
	assert.InDelta(t, wantModelless, afterModelless.TokenUsage.EstimatedCostUSD, 1e-12)

	res, err = svc.RecalculateCosts(ctx, "test-project", defaultModel)
	require.NoError(t, err)
	assert.Zero(t, res.CardsUpdated, "a second pass changes nothing")

	// Priced usage reported afterwards joins the moved bucket.
	got, err = svc.ReportUsage(ctx, "test-project", named.ID, ReportUsageInput{
		AgentID: "agent-1", Model: lateModel, Phase: "execute", PromptTokens: 1000,
	})
	require.NoError(t, err)
	require.Len(t, got.UsageBreakdown, 1)
	assert.Equal(t, int64(6000), got.UsageBreakdown[0].PromptTokens)
	assert.InDelta(t, wantNamed+PriceTokens(lateRate, 1000, 0, 0, 0), got.TokenUsage.EstimatedCostUSD, 1e-12)
}
