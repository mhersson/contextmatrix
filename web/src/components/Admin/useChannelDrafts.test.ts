import { describe, it, expect, vi, beforeEach } from 'vitest';
import { act, renderHook } from '@testing-library/react';
import { useState } from 'react';
import { api } from '../../api/client';
import { useChannelDrafts } from './useChannelDrafts';
import type { ModelRowsResponse } from '../../types';

vi.mock('../../api/client', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/client')>()),
  api: { putModelRows: vi.fn() },
}));

const putModelRows = vi.mocked(api.putModelRows);

function response(): ModelRowsResponse {
  return {
    rows: {
      endpoint: { orchestrator: { models: ['a/orch'] }, coder: { models: ['a/one', 'b/two'] } },
      claude_code: { orchestrator: { models: ['opus'], effort: 'high' } },
    },
    defaults: { endpoint: { model: '' }, claude_code: { model: '', effort: '' } },
    channels: ['endpoint', 'claude_code'],
  };
}

/** The page's wiring: the saved rows live beside the drafts and take a save's answer; setSaved stands in for a refetch. */
function useHarness(initial: ModelRowsResponse | null) {
  const [saved, setSaved] = useState(initial);
  return { saved, setSaved, drafts: useChannelDrafts(saved, setSaved) };
}

function deferred<T>() {
  let resolve!: (v: T) => void;
  let reject!: (e: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

describe('useChannelDrafts', () => {
  beforeEach(() => {
    putModelRows.mockReset();
  });

  it('shows the saved rows until a channel is edited, and an edit dirties that channel only', () => {
    const { result } = renderHook(() => useHarness(response()));
    expect(result.current.drafts.rowsFor('endpoint').coder?.models).toEqual(['a/one', 'b/two']);
    expect(result.current.drafts.isDirty('endpoint')).toBe(false);

    act(() => result.current.drafts.setModels('endpoint', 'coder', ['b/two', 'a/one']));

    expect(result.current.drafts.rowsFor('endpoint').coder?.models).toEqual(['b/two', 'a/one']);
    expect(result.current.drafts.rowsFor('endpoint').orchestrator?.models).toEqual(['a/orch']);
    expect(result.current.drafts.isDirty('endpoint')).toBe(true);
    expect(result.current.drafts.isDirty('claude_code')).toBe(false);
  });

  it('is clean again when the draft comes back to the saved rows', () => {
    const { result } = renderHook(() => useHarness(response()));
    act(() => result.current.drafts.setModels('endpoint', 'coder', ['a/one']));
    act(() => result.current.drafts.setModels('endpoint', 'coder', ['a/one', 'b/two']));
    expect(result.current.drafts.isDirty('endpoint')).toBe(false);
  });

  it('an effort change dirties a Claude Code row and unset removes the effort', () => {
    const { result } = renderHook(() => useHarness(response()));
    act(() => result.current.drafts.setEffort('claude_code', 'orchestrator', 'low'));
    expect(result.current.drafts.isDirty('claude_code')).toBe(true);

    act(() => result.current.drafts.setEffort('claude_code', 'orchestrator', ''));
    expect(result.current.drafts.rowsFor('claude_code').orchestrator).toEqual({ models: ['opus'] });
  });

  it('emptying a row drops its effort, so the row added again starts unset; a model change keeps it', () => {
    const { result } = renderHook(() => useHarness(response()));
    act(() => result.current.drafts.setModels('claude_code', 'orchestrator', ['sonnet']));
    expect(result.current.drafts.rowsFor('claude_code').orchestrator).toEqual({ models: ['sonnet'], effort: 'high' });

    act(() => result.current.drafts.setModels('claude_code', 'orchestrator', []));
    act(() => result.current.drafts.setModels('claude_code', 'orchestrator', ['opus']));

    expect(result.current.drafts.rowsFor('claude_code').orchestrator).toEqual({ models: ['opus'] });
    expect(result.current.drafts.isDirty('claude_code')).toBe(true);
  });

  it('ignores edits before the rows have loaded', () => {
    const { result } = renderHook(() => useHarness(null));
    act(() => result.current.drafts.setModels('endpoint', 'coder', ['a/one']));
    expect(result.current.drafts.rowsFor('endpoint')).toEqual({});
    expect(result.current.drafts.isDirty('endpoint')).toBe(false);
  });

  it('Save PUTs only that channel, takes the answer as saved and keeps the other draft', async () => {
    const answer = response();
    answer.rows.endpoint = { coder: { models: ['b/two'] }, reviewer: { models: ['c/three'] } };
    putModelRows.mockResolvedValue(answer);
    const { result } = renderHook(() => useHarness(response()));

    act(() => {
      result.current.drafts.setModels('endpoint', 'orchestrator', []);
      result.current.drafts.setModels('endpoint', 'coder', ['b/two']);
      result.current.drafts.setModels('endpoint', 'reviewer', ['c/three']);
      result.current.drafts.setModels('claude_code', 'coder', ['sonnet']);
    });
    await act(() => result.current.drafts.save('endpoint'));

    expect(putModelRows).toHaveBeenCalledOnce();
    expect(putModelRows).toHaveBeenCalledWith('endpoint', { coder: { models: ['b/two'] }, reviewer: { models: ['c/three'] } });
    expect(result.current.saved).toBe(answer);
    expect(result.current.drafts.isDirty('endpoint')).toBe(false);
    expect(result.current.drafts.rowsFor('endpoint')).toEqual(answer.rows.endpoint);
    expect(result.current.drafts.isDirty('claude_code')).toBe(true);
    expect(result.current.drafts.saving).toBeNull();
  });

  it('sends a Claude Code effort with its row', async () => {
    putModelRows.mockResolvedValue(response());
    const { result } = renderHook(() => useHarness(response()));
    act(() => {
      result.current.drafts.setModels('claude_code', 'coder', ['sonnet', 'claude-opus-5-5']);
      result.current.drafts.setEffort('claude_code', 'coder', 'max');
    });
    await act(() => result.current.drafts.save('claude_code'));

    expect(putModelRows).toHaveBeenCalledWith('claude_code', {
      orchestrator: { models: ['opus'], effort: 'high' },
      coder: { models: ['sonnet', 'claude-opus-5-5'], effort: 'max' },
    });
  });

  it('sends nothing for a clean channel', async () => {
    const { result } = renderHook(() => useHarness(response()));
    await act(() => result.current.drafts.save('endpoint'));
    expect(putModelRows).not.toHaveBeenCalled();
  });

  it('Discard drops that channel only', () => {
    const { result } = renderHook(() => useHarness(response()));
    act(() => {
      result.current.drafts.setModels('endpoint', 'coder', ['b/two']);
      result.current.drafts.setModels('claude_code', 'coder', ['sonnet']);
    });
    act(() => result.current.drafts.discard('endpoint'));

    expect(result.current.drafts.rowsFor('endpoint').coder?.models).toEqual(['a/one', 'b/two']);
    expect(result.current.drafts.isDirty('endpoint')).toBe(false);
    expect(result.current.drafts.isDirty('claude_code')).toBe(true);
  });

  it('a 422 keeps the draft and exposes the details until a discard', async () => {
    putModelRows.mockRejectedValue({ code: 'VALIDATION_ERROR', error: 'invalid model rows', details: 'coder: "x/gone" is not on the gateway list' });
    const { result } = renderHook(() => useHarness(response()));
    act(() => result.current.drafts.setModels('endpoint', 'coder', ['x/gone']));
    await act(() => result.current.drafts.save('endpoint'));

    expect(result.current.drafts.saveErrors).toEqual({ endpoint: 'invalid model rows: coder: "x/gone" is not on the gateway list' });
    expect(result.current.drafts.rowsFor('endpoint').coder?.models).toEqual(['x/gone']);
    expect(result.current.drafts.isDirty('endpoint')).toBe(true);
    expect(result.current.drafts.saving).toBeNull();

    act(() => result.current.drafts.discard('endpoint'));
    expect(result.current.drafts.saveErrors).toEqual({});
  });

  it('a save error goes with its draft when an edit brings the draft back to the saved rows', async () => {
    putModelRows.mockRejectedValue({ code: 'VALIDATION_ERROR', error: 'invalid model rows', details: 'coder: "x/gone" is not on the gateway list' });
    const { result } = renderHook(() => useHarness(response()));
    act(() => result.current.drafts.setModels('endpoint', 'coder', ['a/one', 'b/two', 'x/gone']));
    await act(() => result.current.drafts.save('endpoint'));
    expect(result.current.drafts.saveErrors.endpoint).toBeDefined();

    act(() => result.current.drafts.setModels('endpoint', 'coder', ['a/one', 'b/two']));
    expect(result.current.drafts.isDirty('endpoint')).toBe(false);
    expect(result.current.drafts.saveErrors).toEqual({});

    // A new draft starts without the old error.
    act(() => result.current.drafts.setModels('endpoint', 'coder', ['b/two']));
    expect(result.current.drafts.saveErrors).toEqual({});
  });

  it('a successful save clears the channel error', async () => {
    putModelRows.mockRejectedValueOnce({ code: 'VALIDATION_ERROR', error: 'invalid model rows', details: 'coder detail' }).mockResolvedValueOnce(response());
    const { result } = renderHook(() => useHarness(response()));
    act(() => result.current.drafts.setModels('endpoint', 'coder', ['x/gone']));
    await act(() => result.current.drafts.save('endpoint'));
    expect(result.current.drafts.saveErrors.endpoint).toBeDefined();

    act(() => result.current.drafts.setModels('endpoint', 'coder', ['b/two']));
    await act(() => result.current.drafts.save('endpoint'));
    expect(result.current.drafts.isDirty('endpoint')).toBe(false);
    expect(result.current.drafts.saveErrors).toEqual({});
  });

  it("keeps each channel's save error through the other channel's saves", async () => {
    putModelRows
      .mockRejectedValueOnce({ code: 'VALIDATION_ERROR', error: 'invalid model rows', details: 'endpoint detail' })
      .mockResolvedValueOnce(response())
      .mockRejectedValueOnce({ code: 'VALIDATION_ERROR', error: 'invalid model rows', details: 'claude_code detail' });
    const { result } = renderHook(() => useHarness(response()));
    act(() => {
      result.current.drafts.setModels('endpoint', 'coder', ['x/gone']);
      result.current.drafts.setModels('claude_code', 'coder', ['sonnet']);
    });

    await act(() => result.current.drafts.save('endpoint'));
    await act(() => result.current.drafts.save('claude_code'));
    expect(result.current.drafts.saveErrors).toEqual({ endpoint: 'invalid model rows: endpoint detail' });

    act(() => result.current.drafts.setModels('claude_code', 'coder', ['fable']));
    await act(() => result.current.drafts.save('claude_code'));
    expect(result.current.drafts.saveErrors).toEqual({
      endpoint: 'invalid model rows: endpoint detail',
      claude_code: 'invalid model rows: claude_code detail',
    });
  });

  it('drops a draft an edit brings back to the saved rows, so a later answer shows through', async () => {
    const answer = response();
    answer.rows.endpoint = { coder: { models: ['changed/elsewhere'] } };
    putModelRows.mockResolvedValue(answer);
    const { result } = renderHook(() => useHarness(response()));
    act(() => {
      result.current.drafts.setModels('endpoint', 'coder', ['a/one']);
      result.current.drafts.setModels('endpoint', 'coder', ['a/one', 'b/two']);
      result.current.drafts.setModels('claude_code', 'coder', ['sonnet']);
    });

    await act(() => result.current.drafts.save('claude_code'));

    expect(result.current.drafts.rowsFor('endpoint')).toEqual({ coder: { models: ['changed/elsewhere'] } });
    expect(result.current.drafts.isDirty('endpoint')).toBe(false);
  });

  it("refuses Discard while that channel's PUT is in flight", async () => {
    const put = deferred<ModelRowsResponse>();
    putModelRows.mockReturnValue(put.promise);
    const { result } = renderHook(() => useHarness(response()));
    act(() => result.current.drafts.setModels('endpoint', 'coder', ['b/two']));
    let pending!: Promise<void>;
    act(() => {
      pending = result.current.drafts.save('endpoint');
    });

    act(() => result.current.drafts.discard('endpoint'));
    expect(result.current.drafts.rowsFor('endpoint').coder?.models).toEqual(['b/two']);

    await act(async () => {
      put.resolve(response());
      await pending;
    });
  });

  it('keeps an edit made while the PUT is in flight as a draft over the answer', async () => {
    const put = deferred<ModelRowsResponse>();
    putModelRows.mockReturnValue(put.promise);
    const answer = response();
    answer.rows.endpoint = { ...answer.rows.endpoint, coder: { models: ['b/two'] } };
    const { result } = renderHook(() => useHarness(response()));

    act(() => result.current.drafts.setModels('endpoint', 'coder', ['b/two']));
    let pending!: Promise<void>;
    act(() => {
      pending = result.current.drafts.save('endpoint');
    });
    expect(result.current.drafts.saving).toBe('endpoint');
    act(() => result.current.drafts.setModels('endpoint', 'coder', ['b/two', 'c/three']));
    await act(async () => {
      put.resolve(answer);
      await pending;
    });

    expect(result.current.saved).toBe(answer);
    expect(result.current.drafts.rowsFor('endpoint').coder?.models).toEqual(['b/two', 'c/three']);
    expect(result.current.drafts.isDirty('endpoint')).toBe(true);
  });

  it('an answer that normalises an ID leaves no draft: the rows on screen are compared with what was sent', async () => {
    const answer = response();
    answer.rows.claude_code = { ...answer.rows.claude_code, coder: { models: ['sonnet', 'claude-opus-5-5'] } };
    putModelRows.mockResolvedValue(answer);
    const { result } = renderHook(() => useHarness(response()));
    act(() => result.current.drafts.setModels('claude_code', 'coder', ['sonnet', 'claude-opus-5.5']));

    await act(() => result.current.drafts.save('claude_code'));

    expect(result.current.drafts.rowsFor('claude_code').coder?.models).toEqual(['sonnet', 'claude-opus-5-5']);
    expect(result.current.drafts.isDirty('claude_code')).toBe(false);
  });

  it('edits during the save that end at what was sent leave no draft once the answer lands, even when it normalises an ID', async () => {
    const put = deferred<ModelRowsResponse>();
    putModelRows.mockReturnValue(put.promise);
    const answer = response();
    answer.rows.claude_code = { ...answer.rows.claude_code, coder: { models: ['sonnet', 'claude-opus-5-5'] } };
    const { result } = renderHook(() => useHarness(response()));
    act(() => result.current.drafts.setModels('claude_code', 'coder', ['sonnet', 'claude-opus-5.5']));
    let pending!: Promise<void>;
    act(() => {
      pending = result.current.drafts.save('claude_code');
    });

    act(() => result.current.drafts.setModels('claude_code', 'coder', ['sonnet']));
    act(() => result.current.drafts.setModels('claude_code', 'coder', ['sonnet', 'claude-opus-5.5']));
    await act(async () => {
      put.resolve(answer);
      await pending;
    });

    expect(result.current.drafts.rowsFor('claude_code').coder?.models).toEqual(['sonnet', 'claude-opus-5-5']);
    expect(result.current.drafts.isDirty('claude_code')).toBe(false);
  });

  it('a draft that equals the answer but not what was sent does not linger to hide a later answer', async () => {
    const put = deferred<ModelRowsResponse>();
    putModelRows.mockReturnValueOnce(put.promise);
    const answer = response();
    answer.rows.claude_code = { ...answer.rows.claude_code, coder: { models: ['sonnet', 'claude-opus-5-5'] } };
    const { result } = renderHook(() => useHarness(response()));
    act(() => result.current.drafts.setModels('claude_code', 'coder', ['sonnet', 'claude-opus-5.5']));
    let pending!: Promise<void>;
    act(() => {
      pending = result.current.drafts.save('claude_code');
    });
    act(() => result.current.drafts.setModels('claude_code', 'coder', ['sonnet', 'claude-opus-5-5']));
    await act(async () => {
      put.resolve(answer);
      await pending;
    });
    expect(result.current.drafts.isDirty('claude_code')).toBe(false);

    // Another save's answer carries rows someone else wrote for this channel; they must show through.
    const later = response();
    later.rows.claude_code = { ...later.rows.claude_code, coder: { models: ['haiku'] } };
    putModelRows.mockResolvedValueOnce(later);
    act(() => result.current.drafts.setModels('endpoint', 'coder', ['b/two']));
    await act(() => result.current.drafts.save('endpoint'));

    expect(result.current.drafts.rowsFor('claude_code').coder?.models).toEqual(['haiku']);
    expect(result.current.drafts.isDirty('claude_code')).toBe(false);
  });

  it('a change of the saved rows during the PUT neither drops the draft nor turns it clean', async () => {
    const put = deferred<ModelRowsResponse>();
    putModelRows.mockReturnValue(put.promise);
    const refetched = response();
    refetched.rows.endpoint = { ...refetched.rows.endpoint, coder: { models: ['x/three'] } };
    const answer = response();
    answer.rows.endpoint = { ...answer.rows.endpoint, coder: { models: ['b/two'] } };
    const { result } = renderHook(() => useHarness(response()));
    act(() => result.current.drafts.setModels('endpoint', 'coder', ['b/two']));
    let pending!: Promise<void>;
    act(() => {
      pending = result.current.drafts.save('endpoint');
    });

    act(() => result.current.setSaved(refetched));
    act(() => result.current.drafts.setModels('endpoint', 'coder', ['x/three']));
    expect(result.current.drafts.rowsFor('endpoint').coder?.models).toEqual(['x/three']);
    await act(async () => {
      put.resolve(answer);
      await pending;
    });

    expect(result.current.drafts.rowsFor('endpoint').coder?.models).toEqual(['x/three']);
    expect(result.current.drafts.isDirty('endpoint')).toBe(true);
  });

  it('a revert during a PUT that fails leaves no draft and no error', async () => {
    const put = deferred<ModelRowsResponse>();
    putModelRows.mockReturnValue(put.promise);
    const { result } = renderHook(() => useHarness(response()));
    act(() => result.current.drafts.setModels('endpoint', 'coder', ['b/two']));
    let pending!: Promise<void>;
    act(() => {
      pending = result.current.drafts.save('endpoint');
    });
    act(() => result.current.drafts.setModels('endpoint', 'coder', ['a/one', 'b/two']));
    await act(async () => {
      put.reject({ code: 'VALIDATION_ERROR', error: 'invalid model rows', details: 'coder detail' });
      await pending;
    });

    expect(result.current.drafts.isDirty('endpoint')).toBe(false);
    expect(result.current.drafts.saveErrors).toEqual({});
  });

  it('runs one save at a time', async () => {
    const put = deferred<ModelRowsResponse>();
    putModelRows.mockReturnValue(put.promise);
    const { result } = renderHook(() => useHarness(response()));
    act(() => {
      result.current.drafts.setModels('endpoint', 'coder', ['b/two']);
      result.current.drafts.setModels('claude_code', 'coder', ['sonnet']);
    });
    let pending!: Promise<void>;
    act(() => {
      pending = result.current.drafts.save('endpoint');
    });
    await act(() => result.current.drafts.save('claude_code'));
    await act(async () => {
      put.resolve(response());
      await pending;
    });

    expect(putModelRows).toHaveBeenCalledOnce();
    expect(result.current.drafts.isDirty('claude_code')).toBe(true);
  });
});
