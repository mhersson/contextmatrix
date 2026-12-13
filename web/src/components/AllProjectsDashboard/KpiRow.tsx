import type { CSSProperties, ReactNode } from 'react';
import { Sparkline } from '../Sparkline/Sparkline';
import { SUBSCRIPTION_TOOLTIP, UNPRICED_MARK, UNPRICED_TOOLTIP, subscriptionShareText } from '../../lib/subscription';
import { formatUsd } from './utils';

interface KpiRowProps {
  costLast30dUsd: number;
  costPrior30dUsd: number;
  costSeries30d: number[] | undefined;
  costHasEstimates?: boolean;
  /** costLast30dUsd leaves out usage with no price. */
  costHasUnpriced?: boolean;
  /** The part of costLast30dUsd that is API-equivalent subscription cost, not billed. */
  costSubscriptionUsd?: number;
  stateCountsParents: Record<string, number>;
  doneTodayParents: number;
  chatCostLast30dUsd: number;
  chatCostPrior30dUsd: number;
  chatCostSeries30d: number[] | undefined;
  /** The part of chatCostLast30dUsd that is API-equivalent subscription cost, not billed. */
  chatCostSubscriptionUsd?: number;
  /** chatCostLast30dUsd leaves out usage with no price. */
  chatCostHasUnpriced?: boolean;
}

interface KpiTileProps {
  label: string;
  badge: string;
  value: ReactNode;
  accent: 'blue' | 'yellow' | 'green' | 'aqua';
  /** Cost tiles keep a neutral figure; the accent only drives border/wash. */
  neutralValue?: boolean;
  tooltip?: string;
  delta?: { pct: number; up: boolean };
  sparkline?: { values: number[]; color: string };
}

const ACCENT_TO_VAR: Record<KpiTileProps['accent'], string> = {
  blue: 'var(--blue)',
  yellow: 'var(--yellow)',
  green: 'var(--green)',
  aqua: 'var(--aqua)',
};

function KpiTile({ label, badge, value, accent, neutralValue, tooltip, delta, sparkline }: KpiTileProps) {
  const accentVar = ACCENT_TO_VAR[accent];
  return (
    <div
      className="apd-kpi"
      title={tooltip}
      // aria-label intentionally not set: accessible name is composed from descendants
      style={{ '--apd-acc': accentVar } as CSSProperties}
    >
      <div className="apd-kpi-label">
        <span>{label}</span>
        <span className="apd-kpi-badge">{badge}</span>
      </div>
      <div className="apd-kpi-value-row">
        <span className="apd-kpi-value" style={{ color: neutralValue ? 'var(--fg)' : accentVar }}>
          {value}
          {delta !== undefined && (
            <span
              className={`apd-kpi-delta metric-tile__delta ${delta.up ? 'metric-tile__delta--up' : 'metric-tile__delta--down'}`}
            >
              {delta.up ? '+' : ''}{delta.pct}%
            </span>
          )}
        </span>
        {sparkline && (
          <Sparkline values={sparkline.values} color={sparkline.color} />
        )}
      </div>
    </div>
  );
}

interface CostValueProps {
  amount: number;
  estimated?: boolean;
  subscription?: boolean;
  unpriced?: boolean;
}

function CostValue({ amount, estimated, subscription, unpriced }: CostValueProps) {
  const fixed = amount.toFixed(2);
  const [whole, frac] = fixed.split('.');
  return (
    <>
      ${whole}
      <span style={{ fontSize: '0.55em', color: 'var(--grey1)', fontWeight: 400 }}>.{frac}</span>
      {subscription ? '≈' : estimated ? '*' : ''}
      {unpriced ? UNPRICED_MARK : ''}
    </>
  );
}

const DELIVERY_UNIT_TOOLTIP = 'Counts delivery units (standalone tasks + parents). Subtasks are excluded.';

const COST_TOOLTIP =
  "Sum of estimated cost on cards updated in the last 30 days. Each card's full cost is attributed to its last-update day, so long-running parent cards may show as a spike on their most recent touch day - token counts as reported by agents. Values marked * include costs estimated from a known price.";

const CHAT_COST_TOOLTIP =
  "Server-wide chat session cost over the last 30 UTC days, bucketed by session last-active day. Cached server-side for 30 seconds.";

