package service

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	protocol "github.com/mhersson/contextmatrix-protocol"
	"github.com/mhersson/contextmatrix/internal/board"
	"github.com/mhersson/contextmatrix/internal/ctxlog"
	"github.com/mhersson/contextmatrix/internal/metrics"
	"github.com/mhersson/contextmatrix/internal/storage"
)

// ChatCostSummarizer is the consumer-defined interface for retrieving server-wide
// chat session cost aggregates. Defined here (not in the chat package) to avoid a
// service → chat import edge; main adapts *chat.Manager to it.
type ChatCostSummarizer interface {
	GetChatCostSummary(ctx context.Context) (ChatCostSummary, error)
}

// ChatCostSummary is the server-wide chat cost over the last 30 days and the
// 30 days before. Its fields mirror chat.CostSummary so main converts one to
// the other.
type ChatCostSummary struct {
	Last30d             float64
	Prior30d            float64
	SubscriptionLast30d float64
	Series30d           []float64
	// HasUnpriced is true when a session in the last 30 days used a model with
	// no gateway cost and no price, which Last30d leaves out.
	HasUnpriced bool
}

// ActiveAgent describes an agent currently working on a card.
type ActiveAgent struct {
	AgentID       string    `json:"agent_id"`
	CardID        string    `json:"card_id"`
	CardTitle     string    `json:"card_title"`
	Since         time.Time `json:"since"`
	LastHeartbeat time.Time `json:"last_heartbeat"`
}

// ModelCost contains per-model cost aggregation. Cards whose TokenUsage has
// no Model set are bucketed under "unknown" so totals reconcile.
type ModelCost struct {
	Model            string  `json:"model"`
	PromptTokens     int64   `json:"prompt_tokens"`
	CompletionTokens int64   `json:"completion_tokens"`
	EstimatedCostUSD float64 `json:"estimated_cost_usd"`
	CardCount        int     `json:"card_count"`
	// HasEstimates is true when any card folded into this row carries a
	// rate-table-estimated cost. On the breakdown path this is bucket-level -
	// only rows whose own (agent, model) bucket is estimated are flagged, so
	// a card mixing actual and estimated buckets does not mark this row's
	// actual-cost buckets; on the legacy fallback path (no breakdown) it is
	// card-level via costHasEstimates.
	HasEstimates bool `json:"has_estimates,omitempty"`
	// HasUnpriced is true when any of this model's own buckets holds usage
	// with no price: its tokens count here, its cost is left out.
	HasUnpriced bool `json:"has_unpriced,omitempty"`
	// Subscription is true when EstimatedCostUSD includes any API-equivalent
	// estimate of flat-rate subscription usage; that part was not billed.
	Subscription bool `json:"subscription,omitempty"`
}

// CardCost contains per-card cost summary.
type CardCost struct {
	CardID           string  `json:"card_id"`
	CardTitle        string  `json:"card_title"`
	AssignedAgent    string  `json:"assigned_agent,omitempty"`
	PromptTokens     int64   `json:"prompt_tokens"`
	CompletionTokens int64   `json:"completion_tokens"`
	EstimatedCostUSD float64 `json:"estimated_cost_usd"`
	// HasEstimates is true when this card - or any subtask folded into it -
	// carries a rate-table-estimated cost. See costHasEstimates.
	HasEstimates bool `json:"has_estimates,omitempty"`
	// HasUnpriced is true when this card - or any subtask folded into it -
	// holds usage EstimatedCostUSD leaves out. See costHasUnpriced.
	HasUnpriced bool `json:"has_unpriced,omitempty"`
	// SubscriptionCostUSD is the part of EstimatedCostUSD that is an
	// API-equivalent estimate of flat-rate subscription usage.
	SubscriptionCostUSD float64 `json:"subscription_cost_usd,omitempty"`
}

