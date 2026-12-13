import { useMemo } from 'react';
import type { ModelCost } from '../../types';
import { chipTint } from '../../lib/chip';
import {
  ESTIMATE_TOOLTIP,
  NO_PRICE_TOOLTIP,
  SUBSCRIPTION_TOOLTIP,
  UNPRICED_MARK,
  UNPRICED_TOOLTIP,
} from '../../lib/subscription';
import { NoPrice } from '../NoPrice';
import { DeckPanel } from './DeckPanel';
import { joinTitles } from './utils';

const ATTRIBUTION_NOTE =
  'A card counts under every model it used, so one card can appear in several rows and the card counts can add up to more than the number of cards.';

const MIN_BAR_PCT = 2;

export function CostByModel({ modelCosts }: { modelCosts: ModelCost[] }) {
  const sorted = useMemo(
    () => [...modelCosts].sort((a, b) => b.estimated_cost_usd - a.estimated_cost_usd),
    [modelCosts],
  );
  const max = sorted.reduce(
    (acc, m) => (m.estimated_cost_usd > acc ? m.estimated_cost_usd : acc),
    0,
  );

  return (
    <DeckPanel
      area="models"
      accent="var(--green)"
      title="Cost by model"
      meta={
        <>
          <span>{modelCosts.length} models · 30d</span>
          <span
            role="note"
            tabIndex={0}
            aria-label={ATTRIBUTION_NOTE}
            title={ATTRIBUTION_NOTE}
            style={{
              color: 'var(--grey1)',
              cursor: 'help',
              lineHeight: 1,
            }}
          >
            <span aria-hidden="true">&#9432;</span>
          </span>
        </>
      }
    >
      {sorted.length === 0 ? (
        <div className="apd-panel-empty" style={{ flex: 1 }}>
          No cost in the last 30 days
        </div>
      ) : (
        <div className="apd-panel-body" style={{ padding: '0 14px 10px' }}>
          {sorted.map((mc) => {
            const noPrice = Boolean(mc.has_unpriced) && mc.estimated_cost_usd === 0;
            const pct = noPrice
              ? MIN_BAR_PCT
              : max > 0
                ? Math.max(MIN_BAR_PCT, (mc.estimated_cost_usd / max) * 100)
                : 0;
            return (
              <div
                key={mc.model}
                className="apd-cost-row"
                style={{ borderBottom: '1px solid var(--bg1)' }}
              >
                <span
                  className="chip-pill apd-model-pill"
                  style={chipTint('var(--aqua)')}
                  title={mc.model}
                >
                  {mc.model}
                </span>
                <div className="apd-bar-wrap" style={{ backgroundColor: 'var(--bg1)' }}>
                  <div
                    className="apd-bar"
                    style={{
                      width: `${pct}%`,
                      backgroundColor: 'var(--aqua)',
                    }}
                  />
                </div>
                <span
                  style={{
                    textAlign: 'right',
                    fontFamily: 'var(--font-mono)',
                    fontSize: 11.5,
                    color: 'var(--yellow)',
                    fontVariantNumeric: 'tabular-nums',
                    letterSpacing: '-0.01em',
                    whiteSpace: 'nowrap',
                  }}
                  title={
                    noPrice
                      ? NO_PRICE_TOOLTIP
                      : joinTitles(
                          mc.subscription ? SUBSCRIPTION_TOOLTIP : mc.has_estimates && ESTIMATE_TOOLTIP,
                          mc.has_unpriced && UNPRICED_TOOLTIP,
                        )
                  }
                >
                  {noPrice ? (
                    <NoPrice />
                  ) : (
                    <>
                      ${mc.estimated_cost_usd.toFixed(2)}
                      {mc.subscription ? '≈' : mc.has_estimates ? '*' : ''}
                      {mc.has_unpriced ? UNPRICED_MARK : ''}
                    </>
                  )}
                </span>
                <span
                  style={{
                    textAlign: 'right',
                    fontFamily: 'var(--font-mono)',
                    fontSize: 10.5,
                    color: 'var(--grey1)',
                    fontVariantNumeric: 'tabular-nums',
                  }}
                >
                  {mc.card_count}c
                </span>
              </div>
            );
          })}
        </div>
      )}
    </DeckPanel>
  );
}