/** Leads a cost tile's tooltip with its subscription part and the usage it leaves out, when it has either. */
function costTooltip(base: string, total: number, subscription: number | undefined, unpriced: boolean | undefined): string {
  const lead: string[] = [];
  if (subscription && subscription > 0) {
    lead.push(SUBSCRIPTION_TOOLTIP, `${formatUsd(total)} ${subscriptionShareText(subscription, formatUsd)}`);
  }
  if (unpriced) lead.push(UNPRICED_TOOLTIP);
  return lead.length > 0 ? `${lead.join('\n')}\n\n${base}` : base;
}

export function KpiRow({
  costLast30dUsd,
  costPrior30dUsd,
  costSeries30d,
  costHasEstimates,
  costHasUnpriced,
  stateCountsParents,
  doneTodayParents,
  chatCostLast30dUsd,
  chatCostPrior30dUsd,
  chatCostSeries30d,
  costSubscriptionUsd,
  chatCostSubscriptionUsd,
  chatCostHasUnpriced,
}: KpiRowProps) {
  const openParents = stateCountsParents['todo'] ?? 0;
  const inProgressParents = (stateCountsParents['in_progress'] ?? 0) + (stateCountsParents['review'] ?? 0);

  const hasDelta =
    Number.isFinite(costLast30dUsd) &&
    Number.isFinite(costPrior30dUsd) &&
    costPrior30dUsd > 0;
  const deltaPct = hasDelta
    ? Math.round(((costLast30dUsd - costPrior30dUsd) / costPrior30dUsd) * 100)
    : 0;
  // The rounded 0% case is treated as up to avoid red-styling tiny decreases
  // like $9.99 -> $10 (rounds to 0% but is technically negative).
  const deltaUp = hasDelta && (costLast30dUsd >= costPrior30dUsd || deltaPct === 0);

  const hasChatDelta =
    Number.isFinite(chatCostLast30dUsd) &&
    Number.isFinite(chatCostPrior30dUsd) &&
    chatCostPrior30dUsd > 0;
  const chatDeltaPct = hasChatDelta
    ? Math.round(((chatCostLast30dUsd - chatCostPrior30dUsd) / chatCostPrior30dUsd) * 100)
    : 0;
  const chatDeltaUp = hasChatDelta && (chatCostLast30dUsd >= chatCostPrior30dUsd || chatDeltaPct === 0);

  return (
    <div className="apd-kpi-row">
      <KpiTile
        label="Open tasks"
        badge="ALL"
        value={openParents}
        accent="blue"
        tooltip={DELIVERY_UNIT_TOOLTIP}
      />
      <KpiTile
        label="In progress"
        badge="ACTIVE"
        value={inProgressParents}
        accent="yellow"
        tooltip={DELIVERY_UNIT_TOOLTIP}
      />
      <KpiTile
        label="Done today"
        badge="UTC"
        value={doneTodayParents}
        accent="green"
        tooltip={DELIVERY_UNIT_TOOLTIP}
      />
      <KpiTile
        label="Cost · 30d"
        badge="USD"
        value={
          <CostValue
            amount={costLast30dUsd}
            estimated={costHasEstimates}
            subscription={(costSubscriptionUsd ?? 0) > 0}
            unpriced={costHasUnpriced}
          />
        }
        accent="green"
        neutralValue
        tooltip={costTooltip(COST_TOOLTIP, costLast30dUsd, costSubscriptionUsd, costHasUnpriced)}
        delta={hasDelta ? { pct: deltaPct, up: deltaUp } : undefined}
        sparkline={costSeries30d !== undefined ? { values: costSeries30d, color: 'var(--green)' } : undefined}
      />
      <KpiTile
        label="Chat cost · 30d"
        badge="USD"
        value={
          <CostValue
            amount={chatCostLast30dUsd}
            subscription={(chatCostSubscriptionUsd ?? 0) > 0}
            unpriced={chatCostHasUnpriced}
          />
        }
        accent="aqua"
        neutralValue
        tooltip={costTooltip(CHAT_COST_TOOLTIP, chatCostLast30dUsd, chatCostSubscriptionUsd, chatCostHasUnpriced)}
        delta={hasChatDelta ? { pct: chatDeltaPct, up: chatDeltaUp } : undefined}
        sparkline={chatCostSeries30d !== undefined ? { values: chatCostSeries30d, color: 'var(--aqua)' } : undefined}
      />
    </div>
  );
}