// MetricSeries holds an 8-sample daily window (oldest first, today last) for
// each tile on the board's metrics ribbon. Shipped is bucketed by Updated
// across cards in the done state. The other three are reconstructed by
// walking each card's state_changed activity-log entries - accurate for cards
// that have state-change entries; for older cards without state-change entries
// the sparkline falls back to the card's
// current state. ActiveAgents counts cards where the reconstructed state
// is in_progress/review and the card currently has an assigned agent
// (claim history isn't tracked, so per-day agent presence is approximate).
// The *Parents variants (InFlightParents, StalledParents, ShippedParents)
// mirror the above but exclude subtasks (cards with a non-empty Parent field).
// ActiveAgents has no parents variant by design - an agent working a subtask
// is still real activity.
type MetricSeries struct {
	ActiveAgents    []int `json:"active_agents"`
	InFlight        []int `json:"in_flight"`
	Stalled         []int `json:"stalled"`
	Shipped         []int `json:"shipped"`
	InFlightParents []int `json:"in_flight_parents"`
	StalledParents  []int `json:"stalled_parents"`
	ShippedParents  []int `json:"shipped_parents"`
}

// MetricSeriesDays is the number of daily samples in each MetricSeries slice.
const MetricSeriesDays = 8

// DashboardData contains all data needed for the project dashboard view.
type DashboardData struct {
	StateCounts        map[string]int `json:"state_counts"`
	StateCountsParents map[string]int `json:"state_counts_parents"`
	ActiveAgents       []ActiveAgent  `json:"active_agents"`
	TotalCostUSD       float64        `json:"total_cost_usd"`
	// TotalSubscriptionCostUSD is the part of TotalCostUSD that is an
	// API-equivalent estimate of flat-rate subscription usage, not billed spend.
	TotalSubscriptionCostUSD float64 `json:"total_subscription_cost_usd,omitempty"`
	// TotalCostHasEstimates is true when any card contributing to
	// TotalCostUSD carries a rate-table-estimated cost. See costHasEstimates.
	TotalCostHasEstimates bool `json:"total_cost_has_estimates,omitempty"`
	// TotalCostHasUnpriced is true when any card counted in TotalCostUSD
	// holds usage the total leaves out. See costHasUnpriced.
	TotalCostHasUnpriced bool    `json:"total_cost_has_unpriced,omitempty"`
	TotalCostUSDLast30d  float64 `json:"total_cost_usd_last_30d"`
	// TotalCostHasEstimatesLast30d is true when any card contributing to
	// TotalCostUSDLast30d (the same last-30d window bucketCostSeries walks)
	// carries a rate-table-estimated cost. Scoped separately from
	// TotalCostHasEstimates so a legacy estimated card outside the 30d
	// window does not permanently mark a fully-measured 30d figure.
	TotalCostHasEstimatesLast30d bool `json:"total_cost_has_estimates_last_30d,omitempty"`
	// TotalCostHasUnpricedLast30d is TotalCostHasUnpriced over the cards
	// counted in TotalCostUSDLast30d.
	TotalCostHasUnpricedLast30d  bool         `json:"total_cost_has_unpriced_last_30d,omitempty"`
	TotalCostUSDPrior30d         float64      `json:"total_cost_usd_prior_30d"`
	CostSeries30d                []float64    `json:"cost_series_30d"`
	CardsCompletedToday          int          `json:"cards_completed_today"`
	CardsCompletedTodayParents   int          `json:"cards_completed_today_parents"`
	CardsCompletedLast7d         int          `json:"cards_completed_last_7d"`
	CardsCompletedLast7dParents  int          `json:"cards_completed_last_7d_parents"`
	CardsCompletedPrior7d        int          `json:"cards_completed_prior_7d"`
	CardsCompletedPrior7dParents int          `json:"cards_completed_prior_7d_parents"`
	MetricSeries                 MetricSeries `json:"metric_series"`
	// ModelCosts30d / CardCosts30d restrict the cost rollups to cards whose
	// Updated falls inside the last-30d window (the same boundary as
	// TotalCostUSDLast30d): a card's full cost attributes to its last-touch
	// day, so the slices sum to the 30d KPI figure.
	ModelCosts30d []ModelCost `json:"model_costs_30d"`
	CardCosts30d  []CardCost  `json:"card_costs_30d"`
	// ChatCostUSDLast30d, ChatCostUSDPrior30d, and ChatCostSeries30d are
	// server-wide aggregates (not per-project). They ride on the per-project
	// dashboard payload for fan-out convenience and are cached in chat.Manager
	// for 30 seconds to prevent N× amplification on concurrent project polls.
	ChatCostUSDLast30d  float64   `json:"chat_cost_usd_last_30d"`
	ChatCostUSDPrior30d float64   `json:"chat_cost_usd_prior_30d"`
	ChatCostSeries30d   []float64 `json:"chat_cost_series_30d,omitempty"`
	// ChatSubscriptionCostUSD is the part of ChatCostUSDLast30d that is
	// API-equivalent subscription cost.
	ChatSubscriptionCostUSD float64 `json:"chat_subscription_cost_usd,omitempty"`
	// ChatCostHasUnpricedLast30d is true when ChatCostUSDLast30d leaves out the usage
	// of a session with no gateway cost and no price.
	ChatCostHasUnpricedLast30d bool `json:"chat_cost_has_unpriced_last_30d,omitempty"`
}

