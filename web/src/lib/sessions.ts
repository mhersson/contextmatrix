import type { ChatSession, ChatStatus, SessionKind } from '../types';
import { formatCost } from './format';
import {
  NO_PRICE_TOOLTIP,
  SUBSCRIPTION_TOOLTIP,
  UNPRICED_MARK,
  UNPRICED_TOOLTIP,
  sessionCostText,
  sessionSubscriptionUSD,
} from './subscription';

export type SessionsTab = SessionKind | 'playbooks';

/** The `?tab=` value of each Sessions page tab. */
export const SESSIONS_TAB: Record<SessionsTab, string> = { chat: 'chats', architect: 'blueprints', playbooks: 'playbooks' };

export function sessionsTabHref(tab: SessionsTab): string {
  return `/sessions?tab=${SESSIONS_TAB[tab]}`;
}

/** The tab a `?tab=` value names; Chats for a missing or unknown value. */
export function sessionsTab(value: string | null): SessionsTab {
  return (Object.keys(SESSIONS_TAB) as SessionsTab[]).find((t) => SESSIONS_TAB[t] === value) ?? 'chat';
}

export function sessionKind(s: ChatSession): SessionKind {
  return s.kind === 'architect' ? 'architect' : 'chat';
}

export function isLive(s: ChatSession): boolean {
  return s.status === 'active' || s.status === 'warm-idle';
}

export function sessionProjects(s: ChatSession): string[] {
  if (sessionKind(s) === 'architect') return s.workspace ?? [];
  return s.project ? [s.project] : [];
}

/** A blueprint's cost is the architect's recorded spend, never CM's estimate; undefined until recorded. */
export function sessionCostUSD(s: ChatSession): number | undefined {
  return sessionKind(s) === 'architect' ? s.spent_usd : (s.estimated_cost_usd ?? 0);
}

/** The part of a session's cost that is API-equivalent subscription cost; 0 when its cost is unknown. */
export function sessionSubscriptionCostUSD(s: ChatSession): number {
  const total = sessionCostUSD(s);
  if (total === undefined) return 0;
  return sessionSubscriptionUSD({
    total,
    subscription: s.subscription_cost_usd,
    blueprint: sessionKind(s) === 'architect',
    channel: s.llm_channel,
  });
}

/** "no price" stands in for the amount: the session's cost is $0 and leaves out usage that had no price. */
export function sessionNoPrice(s: ChatSession): boolean {
  return s.has_unpriced === true && sessionCostUSD(s) === 0;
}

/**
 * The session cost with its subscription share, by the same rule as the chat pane header, marked + when it
 * leaves out usage with no price. Check sessionNoPrice first: it stands in for a $0 amount.
 */
export function sessionCostLabel(s: ChatSession, fmt: (usd: number) => string): string | undefined {
  const v = sessionCostUSD(s);
  if (v === undefined) return undefined;
  return `${sessionCostText(v, sessionSubscriptionCostUSD(s), fmt)}${s.has_unpriced ? UNPRICED_MARK : ''}`;
}

/** The tooltip of a session's cost cell; undefined for a plain amount. */
export function sessionCostTitle(s: ChatSession): string | undefined {
  if (sessionNoPrice(s)) return NO_PRICE_TOOLTIP;
  const lines = [
    sessionSubscriptionCostUSD(s) > 0 && SUBSCRIPTION_TOOLTIP,
    s.has_unpriced && sessionCostUSD(s) !== undefined && UNPRICED_TOOLTIP,
  ].filter((l): l is string => Boolean(l));
  return lines.length > 0 ? lines.join('\n') : undefined;
}

export function formatSessionCost(s: ChatSession): string {
  return sessionCostLabel(s, formatCost) ?? '-';
}

export function statusDotColor(status: ChatStatus): string {
  switch (status) {
    case 'active':
      return 'var(--green)';
    case 'warm-idle':
      return 'var(--yellow)';
    default:
      return 'var(--grey0)';
  }
}
