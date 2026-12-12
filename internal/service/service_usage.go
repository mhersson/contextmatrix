package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	protocol "github.com/mhersson/contextmatrix-protocol"

	"github.com/mhersson/contextmatrix/internal/board"
	"github.com/mhersson/contextmatrix/internal/ctxlog"
	"github.com/mhersson/contextmatrix/internal/events"
	"github.com/mhersson/contextmatrix/internal/lock"
	"github.com/mhersson/contextmatrix/internal/metrics"
	"github.com/mhersson/contextmatrix/internal/storage"
)

// ModelRate defines per-token cost rates for a model. CacheRead and CacheWrite
// are optional per-token cache rates; zero means "derive from Prompt with the
// Anthropic-convention multipliers below" so existing configs keep pricing
// identically.
type ModelRate struct {
	Prompt     float64
	Completion float64
	CacheRead  float64
	CacheWrite float64
}

const (
	cacheReadMultiplier     = 0.10
	cacheCreationMultiplier = 1.25
)

// Resolved returns the rate with CM's cache defaults applied where CacheRead
// or CacheWrite is unset. Every cost path prices through this, so a consumer
// that multiplies tokens by a resolved rate (the architect) agrees with
// PriceTokens to the cent.
func (r ModelRate) Resolved() ModelRate {
	if r.CacheRead == 0 {
		r.CacheRead = r.Prompt * cacheReadMultiplier
	}

	if r.CacheWrite == 0 {
		r.CacheWrite = r.Prompt * cacheCreationMultiplier
	}

	return r
}

// PriceTokens computes the estimated cost in USD for a single usage delta
// using the resolved rate.
func PriceTokens(rate ModelRate, prompt, cacheRead, cacheCreation, completion int64) float64 {
	r := rate.Resolved()

	return float64(prompt)*r.Prompt +
		float64(cacheRead)*r.CacheRead +
		float64(cacheCreation)*r.CacheWrite +
		float64(completion)*r.Completion
}

// SetCatalogRateLookup installs a catalog-backed rate fallback used when a
// model is not in the static token_costs override map.
func (s *CardService) SetCatalogRateLookup(fn func(model string) (ModelRate, bool)) {
	s.catalogRate = fn
}

// SetModelValidator wires catalog-backed model-pin validation. fn reports
// whether a slug is in the served model set and must fail open (return true)
// when the catalog is unavailable. Nil disables pin validation.
func (s *CardService) SetModelValidator(fn func(ctx context.Context, slug string) bool) {
	s.modelValidator = fn
}

// rateFor resolves a model's per-token rate: the static token_costs override
// wins first (e.g. cache-aware rates), else the catalog fallback, else false.
// Used by every cost path so ReportUsage, RecalculateCosts, and the PriceTokens
// method all price identically.
func (s *CardService) rateFor(model string) (ModelRate, bool) {
	if rate, ok := s.tokenCosts[model]; ok {
		return rate, true
	}

	if s.catalogRate != nil {
		return s.catalogRate(model)
	}

	return ModelRate{}, false
}

// PriceTokens looks up the model via rateFor (static token_costs first, then
// catalog fallback) and delegates to the package-level PriceTokens helper.
// Returns (cost, true) when the model is known and (0, false) when it is not.
// Chat and other callers use this via the chat.Pricer interface.
func (s *CardService) PriceTokens(model string, prompt, cacheRead, cacheCreation, completion int64) (float64, bool) {
	rate, ok := s.rateFor(model)
	if !ok {
		return 0, false
	}

	return PriceTokens(rate, prompt, cacheRead, cacheCreation, completion), true
}

// ResolvedRate resolves a model's per-token rate the way every cost path
// does (static token_costs first, then the catalog) and applies the cache
// defaults. Returns (ModelRate{}, false) for an unknown model.
func (s *CardService) ResolvedRate(model string) (ModelRate, bool) {
	rate, ok := s.rateFor(model)
	if !ok {
		return ModelRate{}, false
	}

	return rate.Resolved(), true
}

