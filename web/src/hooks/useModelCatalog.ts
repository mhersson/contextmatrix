import { useEffect, useSyncExternalStore } from 'react';
import { api } from '../api/client';
import type { ChannelModelList, LLMChannel } from '../types';
import { useSSEBus } from './useSSEBus';

const EMPTY: ChannelModelList = { source: 'none', channel: 'endpoint', available: false, models: [] };

// Module-level so CardPanel and CreateCardPanel, which can be mounted together,
// share one list and one request. The server decides the channel, so an
// answer is filed under the channel it names.
const entries = new Map<LLMChannel, ChannelModelList>();
let answered: LLMChannel | null = null;
let inflight = false;
let stale = false;
// The global mode the list matches: seeded by the first answer after a mount
// or reconnect, else by the first event. Usage readings fire the same event
// without a switch.
let seenMode: string | null = null;
const listeners = new Set<() => void>();

function subscribeStore(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

function snapshot(): ChannelModelList {
  return (answered === null ? undefined : entries.get(answered)) ?? EMPTY;
}

// A failed request keeps the list shown: the empty list (free text) until
// something has answered. It also forgets the mode, so the next event asks again.
function load(): void {
  if (inflight) return;
  inflight = true;
  api
    .getModelCatalog()
    .then(
      (list) => {
        entries.set(list.channel, list);
        answered = list.channel;
        seenMode ??= list.channel;
        listeners.forEach((l) => l());
      },
      () => {
        seenMode = null;
      },
    )
    .finally(() => {
      inflight = false;
      // A switch seen mid-request wants an answer from after it.
      if (stale) {
        stale = false;
        load();
      }
    });
}

function onChannelEvent(mode: unknown): void {
  if (typeof mode !== 'string' || mode === seenMode) return;
  seenMode = mode;
  if (inflight) stale = true;
  else load();
}

/**
 * The model list for the card pin pickers: GET /api/models, the list of the
 * channel card runs use. Every mount asks again, since the channel can switch
 * while no picker is mounted, and shows the last answer meanwhile. An LLM
 * channel event naming a mode other than the last one seen asks again too.
 * Agent backend only (`enabled`).
 */
export function useModelCatalog(enabled: boolean): ChannelModelList {
  const list = useSyncExternalStore(subscribeStore, snapshot);
  const { subscribe, reconnectEpoch } = useSSEBus();

  useEffect(() => {
    if (!enabled) return;
    // A switch made while nothing listened is unknown; let this answer re-seed the mode.
    seenMode = null;
    load();
  }, [enabled, reconnectEpoch]);

  useEffect(() => {
    if (!enabled) return;
    return subscribe('llm_channel.*', (e) => onChannelEvent(e.data?.mode));
  }, [enabled, subscribe]);

  return list;
}