// GetDashboard computes aggregated dashboard data for a project.
func (s *CardService) GetDashboard(ctx context.Context, project string) (*DashboardData, error) {
	cards, err := s.store.ListCards(ctx, project, storage.CardFilter{})
	if err != nil {
		return nil, fmt.Errorf("list cards: %w", err)
	}

	s.overlayLiveness(cards...)

	now := s.clk.Now()
	tz := now.Location()

	// State counts: too trivial to extract - just two lines per card.
	stateCounts := make(map[string]int)
	stateCountsParents := make(map[string]int)

	for _, card := range cards {
		stateCounts[card.State]++
		if card.Parent == "" {
			stateCountsParents[card.State]++
		}
	}

	byID := buildCardIndex(cards)
	_, cardCosts, totalCostUSD, totalSubscriptionCostUSD := aggregateCostsWithParentIndex(cards, byID)

	// 30d rollups: same window boundary as bucketCostSeries' last30d (local
	// midnight, 29 days back). The full card index keeps subtask folding
	// intact when a parent's own last touch falls outside the window.
	windowStart := costWindowStart(now, tz)

	var cards30d []*board.Card

	for _, card := range cards {
		if card.TokenUsage != nil && !card.Updated.Before(windowStart) {
			cards30d = append(cards30d, card)
		}
	}

	modelCosts30d, cardCosts30d, _, _ := aggregateCostsWithParentIndex(cards30d, byID)

	// Every card that contributes to totalCostUSD folds its costHasEstimates
	// and costHasUnpriced flags into exactly one CardCost row (its own, or its
	// parent's via subtask folding) - so OR-ing across cardCosts recovers the
	// grand-total flags without needing a separate accumulator threaded
	// through the aggregate function's signature.
	var totalCostHasEstimates, totalCostHasUnpriced bool

	for _, cc := range cardCosts {
		totalCostHasEstimates = totalCostHasEstimates || cc.HasEstimates
		totalCostHasUnpriced = totalCostHasUnpriced || cc.HasUnpriced
	}

	completions := bucketCompletions(cards, now, tz)
	sparkline := bucketSparkline(cards, now, tz)
	activeAgents := buildAgentList(cards, now)
	costs30d := bucketCostSeries(cards, now, tz)

	// Server-wide chat cost summary. Errors here are non-fatal: the rest of
	// the dashboard still renders with zero values for the chat-cost fields.
	var chatCost ChatCostSummary

	if cs := s.chatCostSummarizerOrNil(); cs != nil {
		var chatErr error

		chatCost, chatErr = cs.GetChatCostSummary(ctx)
		if chatErr != nil {
			ctxlog.Logger(ctx).Warn("chat cost summary failed", "error", chatErr)
			metrics.ChatCostSummaryErrorsTotal.Inc()

			chatCost = ChatCostSummary{}
		}
	}

	return &DashboardData{
		StateCounts:                  stateCounts,
		StateCountsParents:           stateCountsParents,
		ActiveAgents:                 activeAgents,
		TotalCostUSD:                 totalCostUSD,
		TotalSubscriptionCostUSD:     totalSubscriptionCostUSD,
		TotalCostHasEstimates:        totalCostHasEstimates,
		TotalCostHasUnpriced:         totalCostHasUnpriced,
		TotalCostHasEstimatesLast30d: costs30d.hasEstimatesLast30d,
		TotalCostHasUnpricedLast30d:  costs30d.hasUnpricedLast30d,
		TotalCostUSDLast30d:          costs30d.last30d,
		TotalCostUSDPrior30d:         costs30d.prior30d,
		CostSeries30d:                costs30d.series30d,
		CardsCompletedToday:          completions.today,
		CardsCompletedTodayParents:   completions.todayParents,
		CardsCompletedLast7d:         completions.last7d,
		CardsCompletedLast7dParents:  completions.last7dParents,
		CardsCompletedPrior7d:        completions.prior7d,
		CardsCompletedPrior7dParents: completions.prior7dParents,
		MetricSeries:                 sparkline,
		ModelCosts30d:                modelCosts30d,
		CardCosts30d:                 cardCosts30d,
		ChatCostUSDLast30d:           chatCost.Last30d,
		ChatCostUSDPrior30d:          chatCost.Prior30d,
		ChatCostSeries30d:            chatCost.Series30d,
		ChatSubscriptionCostUSD:      chatCost.SubscriptionLast30d,
		ChatCostHasUnpricedLast30d:   chatCost.HasUnpriced,
	}, nil
}

