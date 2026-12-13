import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { renderHook, act, waitFor } from '@testing-library/react';
import type { ChatMessage } from '../types';
import { useChatStream } from './useChatStream';

const listChatMessagesMock = vi.fn<(id: string, since: number, limit: number) => Promise<{ messages: ChatMessage[] }>>();
const listChatMessagesTailMock = vi.fn<(id: string, limit: number) => Promise<{ messages: ChatMessage[] }>>();
const listChatMessagesBeforeMock = vi.fn<(id: string, beforeSeq: number, limit: number) => Promise<{ messages: ChatMessage[] }>>();

vi.mock('../api/client', () => ({
  api: {
    listChatMessages: (...args: Parameters<typeof listChatMessagesMock>) => listChatMessagesMock(...args),
    listChatMessagesTail: (...args: Parameters<typeof listChatMessagesTailMock>) => listChatMessagesTailMock(...args),
    listChatMessagesBefore: (...args: Parameters<typeof listChatMessagesBeforeMock>) => listChatMessagesBeforeMock(...args),
  },
}));

interface MockEventSourceLike {
  onopen?: () => void;
  onmessage?: (e: { data: string }) => void;
  onerror?: () => void;
  close(): void;
  url: string;
}

const instances: MockEventSourceLike[] = [];

class MockES {
  url: string;
  onopen?: () => void;
  onmessage?: (e: { data: string }) => void;
  onerror?: () => void;
  listeners: Record<string, EventListener[]> = {};
  constructor(url: string) {
    this.url = url;
    instances.push(this);
    queueMicrotask(() => this.onopen?.());
  }
  addEventListener(type: string, listener: EventListener) {
    (this.listeners[type] ??= []).push(listener);
  }
  emit(type: string, data: unknown) {
    for (const l of this.listeners[type] ?? []) {
      l({ data: JSON.stringify(data) } as unknown as Event);
    }
  }
  close() {}
}

function makeMessage(seq: number, role = 'user', content = `m${seq}`): ChatMessage {
  return {
    id: seq,
    session_id: 'S1',
    seq,
    role,
    content,
    created_at: `2026-05-14T00:00:${String(seq % 60).padStart(2, '0')}Z`,
  } as ChatMessage;
}