// ReportUsageInput contains the fields for reporting token usage on a card.
type ReportUsageInput struct {
	AgentID string
	// OnBehalfOf overrides the bucket identity (e.g. a sub-agent invoked
	// through the skills route) while authorization stays keyed on AgentID -
	// the claim check never sees OnBehalfOf. Empty means the bucket is keyed
	// on AgentID, matching pre-existing behavior.
	OnBehalfOf          string
	Model               string
	PromptTokens        int64
	CompletionTokens    int64
	CacheReadTokens     int64
	CacheCreationTokens int64
	// ActualCostUSD is the provider-reported cost for this delta, or Claude
	// Code's API-equivalent figure on a subscription report. When set it
	// bypasses the rate-table estimate for this call. The bucket records
	// cost_source "actual"; EstimatedCostUSD is incremented by this value
	// rather than the rate-table result.
	ActualCostUSD *float64
	// Source is who produced the token counts: "" or "self" (agent-estimated,
	// the default) or "collector" (measured from real usage frames). Sets
	// UsageBucket.CountsSource, which is sticky once "collector" - mirrors the
	// sticky "actual" cost_source flag.
	Source string
	// Phase and Step attribute the spend: Phase (falling back to the card's
	// current phase when empty) names the bucket role, Step is recorded on
	// the bucket's step list, and both label the Prometheus series.
	// DurationMS is the wall time of the harness step, metrics-only; values
	// <= 0 are ignored.
	Phase      string
	Step       string
	DurationMS int64
	// CostBasis is "" (metered) or protocol.CostBasisSubscription. A
	// subscription report is never priced from a rate table: it carries
	// Claude Code's figure or counts at $0, and lands in its own bucket.
	CostBasis string
}

// ProjectUsage contains aggregated token usage across all cards in a project.
type ProjectUsage struct {
	PromptTokens        int64   `json:"prompt_tokens"`
	CompletionTokens    int64   `json:"completion_tokens"`
	CacheReadTokens     int64   `json:"cache_read_tokens"`
	CacheCreationTokens int64   `json:"cache_creation_tokens"`
	EstimatedCostUSD    float64 `json:"estimated_cost_usd"`
	// SubscriptionCostUSD is the part of EstimatedCostUSD that is an
	// API-equivalent estimate of flat-rate subscription usage.
	SubscriptionCostUSD float64 `json:"subscription_cost_usd,omitempty"`
	CardCount           int     `json:"card_count"`
}

// RecalculateCostsResult summarises the outcome of a cost recalculation pass.
//
// TotalCostRecalculated accumulates each updated card's full new cost: for
// breakdown cards that is the complete bucket sum (including actual
// buckets), not the re-pricing delta - consistent with the legacy whole-card
// semantics. Cards that were not written contribute nothing.
type RecalculateCostsResult struct {
	CardsUpdated          int     `json:"cards_updated"`
	TotalCostRecalculated float64 `json:"total_cost_recalculated"`
}