// completionCounts holds the rolling-window completion counters returned by
// bucketCompletions.
type completionCounts struct {
	today          int
	todayParents   int
	last7d         int
	last7dParents  int
	prior7d        int
	prior7dParents int
}

// buildAgentList returns the slice of ActiveAgent entries for cards that
// currently have an assigned agent in a non-terminal state.
func buildAgentList(cards []*board.Card, now time.Time) []ActiveAgent {
	_ = now // reserved for future relative-since calculations
	out := make([]ActiveAgent, 0)

	for _, card := range cards {
		if card.AssignedAgent == "" {
			continue
		}

		if card.State == board.StateDone || card.State == board.StateStalled || card.State == board.StateNotPlanned {
			continue
		}

		aa := ActiveAgent{
			AgentID:   card.AssignedAgent,
			CardID:    card.ID,
			CardTitle: card.Title,
			Since:     card.Updated,
		}
		if card.LastHeartbeat != nil {
			aa.LastHeartbeat = *card.LastHeartbeat
			aa.Since = *card.LastHeartbeat
		}

		out = append(out, aa)
	}

	return out
}

// bucketCompletions counts done-cards falling into today / last-7d / prior-7d
// windows, splitting parent-only cards into the *Parents variants.
func bucketCompletions(cards []*board.Card, now time.Time, tz *time.Location) completionCounts {
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, tz)
	last7dStart := now.Add(-7 * 24 * time.Hour)
	prior7dStart := now.Add(-14 * 24 * time.Hour)

	var counts completionCounts

	for _, card := range cards {
		if card.State != board.StateDone {
			continue
		}

		isParent := card.Parent == ""

		if !card.Updated.Before(todayStart) {
			counts.today++
			if isParent {
				counts.todayParents++
			}
		}

		if !card.Updated.Before(last7dStart) {
			counts.last7d++
			if isParent {
				counts.last7dParents++
			}
		} else if !card.Updated.Before(prior7dStart) {
			counts.prior7d++
			if isParent {
				counts.prior7dParents++
			}
		}
	}

	return counts
}

