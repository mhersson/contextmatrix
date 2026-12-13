import { describe, it, expect, vi, beforeEach } from 'vitest';
import { act, render, renderHook, waitFor } from '@testing-library/react';
import { api } from '../api/client';
import { resetChannelModelsCacheForTests, useChannelModels } from './useChannelModels';
import type { ChannelModelList, LLMChannel } from '../types';

vi.mock('../api/client', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../api/client')>()),
  api: { getChannelModels: vi.fn() },
}));

const getChannelModels = vi.mocked(api.getChannelModels);

function list(channel: LLMChannel, ids: string[], extra: Partial<ChannelModelList> = {}): ChannelModelList {
  return {
    source: channel === 'endpoint' ? 'endpoint' : 'claude_code',
    channel,
    available: true,
    models: ids.map((id) => ({ id, max_tokens: 0, prompt_price_per_tok: 0, completion_price_per_tok: 0, priced: false })),
    ...extra,
  };
}

function ids(l: ChannelModelList | null): string[] | null {
  return l ? l.models.map((m) => m.id) : null;
}

function deferred<T>() {
  let resolve!: (v: T) => void;
  const promise = new Promise<T>((r) => {
    resolve = r;
  });
  return { promise, resolve };
}

describe('useChannelModels', () => {
  beforeEach(() => {
    resetChannelModelsCacheForTests();
    getChannelModels.mockReset();
  });

  it('fetches nothing without a channel', () => {
    const { result } = renderHook(() => useChannelModels(null));
    expect(result.current.list).toBeNull();
    expect(getChannelModels).not.toHaveBeenCalled();
  });

  it('caches an available list per channel', async () => {
    getChannelModels.mockImplementation(async (channel) =>
      channel === 'endpoint' ? list('endpoint', ['z-ai/glm-5.2']) : list('claude_code', ['opus']),
    );

    const first = renderHook(() => useChannelModels('endpoint'));
    expect(first.result.current.list).toBeNull();
    await waitFor(() => expect(ids(first.result.current.list)).toEqual(['z-ai/glm-5.2']));

    const second = renderHook(() => useChannelModels('endpoint'));
    expect(ids(second.result.current.list)).toEqual(['z-ai/glm-5.2']);

    const other = renderHook(() => useChannelModels('claude_code'));
    await waitFor(() => expect(ids(other.result.current.list)).toEqual(['opus']));

    expect(getChannelModels.mock.calls).toEqual([['endpoint'], ['claude_code']]);
  });

  it('shares one request between consumers that mount together', async () => {
    const answer = deferred<ChannelModelList>();
    getChannelModels.mockReturnValue(answer.promise);

    const a = renderHook(() => useChannelModels('endpoint'));
    const b = renderHook(() => useChannelModels('endpoint'));
    await act(async () => answer.resolve(list('endpoint', ['a/one'])));

    expect(ids(a.result.current.list)).toEqual(['a/one']);
    expect(ids(b.result.current.list)).toEqual(['a/one']);
    expect(getChannelModels).toHaveBeenCalledOnce();
  });

  it('does not cache an unavailable list, so a later mount retries and every consumer gets the answer', async () => {
    getChannelModels.mockResolvedValueOnce(list('endpoint', [], { source: 'none', available: false, error: 'no gateway fetch has succeeded yet' }));
    const first = renderHook(() => useChannelModels('endpoint'));
    await waitFor(() => expect(first.result.current.list?.available).toBe(false));
    expect(first.result.current.list?.error).toBe('no gateway fetch has succeeded yet');

    getChannelModels.mockResolvedValueOnce(list('endpoint', ['a/one']));
    const later = renderHook(() => useChannelModels('endpoint'));
    await waitFor(() => expect(ids(later.result.current.list)).toEqual(['a/one']));
    expect(ids(first.result.current.list)).toEqual(['a/one']);
    expect(getChannelModels).toHaveBeenCalledTimes(2);
  });

  it('keeps an unavailable list shown while a later mount retries', async () => {
    getChannelModels.mockResolvedValueOnce(list('endpoint', [], { source: 'none', available: false, error: 'gateway down' }));
    const first = renderHook(() => useChannelModels('endpoint'));
    await waitFor(() => expect(first.result.current.list?.available).toBe(false));

    const retry = deferred<ChannelModelList>();
    getChannelModels.mockReturnValueOnce(retry.promise);
    const later = renderHook(() => useChannelModels('endpoint'));
    expect(getChannelModels).toHaveBeenCalledTimes(2);
    expect(first.result.current.list?.available).toBe(false);
    expect(later.result.current.list?.available).toBe(false);

    await act(async () => retry.resolve(list('endpoint', ['a/one'])));
    expect(ids(first.result.current.list)).toEqual(['a/one']);
  });

  it('retries once for a consumer mounted under one gated on the list while the list is down', async () => {
    let calls = 0;
    getChannelModels.mockImplementation(() => {
      calls++;
      // The cap turns a request loop into a failed count instead of a hang.
      if (calls > 20) return new Promise<ChannelModelList>(() => {});
      return new Promise((resolve) =>
        setTimeout(() => resolve(list('endpoint', [], { source: 'none', available: false, error: 'gateway down' })), 1),
      );
    });
    function Picker() {
      useChannelModels('endpoint');
      return null;
    }
    function Panel() {
      const { list: models } = useChannelModels('endpoint');
      return models ? <Picker /> : null;
    }

    render(<Panel />);
    await act(async () => {
      await new Promise((r) => setTimeout(r, 200));
    });

    expect(getChannelModels).toHaveBeenCalledTimes(2);
  });

  it('drops the answer to a request started before the test reset', async () => {
    const old = deferred<ChannelModelList>();
    getChannelModels.mockReturnValueOnce(old.promise);
    renderHook(() => useChannelModels('endpoint')).unmount();
    resetChannelModelsCacheForTests();

    const fresh = deferred<ChannelModelList>();
    getChannelModels.mockReturnValueOnce(fresh.promise);
    const { result } = renderHook(() => useChannelModels('endpoint'));
    expect(getChannelModels).toHaveBeenCalledTimes(2);

    await act(async () => old.resolve(list('endpoint', ['old'])));
    expect(result.current.list).toBeNull();

    await act(async () => fresh.resolve(list('endpoint', ['new'])));
    expect(ids(result.current.list)).toEqual(['new']);
  });

  it('maps a failed request to an unavailable list with the error, and retries on a later mount', async () => {
    getChannelModels.mockRejectedValueOnce({ error: 'invalid channel', code: 'BAD_REQUEST' });
    const first = renderHook(() => useChannelModels('endpoint'));
    await waitFor(() => expect(first.result.current.list).not.toBeNull());
    expect(first.result.current.list).toMatchObject({ channel: 'endpoint', available: false, error: 'invalid channel', models: [] });

    getChannelModels.mockRejectedValueOnce(new TypeError('Failed to fetch'));
    const later = renderHook(() => useChannelModels('endpoint'));
    await waitFor(() => expect(getChannelModels).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(later.result.current.list?.available).toBe(false));
    expect(later.result.current.list?.error).toBeTruthy();
  });

  it('refresh refetches past the cache and updates every consumer of that channel only', async () => {
    getChannelModels.mockImplementation(async (channel) =>
      channel === 'endpoint' ? list('endpoint', ['a/one']) : list('claude_code', ['opus']),
    );
    const panel = renderHook(() => useChannelModels('endpoint'));
    const picker = renderHook(() => useChannelModels('endpoint'));
    const cc = renderHook(() => useChannelModels('claude_code'));
    await waitFor(() => expect(ids(panel.result.current.list)).toEqual(['a/one']));
    await waitFor(() => expect(ids(cc.result.current.list)).toEqual(['opus']));
    const ccBefore = cc.result.current.list;

    getChannelModels.mockResolvedValueOnce(
      list('endpoint', ['a/one'], {
        models: [{ id: 'a/one', max_tokens: 0, prompt_price_per_tok: 0, completion_price_per_tok: 0, priced: false, blacklisted: true, blacklist_reason: 'no tool calls' }],
      }),
    );
    act(() => panel.result.current.refresh());

    await waitFor(() => expect(picker.result.current.list?.models[0].blacklisted).toBe(true));
    expect(panel.result.current.list?.models[0].blacklist_reason).toBe('no tool calls');
    expect(cc.result.current.list).toBe(ccBefore);
    expect(getChannelModels.mock.calls).toEqual([['endpoint'], ['claude_code'], ['endpoint']]);
  });

  it('refresh during a request fetches again after it, and the later answer wins', async () => {
    const first = deferred<ChannelModelList>();
    const second = deferred<ChannelModelList>();
    getChannelModels.mockReturnValueOnce(first.promise).mockReturnValueOnce(second.promise);

    const { result } = renderHook(() => useChannelModels('endpoint'));
    act(() => result.current.refresh());
    expect(getChannelModels).toHaveBeenCalledOnce();

    await act(async () => first.resolve(list('endpoint', ['before'])));
    expect(getChannelModels).toHaveBeenCalledTimes(2);
    await act(async () => second.resolve(list('endpoint', ['after'])));
    expect(ids(result.current.list)).toEqual(['after']);
  });

  it('keeps an available list on screen while a refresh runs and when it fails', async () => {
    getChannelModels.mockResolvedValueOnce(list('endpoint', ['a/one']));
    const { result } = renderHook(() => useChannelModels('endpoint'));
    await waitFor(() => expect(ids(result.current.list)).toEqual(['a/one']));

    const failing = deferred<ChannelModelList>();
    getChannelModels.mockReturnValueOnce(failing.promise);
    act(() => result.current.refresh());
    expect(ids(result.current.list)).toEqual(['a/one']);

    await act(async () => failing.resolve(list('endpoint', [], { available: false, error: 'gateway down' })));
    expect(result.current.list?.available).toBe(true);
    expect(ids(result.current.list)).toEqual(['a/one']);
  });

  it('follows a channel change', async () => {
    getChannelModels.mockImplementation(async (channel) =>
      channel === 'endpoint' ? list('endpoint', ['a/one']) : list('claude_code', ['opus']),
    );
    const { result, rerender } = renderHook(({ channel }: { channel: LLMChannel | null }) => useChannelModels(channel), {
      initialProps: { channel: 'endpoint' as LLMChannel | null },
    });
    await waitFor(() => expect(ids(result.current.list)).toEqual(['a/one']));

    rerender({ channel: 'claude_code' });
    await waitFor(() => expect(ids(result.current.list)).toEqual(['opus']));

    rerender({ channel: null });
    expect(result.current.list).toBeNull();
  });
});