// ReportUsage increments token usage counters on a card and recalculates cost.
//
// Zero-token calls are intentionally written and emit an event, but open no
// usage bucket. This makes a heartbeat+report_usage pair at idle a useful
// health signal even when no new tokens are consumed - removing this write
// would silently drop that observability.
//
// Multiple calls with different model names cause the stored TokenUsage.Model
// to be overwritten with the most recently reported model. Cost arithmetic is
// unaffected: each delta is priced using the model passed in that call. The
// overwrite ensures that RecalculateCosts - which uses TokenUsage.Model as a
// fallback - always applies the most recent model, which is the correct default
// for the typical single-primary-model-per-card agent pattern.
func (s *CardService) ReportUsage(ctx context.Context, project, id string, input ReportUsageInput) (*board.Card, error) {
	id = strings.ToUpper(id)

	subscription := input.CostBasis == protocol.CostBasisSubscription

	// Resolve the model rate BEFORE taking writeMu: the catalog fallback can
	// block on network I/O (stale-cache refresh), and holding the global card
	// write lock across that stalls every claim/heartbeat/transition. Nothing
	// the lookup reads is guarded by writeMu - tokenCosts is immutable after
	// construction and catalogRate is wired once at startup.
	var (
		rate   ModelRate
		rateOK bool
	)

	if !subscription && input.ActualCostUSD == nil && input.Model != "" {
		rate, rateOK = s.rateFor(input.Model)
	}

	s.writeMu.Lock()

	unlocked := false

	defer func() {
		if !unlocked {
			s.writeMu.Unlock()
		}
	}()

	card, err := s.store.GetCard(ctx, project, id)
	if err != nil {
		return nil, fmt.Errorf("get card: %w", err)
	}

	// Verify agent ownership.
	if card.AssignedAgent != "" && !s.OwnsClaim(card, input.AgentID) {
		return nil, fmt.Errorf("agent authorization: %w", lock.ErrAgentMismatch)
	}

	// Snapshot for rollback on commit failure.
	snapshot, err := s.store.GetCard(ctx, project, id)
	if err != nil {
		return nil, fmt.Errorf("get card snapshot: %w", err)
	}

	if card.TokenUsage == nil {
		card.TokenUsage = &board.TokenUsage{}
	}

	// Migration bucket: when a legacy card (cumulative spend or tokens, no
	// buckets) starts bucketing, seed a bucket carrying the pre-existing
	// cumulative so the bucket sum stays equal to the cumulative cost. Without
	// this the dashboard - which switches to the breakdown path on
	// len(UsageBreakdown) > 0 - would attribute only the new delta and silently
	// drop the legacy spend. Tokens-but-zero-cost cards (the old fill-missing
	// population) are seeded too so token rollups stay complete and
	// RecalculateCosts can later price the migrated bucket from the rate table.
	// Seeded before the model-store and increments below so it reflects the
	// legacy model and pre-existing totals only. Agent is the card's
	// AssignedAgent (may be empty, mapping to the dashboard's "unassigned"
	// rollup, matching the legacy attribution path).
	hasLegacyUsage := card.TokenUsage.EstimatedCostUSD > 0 ||
		card.TokenUsage.PromptTokens > 0 ||
		card.TokenUsage.CompletionTokens > 0 ||
		card.TokenUsage.CacheReadTokens > 0 ||
		card.TokenUsage.CacheCreationTokens > 0

	if len(card.UsageBreakdown) == 0 && hasLegacyUsage {
		card.UsageBreakdown = append(card.UsageBreakdown, board.UsageBucket{
			Agent:               card.AssignedAgent,
			Model:               card.TokenUsage.Model,
			PromptTokens:        card.TokenUsage.PromptTokens,
			CompletionTokens:    card.TokenUsage.CompletionTokens,
			CacheReadTokens:     card.TokenUsage.CacheReadTokens,
			CacheCreationTokens: card.TokenUsage.CacheCreationTokens,
			CostUSD:             card.TokenUsage.EstimatedCostUSD,
			CostSource:          board.CostSourceEstimated,
		})
	}

	// Store the model name when provided
	if input.Model != "" {
		card.TokenUsage.Model = input.Model
	}

	card.TokenUsage.PromptTokens += input.PromptTokens
	card.TokenUsage.CompletionTokens += input.CompletionTokens
	card.TokenUsage.CacheReadTokens += input.CacheReadTokens
	card.TokenUsage.CacheCreationTokens += input.CacheCreationTokens

	// A reported cost (a gateway's, or Claude Code's figure on a subscription
	// report) wins; else metered usage is priced from a published rate; else it
	// is recorded under the unpriced basis at $0.
	var deltaCost float64

	costSource := board.CostSourceEstimated
	basis := input.CostBasis

	switch {
	case input.ActualCostUSD != nil:
		deltaCost = *input.ActualCostUSD
		costSource = board.CostSourceActual
	case subscription:
		costSource = board.CostSourceNone
	case rateOK:
		deltaCost = PriceTokens(rate, input.PromptTokens, input.CacheReadTokens, input.CacheCreationTokens, input.CompletionTokens)
	default:
		basis = board.CostBasisUnpriced
		costSource = board.CostSourceNone

		if input.Model != "" && reportHasTokens(input) {
			ctxlog.Logger(ctx).Warn("no gateway cost and no published price, cost not calculated",
				"model", input.Model,
				"card_id", id,
			)
			metrics.ReportUsageUnknownModelTotal.WithLabelValues(input.Model).Inc()
		}
	}

	card.TokenUsage.EstimatedCostUSD += deltaCost

	upsertUsageBucket(card, input, basis, deltaCost, costSource)

	card.Updated = s.clk.Now()

	// See applyCardMutation: an owner-attributed usage report is proof of
	// liveness and refreshes the claim heartbeat on the same write. The
	// ownership check above already passed, so card.AssignedAgent != ""
	// here means it equals input.AgentID.
	if card.AssignedAgent != "" {
		now := card.Updated
		card.LastHeartbeat = &now
	}

	if err := s.store.UpdateCard(ctx, project, card); err != nil {
		return nil, fmt.Errorf("update card: %w", err)
	}

	// Enqueue the commit under writeMu, then release writeMu before awaiting
	// so a slow commit does not stall other concurrent writers. Per-project
	// worker ordering still guarantees in-enqueue-order landing.
	commitDone, notify := s.enqueueCardCommit(ctx, project, id, input.AgentID, "usage reported")

	s.writeMu.Unlock()

	unlocked = true

	if err := s.awaitCommit(s.repoOf(project), commitDone, notify); err != nil {
		s.writeMu.Lock()
		rollbackErr := s.rollbackCardOnCommitFailure(ctx, project, snapshot, err)
		s.writeMu.Unlock()

		return nil, rollbackErr
	}

	// If the card has no active agent, flush immediately - there is no
	// subsequent ReleaseCard call to flush deferred paths (e.g. report_usage
	// called after complete_task). Re-acquire writeMu because
	// flushDeferredCommit mutates deferredPaths.
	if card.AssignedAgent == "" {
		s.writeMu.Lock()
		flushErr := s.flushDeferredCommit(ctx, id, input.AgentID)
		s.writeMu.Unlock()

		if flushErr != nil {
			ctxlog.Logger(ctx).Error("flush deferred commit on post-release usage report", "card_id", id, "error", flushErr)
		}
	}

	s.emitUsageMetrics(ctx, project, card, input, deltaCost, costSource)

	s.bus.Publish(events.Event{
		Type:      events.CardUsageReported,
		Project:   project,
		CardID:    id,
		Agent:     input.AgentID,
		Timestamp: card.Updated,
		Data: map[string]any{
			"prompt_tokens":         input.PromptTokens,
			"completion_tokens":     input.CompletionTokens,
			"cache_read_tokens":     input.CacheReadTokens,
			"cache_creation_tokens": input.CacheCreationTokens,
			"model":                 input.Model,
		},
	})

	s.enrichDependenciesMet(ctx, card)

	return card, nil
}

