import { Fragment } from 'react';
import type { Card, UsageBucket } from '../../../types';
import { formatCost, formatTokens } from '../../../lib/format';
import {
  SUBSCRIPTION_TOOLTIP,
  bucketHasUsage,
  cardTotalText,
  isSubscriptionBucket,
  isUnpricedBucket,
  markTitle,
  subscriptionUSD,
} from '../../../lib/subscription';
import { groupBucketsByRole } from '../utils';

interface MetadataUsageProps {
  card: Card;
  onSubtaskClick?: (cardId: string) => void;
}

/** Role hues follow the board's state chips: review is yellow, execute is blue. */
const ROLE_COLOR: Record<string, string> = {
  review: 'var(--yellow)',
  execute: 'var(--blue)',
  plan: 'var(--purple)',
  judge: 'var(--orange)',
  document: 'var(--aqua)',
  gates: 'var(--green)',
};
const OTHER_COLOR = 'var(--grey1)';

const STEP_WORD: Record<string, string> = {
  mob_seat: 'seat',
  mob_moderator: 'moderator',
  gate: 'gate',
  judge: 'judge',
  checkpoint: 'checkpoint',
  brainstorm: 'brainstorm',
  verify_propose: 'verify',
};

const ESTIMATE_TITLE = 'includes costs estimated from a published price';
const NO_PRICE_TITLE = 'no price: no provider cost and no published price';

const COST_SOURCE_WORD: Record<UsageBucket['cost_source'], string> = {
  actual: 'actual provider cost',
  estimated: 'estimated from a published price',
  none: 'no cost reported',
};

const GRID =
  'grid grid-cols-[minmax(0,1fr)_auto_auto] items-baseline gap-x-3 gap-y-1 text-[12px] text-[var(--fg)]';

interface Segment {
  key: string;
  word: string;
  color: string;
  cost: number;
  hatch: boolean;
  /** '≈' over subscription spend, '*' over costs estimated from a published price, else ''. */
  mark: string;
  /** All of the share's usage had no price: listed as "no price". */
  unpriced: boolean;
}

function roleWord(role: string): string {
  return role || 'other';
}

function roleColor(role: string): string {
  return ROLE_COLOR[role] ?? OTHER_COLOR;
}

function stepWord(step: string): string {
  return STEP_WORD[step] ?? step;
}

function bucketsCost(buckets: UsageBucket[]): number {
  return buckets.reduce((sum, b) => sum + b.cost_usd, 0);
}

function bucketsEstimated(buckets: UsageBucket[]): boolean {
  return buckets.some((b) => b.cost_source === 'estimated');
}

/** Published-price estimates only: older subscription buckets are estimated too, but carry their own mark. */
function meteredEstimated(buckets: UsageBucket[]): boolean {
  return bucketsEstimated(buckets.filter((b) => !isSubscriptionBucket(b)));
}

function allUnpriced(buckets: UsageBucket[]): boolean {
  return buckets.length > 0 && buckets.every(isUnpricedBucket);
}

function costMark(buckets: UsageBucket[]): string {
  if (buckets.some(isSubscriptionBucket)) return '≈';
  return bucketsEstimated(buckets) ? '*' : '';
}

function share(cost: number, total: number): string {
  const pct = (cost / total) * 100;
  return pct < 0.5 ? '<1%' : `${Math.round(pct)}%`;
}

/** Stands in for an amount where the usage had no price. */
function NoPrice() {
  return (
    <span className="bf-usage-noprice" data-testid="no-price">
      no price
    </span>
  );
}

/** A summed amount with its mark, or "no price" when every bucket under it had none. */
function SumAmount({ buckets, cost }: { buckets: UsageBucket[]; cost: number }) {
  if (allUnpriced(buckets)) {
    return (
      <span className="bf-usage-amt" title={NO_PRICE_TITLE}>
        <NoPrice />
      </span>
    );
  }
  const mark = costMark(buckets);
  return (
    <span className="bf-usage-amt" title={markTitle(mark)}>
      {formatCost(cost)}
      {mark}
    </span>
  );
}

function BucketRow({ bucket: b, indent = false }: { bucket: UsageBucket; indent?: boolean }) {
  const tokens = b.prompt_tokens + b.completion_tokens;
  const model = b.model || '(unknown)';
  const slash = model.indexOf('/');
  const counts = b.counts_source === 'collector' ? 'measured (collector-reported)' : 'agent-reported';
  return (
    <>
      <span className={`font-mono truncate${indent ? ' pl-[13px]' : ''}`} title={model}>
        {slash > 0 ? (
          <>
            <span className="text-[var(--grey0)]">{model.slice(0, slash + 1)}</span>
            {model.slice(slash + 1)}
          </>
        ) : (
          model
        )}
      </span>
      <span
        className="text-right tabular-nums text-[var(--grey1)]"
        title={`${tokens.toLocaleString()} tokens`}
      >
        {formatTokens(tokens)}
      </span>
      {isSubscriptionBucket(b) ? (
        <span className="text-right tabular-nums" title={SUBSCRIPTION_TOOLTIP}>
          {formatCost(b.cost_usd)}≈
        </span>
      ) : isUnpricedBucket(b) ? (
        <span className="text-right" title={`${counts} · ${NO_PRICE_TITLE}`}>
          <NoPrice />
        </span>
      ) : (
        <span className="text-right tabular-nums" title={`${counts} · ${COST_SOURCE_WORD[b.cost_source]}`}>
          {formatCost(b.cost_usd)}
          {b.cost_source === 'estimated' ? '*' : ''}
        </span>
      )}
    </>
  );
}

