import { describe, it, expect, vi, beforeEach } from 'vitest';
import { act, renderHook, waitFor } from '@testing-library/react';
import { api } from '../api/client';
import { useModelRows } from './useModelRows';
import type { ModelRowsResponse } from '../types';

vi.mock('../api/client', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../api/client')>()),
  api: { getModelRows: vi.fn() },
}));

const getModelRows = vi.mocked(api.getModelRows);

function response(coder: string[]): ModelRowsResponse {
  return {
    rows: { endpoint: { coder: { models: coder } }, claude_code: {} },
    defaults: { endpoint: { model: '' }, claude_code: { model: '', effort: '' } },
    channels: ['endpoint'],
  };
}

describe('useModelRows', () => {
  beforeEach(() => {
    getModelRows.mockReset();
  });

  it('loads the global rows', async () => {
    getModelRows.mockResolvedValue(response(['z-ai/glm-5.2']));
    const { result } = renderHook(() => useModelRows());
    expect(result.current.response).toBeNull();

    await waitFor(() => expect(result.current.response).not.toBeNull());
    expect(result.current.response?.rows.endpoint.coder?.models).toEqual(['z-ai/glm-5.2']);
    expect(result.current.listError).toBeNull();
  });

  it('reports a failed load as the list error', async () => {
    getModelRows.mockRejectedValue({ error: 'failed to read model rows', code: 'INTERNAL_ERROR' });
    const { result } = renderHook(() => useModelRows());
    await waitFor(() => expect(result.current.listError).toBe('failed to read model rows'));
    expect(result.current.response).toBeNull();
  });

  it('replace shows a save answer without a refetch', async () => {
    getModelRows.mockResolvedValue(response(['a/one']));
    const { result } = renderHook(() => useModelRows());
    await waitFor(() => expect(result.current.response).not.toBeNull());

    act(() => result.current.replace(response(['b/two', 'a/one'])));

    expect(result.current.response?.rows.endpoint.coder?.models).toEqual(['b/two', 'a/one']);
    expect(getModelRows).toHaveBeenCalledOnce();
  });

  it('replace wins over the first load when it answers later', async () => {
    let answerGet!: (r: ModelRowsResponse) => void;
    getModelRows.mockReturnValueOnce(new Promise((resolve) => (answerGet = resolve)));
    const { result } = renderHook(() => useModelRows());

    act(() => result.current.replace(response(['saved'])));
    await act(async () => answerGet(response(['before-save'])));

    expect(result.current.response?.rows.endpoint.coder?.models).toEqual(['saved']);
  });
});