// AggregateUsage returns total token usage across all cards in a project.
func (s *CardService) AggregateUsage(ctx context.Context, project string) (*ProjectUsage, error) {
	cards, err := s.store.ListCards(ctx, project, storage.CardFilter{})
	if err != nil {
		return nil, fmt.Errorf("list cards: %w", err)
	}

	usage := &ProjectUsage{}

	for _, card := range cards {
		if card.TokenUsage != nil {
			usage.PromptTokens += card.TokenUsage.PromptTokens
			usage.CompletionTokens += card.TokenUsage.CompletionTokens
			usage.CacheReadTokens += card.TokenUsage.CacheReadTokens
			usage.CacheCreationTokens += card.TokenUsage.CacheCreationTokens
			usage.EstimatedCostUSD += card.TokenUsage.EstimatedCostUSD
			usage.SubscriptionCostUSD += subscriptionCost(card)
			usage.CardCount++
		}
	}

	return usage, nil
}

// RecalculateCosts recomputes estimated costs for cards.
//
// Cards with UsageBreakdown, each bucket priced through the model fallback
// chain bucket model → card's stored model → defaultModel:
//   - Subscription buckets are left as stored, whatever their cost_source.
//   - An unpriced bucket whose model now has a price is priced and moves into
//     the metered bucket of the same agent, model and role, which keeps its
//     sticky cost_source; with no such bucket it becomes one, cost_source
//     "estimated". It stays while its model has no price; one with no tokens
//     is dropped.
//   - Every metered "estimated" bucket is re-priced from its tokens (stale
//     prices are corrected); one whose model has no rate is left unchanged.
//     Actual costs are never re-priced.
//
// The moves run first, so a moved bucket is priced once. EstimatedCostUSD is
// set to the bucket sum, and the card is written only when a bucket changed.
//
// Legacy cards (no breakdown): fill-missing-only, verbatim pre-breakdown
// behavior - only cards with non-zero tokens and a zero EstimatedCostUSD are
// updated; cards that already have a cost are not modified.
func (s *CardService) RecalculateCosts(ctx context.Context, project, defaultModel string) (*RecalculateCostsResult, error) {
	// Pre-resolve every rate this pass could need BEFORE taking writeMu: the
	// catalog fallback can block on network I/O and must never run under the
	// global card write lock. The lock-free ListCards pass walks the same
	// model fallback chains as the locked pass below; resolveRate memoizes,
	// so a model that only appears mid-pass (concurrent ReportUsage between
	// the two listings) costs at most one bounded lookup under the lock -
	// bounded by the catalog Builder's failure backoff. Memoization also
	// means each model is priced from a single rate snapshot for the whole
	// pass.
	type rateResult struct {
		rate ModelRate
		ok   bool
	}

	resolved := make(map[string]rateResult)

	resolveRate := func(model string) (ModelRate, bool) {
		r, seen := resolved[model]
		if !seen {
			r.rate, r.ok = s.rateFor(model)
			resolved[model] = r
		}

		return r.rate, r.ok
	}

	prewarm, err := s.store.ListCards(ctx, project, storage.CardFilter{})
	if err != nil {
		return nil, fmt.Errorf("list cards: %w", err)
	}

	for _, card := range prewarm {
		if card.TokenUsage == nil {
			continue
		}

		if len(card.UsageBreakdown) > 0 {
			for _, b := range card.UsageBreakdown {
				if repriceable(b) || b.CostBasis == board.CostBasisUnpriced {
					resolveRate(usageModel(b.Model, card.TokenUsage.Model, defaultModel))
				}
			}

			continue
		}

		resolveRate(usageModel("", card.TokenUsage.Model, defaultModel))
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	cards, err := s.store.ListCards(ctx, project, storage.CardFilter{})
	if err != nil {
		return nil, fmt.Errorf("list cards: %w", err)
	}

	result := &RecalculateCostsResult{}

	var (
		updatedPaths []string
		// snapshots preserves the pre-mutation state of every card we
		// wrote so a failed batch commit can restore cache + disk.
		snapshots []*board.Card
	)

	for _, card := range cards {
		if card.TokenUsage == nil {
			continue
		}

		var cost float64

		if len(card.UsageBreakdown) > 0 {
			moved := moveUnpricedBuckets(card, defaultModel, resolveRate)
			repriced := repriceEstimatedBuckets(ctx, card, defaultModel, resolveRate)

			if !moved && !repriced {
				continue
			}

			for _, b := range card.UsageBreakdown {
				cost += b.CostUSD
			}

			card.TokenUsage.EstimatedCostUSD = cost
		} else {
			// Legacy path: only process cards with tokens but no cost yet.
			if card.TokenUsage.PromptTokens == 0 &&
				card.TokenUsage.CompletionTokens == 0 &&
				card.TokenUsage.CacheReadTokens == 0 &&
				card.TokenUsage.CacheCreationTokens == 0 {
				continue
			}

			if card.TokenUsage.EstimatedCostUSD != 0 {
				continue // already has a cost - don't double-count
			}

			model := usageModel("", card.TokenUsage.Model, defaultModel)

			rate, ok := resolveRate(model)
			if !ok {
				ctxlog.Logger(ctx).Warn("recalculate_costs: model not in cost map, skipping card",
					"model", model,
					"card_id", card.ID,
				)

				continue
			}

			cost = PriceTokens(rate, card.TokenUsage.PromptTokens, card.TokenUsage.CacheReadTokens, card.TokenUsage.CacheCreationTokens, card.TokenUsage.CompletionTokens)
			card.TokenUsage.EstimatedCostUSD = cost
		}

		// Persist the effective model name so future recalculations are idempotent.
		if card.TokenUsage.Model == "" && defaultModel != "" {
			card.TokenUsage.Model = defaultModel
		}

		// Snapshot before mutating. store.GetCard returns a deep copy
		// independent of the one we are about to write back.
		snapshot, err := s.store.GetCard(ctx, project, card.ID)
		if err != nil {
			return nil, fmt.Errorf("get card snapshot %s: %w", card.ID, err)
		}

		card.Updated = s.clk.Now()

		if err := s.store.UpdateCard(ctx, project, card); err != nil {
			return nil, fmt.Errorf("update card %s: %w", card.ID, err)
		}

		snapshots = append(snapshots, snapshot)
		updatedPaths = append(updatedPaths, s.cardPath(project, card.ID))
		result.CardsUpdated++
		result.TotalCostRecalculated += cost
	}

	// Batch-commit all recalculated cards in a single git commit.
	r := s.repoOf(project)
	if r.GitAutoCommit && len(updatedPaths) > 0 {
		msg := fmt.Sprintf("[contextmatrix] %s: recalculated costs for %d cards", project, result.CardsUpdated)
		if err := r.Git.CommitFiles(ctx, updatedPaths, msg); err != nil {
			// Batch commit failed: roll each mutated card back to its
			// pre-mutation snapshot so cache + disk stay consistent
			// with git. A partial-rollback failure leaves the cache
			// inconsistent and is reported alongside the commit error.
			var rollbackErrs []error

			for _, snap := range snapshots {
				if rbErr := s.store.UpdateCard(ctx, project, snap); rbErr != nil {
					ctxlog.Logger(ctx).Error("recalculate_costs rollback failed",
						"project", project,
						"card_id", snap.ID,
						"committed", false,
						"rollback_failed", true,
						"commit_error", err,
						"rollback_error", rbErr,
					)
					rollbackErrs = append(rollbackErrs, fmt.Errorf("rollback %s: %w", snap.ID, rbErr))
				}
			}

			if len(rollbackErrs) > 0 {
				return nil, errors.Join(
					append([]error{fmt.Errorf("git commit recalculated costs (rollback failed, state inconsistent): %w", err)}, rollbackErrs...)...,
				)
			}

			return nil, fmt.Errorf("git commit recalculated costs: %w", err)
		}

		r.notifyCommit()
	}

	return result, nil
}

// repriceable reports whether recalculation re-prices the bucket: metered
// estimates only, never a subscription or actual cost.
func repriceable(b board.UsageBucket) bool {
	return b.CostBasis == "" && b.CostSource == board.CostSourceEstimated
}

// moveUnpricedBuckets prices every unpriced bucket whose model now has a rate
// and drops the ones with no tokens. A priced bucket merges into the metered
// bucket of the same agent, model and role, as report_usage would have
// booked it, or becomes that bucket when there is none. Reports whether the
// breakdown changed.
func moveUnpricedBuckets(card *board.Card, defaultModel string, resolveRate func(string) (ModelRate, bool)) bool {
	buckets := card.UsageBreakdown
	drop := make([]bool, len(buckets))
	changed := false

	for i := range buckets {
		u := &buckets[i]
		if u.CostBasis != board.CostBasisUnpriced {
			continue
		}

		// Merges of a shared boards repo can leave an emptied bucket behind.
		if u.PromptTokens == 0 && u.CompletionTokens == 0 && u.CacheReadTokens == 0 && u.CacheCreationTokens == 0 {
			drop[i], changed = true, true

			continue
		}

		rate, ok := resolveRate(usageModel(u.Model, card.TokenUsage.Model, defaultModel))
		if !ok {
			continue
		}

		changed = true
		cost := PriceTokens(rate, u.PromptTokens, u.CacheReadTokens, u.CacheCreationTokens, u.CompletionTokens)

		j := slices.IndexFunc(buckets, func(b board.UsageBucket) bool {
			return b.CostBasis == "" && b.Agent == u.Agent && b.Model == u.Model && b.Role == u.Role
		})
		if j < 0 {
			u.CostBasis = ""
			u.CostSource = board.CostSourceEstimated
			u.CostUSD = cost

			continue
		}

		target := &buckets[j]
		target.PromptTokens += u.PromptTokens
		target.CompletionTokens += u.CompletionTokens
		target.CacheReadTokens += u.CacheReadTokens
		target.CacheCreationTokens += u.CacheCreationTokens
		target.CostUSD += cost

		for _, step := range u.Steps {
			target.Steps = addStep(target.Steps, step)
		}

		if u.CountsSource == "collector" {
			target.CountsSource = "collector"
		}

		drop[i] = true
	}

	if !changed {
		return false
	}

	kept := make([]board.UsageBucket, 0, len(buckets))

	for i, b := range buckets {
		if !drop[i] {
			kept = append(kept, b)
		}
	}

	card.UsageBreakdown = kept

	return true
}

// repriceEstimatedBuckets re-prices every metered estimated bucket from its
// tokens. A bucket whose model has no rate keeps its stored cost. Reports
// whether any price changed.
func repriceEstimatedBuckets(ctx context.Context, card *board.Card, defaultModel string, resolveRate func(string) (ModelRate, bool)) bool {
	changed := false

	for i := range card.UsageBreakdown {
		b := &card.UsageBreakdown[i]
		if !repriceable(*b) {
			continue
		}

		model := usageModel(b.Model, card.TokenUsage.Model, defaultModel)

		rate, ok := resolveRate(model)
		if !ok {
			ctxlog.Logger(ctx).Warn("recalculate_costs: model not in cost map, skipping bucket",
				"model", model,
				"card_id", card.ID,
			)

			continue
		}

		repriced := PriceTokens(rate, b.PromptTokens, b.CacheReadTokens, b.CacheCreationTokens, b.CompletionTokens)
		if repriced != b.CostUSD {
			b.CostUSD = repriced
			changed = true
		}
	}

	return changed
}

// usageModel resolves the cost-recalculation model fallback chain:
// bucket model → card's stored model → defaultModel.
func usageModel(bucketModel, cardModel, defaultModel string) string {
	if bucketModel != "" {
		return bucketModel
	}

	if cardModel != "" {
		return cardModel
	}

	return defaultModel
}

// upsertUsageBucket merges one report into the card's (agent, model, role,
// cost_basis) bucket, so subscription and unpriced usage never merge into a
// priced metered one. basis is the report's effective basis.
// The role comes from the report's phase, else the card's phase.
// The bucket identity is in.OnBehalfOf when non-empty, else in.AgentID -
// authorization was already checked against AgentID by the caller, so this
// only affects attribution, never the ownership gate. A bucket that has ever
// received an actual-cost report stays "actual", and one that has ever
// received a collector-sourced report stays "collector" - mixed-source sums
// are still real spend/counts, and the flags' job is to protect the bucket
// from rate-table recalculation and from being mistaken for an estimate.
// A report with no tokens and no positive cost opens no bucket.
func upsertUsageBucket(card *board.Card, in ReportUsageInput, basis string, cost float64, source string) {
	bucketAgent := in.AgentID
	if in.OnBehalfOf != "" {
		bucketAgent = in.OnBehalfOf
	}

	countsSource := ""
	if in.Source == "collector" {
		countsSource = "collector"
	}

	phase := in.Phase
	if phase == "" {
		phase = card.Phase
	}

	role := usageRoles[phase]
	step := bucketStep(in.Step)

	for i := range card.UsageBreakdown {
		b := &card.UsageBreakdown[i]
		if b.Agent == bucketAgent && b.Model == in.Model && b.Role == role && b.CostBasis == basis {
			b.PromptTokens += in.PromptTokens
			b.CompletionTokens += in.CompletionTokens
			b.CacheReadTokens += in.CacheReadTokens
			b.CacheCreationTokens += in.CacheCreationTokens
			b.CostUSD += cost
			b.Steps = addStep(b.Steps, step)

			if source == board.CostSourceActual {
				b.CostSource = board.CostSourceActual
			}

			if countsSource == "collector" {
				b.CountsSource = "collector"
			}

			return
		}
	}

	if !reportHasTokens(in) && cost <= 0 {
		return
	}

	card.UsageBreakdown = append(card.UsageBreakdown, board.UsageBucket{
		Agent:               bucketAgent,
		Model:               in.Model,
		Role:                role,
		Steps:               addStep(nil, step),
		PromptTokens:        in.PromptTokens,
		CompletionTokens:    in.CompletionTokens,
		CacheReadTokens:     in.CacheReadTokens,
		CacheCreationTokens: in.CacheCreationTokens,
		CostUSD:             cost,
		CostSource:          source,
		CountsSource:        countsSource,
		CostBasis:           basis,
	})
}

func reportHasTokens(in ReportUsageInput) bool {
	return in.PromptTokens > 0 || in.CompletionTokens > 0 || in.CacheReadTokens > 0 || in.CacheCreationTokens > 0
}

// usageRoles maps a phase to the bucket role it is billed under. pr_gates
// and integrate collapse into "gates"; any other phase leaves the role empty.
var usageRoles = map[string]string{
	"plan": "plan", "execute": "execute", "judge": "judge", "document": "document",
	"review": "review", "pr_gates": "gates", "integrate": "gates",
}

// bucketStep returns the step word to record on a bucket: empty for the
// primary phase call and for anything outside the known step vocabulary.
func bucketStep(step string) string {
	s := metrics.NormalizeStep(step)
	if s == "main" || s == "other" {
		return ""
	}

	return s
}

func addStep(steps []string, step string) []string {
	if step == "" || slices.Contains(steps, step) {
		return steps
	}

	steps = append(steps, step)
	slices.Sort(steps)

	return steps
}

// emitUsageMetrics records the Prometheus side of a usage report. Called
// after the commit landed so failed reports emit nothing. Model-less reports
// (heartbeat health pattern) are skipped entirely - there is no spend or
// model call to attribute. Metered usage with no cost source adds no cost
// series; its tokens and calls still count.
func (s *CardService) emitUsageMetrics(ctx context.Context, project string, card *board.Card, input ReportUsageInput, deltaCost float64, costSource string) {
	if input.Model == "" {
		return
	}

	phase := input.Phase
	if phase == "" {
		phase = card.Phase
	}

	phase = metrics.NormalizePhase(phase)
	mode := s.runModeLabel(ctx, project, card)

	switch {
	case input.CostBasis == protocol.CostBasisSubscription:
		metrics.LLMSubscriptionCostUSDTotal.WithLabelValues(project, input.Model, phase, mode).Add(deltaCost)
	case costSource != board.CostSourceNone:
		metrics.LLMCostUSDTotal.WithLabelValues(project, input.Model, phase, mode, costSource).Add(deltaCost)
	}

	metrics.LLMCallsTotal.WithLabelValues(project, input.Model, phase, mode).Inc()

	kinds := []struct {
		kind   string
		tokens int64
	}{
		{"prompt", input.PromptTokens},
		{"completion", input.CompletionTokens},
		{"cache_read", input.CacheReadTokens},
		{"cache_creation", input.CacheCreationTokens},
	}
	for _, k := range kinds {
		if k.tokens > 0 {
			metrics.LLMTokensTotal.WithLabelValues(project, input.Model, phase, k.kind).Add(float64(k.tokens))
		}
	}

	if input.DurationMS > 0 {
		metrics.LLMStepDuration.WithLabelValues(input.Model, phase, metrics.NormalizeStep(input.Step)).
			Observe(float64(input.DurationMS) / 1000.0)
	}
}

// runModeLabel derives the bounded run_mode label from the card's frontmatter,
// falling back to the parent card for subtasks: execute-phase usage lands on
// subtask cards, which never carry the run-mode fields themselves.
func (s *CardService) runModeLabel(ctx context.Context, project string, card *board.Card) string {
	if mode, ok := runModeOf(card); ok {
		return mode
	}

	if card.Parent == "" {
		return "normal"
	}

	parent, err := s.store.GetCard(ctx, project, card.Parent)
	if err != nil {
		return "normal"
	}

	if mode, ok := runModeOf(parent); ok {
		return mode
	}

	return "normal"
}

func runModeOf(card *board.Card) (string, bool) {
	if card.MobParticipants >= 2 {
		return "mob", true
	}

	return "", false
}

// enrichSubtaskCost sets SubtaskCostUSD to the summed EstimatedCostUSD of the
// card's direct subtasks and SubtaskUsage to their buckets, in ID order.
// Assigns rather than accumulates so a value carried in from the store cache
// is overwritten. Best-effort: a list failure leaves the fields as-is rather
// than failing the read - the rollup is a decoration on an otherwise intact
// card.
func (s *CardService) enrichSubtaskCost(ctx context.Context, card *board.Card) {
	if card.Type == board.SubtaskType {
		return
	}

	subs, err := s.store.ListCards(ctx, card.Project, storage.CardFilter{Parent: card.ID})
	if err != nil {
		ctxlog.Logger(ctx).Warn("enrich subtask cost", "card_id", card.ID, "error", err)

		return
	}

	var sum float64

	card.SubtaskCostHasEstimates = false
	card.SubtaskCostHasUnpriced = false
	card.SubtaskUsage = nil

	for _, sub := range subs {
		if sub.TokenUsage != nil {
			sum += sub.TokenUsage.EstimatedCostUSD
		}

		card.SubtaskCostHasEstimates = card.SubtaskCostHasEstimates || costHasEstimates(sub)
		card.SubtaskCostHasUnpriced = card.SubtaskCostHasUnpriced || costHasUnpriced(sub)

		if buckets := subtaskBuckets(sub); len(buckets) > 0 {
			card.SubtaskUsage = append(card.SubtaskUsage, board.SubtaskUsage{CardID: sub.ID, Buckets: buckets})
		}
	}

	card.SubtaskCostUSD = sum
}

// subtaskBuckets returns a subtask's usage buckets. A subtask that predates
// bucketing carries only cumulative TokenUsage; that becomes one bucket
// marked "estimated", matching how costHasEstimates classifies it.
func subtaskBuckets(sub *board.Card) []board.UsageBucket {
	if len(sub.UsageBreakdown) > 0 {
		return sub.UsageBreakdown
	}

	if sub.TokenUsage == nil || sub.TokenUsage.EstimatedCostUSD == 0 {
		return nil
	}

	return []board.UsageBucket{{
		Model:               sub.TokenUsage.Model,
		PromptTokens:        sub.TokenUsage.PromptTokens,
		CompletionTokens:    sub.TokenUsage.CompletionTokens,
		CacheReadTokens:     sub.TokenUsage.CacheReadTokens,
		CacheCreationTokens: sub.TokenUsage.CacheCreationTokens,
		CostUSD:             sub.TokenUsage.EstimatedCostUSD,
		CostSource:          board.CostSourceEstimated,
	}}
}