// bucketSparkline builds the 8-sample MetricSeries for the dashboard ribbon.
// Shipped is bucketed by Updated (accurate for done cards). InFlight, Stalled,
// and ActiveAgents are reconstructed by replaying each card's state_changed
// activity-log entries.
func bucketSparkline(cards []*board.Card, now time.Time, tz *time.Location) MetricSeries {
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, tz)

	// Day boundaries for the sparkline window. dayEnds[i] is the end-of-day
	// instant for sample i; i=0 is 7 days ago, i=MetricSeriesDays-1 is today.
	// Today's end is the upcoming midnight (so "now" counts as part of today).
	dayStarts := make([]time.Time, MetricSeriesDays)
	dayEnds := make([]time.Time, MetricSeriesDays)

	for i := range MetricSeriesDays {
		offset := time.Duration(MetricSeriesDays-1-i) * 24 * time.Hour
		dayStarts[i] = todayStart.Add(-offset)
		dayEnds[i] = dayStarts[i].Add(24 * time.Hour)
	}

	ms := MetricSeries{
		ActiveAgents:    make([]int, MetricSeriesDays),
		InFlight:        make([]int, MetricSeriesDays),
		Stalled:         make([]int, MetricSeriesDays),
		Shipped:         make([]int, MetricSeriesDays),
		InFlightParents: make([]int, MetricSeriesDays),
		StalledParents:  make([]int, MetricSeriesDays),
		ShippedParents:  make([]int, MetricSeriesDays),
	}

	for _, card := range cards {
		isParent := card.Parent == ""

		// Shipped sparkline: bucket each done card by the day it
		// transitioned to done (approximated by Updated). Accurate
		// because the Updated stamp on a done card is the moment
		// it landed in done.
		if card.State == board.StateDone {
			for i := range MetricSeriesDays {
				if !card.Updated.Before(dayStarts[i]) && card.Updated.Before(dayEnds[i]) {
					ms.Shipped[i]++
					if isParent {
						ms.ShippedParents[i]++
					}

					break
				}
			}
		}

		// Reconstruct historical state at end-of-day for each sample.
		// Extract the card's state_changed entries once, then sweep the
		// 8 day-end instants against the sorted slice in O(N+8) rather
		// than O(N * 8) repeated full walks per card.
		changes, baseline := extractStateChanges(card)

		for i := range MetricSeriesDays {
			if card.Created.After(dayEnds[i]) {
				continue
			}

			state := stateAtTimeFromChanges(card, changes, baseline, dayEnds[i])

			switch state {
			case board.StateInProgress, board.StateReview:
				ms.InFlight[i]++
				if isParent {
					ms.InFlightParents[i]++
				}

				if card.AssignedAgent != "" {
					ms.ActiveAgents[i]++
				}
			case board.StateStalled:
				ms.Stalled[i]++
				if isParent {
					ms.StalledParents[i]++
				}
			}
		}
	}

	return ms
}

// costHasEstimates reports whether the card's cost includes any rate-table
// estimate: an estimated breakdown bucket, or legacy non-zero cost with no
// breakdown at all (predates cost_source and was rate-table priced).
func costHasEstimates(c *board.Card) bool {
	for _, b := range c.UsageBreakdown {
		if b.CostSource == board.CostSourceEstimated {
			return true
		}
	}

	return len(c.UsageBreakdown) == 0 &&
		c.TokenUsage != nil && c.TokenUsage.EstimatedCostUSD != 0
}

// costHasUnpriced reports whether the card holds metered usage with no price,
// which its cost total leaves out. Legacy cards with no breakdown never do.
func costHasUnpriced(c *board.Card) bool {
	for _, b := range c.UsageBreakdown {
		if bucketUnpriced(b) {
			return true
		}
	}

	return false
}

// bucketUnpriced reports whether b is an unpriced bucket holding tokens and no
// cost. A shared-board merge can leave one with no tokens, which does not count.
func bucketUnpriced(b board.UsageBucket) bool {
	return b.CostBasis == board.CostBasisUnpriced && b.CostUSD == 0 &&
		b.PromptTokens+b.CompletionTokens+b.CacheReadTokens+b.CacheCreationTokens > 0
}

// subscriptionCost sums the card's subscription-basis buckets: the part of its
// cost that is an API-equivalent estimate, not billed spend.
func subscriptionCost(c *board.Card) float64 {
	var sum float64

	for _, b := range c.UsageBreakdown {
		if b.CostBasis == protocol.CostBasisSubscription {
			sum += b.CostUSD
		}
	}

	return sum
}

// buildCardIndex maps card ID → card for parent lookups during subtask folding.
func buildCardIndex(cards []*board.Card) map[string]*board.Card {
	byID := make(map[string]*board.Card, len(cards))
	for _, card := range cards {
		byID[card.ID] = card
	}

	return byID
}

