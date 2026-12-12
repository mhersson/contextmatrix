import { describe, it, expect } from 'vitest';
import {
  sessionKind,
  isLive,
  sessionProjects,
  sessionCostUSD,
  sessionCostTitle,
  formatSessionCost,
  sessionNoPrice,
  sessionsTab,
  SESSIONS_TAB,
} from './sessions';
import { NO_PRICE_TOOLTIP, SUBSCRIPTION_TOOLTIP, UNPRICED_MARK, UNPRICED_TOOLTIP } from './subscription';
import type { ChatSession } from '../types';

function sess(o: Partial<ChatSession> = {}): ChatSession {
  return {
    id: 'S1',
    title: 't',
    status: 'cold',
    created_at: '2026-07-01T10:00:00Z',
    last_active: '2026-07-02T10:00:00Z',
    created_by: 'human:alice',
    ...o,
  };
}

describe('sessionCostUSD', () => {
  it('uses the estimate for a chat', () => {
    expect(sessionCostUSD(sess({ estimated_cost_usd: 0.5 }))).toBe(0.5);
    expect(sessionCostUSD(sess())).toBe(0);
  });
  it('uses the recorded spend for a blueprint, never the estimate', () => {
    expect(sessionCostUSD(sess({ kind: 'architect', spent_usd: 2, estimated_cost_usd: 9 }))).toBe(2);
    expect(sessionCostUSD(sess({ kind: 'architect', estimated_cost_usd: 9 }))).toBeUndefined();
    expect(sessionCostUSD(sess({ kind: 'architect', spent_usd: 0, estimated_cost_usd: 9 }))).toBe(0);
  });
});

describe('formatSessionCost', () => {
  it('is a hyphen exactly when the cost is undefined', () => {
    expect(formatSessionCost(sess({ kind: 'architect', estimated_cost_usd: 9 }))).toBe('-');
    expect(formatSessionCost(sess({ kind: 'architect', spent_usd: 2 }))).toBe('$2.00');
    expect(formatSessionCost(sess({ kind: 'architect', spent_usd: 0 }))).not.toBe('-');
  });
});

describe('formatSessionCost subscription share', () => {
  it('follows the chat rule for a chat', () => {
    expect(formatSessionCost(sess({ estimated_cost_usd: 0.5, subscription_cost_usd: 0.5, llm_channel: 'claude_code' }))).toBe('≈ $0.50');
    expect(formatSessionCost(sess({ estimated_cost_usd: 1.5, subscription_cost_usd: 0.5, llm_channel: 'endpoint' }))).toBe(
      '$1.50 (≈ $0.50 subscription)',
    );
    expect(formatSessionCost(sess({ estimated_cost_usd: 1.5, llm_channel: 'endpoint' }))).toBe('$1.50');
  });

  it("reads a blueprint's spend on Claude Code as all API-equivalent", () => {
    expect(
      formatSessionCost(sess({ kind: 'architect', spent_usd: 2, subscription_cost_usd: 1.2, llm_channel: 'claude_code' })),
    ).toBe('≈ $2.00');
    expect(
      formatSessionCost(sess({ kind: 'architect', spent_usd: 2, subscription_cost_usd: 0.5, llm_channel: 'endpoint' })),
    ).toBe('$2.00 (≈ $0.50 subscription)');
  });
});

describe('usage with no price', () => {
  it('stands "no price" in for the amount exactly when the flag is set and the cost is $0', () => {
    expect(sessionNoPrice(sess({ has_unpriced: true }))).toBe(true);
    expect(sessionNoPrice(sess({ has_unpriced: true, estimated_cost_usd: 0 }))).toBe(true);
    expect(sessionNoPrice(sess({ kind: 'architect', spent_usd: 0, has_unpriced: true }))).toBe(true);
    expect(sessionNoPrice(sess())).toBe(false);
    expect(sessionNoPrice(sess({ has_unpriced: true, estimated_cost_usd: 0.5 }))).toBe(false);
  });

  it('keeps a blueprint with no recorded spend unknown', () => {
    const s = sess({ kind: 'architect', has_unpriced: true, estimated_cost_usd: 9 });
    expect(sessionNoPrice(s)).toBe(false);
    expect(formatSessionCost(s)).toBe('-');
  });

  it('marks a priced amount that leaves usage out, after any subscription share', () => {
    expect(formatSessionCost(sess({ estimated_cost_usd: 1.5, has_unpriced: true }))).toBe(`$1.50${UNPRICED_MARK}`);
    expect(
      formatSessionCost(sess({ estimated_cost_usd: 1.5, subscription_cost_usd: 0.5, llm_channel: 'endpoint', has_unpriced: true })),
    ).toBe(`$1.50 (≈ $0.50 subscription)${UNPRICED_MARK}`);
    expect(formatSessionCost(sess({ kind: 'architect', spent_usd: 2, has_unpriced: true }))).toBe(`$2.00${UNPRICED_MARK}`);
    expect(formatSessionCost(sess({ estimated_cost_usd: 1.5 }))).not.toContain(UNPRICED_MARK);
  });

  it('titles the cell by its state', () => {
    expect(sessionCostTitle(sess({ has_unpriced: true }))).toBe(NO_PRICE_TOOLTIP);
    expect(sessionCostTitle(sess({ estimated_cost_usd: 1.5, has_unpriced: true }))).toBe(UNPRICED_TOOLTIP);
    expect(
      sessionCostTitle(sess({ estimated_cost_usd: 1.5, subscription_cost_usd: 0.5, llm_channel: 'endpoint', has_unpriced: true })),
    ).toBe(`${SUBSCRIPTION_TOOLTIP}\n${UNPRICED_TOOLTIP}`);
    expect(sessionCostTitle(sess({ estimated_cost_usd: 0.5, subscription_cost_usd: 0.5, llm_channel: 'claude_code' }))).toBe(
      SUBSCRIPTION_TOOLTIP,
    );
    expect(sessionCostTitle(sess({ estimated_cost_usd: 1.5 }))).toBeUndefined();
    expect(sessionCostTitle(sess())).toBeUndefined();
  });
});

describe('sessionsTab', () => {
  it('reads each tab back from its own value', () => {
    for (const tab of ['chat', 'architect', 'playbooks'] as const) {
      expect(sessionsTab(SESSIONS_TAB[tab])).toBe(tab);
    }
  });

  it('falls back to chats for a missing or unknown value', () => {
    expect(sessionsTab(null)).toBe('chat');
    expect(sessionsTab('bogus')).toBe('chat');
  });
});

describe('sessionKind', () => {
  it('treats an absent kind as chat', () => {
    expect(sessionKind(sess())).toBe('chat');
    expect(sessionKind(sess({ kind: 'architect' }))).toBe('architect');
  });
});

describe('isLive', () => {
  it('is true for active and warm-idle only', () => {
    expect(isLive(sess({ status: 'active' }))).toBe(true);
    expect(isLive(sess({ status: 'warm-idle' }))).toBe(true);
    expect(isLive(sess({ status: 'ending' }))).toBe(false);
    expect(isLive(sess({ status: 'cold' }))).toBe(false);
  });
});

describe('sessionProjects', () => {
  it('reads the workspace for a blueprint and the project for a chat', () => {
    expect(sessionProjects(sess({ kind: 'architect', workspace: ['a', 'b'] }))).toEqual(['a', 'b']);
    expect(sessionProjects(sess({ kind: 'architect' }))).toEqual([]);
    expect(sessionProjects(sess({ project: 'p' }))).toEqual(['p']);
    expect(sessionProjects(sess())).toEqual([]);
  });
});