describe('useChatStream', () => {
  beforeEach(() => {
    (globalThis as unknown as { EventSource: typeof MockES }).EventSource = MockES;
    instances.length = 0;
    listChatMessagesMock.mockReset();
    listChatMessagesMock.mockResolvedValue({ messages: [] });
    listChatMessagesTailMock.mockReset();
    listChatMessagesTailMock.mockResolvedValue({ messages: [] });
    listChatMessagesBeforeMock.mockReset();
    listChatMessagesBeforeMock.mockResolvedValue({ messages: [] });
  });
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it('connects and reports connected=true', async () => {
    const { result } = renderHook(() => useChatStream('S1'));
    await waitFor(() => expect(result.current.connected).toBe(true));
    expect(instances).toHaveLength(1);
    expect(instances[0].url).toContain('/api/chats/S1/stream');
    expect(instances[0].url).toContain('since_seq=0');
  });

  it('appends incoming messages to logs', async () => {
    const { result } = renderHook(() => useChatStream('S1'));
    await waitFor(() => expect(result.current.connected).toBe(true));
    act(() => {
      instances[0].onmessage?.({ data: JSON.stringify({ seq: 1, role: 'user', content: 'hi' }) });
    });
    await waitFor(() => expect(result.current.logs).toHaveLength(1));
    expect(result.current.logs[0].content).toBe('hi');
    expect(result.current.logs[0].type).toBe('user');
    expect(result.current.logs[0].seq).toBe(1);
  });

  it('maps assistant_text role to text type', async () => {
    const { result } = renderHook(() => useChatStream('S1'));
    await waitFor(() => expect(result.current.connected).toBe(true));
    act(() => {
      instances[0].onmessage?.({ data: JSON.stringify({ seq: 2, role: 'assistant_text', content: 'hello' }) });
    });
    await waitFor(() => expect(result.current.logs).toHaveLength(1));
    expect(result.current.logs[0].type).toBe('text');
  });

  it('ignores malformed payloads', async () => {
    const { result } = renderHook(() => useChatStream('S1'));
    await waitFor(() => expect(result.current.connected).toBe(true));
    act(() => {
      instances[0].onmessage?.({ data: 'not-json' });
    });
    expect(result.current.logs).toHaveLength(0);
  });

  it('bootstraps the NEWEST page before subscribing SSE and reports hasMore', async () => {
    // A long session: the newest page starts at seq 21, so history remains.
    listChatMessagesTailMock.mockResolvedValue({
      messages: Array.from({ length: 10 }, (_, i) => makeMessage(21 + i)),
    });

    const { result } = renderHook(() => useChatStream('S1'));
    await waitFor(() => expect(result.current.logs).toHaveLength(10));

    expect(listChatMessagesTailMock).toHaveBeenCalledWith('S1', 200);
    expect(result.current.logs[0].seq).toBe(21);
    expect(result.current.logs[9].seq).toBe(30);
    expect(result.current.hasMore).toBe(true);

    // SSE subscribes with since_seq=30 so it only delivers strictly newer events.
    await waitFor(() => expect(instances).toHaveLength(1));
    expect(instances[0].url).toContain('since_seq=30');
  });

  it('reports hasMore=false when the bootstrap page starts at seq 1', async () => {
    listChatMessagesTailMock.mockResolvedValue({
      messages: [makeMessage(1), makeMessage(2)],
    });

    const { result } = renderHook(() => useChatStream('S1'));
    await waitFor(() => expect(result.current.logs).toHaveLength(2));

    expect(result.current.hasMore).toBe(false);
  });

  it('dedups SSE events whose seq is <= last bootstrap seq', async () => {
    listChatMessagesTailMock.mockResolvedValue({
      messages: [makeMessage(1, 'user', 'past1'), makeMessage(2, 'assistant_text', 'past2')],
    });

    const { result } = renderHook(() => useChatStream('S1'));
    await waitFor(() => expect(result.current.connected).toBe(true));

    act(() => {
      // SSE replays seq=2 (already in bootstrap) and delivers a fresh seq=3.
      instances[0].onmessage?.({ data: JSON.stringify({ seq: 2, role: 'assistant_text', content: 'past2-dup' }) });
      instances[0].onmessage?.({ data: JSON.stringify({ seq: 3, role: 'assistant_text', content: 'new3' }) });
    });

    await waitFor(() => expect(result.current.logs).toHaveLength(3));
    expect(result.current.logs.map((l) => l.content)).toEqual(['past1', 'past2', 'new3']);
  });

  it('continues with SSE only when bootstrap fetch fails', async () => {
    listChatMessagesTailMock.mockRejectedValue(new Error('boom'));

    const { result } = renderHook(() => useChatStream('S1'));
    await waitFor(() => expect(result.current.connected).toBe(true));

    act(() => {
      instances[0].onmessage?.({ data: JSON.stringify({ seq: 1, role: 'user', content: 'hi' }) });
    });
    await waitFor(() => expect(result.current.logs).toHaveLength(1));
    expect(result.current.hasMore).toBe(false);
  });

  it('loadOlder pages backward, prepends in order, and exhausts at seq 1', async () => {
    listChatMessagesTailMock.mockResolvedValue({
      messages: Array.from({ length: 10 }, (_, i) => makeMessage(21 + i)),
    });
    const { result } = renderHook(() => useChatStream('S1'));
    await waitFor(() => expect(result.current.hasMore).toBe(true));

    listChatMessagesBeforeMock.mockResolvedValueOnce({
      messages: Array.from({ length: 10 }, (_, i) => makeMessage(11 + i)),
    });
    await act(async () => {
      await result.current.loadOlder();
    });

    expect(listChatMessagesBeforeMock).toHaveBeenCalledWith('S1', 21, 200);
    expect(result.current.logs.map((l) => l.seq)).toEqual(
      Array.from({ length: 20 }, (_, i) => 11 + i),
    );
    expect(result.current.hasMore).toBe(true);

    listChatMessagesBeforeMock.mockResolvedValueOnce({
      messages: Array.from({ length: 10 }, (_, i) => makeMessage(1 + i)),
    });
    await act(async () => {
      await result.current.loadOlder();
    });

    expect(listChatMessagesBeforeMock).toHaveBeenLastCalledWith('S1', 11, 200);
    expect(result.current.logs).toHaveLength(30);
    expect(result.current.logs[0].seq).toBe(1);
    expect(result.current.hasMore).toBe(false);

    // Exhausted: further calls never hit the API.
    const calls = listChatMessagesBeforeMock.mock.calls.length;
    await act(async () => {
      await result.current.loadOlder();
    });
    expect(listChatMessagesBeforeMock.mock.calls.length).toBe(calls);
  });

  it('discards a stale loadOlder page after an A→B→A session swap', async () => {
    listChatMessagesTailMock.mockResolvedValue({
      messages: Array.from({ length: 10 }, (_, i) => makeMessage(21 + i)),
    });
    const { result, rerender } = renderHook(
      ({ id }: { id: string }) => useChatStream(id),
      { initialProps: { id: 'S1' } },
    );
    await waitFor(() => expect(result.current.hasMore).toBe(true));

    // Start a page fetch for the FIRST S1 lifetime and keep it pending.
    let resolveStale: (v: { messages: ChatMessage[] }) => void = () => {};
    listChatMessagesBeforeMock.mockReturnValueOnce(
      new Promise((resolve) => {
        resolveStale = resolve;
      }),
    );
    let stale: Promise<void> = Promise.resolve();
    act(() => {
      stale = result.current.loadOlder();
    });

    // Swap away and back - same session ID, new stream lifetime.
    rerender({ id: 'S2' });
    rerender({ id: 'S1' });
    await waitFor(() => expect(result.current.logs).toHaveLength(10));

    // The stale page resolves now; it must be discarded entirely.
    await act(async () => {
      resolveStale({ messages: Array.from({ length: 10 }, (_, i) => makeMessage(11 + i)) });
      await stale;
    });

    expect(result.current.logs.map((l) => l.seq)).toEqual(
      Array.from({ length: 10 }, (_, i) => 21 + i),
    );
    // And it must not have unlocked or corrupted paging: the next loadOlder
    // still pages from seq 21.
    listChatMessagesBeforeMock.mockResolvedValueOnce({
      messages: Array.from({ length: 10 }, (_, i) => makeMessage(11 + i)),
    });
    await act(async () => {
      await result.current.loadOlder();
    });
    expect(listChatMessagesBeforeMock).toHaveBeenLastCalledWith('S1', 21, 200);
    expect(result.current.logs).toHaveLength(20);
  });

  it('flips hasMore off when the ring cannot hold a full history page', async () => {
    listChatMessagesTailMock.mockResolvedValue({
      messages: Array.from({ length: 10 }, (_, i) => makeMessage(21 + i)),
    });
    // Test-seam capacity 15: bootstrap fills 10, leaving room for only 5.
    const { result } = renderHook(() => useChatStream('S1', 15));
    await waitFor(() => expect(result.current.hasMore).toBe(true));

    listChatMessagesBeforeMock.mockResolvedValueOnce({
      messages: Array.from({ length: 10 }, (_, i) => makeMessage(11 + i)),
    });
    await act(async () => {
      await result.current.loadOlder();
    });

    // Only the NEWEST 5 batch rows (16..20) fit - transcript stays
    // contiguous - and hasMore flips off so the UI stops offering deeper
    // history (it stays server-side).
    expect(result.current.logs.map((l) => l.seq)).toEqual(
      Array.from({ length: 15 }, (_, i) => 16 + i),
    );
    expect(result.current.hasMore).toBe(false);
  });

  it('serializes concurrent loadOlder calls to one in-flight fetch', async () => {
    listChatMessagesTailMock.mockResolvedValue({
      messages: [makeMessage(21), makeMessage(22)],
    });
    const { result } = renderHook(() => useChatStream('S1'));
    await waitFor(() => expect(result.current.hasMore).toBe(true));

    let resolveFetch: (v: { messages: ChatMessage[] }) => void = () => {};
    listChatMessagesBeforeMock.mockReturnValueOnce(
      new Promise((resolve) => {
        resolveFetch = resolve;
      }),
    );

    let first: Promise<void> = Promise.resolve();
    let second: Promise<void> = Promise.resolve();
    act(() => {
      first = result.current.loadOlder();
      second = result.current.loadOlder();
    });
    await waitFor(() => expect(result.current.loadingOlder).toBe(true));

    await act(async () => {
      resolveFetch({ messages: [makeMessage(20)] });
      await Promise.all([first, second]);
    });

    expect(listChatMessagesBeforeMock).toHaveBeenCalledTimes(1);
  });

  it('preserves divider and rehydration fields across a history page boundary', async () => {
    listChatMessagesTailMock.mockResolvedValue({
      messages: [makeMessage(10, 'assistant_text', 'after-clear')],
    });
    const { result } = renderHook(() => useChatStream('S1'));
    await waitFor(() => expect(result.current.logs).toHaveLength(1));

    listChatMessagesBeforeMock.mockResolvedValueOnce({
      messages: [
        { ...makeMessage(8, 'user', 'old'), rehydration_phase: true },
        { ...makeMessage(9, 'system', 'Context cleared'), kind: 'divider' },
      ] as ChatMessage[],
    });
    await act(async () => {
      await result.current.loadOlder();
    });

    expect(result.current.logs.map((l) => l.seq)).toEqual([8, 9, 10]);
    expect(result.current.logs[0].rehydration_phase).toBe(true);
    expect(result.current.logs[1].kind).toBe('divider');
  });

  it('maps tool_result and tool_result_summary roles to the tool_result type', async () => {
    listChatMessagesTailMock.mockResolvedValue({
      messages: [
        makeMessage(1, 'tool_result', 'raw output'),
        makeMessage(2, 'tool_result_summary', 'summarized output'),
      ],
    });
    const { result } = renderHook(() => useChatStream('S1'));
    await waitFor(() => expect(result.current.logs).toHaveLength(2));

    expect(result.current.logs.every((l) => l.type === 'tool_result')).toBe(true);
  });

  it('coalesces a synchronous SSE burst into at most two commits', async () => {
    let renders = 0;
    const { result } = renderHook(() => {
      renders++;
      return useChatStream('S1');
    });
    await waitFor(() => expect(result.current.connected).toBe(true));
    const rendersBefore = renders;

    act(() => {
      for (let seq = 1; seq <= 5; seq++) {
        instances[0].onmessage?.({ data: JSON.stringify({ seq, role: 'user', content: `m${seq}` }) });
      }
    });

    await waitFor(() => expect(result.current.logs).toHaveLength(5));
    // The ring buffer's 50 ms coalescing window publishes the burst as one
    // notification (a second commit may come from unrelated state).
    expect(renders - rendersBefore).toBeLessThanOrEqual(2);
  });

  it('parses assistant_working fields from session_updated events', async () => {
    const { result } = renderHook(() => useChatStream('S1'));
    await waitFor(() => expect(result.current.connected).toBe(true));

    act(() => {
      (instances[0] as unknown as MockES).emit('session_updated', {
        assistant_working: true,
        assistant_working_since: '2026-07-24T10:00:00Z',
      });
    });
    await waitFor(() => expect(result.current.sessionUpdate?.assistant_working).toBe(true));
    expect(result.current.sessionUpdate?.assistant_working_since).toBe('2026-07-24T10:00:00Z');

    act(() => {
      (instances[0] as unknown as MockES).emit('session_updated', { assistant_working: false });
    });
    await waitFor(() => expect(result.current.sessionUpdate?.assistant_working).toBe(false));
  });

  it('parses the subscription cost from session_updated events', async () => {
    const { result } = renderHook(() => useChatStream('S1'));
    await waitFor(() => expect(result.current.connected).toBe(true));
    act(() => {
      (instances[0] as unknown as MockES).emit('session_updated', { estimated_cost_usd: 0.9, subscription_cost_usd: 0.6 });
    });
    await waitFor(() => expect(result.current.sessionUpdate?.subscription_cost_usd).toBe(0.6));
  });

  it('carries has_unpriced from session_updated events and keeps it across later updates', async () => {
    const { result } = renderHook(() => useChatStream('S1'));
    await waitFor(() => expect(result.current.connected).toBe(true));
    const es = instances[0] as unknown as MockES;

    act(() => es.emit('session_updated', { estimated_cost_usd: 0.2 }));
    await waitFor(() => expect(result.current.sessionUpdate?.estimated_cost_usd).toBe(0.2));
    expect(result.current.sessionUpdate?.has_unpriced).toBeUndefined();

    act(() => es.emit('session_updated', { prompt_tokens: 10, has_unpriced: true }));
    await waitFor(() => expect(result.current.sessionUpdate?.has_unpriced).toBe(true));

    // The server omits the flag when false; a later update without it keeps it set.
    act(() => es.emit('session_updated', { prompt_tokens: 20 }));
    await waitFor(() => expect(result.current.sessionUpdate?.prompt_tokens).toBe(20));
    expect(result.current.sessionUpdate?.has_unpriced).toBe(true);
  });

  it('ignores a has_unpriced that is not a boolean', async () => {
    const { result } = renderHook(() => useChatStream('S1'));
    await waitFor(() => expect(result.current.connected).toBe(true));
    act(() => (instances[0] as unknown as MockES).emit('session_updated', { prompt_tokens: 5, has_unpriced: 'yes' }));
    await waitFor(() => expect(result.current.sessionUpdate?.prompt_tokens).toBe(5));
    expect(result.current.sessionUpdate?.has_unpriced).toBeUndefined();
  });

  describe('usage limit', () => {
    const LIMIT = { window: 'five_hour', resets_at: '2026-11-12T13:00:00Z' };
    let seq = 0;
    const row = (es: MockES, role: string) =>
      act(() => {
        seq += 1;
        es.onmessage?.({ data: JSON.stringify({ seq, role, content: `${role} ${seq}` }) });
      });

    async function limited(id = 'S1') {
      seq = 0;
      const hook = renderHook(({ sid }) => useChatStream(sid), { initialProps: { sid: id } });
      await waitFor(() => expect(hook.result.current.connected).toBe(true));
      expect(hook.result.current.usageLimit).toBeNull();
      const es = instances[instances.length - 1] as unknown as MockES;
      row(es, 'system');
      act(() => es.emit('session_updated', { usage_limit: LIMIT }));
      await waitFor(() => expect(hook.result.current.usageLimit).toEqual(LIMIT));
      return { ...hook, es };
    }

    it('outlives a trailing assistant row from the stopped turn and later session updates', async () => {
      const { result, es } = await limited();
      row(es, 'assistant_text');
      row(es, 'tool_call');
      act(() => es.emit('session_updated', { assistant_working: false }));
      await waitFor(() => expect(result.current.logs).toHaveLength(3));
      expect(result.current.usageLimit).toEqual(LIMIT);
      expect(result.current.sessionUpdate).not.toHaveProperty('usage_limit');
    });

    it.each(['assistant_text', 'assistant_thinking', 'tool_call'])(
      'clears on %s after a message the person sent past the banner',
      async (role) => {
        const { result, es } = await limited();
        row(es, 'user');
        await waitFor(() => expect(result.current.logs).toHaveLength(2));
        expect(result.current.usageLimit).toEqual(LIMIT);
        row(es, role);
        await waitFor(() => expect(result.current.usageLimit).toBeNull());
      },
    );

    it('keeps the banner through rows that are not assistant output', async () => {
      const { result, es } = await limited();
      row(es, 'user');
      row(es, 'system');
      row(es, 'tool_result');
      await waitFor(() => expect(result.current.logs).toHaveLength(4));
      expect(result.current.usageLimit).toEqual(LIMIT);
    });

    it('resets on a session switch, and a new session needs its own message before output clears', async () => {
      const { result, rerender } = await limited();
      rerender({ sid: 'S2' });
      await waitFor(() => expect(result.current.usageLimit).toBeNull());
      await waitFor(() => expect(result.current.connected).toBe(true));
      const es2 = instances[instances.length - 1] as unknown as MockES;
      seq = 0;
      row(es2, 'user');
      act(() => es2.emit('session_updated', { usage_limit: LIMIT }));
      await waitFor(() => expect(result.current.usageLimit).toEqual(LIMIT));
      // The message came before this banner, so the reply to it is the stopped turn's trailing output.
      row(es2, 'assistant_text');
      await waitFor(() => expect(result.current.logs).toHaveLength(2));
      expect(result.current.usageLimit).toEqual(LIMIT);
    });
  });

  it('keeps a usage limit with no reset time', async () => {
    const { result } = renderHook(() => useChatStream('S1'));
    await waitFor(() => expect(result.current.connected).toBe(true));
    act(() => {
      (instances[0] as unknown as MockES).emit('session_updated', { usage_limit: {} });
    });
    await waitFor(() => expect(result.current.usageLimit).toEqual({}));
  });

  it('hands blueprint frames to their listeners and keeps them out of the transcript', async () => {
    listChatMessagesTailMock.mockResolvedValue({ messages: [makeMessage(1), makeMessage(2)] });
    const { result } = renderHook(() => useChatStream('S1'));
    await waitFor(() => expect(result.current.connected).toBe(true));
    const frames: string[] = [];
    const unsubscribe = result.current.subscribeBlueprint((frame) => frames.push(frame));

    act(() => {
      instances[0].onmessage?.({ data: JSON.stringify({ seq: 0, role: '', content: '{"type":"snapshot"}', kind: 'blueprint' }) });
      instances[0].onmessage?.({ data: JSON.stringify({ seq: 3, role: 'assistant_text', content: 'm3' }) });
    });
    await waitFor(() => expect(result.current.logs).toHaveLength(3));
    expect(result.current.logs.map((l) => l.content)).toEqual(['m1', 'm2', 'm3']);
    expect(frames).toEqual(['{"type":"snapshot"}']);

    unsubscribe();
    act(() => {
      instances[0].onmessage?.({ data: JSON.stringify({ seq: 0, role: '', content: '{"type":"draft"}', kind: 'blueprint' }) });
    });
    expect(frames).toHaveLength(1);
  });

  it('drops blueprint frames nobody listens to and takes the next transcript event', async () => {
    const { result } = renderHook(() => useChatStream('S1'));
    await waitFor(() => expect(result.current.connected).toBe(true));

    act(() => {
      instances[0].onmessage?.({ data: JSON.stringify({ seq: 0, role: '', content: '{"type":"snapshot"}', kind: 'blueprint' }) });
      instances[0].onmessage?.({ data: JSON.stringify({ seq: 1, role: 'user', content: 'hi' }) });
    });
    await waitFor(() => expect(result.current.logs).toHaveLength(1));
    expect(result.current.logs[0]).toMatchObject({ seq: 1, content: 'hi' });
  });

  it('counts every stream open, per session', async () => {
    const { result, rerender } = renderHook(({ id }) => useChatStream(id), { initialProps: { id: 'S1' } });
    await waitFor(() => expect(result.current.connection).toBe(1));
    vi.useFakeTimers();
    act(() => {
      instances[0].onerror?.();
      vi.advanceTimersByTime(1000);
    });
    vi.useRealTimers();
    await waitFor(() => expect(result.current.connection).toBe(2));

    rerender({ id: 'S2' });
    expect(result.current.connection).toBe(0);
    await waitFor(() => expect(result.current.connection).toBe(1));
  });

  it('reconnects from the last transcript seq whatever blueprint frames came after it', async () => {
    listChatMessagesTailMock.mockResolvedValue({ messages: [makeMessage(1), makeMessage(2)] });
    const { result } = renderHook(() => useChatStream('S1'));
    await waitFor(() => expect(result.current.connected).toBe(true));
    act(() => {
      instances[0].onmessage?.({ data: JSON.stringify({ seq: 3, role: 'assistant_text', content: 'm3' }) });
      instances[0].onmessage?.({ data: JSON.stringify({ seq: 0, role: '', content: '{"type":"snapshot"}', kind: 'blueprint' }) });
    });
    vi.useFakeTimers();
    act(() => {
      instances[0].onerror?.();
      vi.advanceTimersByTime(1000);
    });
    vi.useRealTimers();
    expect(instances[1].url).toContain('since_seq=3');
  });
});