// aggregateCostsWithParentIndex rolls up token usage and estimated cost per
// model and per card, plus the grand total. Cards with UsageBreakdown roll up
// per bucket; legacy cards fall back to TokenUsage. The caller supplies the
// parent index, so a windowed subset of cards can still fold subtask spend
// into parents that sit outside the subset. Model rows sort cost desc, name asc.
func aggregateCostsWithParentIndex(cards []*board.Card, byID map[string]*board.Card) (modelCosts []ModelCost, cardCosts []CardCost, totalCostUSD, totalSubscriptionCostUSD float64) {
	modelCostMap := make(map[string]*ModelCost)

	// Per-card rows fold subtask spend into the parent's row so the Top cards
	// table shows per-run cost and its column still sums to the project total.
	// Rows materialize in first-touch card order.
	cardCostMap := make(map[string]*CardCost)

	var cardCostOrder []string

	rowFor := func(c *board.Card) *CardCost {
		row, ok := cardCostMap[c.ID]
		if !ok {
			row = &CardCost{CardID: c.ID, CardTitle: c.Title, AssignedAgent: c.AssignedAgent}
			cardCostMap[c.ID] = row
			cardCostOrder = append(cardCostOrder, c.ID)
		}

		return row
	}

	for _, card := range cards {
		if card.TokenUsage == nil {
			continue
		}

		totalCostUSD += card.TokenUsage.EstimatedCostUSD

		cardSubscription := subscriptionCost(card)
		totalSubscriptionCostUSD += cardSubscription

		est := costHasEstimates(card)
		unpriced := costHasUnpriced(card)

		// Orphan subtasks (parent not in this project) keep their own row so
		// no spend disappears from the table.
		rowCard := card
		if card.Parent != "" {
			if parent, ok := byID[card.Parent]; ok {
				rowCard = parent
			}
		}

		row := rowFor(rowCard)
		row.PromptTokens += card.TokenUsage.PromptTokens
		row.CompletionTokens += card.TokenUsage.CompletionTokens
		row.EstimatedCostUSD += card.TokenUsage.EstimatedCostUSD
		row.HasEstimates = row.HasEstimates || est
		row.HasUnpriced = row.HasUnpriced || unpriced
		row.SubscriptionCostUSD += cardSubscription

		if len(card.UsageBreakdown) > 0 {
			// Breakdown path: sum each (agent, model) bucket directly.
			// CardCount is incremented once per card, not per bucket - two
			// buckets on the same model (e.g. two agents using one model)
			// must not double-count the card.
			modelAccounted := make(map[string]bool) // model → counted

			for _, b := range card.UsageBreakdown {
				// Skip zero-usage buckets from the model rollup; a cache-only
				// unpriced bucket still flags its model.
				if b.PromptTokens == 0 && b.CompletionTokens == 0 && b.CostUSD == 0 && !bucketUnpriced(b) {
					continue
				}

				model := b.Model
				if model == "" {
					model = "unknown"
				}

				mc, ok := modelCostMap[model]
				if !ok {
					mc = &ModelCost{Model: model}
					modelCostMap[model] = mc
				}

				mc.PromptTokens += b.PromptTokens
				mc.CompletionTokens += b.CompletionTokens
				mc.EstimatedCostUSD += b.CostUSD
				mc.HasEstimates = mc.HasEstimates || b.CostSource == board.CostSourceEstimated
				mc.HasUnpriced = mc.HasUnpriced || bucketUnpriced(b)
				mc.Subscription = mc.Subscription || b.CostBasis == protocol.CostBasisSubscription

				if !modelAccounted[model] {
					mc.CardCount++
					modelAccounted[model] = true
				}
			}
		} else {
			// Legacy path: attribute the card's own TokenUsage.
			// Skip cards with no measurable usage from the model rollup.
			if card.TokenUsage.PromptTokens == 0 && card.TokenUsage.CompletionTokens == 0 && card.TokenUsage.EstimatedCostUSD == 0 {
				continue
			}

			model := card.TokenUsage.Model
			if model == "" {
				model = "unknown"
			}

			mc, ok := modelCostMap[model]
			if !ok {
				mc = &ModelCost{Model: model}
				modelCostMap[model] = mc
			}

			mc.PromptTokens += card.TokenUsage.PromptTokens
			mc.CompletionTokens += card.TokenUsage.CompletionTokens
			mc.EstimatedCostUSD += card.TokenUsage.EstimatedCostUSD
			mc.HasEstimates = mc.HasEstimates || est
			mc.CardCount++
		}
	}

	cardCosts = make([]CardCost, 0, len(cardCostOrder))
	for _, id := range cardCostOrder {
		cardCosts = append(cardCosts, *cardCostMap[id])
	}

	modelCosts = make([]ModelCost, 0, len(modelCostMap))
	for _, mc := range modelCostMap {
		modelCosts = append(modelCosts, *mc)
	}

	// Stable wire ordering: cost desc, identifier asc on ties.
	sort.Slice(modelCosts, func(i, j int) bool {
		if modelCosts[i].EstimatedCostUSD != modelCosts[j].EstimatedCostUSD {
			return modelCosts[i].EstimatedCostUSD > modelCosts[j].EstimatedCostUSD
		}

		return modelCosts[i].Model < modelCosts[j].Model
	})

	return modelCosts, cardCosts, totalCostUSD, totalSubscriptionCostUSD
}