/**
 * Info-rail section answering "how much did this card cost, and where did it
 * go": the total including subtasks, a cost bar and legend split by role,
 * this card's buckets grouped under role headers, then one block per costed
 * subtask. A header shows a subtotal only over two or more rows; a single
 * row already carries the amount in the same column. Color means role and
 * nothing else. Usage with no price reads "no price" and stays out of every
 * amount and share; the bar draws only shares that cost something. Renders
 * nothing when there is neither a breakdown nor subtask usage.
 */
export function MetadataUsage({ card, onSubtaskClick }: MetadataUsageProps) {
  const buckets = (card.usage_breakdown ?? []).filter(bucketHasUsage);
  const ownCost = card.token_usage?.estimated_cost_usd ?? bucketsCost(buckets);
  const subtasks = (card.subtask_usage ?? [])
    .map((s) => ({ ...s, buckets: s.buckets.filter(bucketHasUsage) }))
    .filter((s) => s.buckets.length > 0);
  const subtaskBuckets = subtasks.flatMap((s) => s.buckets);
  const subtaskCost = card.subtask_cost_usd ?? bucketsCost(subtaskBuckets);
  const total = ownCost + subtaskCost;
  // Subtask usage counts whatever it cost: $0 and unpriced usage still belong on the card.
  const subtaskUsage = subtaskCost > 0 || subtaskBuckets.length > 0;
  if (buckets.length === 0 && !subtaskUsage) {
    return null;
  }
  const allBuckets = [...buckets, ...subtaskBuckets];
  const hasUnpriced = (card.subtask_cost_has_unpriced ?? false) || allBuckets.some(isUnpricedBucket);
  const totalUnpriced = total === 0 && allUnpriced(allBuckets);
  const zeroSubscriptionOnly = total === 0 && allBuckets.length > 0 && allBuckets.every(isSubscriptionBucket);

  const subtaskSubscription = subtaskCost > 0 ? subscriptionUSD(subtaskBuckets) : 0;
  const subscription = subscriptionUSD(buckets) + subtaskSubscription;

  // The server's subtask flag counts subscription buckets as estimates; the
  // buckets themselves tell the two apart when any subtask ran on the subscription.
  const subtaskMetered =
    subtaskSubscription > 0 ? meteredEstimated(subtaskBuckets) : (card.subtask_cost_has_estimates ?? false);
  const hasEstimates =
    meteredEstimated(buckets) ||
    (buckets.length === 0 && ownCost > 0) ||
    (subtaskCost > 0 && subtaskMetered);
  const totalText = cardTotalText(total, subscription, formatCost, hasEstimates ? '*' : '', zeroSubscriptionOnly);

  const groups = groupBucketsByRole(buckets);
  const segments: Segment[] = groups.map((g) => ({
    key: g.role || 'other',
    word: roleWord(g.role),
    color: roleColor(g.role),
    cost: g.cost,
    hatch: false,
    mark: costMark(g.buckets),
    unpriced: allUnpriced(g.buckets),
  }));
  if (buckets.length === 0 && ownCost > 0) {
    segments.push({
      key: 'other',
      word: 'other',
      color: OTHER_COLOR,
      cost: ownCost,
      hatch: false,
      mark: '*',
      unpriced: false,
    });
  }
  if (subtaskUsage) {
    segments.push({
      key: 'subtasks',
      word: 'subtasks',
      color: OTHER_COLOR,
      cost: subtaskCost,
      hatch: true,
      mark: subtaskSubscription > 0 ? '≈' : (card.subtask_cost_has_estimates ?? false) ? '*' : '',
      unpriced: subtaskCost === 0 && allUnpriced(subtaskBuckets),
    });
  }
  const showSplit = total > 0 && segments.length > 1;
  const barSegments = segments.filter((s) => s.cost > 0);
  const totalLabel = `Total${subtaskUsage ? ' incl. subtasks' : ''}`;

  return (
    <section className="bf-aside-section">
      <h4>Models used</h4>
      {totalText === null ? (
        <div className={GRID}>
          <span className="truncate font-semibold">{totalLabel}</span>
          <span aria-hidden="true" />
          {totalUnpriced ? (
            <span className="text-right" title={NO_PRICE_TITLE}>
              <NoPrice />
            </span>
          ) : (
            <span className="text-right tabular-nums font-semibold" title={hasEstimates ? ESTIMATE_TITLE : undefined}>
              {formatCost(total)}
              {hasEstimates ? '*' : ''}
            </span>
          )}
        </div>
      ) : (
        // The labelled total is too wide for the amount column; it wraps under the label.
        <div className="flex flex-wrap items-baseline justify-between gap-x-3 text-[12px] text-[var(--fg)]">
          <span className="font-semibold">{totalLabel}</span>
          <span
            className="ml-auto text-right tabular-nums font-semibold"
            title={hasEstimates ? `${SUBSCRIPTION_TOOLTIP}\n* ${ESTIMATE_TITLE}` : SUBSCRIPTION_TOOLTIP}
          >
            {totalText}
          </span>
        </div>
      )}
      {hasUnpriced && (
        <p className="bf-usage-note" data-testid="usage-unpriced-note">
          Some usage has no price: it is left out of this total and of any cost cap.
        </p>
      )}

      {showSplit && (
        <>
          <div className="bf-usage-bar" role="img" aria-label="cost split by role">
            {barSegments.map((s) => (
              <span
                key={s.key}
                className={`bf-usage-seg${s.hatch ? ' bf-usage-seg--hatch' : ''}`}
                style={{ flex: `${s.cost / total} 0 0`, backgroundColor: s.hatch ? undefined : s.color }}
                title={[`${s.word} ${formatCost(s.cost)}${s.mark} (${share(s.cost, total)})`, markTitle(s.mark)]
                  .filter(Boolean)
                  .join('\n')}
              />
            ))}
          </div>
          <div className="bf-usage-legend">
            {segments.map((s) => (
              <span key={s.key} className="bf-usage-legend-item">
                <span
                  className={`bf-usage-swatch${s.hatch ? ' bf-usage-swatch--hatch' : ''}`}
                  style={{ backgroundColor: s.hatch ? undefined : s.color }}
                  aria-hidden="true"
                />
                <span className="text-[var(--grey2)]">{s.word}</span>
                {s.unpriced ? (
                  <span title={NO_PRICE_TITLE}>
                    <NoPrice />
                  </span>
                ) : (
                  <span className="tabular-nums" title={markTitle(s.mark)}>
                    {formatCost(s.cost)}
                    {s.mark}
                  </span>
                )}
              </span>
            ))}
          </div>
        </>
      )}

      {buckets.length > 0 && (
        <>
          {subtaskUsage && (
            <div className="bf-usage-card bf-usage-card--own">
              <span className="bf-usage-id">{card.id}</span>
              <span className="bf-usage-kind">this card</span>
              <SumAmount buckets={buckets} cost={ownCost} />
            </div>
          )}
          <div className={GRID}>
            {groups.map((g) => {
              // Usage older versions recorded under role and step "judge" would read
              // "judge judge": a step named like its role adds nothing.
              const steps = g.steps.map(stepWord).filter((w) => w !== roleWord(g.role));
              return (
                <Fragment key={g.role || 'other'}>
                  <div className="bf-usage-role">
                    <span
                      className="bf-usage-swatch"
                      style={{ backgroundColor: roleColor(g.role) }}
                      aria-hidden="true"
                    />
                    <span
                      className="text-[var(--grey2)]"
                      title={
                        g.role
                          ? undefined
                          : 'spend with no role: reported before roles existed or without a phase'
                      }
                    >
                      {roleWord(g.role)}
                    </span>
                    {steps.length > 0 && <span className="bf-usage-steps">{steps.join(', ')}</span>}
                    {g.buckets.length > 1 && <SumAmount buckets={g.buckets} cost={g.cost} />}
                  </div>
                  {g.buckets.map((b, i) => (
                    <BucketRow key={`${b.model}:${i}`} bucket={b} indent />
                  ))}
                </Fragment>
              );
            })}
          </div>
        </>
      )}

      {subtasks.map((s) => (
        <Fragment key={s.card_id}>
          <div className="bf-usage-card">
            {onSubtaskClick ? (
              <button
                type="button"
                className="bf-usage-id bf-usage-link"
                onClick={() => onSubtaskClick(s.card_id)}
              >
                {s.card_id}
              </button>
            ) : (
              <span className="bf-usage-id">{s.card_id}</span>
            )}
            <span className="bf-usage-kind">subtask</span>
            {s.buckets.length > 1 && <SumAmount buckets={s.buckets} cost={bucketsCost(s.buckets)} />}
          </div>
          <div className={GRID}>
            {s.buckets.map((b, i) => (
              <BucketRow key={`${b.model}:${i}`} bucket={b} />
            ))}
          </div>
        </Fragment>
      ))}
    </section>
  );
}
