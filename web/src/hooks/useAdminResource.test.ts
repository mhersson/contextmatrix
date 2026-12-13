import { describe, it, expect, vi, beforeEach } from 'vitest';
import { act, renderHook } from '@testing-library/react';
import { useAdminResource } from './useAdminResource';

interface Deferred {
  resolve: (value: string) => void;
  reject: (err: unknown) => void;
}

const fetcher = vi.fn<() => Promise<string>>();
let pending: Deferred[] = [];

beforeEach(() => {
  pending = [];
  fetcher.mockReset();
  fetcher.mockImplementation(() => new Promise<string>((resolve, reject) => pending.push({ resolve, reject })));
});

function renderResource() {
  return renderHook(() => useAdminResource(fetcher, 'initial', 'Failed to load.'));
}

describe('useAdminResource - overlapping fetches', () => {
  it('an older refetch that answers last does not overwrite a newer one', async () => {
    const { result } = renderResource();
    await act(async () => pending[0].resolve('first'));
    act(() => {
      void result.current.refetch();
    });
    act(() => {
      void result.current.refetch();
    });
    expect(pending).toHaveLength(3);

    await act(async () => pending[2].resolve('newest'));
    await act(async () => pending[1].resolve('older'));

    expect(result.current.items).toBe('newest');
  });

  it('an older failure that answers last sets no list error', async () => {
    const { result } = renderResource();
    await act(async () => pending[0].resolve('first'));
    act(() => {
      void result.current.refetch();
    });
    act(() => {
      void result.current.refetch();
    });

    await act(async () => pending[2].resolve('newest'));
    await act(async () => pending[1].reject({ code: 'INTERNAL_ERROR', error: 'boom' }));

    expect(result.current.listError).toBeNull();
    expect(result.current.items).toBe('newest');
  });

  it('stays loading until the newest fetch answers, not the first load', async () => {
    const { result } = renderResource();
    act(() => {
      void result.current.refetch();
    });

    await act(async () => pending[0].resolve('first'));
    expect(result.current.loading).toBe(true);
    expect(result.current.items).toBe('initial');

    await act(async () => pending[1].resolve('second'));
    expect(result.current.loading).toBe(false);
    expect(result.current.items).toBe('second');
  });

  it('a refresh started after a refetch wins over it, whichever answers last', async () => {
    const { result } = renderResource();
    await act(async () => pending[0].resolve('first'));
    act(() => {
      void result.current.refetch();
    });
    act(() => {
      void result.current.refresh('Failed to reload.');
    });

    await act(async () => pending[2].resolve('refreshed'));
    await act(async () => pending[1].resolve('refetched'));

    expect(result.current.items).toBe('refreshed');
  });

  it('an older refresh that answers last does not overwrite a newer refetch', async () => {
    const { result } = renderResource();
    await act(async () => pending[0].resolve('first'));
    act(() => {
      void result.current.refresh('Failed to reload.');
    });
    act(() => {
      void result.current.refetch();
    });

    await act(async () => pending[2].resolve('refetched'));
    await act(async () => pending[1].resolve('refreshed'));

    expect(result.current.items).toBe('refetched');
  });

  it('setItems still wins over a fetch in flight when it was called', async () => {
    const { result } = renderResource();
    await act(async () => pending[0].resolve('first'));
    act(() => {
      void result.current.refetch();
    });

    act(() => result.current.setItems('set'));
    await act(async () => pending[1].resolve('fetched'));

    expect(result.current.items).toBe('set');
  });
});