// costWindowStart returns the start of the last-30d cost window: local
// midnight 29 days back - identical to bucketCostSeries' dayStarts[0]
// boundary, so windowed rollups agree with TotalCostUSDLast30d.
func costWindowStart(now time.Time, tz *time.Location) time.Time {
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, tz)

	return todayStart.Add(-29 * 24 * time.Hour)
}

// costSeries holds the cost aggregates bucketCostSeries computes over a
// 30-day sliding window.
type costSeries struct {
	// last30d sums EstimatedCostUSD for cards whose Updated is within the
	// last 30 days (>= dayStarts[0]).
	last30d float64
	// prior30d sums cards whose Updated falls in the prior 30-day window
	// (dayStarts[0]-30*24h <= Updated < dayStarts[0]).
	prior30d float64
	// series30d is the 30-element daily bucket slice (index 0 = oldest day,
	// 29 = today).
	series30d []float64
	// hasEstimatesLast30d and hasUnpricedLast30d are true when any card in
	// the last30d window (the same card set that contributes to last30d)
	// matches costHasEstimates or costHasUnpriced.
	hasEstimatesLast30d bool
	hasUnpricedLast30d  bool
}

// bucketCostSeries computes the 30-day cost aggregates. Cards with nil
// TokenUsage are skipped entirely. Cards older than 60 days from dayStarts[0]
// are excluded from every accumulator.
func bucketCostSeries(cards []*board.Card, now time.Time, tz *time.Location) costSeries {
	const numDays = 30

	out := costSeries{series30d: make([]float64, numDays)}

	// Window boundaries.
	// "Last 30 days" = the 30 daily buckets ending at the next tz midnight
	// (so the actual window spans 30 * 24h aligned on local midnight, not
	// strictly now-720h). Deriving the buckets from costWindowStart keeps
	// this window structurally identical to the ModelCosts30d/CardCosts30d
	// rollups in GetDashboard.
	windowStart := costWindowStart(now, tz)
	priorStart := windowStart.Add(-30 * 24 * time.Hour) // start of the prior 30d window

	// dayStarts[i] = windowStart + i*24h  → index 0 is the oldest bucket.
	dayStarts := make([]time.Time, numDays)
	dayEnds := make([]time.Time, numDays)

	for i := range numDays {
		dayStarts[i] = windowStart.Add(time.Duration(i) * 24 * time.Hour)
		dayEnds[i] = dayStarts[i].Add(24 * time.Hour)
	}

	for _, card := range cards {
		if card.TokenUsage == nil {
			continue
		}

		updated := card.Updated
		cost := card.TokenUsage.EstimatedCostUSD

		// Exclude cards older than 60 days (i.e. before priorStart).
		if updated.Before(priorStart) {
			continue
		}

		if !updated.Before(windowStart) {
			// Within the last 30 days.
			out.last30d += cost
			out.hasEstimatesLast30d = out.hasEstimatesLast30d || costHasEstimates(card)
			out.hasUnpricedLast30d = out.hasUnpricedLast30d || costHasUnpriced(card)

			// Find the matching day bucket via linear scan.
			for i := range numDays {
				if !updated.Before(dayStarts[i]) && updated.Before(dayEnds[i]) {
					out.series30d[i] += cost

					break
				}
			}
		} else {
			// Prior 30-day window: priorStart <= updated < windowStart.
			out.prior30d += cost
		}
	}

	return out
}

// ActivityFeedEntry is one row in the cross-card activity feed. Mirrors a
// board.ActivityEntry with the owning card's ID stamped on so a flattened
// feed can route to source.
type ActivityFeedEntry struct {
	Agent   string    `json:"agent"`
	Action  string    `json:"action"`
	Message string    `json:"message,omitempty"`
	CardID  string    `json:"card_id"`
	TS      time.Time `json:"ts"`
}

