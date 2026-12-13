import { describe, it, expect, vi, beforeEach } from 'vitest';
import { act, renderHook, waitFor } from '@testing-library/react';
import type { BoardEvent, ChannelModelList } from '../types';

const getModelCatalog = vi.fn();
vi.mock('../api/client', () => ({ api: { getModelCatalog: (...a: unknown[]) => getModelCatalog(...a) } }));

const bus = vi.hoisted(() => ({ handlers: new Set<(e: BoardEvent) => void>(), epoch: 0 }));
vi.mock('./useSSEBus', () => ({
  useSSEBus: () => ({
    subscribe: (pattern: string, fn: (e: BoardEvent) => void) => {
      if (pattern !== 'llm_channel.*') return () => {};
      bus.handlers.add(fn);
      return () => {
        bus.handlers.delete(fn);
      };
    },
    connected: true,
    reconnectEpoch: bus.epoch,
  }),
}));

function emit(data?: Record<string, unknown>) {
  act(() => {
    bus.handlers.forEach((fn) =>
      fn({ type: 'llm_channel.changed', project: '', card_id: '', timestamp: '', data } as BoardEvent),
    );
  });
}

const ENDPOINT: ChannelModelList = {
  source: 'openrouter',
  channel: 'endpoint',
  available: true,
  models: [{ id: 'vendor/model-a', max_tokens: 200000, prompt_price_per_tok: 0, completion_price_per_tok: 0, priced: true }],
};

const CLAUDE_CODE: ChannelModelList = {
  source: 'claude_code',
  channel: 'claude_code',
  available: true,
  models: [{ id: 'opus', max_tokens: 1000000, prompt_price_per_tok: 0, completion_price_per_tok: 0, priced: false, kind: 'alias' }],
};

async function loadHook(enabled = true) {
  const { useModelCatalog } = await import('./useModelCatalog');
  return renderHook(() => useModelCatalog(enabled));
}

