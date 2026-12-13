import type { ChatUsageLimit, UsageBucket } from '../types';
import { formatReset } from './llmChannel';

export const SUBSCRIPTION_TOOLTIP = 'API-equivalent cost, not billed: the Claude subscription covers this usage';

/** Follows a total that leaves out usage with no price. */
export const UNPRICED_MARK = '+';
export const UNPRICED_TOOLTIP = 'Some usage had no price: it is left out of this total';

/** The tooltip of an amount marked *. */
export const ESTIMATE_TOOLTIP = 'includes costs estimated from a known price';

/** The tooltip of "no price" standing in for an amount. */
export const NO_PRICE_TOOLTIP = 'no price: includes usage with no provider cost and no known price';

/** The tooltip of "no price" on a bucket whose usage had no price at all. */
export const NO_PRICE_BUCKET_TOOLTIP = 'no price: no provider cost and no known price';

// The total and the subscription part come from separate float sums; a gap
// under a micro-dollar is rounding, not metered spend.
const EPSILON = 1e-6;

type Fmt = (usd: number) => string;

export function isSubscriptionBucket(b: UsageBucket): boolean {
  return b.cost_basis === 'subscription';
}

/** False for a bucket with neither tokens nor cost, which a shared-board merge can leave behind. */
export function bucketHasUsage(b: UsageBucket): boolean {
  const tokens = b.prompt_tokens + b.completion_tokens + (b.cache_read_tokens ?? 0) + (b.cache_creation_tokens ?? 0);
  return tokens > 0 || b.cost_usd !== 0;
}

/** Metered usage CM could not price, held at $0. Mirrors the server's test. */
export function isUnpricedBucket(b: UsageBucket): boolean {
  return b.cost_basis === 'unpriced' && b.cost_usd === 0 && bucketHasUsage(b);
}

export function subscriptionUSD(buckets: readonly UsageBucket[]): number {
  return buckets.reduce((sum, b) => (isSubscriptionBucket(b) ? sum + b.cost_usd : sum), 0);
}

function allSubscription(total: number, subscription: number): boolean {
  return total - subscription <= EPSILON;
}

/**
 * A card total that holds subscription usage, API-equivalent and not billed; null when it holds none.
 * `mark` follows the total. `subscriptionOnly` keeps ≈ on a total whose usage is all subscription at $0.
 */
export function cardTotalText(
  total: number,
  subscription: number,
  fmt: Fmt,
  mark = '',
  subscriptionOnly = false,
): string | null {
  if (subscription <= 0 && !subscriptionOnly) return null;
  if (allSubscription(total, subscription)) return `≈ ${fmt(total)} API-equivalent`;
  return `${fmt(total)}${mark} total · ${fmt(subscription)} of it API-equivalent, not billed`;
}

/** The chat rule: "≈ $Y" when all of it is subscription, "$X (≈ $Y subscription)" when mixed. */
export function sessionCostText(total: number, subscription: number, fmt: Fmt): string {
  if (subscription <= 0) return fmt(total);
  if (allSubscription(total, subscription)) return `≈ ${fmt(total)}`;
  return `${fmt(total)} (≈ ${fmt(subscription)} subscription)`;
}

export interface SessionCostInput {
  total: number;
  subscription?: number;
  blueprint: boolean;
  channel?: string;
}

/**
 * The subscription part of a session's cost. A blueprint's total is the
 * architect's own spend, which carries no basis, so on Claude Code all of it
 * counts; elsewhere CM's recorded part is capped at the total.
 */
export function sessionSubscriptionUSD({ total, subscription, blueprint, channel }: SessionCostInput): number {
  if (blueprint && channel === 'claude_code') return total;
  return Math.min(Math.max(subscription ?? 0, 0), total);
}

/** The API-equivalent subscription part of a total. */
export function subscriptionShareText(subscription: number, fmt: Fmt): string {
  return `incl. ≈ ${fmt(subscription)} API-equivalent`;
}

/** The tooltip of an amount marked ≈ that is only partly subscription: the shared sentence, then the share. */
export function subscriptionShareTitle(subscription: number, fmt: Fmt): string {
  return `${SUBSCRIPTION_TOOLTIP}\n${subscriptionShareText(subscription, fmt)}`;
}

/** The tooltip for an amount's mark: the shared sentence goes wherever ≈ or + shows. */
export function markTitle(mark: string): string | undefined {
  if (mark === '≈') return SUBSCRIPTION_TOOLTIP;
  if (mark === UNPRICED_MARK) return UNPRICED_TOOLTIP;
  return undefined;
}

/** The parked label for a run a usage limit stopped; null without a usable reset time. */
export function parkedResetLabel(resetsAt: string | undefined, now: number = Date.now()): string | null {
  if (!resetsAt) return null;
  const reset = formatReset(resetsAt);
  if (!reset) return null;
  return Date.parse(resetsAt) > now
    ? `Parked - usage limit, resets ${reset}`
    : `Parked - usage limit reset ${reset}`;
}

export function usageLimitText(limit: ChatUsageLimit): string {
  const reset = limit.resets_at ? formatReset(limit.resets_at) : null;
  return `Claude usage limit reached · ${reset ? `resets ${reset}` : 'reset time not reported'}`;
}
