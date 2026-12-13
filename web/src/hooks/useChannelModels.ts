import { useCallback, useEffect, useSyncExternalStore } from 'react';
import { api } from '../api/client';
import { errorMessage } from '../lib/errors';
import type { ChannelModelList, LLMChannel } from '../types';

// Module-level so every panel and picker on a channel shares one list and one
// request. Only an available list is a cache hit: a later mount retries any other.
const entries = new Map<LLMChannel, ChannelModelList>();
const inflight = new Set<LLMChannel>();
const stale = new Set<LLMChannel>();
const listeners = new Set<() => void>();

function notify(): void {
  listeners.forEach((l) => l());
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

function unavailable(channel: LLMChannel, error: string): ChannelModelList {
  return { source: 'none', channel, available: false, error, models: [] };
}

// Bumped by the test reset, so an answer to a request from before it is dropped.
let generation = 0;

// Whatever list is shown stays shown while a newer request runs: blanking an
// unavailable one would remount consumers gated on it, and each mount retries.
// An unavailable answer never replaces an available list, as the server keeps
// the last list it loaded.
function load(channel: LLMChannel): void {
  if (inflight.has(channel)) return;
  inflight.add(channel);
  const started = generation;
  api
    .getChannelModels(channel)
    .catch((err: unknown) => unavailable(channel, errorMessage(err, 'The model list could not be loaded.')))
    .then((list) => {
      if (started !== generation) return;
      inflight.delete(channel);
      if (list.available || entries.get(channel)?.available !== true) entries.set(channel, list);
      notify();
      // A refresh asked for mid-request wants an answer from after it.
      if (stale.delete(channel)) load(channel);
    });
}

function refreshChannel(channel: LLMChannel): void {
  if (inflight.has(channel)) {
    stale.add(channel);
    return;
  }
  load(channel);
}

/** Empties the cache; for tests only. */
export function resetChannelModelsCacheForTests(): void {
  generation++;
  entries.clear();
  inflight.clear();
  stale.clear();
  notify();
}

export interface ChannelModelsState {
  /** null with no channel, and while the channel's first answer loads. */
  list: ChannelModelList | null;
  /** Refetches past the cache and updates every consumer of the channel. */
  refresh: () => void;
}

/** One channel's model list (GET /api/models?channel=); a failed request reads as unavailable. */
export function useChannelModels(channel: LLMChannel | null): ChannelModelsState {
  const list = useSyncExternalStore(subscribe, () => (channel ? (entries.get(channel) ?? null) : null));
  useEffect(() => {
    if (channel && entries.get(channel)?.available !== true) load(channel);
  }, [channel]);
  const refresh = useCallback(() => {
    if (channel) refreshChannel(channel);
  }, [channel]);
  return { list, refresh };
}