// ListActivity returns the `limit` most-recent activity-log entries across
// all cards in the project, newest first. Caps `limit` to 500 at the
// service boundary so handlers don't need to repeat the constant.
//
// Today this iterates the card cache, flattens each card's log, sorts, and
// truncates. For projects in the low-thousands of cards it is fine; if it
// ever becomes a hot path, the store can grow a dedicated index. Lives in
// the service layer (not the handler) so future consumers - MCP tool, CLI,
// alternate UI - reuse the same primitive.
func (s *CardService) ListActivity(ctx context.Context, project string, limit int) ([]ActivityFeedEntry, error) {
	if limit <= 0 {
		limit = 50
	}

	if limit > 500 {
		limit = 500
	}

	cards, err := s.store.ListCards(ctx, project, storage.CardFilter{})
	if err != nil {
		return nil, fmt.Errorf("list cards: %w", err)
	}

	totalEntries := 0
	for _, c := range cards {
		totalEntries += len(c.ActivityLog)
	}

	out := make([]ActivityFeedEntry, 0, totalEntries)

	for _, c := range cards {
		for _, e := range c.ActivityLog {
			out = append(out, ActivityFeedEntry{
				Agent:   e.Agent,
				Action:  e.Action,
				Message: e.Message,
				CardID:  c.ID,
				TS:      e.Timestamp,
			})
		}
	}

	sort.Slice(out, func(i, j int) bool { return out[i].TS.After(out[j].TS) })

	if len(out) > limit {
		out = out[:limit]
	}

	return out, nil
}

// stateChange is a parsed state_changed activity-log entry: a transition from
// `from` to `to` at instant `ts`. Used by the sparkline reconstruction to
// avoid re-parsing the message string on every day-end sample.
type stateChange struct {
	ts   time.Time
	from string
	to   string
}

// extractStateChanges parses a card's state_changed activity-log entries into
// a slice of stateChange, sorted ascending by ts. The returned `baseline` is
// the `from` state of the oldest entry (the state the card sat in before any
// recorded transition); empty when no state_changed entries exist. Cards that
// pre-date state-change logging have no entries and the dashboard falls back
// to card.State (legacy behavior, preserved).
func extractStateChanges(card *board.Card) ([]stateChange, string) {
	changes := make([]stateChange, 0, len(card.ActivityLog))

	for _, e := range card.ActivityLog {
		if e.Action != board.StateChangedAction {
			continue
		}

		parts := strings.SplitN(e.Message, " -> ", 2)
		if len(parts) != 2 {
			continue
		}

		changes = append(changes, stateChange{ts: e.Timestamp, from: parts[0], to: parts[1]})
	}

	if len(changes) == 0 {
		return nil, ""
	}

	// Stable sort preserves activity-log insertion order as the tiebreaker
	// when two state_changed entries share a timestamp - important because
	// stateAtTimeFromChanges treats the latest entry at-or-before t as
	// authoritative and we want that to be the latest by insertion order
	// when timestamps collide.
	sort.SliceStable(changes, func(i, j int) bool { return changes[i].ts.Before(changes[j].ts) })

	return changes, changes[0].from
}

// stateAtTimeFromChanges returns the card's state at instant t given a
// pre-sorted (ascending by ts) slice of stateChange and the baseline state.
// Semantics:
//
//  1. Latest change whose ts <= t exists  → use that change's `to`.
//  2. All known changes have ts > t       → use `baseline` (the `from`
//     of the oldest recorded transition).
//  3. No state_changed entries at all     → fall back to card.State
//     (legacy data with no state-change log entries).
//
// O(log N) via binary search on the sorted slice.
func stateAtTimeFromChanges(card *board.Card, changes []stateChange, baseline string, t time.Time) string {
	if len(changes) == 0 {
		return card.State
	}

	// Find the index of the first change whose ts > t; the change before
	// that index is the latest change at-or-before t.
	idx := sort.Search(len(changes), func(i int) bool {
		return changes[i].ts.After(t)
	})

	if idx == 0 {
		return baseline
	}

	return changes[idx-1].to
}
