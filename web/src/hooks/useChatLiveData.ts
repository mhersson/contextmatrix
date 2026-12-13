import { useSyncExternalStore } from 'react';

export interface ChatLiveData {
  contextTokens?: number;
  contextTokensUpdatedAt?: string;
  model?: string;
  estimatedCostUsd?: number;
  /** The part of the session's cost that is API-equivalent subscription cost, from CM's session record. */
  subscriptionCostUsd?: number;
  /** The session's LLM channel (`endpoint` | `claude_code`). */
  llmChannel?: string;
  /** The session had usage with no price, which its cost leaves out. */
  hasUnpriced?: boolean;
  promptTokens?: number;
  completionTokens?: number;
  cacheReadTokens?: number;
  cacheCreationTokens?: number;
  /** A blueprint's spend as the architect recorded it (the view's cost.spent_usd); only a blueprint pane writes it. */
  blueprintSpentUsd?: number;
  /** A blueprint's mode as the architect holds it (the view's mode); only a blueprint pane writes it. */
  blueprintMode?: string;
  /** Whether a blueprint's view runs in plain language; only a blueprint pane writes it. */
  blueprintPlainLanguage?: boolean;
  /** Whether a blueprint's view runs unattended; only a blueprint pane writes it. */
  blueprintUnattended?: boolean;
}

// Module-level store. Acceptable for a small read-by-PaneHeader / written-by-
// ChatThread signal that doesn't fit cleanly inside useChatLayout (which owns
// layout state). Avoids prop-drilling live transcript metadata through
// ChatLayout → ChatPane → PaneHeader.
const store: Map<string, ChatLiveData> = new Map();
const subscribers: Set<() => void> = new Set();

function notify(): void {
  subscribers.forEach((s) => s());
}

function shallowEqualLive(a: ChatLiveData | undefined, b: ChatLiveData): boolean {
  if (!a) return false;
  return (
    a.contextTokens === b.contextTokens &&
    a.contextTokensUpdatedAt === b.contextTokensUpdatedAt &&
    a.model === b.model &&
    a.estimatedCostUsd === b.estimatedCostUsd &&
    a.subscriptionCostUsd === b.subscriptionCostUsd &&
    a.llmChannel === b.llmChannel &&
    a.hasUnpriced === b.hasUnpriced &&
    a.promptTokens === b.promptTokens &&
    a.completionTokens === b.completionTokens &&
    a.cacheReadTokens === b.cacheReadTokens &&
    a.cacheCreationTokens === b.cacheCreationTokens &&
    a.blueprintSpentUsd === b.blueprintSpentUsd &&
    a.blueprintMode === b.blueprintMode &&
    a.blueprintPlainLanguage === b.blueprintPlainLanguage &&
    a.blueprintUnattended === b.blueprintUnattended
  );
}

export function setChatLiveData(chatId: string, partial: ChatLiveData): void {
  const prev = store.get(chatId);
  const next: ChatLiveData = { ...(prev ?? {}), ...partial };
  if (shallowEqualLive(prev, next)) return;
  store.set(chatId, next);
  notify();
}

export function clearChatLiveData(chatId: string): void {
  if (!store.has(chatId)) return;
  store.delete(chatId);
  notify();
}

export function subscribeChatLiveData(callback: () => void): () => void {
  subscribers.add(callback);
  return () => {
    subscribers.delete(callback);
  };
}

export function useChatLiveData(chatId: string | null | undefined): ChatLiveData | undefined {
  return useSyncExternalStore(
    subscribeChatLiveData,
    () => (chatId ? store.get(chatId) : undefined),
    () => undefined,
  );
}