describe('useModelCatalog', () => {
  beforeEach(() => {
    vi.resetModules();
    getModelCatalog.mockReset();
    bus.handlers.clear();
    bus.epoch = 0;
  });

  it('asks without a channel and returns the list of the channel the server answered', async () => {
    getModelCatalog.mockResolvedValue(CLAUDE_CODE);
    const { result } = await loadHook();
    await waitFor(() => expect(result.current.channel).toBe('claude_code'));
    expect(result.current.models.map((m) => m.id)).toEqual(['opus']);
    expect(getModelCatalog).toHaveBeenCalledWith();
  });

  it('stays empty when disabled', async () => {
    const { result } = await loadHook(false);
    expect(result.current.models).toEqual([]);
    expect(getModelCatalog).not.toHaveBeenCalled();
  });

  it('returns the empty endpoint list on fetch failure', async () => {
    getModelCatalog.mockRejectedValue(new Error('boom'));
    const { result } = await loadHook();
    await waitFor(() => expect(getModelCatalog).toHaveBeenCalled());
    expect(result.current).toMatchObject({ channel: 'endpoint', models: [] });
  });

  it('refetches on an event naming another mode, not on one naming the same mode or none', async () => {
    getModelCatalog.mockResolvedValueOnce(ENDPOINT).mockResolvedValueOnce(CLAUDE_CODE);
    const { result } = await loadHook();
    await waitFor(() => expect(result.current.channel).toBe('endpoint'));

    emit({ mode: 'endpoint' });
    emit();
    expect(getModelCatalog).toHaveBeenCalledTimes(1);

    emit({ mode: 'claude_code' });
    await waitFor(() => expect(result.current.channel).toBe('claude_code'));
    emit({ mode: 'claude_code' });
    expect(getModelCatalog).toHaveBeenCalledTimes(2);
  });

  it('makes no further request when an answer names another channel than the event did', async () => {
    getModelCatalog.mockResolvedValue(ENDPOINT);
    const { result } = await loadHook();
    await waitFor(() => expect(getModelCatalog).toHaveBeenCalledTimes(1));

    // The agent cannot use Claude Code, so a switch to it still answers endpoint.
    emit({ mode: 'claude_code' });
    await waitFor(() => expect(getModelCatalog).toHaveBeenCalledTimes(2));
    await act(async () => {});
    emit({ mode: 'claude_code' });
    await act(async () => {});
    expect(getModelCatalog).toHaveBeenCalledTimes(2);
    expect(result.current.channel).toBe('endpoint');
  });

  it('keeps the list when a later request fails', async () => {
    getModelCatalog.mockResolvedValueOnce(ENDPOINT).mockRejectedValueOnce(new Error('boom'));
    const { result } = await loadHook();
    await waitFor(() => expect(result.current.channel).toBe('endpoint'));

    emit({ mode: 'claude_code' });
    await waitFor(() => expect(getModelCatalog).toHaveBeenCalledTimes(2));
    await act(async () => {});
    expect(result.current).toBe(ENDPOINT);
  });

  it('asks again on the next event after a failed request, also one naming the mode it asked for', async () => {
    getModelCatalog.mockResolvedValueOnce(ENDPOINT).mockRejectedValueOnce(new Error('boom')).mockResolvedValueOnce(CLAUDE_CODE);
    const { result } = await loadHook();
    await waitFor(() => expect(result.current.channel).toBe('endpoint'));
    emit({ mode: 'claude_code' });
    await waitFor(() => expect(getModelCatalog).toHaveBeenCalledTimes(2));
    await act(async () => {});
    expect(result.current.channel).toBe('endpoint');

    // A usage reading on the new channel fires the same event.
    emit({ mode: 'claude_code' });

    await waitFor(() => expect(result.current.channel).toBe('claude_code'));
    expect(getModelCatalog).toHaveBeenCalledTimes(3);
  });

  it('asks again after a request that a mode change overtook', async () => {
    let answerFirst: (l: ChannelModelList) => void = () => {};
    getModelCatalog
      .mockReturnValueOnce(new Promise<ChannelModelList>((r) => { answerFirst = r; }))
      .mockResolvedValueOnce(CLAUDE_CODE);
    const { result } = await loadHook();
    emit({ mode: 'claude_code' });
    expect(getModelCatalog).toHaveBeenCalledTimes(1);

    await act(async () => answerFirst(ENDPOINT));
    await waitFor(() => expect(result.current.channel).toBe('claude_code'));
    expect(getModelCatalog).toHaveBeenCalledTimes(2);
  });

  it('shows the last answer to a later mount at once and asks again', async () => {
    getModelCatalog.mockResolvedValueOnce(ENDPOINT).mockResolvedValueOnce(CLAUDE_CODE);
    const { useModelCatalog } = await import('./useModelCatalog');
    const first = renderHook(() => useModelCatalog(true));
    await waitFor(() => expect(first.result.current.channel).toBe('endpoint'));
    first.unmount();

    const second = renderHook(() => useModelCatalog(true));
    expect(second.result.current.channel).toBe('endpoint');
    await waitFor(() => expect(second.result.current.channel).toBe('claude_code'));
    expect(getModelCatalog).toHaveBeenCalledTimes(2);
  });

  it('follows a switch back after a switch it missed while no picker was mounted', async () => {
    getModelCatalog.mockResolvedValueOnce(ENDPOINT).mockResolvedValueOnce(CLAUDE_CODE).mockResolvedValueOnce(ENDPOINT);
    const { useModelCatalog } = await import('./useModelCatalog');
    const first = renderHook(() => useModelCatalog(true));
    await waitFor(() => expect(first.result.current.channel).toBe('endpoint'));
    first.unmount();

    const second = renderHook(() => useModelCatalog(true));
    await waitFor(() => expect(second.result.current.channel).toBe('claude_code'));
    emit({ mode: 'endpoint' });
    await waitFor(() => expect(second.result.current.channel).toBe('endpoint'));
    expect(getModelCatalog).toHaveBeenCalledTimes(3);
  });

  it('asks again on an SSE reconnect and follows a switch back after one it missed', async () => {
    getModelCatalog.mockResolvedValueOnce(ENDPOINT).mockResolvedValueOnce(CLAUDE_CODE).mockResolvedValueOnce(ENDPOINT);
    const { result, rerender } = await loadHook();
    await waitFor(() => expect(result.current.channel).toBe('endpoint'));

    bus.epoch = 1;
    rerender();
    await waitFor(() => expect(result.current.channel).toBe('claude_code'));
    emit({ mode: 'endpoint' });
    await waitFor(() => expect(result.current.channel).toBe('endpoint'));
    expect(getModelCatalog).toHaveBeenCalledTimes(3);
  });
});
