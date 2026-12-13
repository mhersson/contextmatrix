import { describe, it, expect, vi, beforeEach } from 'vitest';
import { act, renderHook } from '@testing-library/react';
import { useCallback, useState } from 'react';
import { api } from '../../api/client';
import { rowsToSave, sameProjectRows, sameRows } from '../../lib/modelRows';
import { useChannelDrafts } from './useChannelDrafts';
import type { RowsByChannel } from './useChannelDrafts';
import { LLM_CHANNELS } from '../../types';
import type { ModelRowScope, ModelRowsResponse, ProjectModelRowsInput, ProjectModelRowsResponse } from '../../types';

vi.mock('../../api/client', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/client')>()),
  api: { putModelRows: vi.fn(), putProjectModelRows: vi.fn() },
}));

const putModelRows = vi.mocked(api.putModelRows);
const putProjectModelRows = vi.mocked(api.putProjectModelRows);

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

/** The admin page's wiring: the saved rows live beside the drafts and take a save's answer; setSaved stands in for a refetch. */
function useHarness(initial: ModelRowsResponse | null) {
  const [saved, setSaved] = useState(initial);
  const put = useCallback(async (sent: RowsByChannel) => {
    for (const channel of LLM_CHANNELS) {
      const rows = sent[channel];
      if (rows) setSaved(await api.putModelRows(channel, rowsToSave(channel, rows)));
    }
  }, []);
  return { saved, setSaved, drafts: useChannelDrafts({ saved: saved?.rows ?? null, same: sameRows, put }) };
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
    await act(() => result.current.drafts.save(['endpoint']));

    expect(putModelRows).toHaveBeenCalledOnce();
    expect(putModelRows).toHaveBeenCalledWith('endpoint', { coder: { models: ['b/two'] }, reviewer: { models: ['c/three'] } });
    expect(result.current.saved).toBe(answer);
    expect(result.current.drafts.isDirty('endpoint')).toBe(false);
    expect(result.current.drafts.rowsFor('endpoint')).toEqual(answer.rows.endpoint);
    expect(result.current.drafts.isDirty('claude_code')).toBe(true);
    expect(result.current.drafts.saving).toEqual([]);
  });

  it('sends a Claude Code effort with its row', async () => {
    putModelRows.mockResolvedValue(response());
    const { result } = renderHook(() => useHarness(response()));
    act(() => {
      result.current.drafts.setModels('claude_code', 'coder', ['sonnet', 'claude-opus-5-5']);
      result.current.drafts.setEffort('claude_code', 'coder', 'max');
    });
    await act(() => result.current.drafts.save(['claude_code']));

    expect(putModelRows).toHaveBeenCalledWith('claude_code', {
      orchestrator: { models: ['opus'], effort: 'high' },
      coder: { models: ['sonnet', 'claude-opus-5-5'], effort: 'max' },
    });
  });

  it('sends nothing for a clean channel', async () => {
    const { result } = renderHook(() => useHarness(response()));
    await act(() => result.current.drafts.save(['endpoint']));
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
    await act(() => result.current.drafts.save(['endpoint']));

    expect(result.current.drafts.saveErrors).toEqual({ endpoint: 'invalid model rows: coder: "x/gone" is not on the gateway list' });
    expect(result.current.drafts.rowsFor('endpoint').coder?.models).toEqual(['x/gone']);
    expect(result.current.drafts.isDirty('endpoint')).toBe(true);
    expect(result.current.drafts.saving).toEqual([]);

    act(() => result.current.drafts.discard('endpoint'));
    expect(result.current.drafts.saveErrors).toEqual({});
  });

  it('a save error goes with its draft when an edit brings the draft back to the saved rows', async () => {
    putModelRows.mockRejectedValue({ code: 'VALIDATION_ERROR', error: 'invalid model rows', details: 'coder: "x/gone" is not on the gateway list' });
    const { result } = renderHook(() => useHarness(response()));
    act(() => result.current.drafts.setModels('endpoint', 'coder', ['a/one', 'b/two', 'x/gone']));
    await act(() => result.current.drafts.save(['endpoint']));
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
    await act(() => result.current.drafts.save(['endpoint']));
    expect(result.current.drafts.saveErrors.endpoint).toBeDefined();

    act(() => result.current.drafts.setModels('endpoint', 'coder', ['b/two']));
    await act(() => result.current.drafts.save(['endpoint']));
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

    await act(() => result.current.drafts.save(['endpoint']));
    await act(() => result.current.drafts.save(['claude_code']));
    expect(result.current.drafts.saveErrors).toEqual({ endpoint: 'invalid model rows: endpoint detail' });

    act(() => result.current.drafts.setModels('claude_code', 'coder', ['fable']));
    await act(() => result.current.drafts.save(['claude_code']));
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

    await act(() => result.current.drafts.save(['claude_code']));

    expect(result.current.drafts.rowsFor('endpoint')).toEqual({ coder: { models: ['changed/elsewhere'] } });
    expect(result.current.drafts.isDirty('endpoint')).toBe(false);
  });

  it("refuses Discard while that channel's PUT is in flight", async () => {
    const put = deferred<ModelRowsResponse>();
    putModelRows.mockReturnValue(put.promise);
    const { result } = renderHook(() => useHarness(response()));
    act(() => result.current.drafts.setModels('endpoint', 'coder', ['b/two']));
    let pending!: Promise<unknown>;
    act(() => {
      pending = result.current.drafts.save(['endpoint']);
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
    let pending!: Promise<unknown>;
    act(() => {
      pending = result.current.drafts.save(['endpoint']);
    });
    expect(result.current.drafts.saving).toEqual(['endpoint']);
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

    await act(() => result.current.drafts.save(['claude_code']));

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
    let pending!: Promise<unknown>;
    act(() => {
      pending = result.current.drafts.save(['claude_code']);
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
    let pending!: Promise<unknown>;
    act(() => {
      pending = result.current.drafts.save(['claude_code']);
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
    await act(() => result.current.drafts.save(['endpoint']));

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
    let pending!: Promise<unknown>;
    act(() => {
      pending = result.current.drafts.save(['endpoint']);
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
    let pending!: Promise<unknown>;
    act(() => {
      pending = result.current.drafts.save(['endpoint']);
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
    let pending!: Promise<unknown>;
    act(() => {
      pending = result.current.drafts.save(['endpoint']);
    });
    await act(() => result.current.drafts.save(['claude_code']));
    await act(async () => {
      put.resolve(response());
      await pending;
    });

    expect(putModelRows).toHaveBeenCalledOnce();
    expect(result.current.drafts.isDirty('claude_code')).toBe(true);
  });
});

function projectAnswer(project: ModelRowScope): ProjectModelRowsResponse {
  return {
    project,
    global: response().rows,
    defaults: { endpoint: { model: '' }, claude_code: { model: '', effort: '' } },
    channels: ['endpoint', 'claude_code'],
  };
}

/** The server keeps only rows with a model, as the project PUT does. */
function stored(body: ProjectModelRowsInput): ModelRowScope {
  return { endpoint: rowsToSave('endpoint', body.endpoint ?? {}), claude_code: rowsToSave('claude_code', body.claude_code ?? {}) };
}

/** The project page's wiring: one PUT carries both channels' rows through rowsToSave. */
function useProjectHarness(initial: ModelRowScope | null) {
  const [saved, setSaved] = useState(initial);
  const put = useCallback(async (sent: RowsByChannel) => {
    const body: ProjectModelRowsInput = {};
    for (const channel of LLM_CHANNELS) {
      const rows = sent[channel];
      if (rows) body[channel] = rowsToSave(channel, rows);
    }
    setSaved((await api.putProjectModelRows('alpha', body)).project);
  }, []);
  return { saved, setSaved, drafts: useChannelDrafts({ saved, same: sameProjectRows, put }) };
}

const projectRows = (): ModelRowScope => ({ endpoint: { coder: { models: ['a/one', 'b/two'] } }, claude_code: {} });

describe('useChannelDrafts - project scope', () => {
  beforeEach(() => {
    putProjectModelRows.mockReset();
    putProjectModelRows.mockImplementation(async (_project, body) => projectAnswer(stored(body)));
  });

  const both = ['endpoint', 'claude_code'] as const;

  it('a role given a row is overridden and dirty; dropping it again is clean, also when the row matched nothing saved', () => {
    const { result } = renderHook(() => useProjectHarness(projectRows()));
    act(() => result.current.drafts.setRow('endpoint', 'reviewer', { models: ['c/three'] }));
    expect(result.current.drafts.rowsFor('endpoint').reviewer).toEqual({ models: ['c/three'] });
    expect(result.current.drafts.isDirty('endpoint')).toBe(true);

    act(() => result.current.drafts.dropRole('endpoint', 'reviewer'));
    expect(result.current.drafts.rowsFor('endpoint')).toEqual(projectRows().endpoint);
    expect(result.current.drafts.isDirty('endpoint')).toBe(false);
  });

  it('setRow copies the effort with the models', () => {
    const { result } = renderHook(() => useProjectHarness(projectRows()));
    act(() => result.current.drafts.setRow('claude_code', 'orchestrator', { models: ['opus'], effort: 'high' }));
    expect(result.current.drafts.rowsFor('claude_code').orchestrator).toEqual({ models: ['opus'], effort: 'high' });
  });

  it('an overridden role with no models is dirty, saves as no row, and has no row once the answer lands', async () => {
    const { result } = renderHook(() => useProjectHarness(projectRows()));
    // A role with no saved row, overridden with nothing in it yet.
    act(() => result.current.drafts.setRow('endpoint', 'reviewer', { models: [] }));
    expect(result.current.drafts.rowsFor('endpoint').reviewer).toEqual({ models: [] });
    expect(result.current.drafts.isDirty('endpoint')).toBe(true);
    // A saved row emptied.
    act(() => result.current.drafts.setModels('endpoint', 'coder', []));

    await act(() => result.current.drafts.save(both));

    expect(putProjectModelRows).toHaveBeenCalledWith('alpha', { endpoint: {}, claude_code: {} });
    expect(result.current.drafts.rowsFor('endpoint')).toEqual({});
    expect(result.current.drafts.isDirty('endpoint')).toBe(false);
  });

  it('a save carries every channel asked for, a clean one as saved, and settles both', async () => {
    const saved = projectRows();
    saved.claude_code = { coder: { models: ['sonnet'], effort: 'low' } };
    const { result } = renderHook(() => useProjectHarness(saved));
    act(() => result.current.drafts.setModels('endpoint', 'coder', ['b/two', 'a/one']));

    await act(() => result.current.drafts.save(both));

    expect(putProjectModelRows).toHaveBeenCalledOnce();
    expect(putProjectModelRows).toHaveBeenCalledWith('alpha', {
      endpoint: { coder: { models: ['b/two', 'a/one'] } },
      claude_code: { coder: { models: ['sonnet'], effort: 'low' } },
    });
    expect(result.current.drafts.isDirty('endpoint')).toBe(false);
    expect(result.current.drafts.isDirty('claude_code')).toBe(false);
  });

  it('keeps a draft of each channel the save carries until the answer, then keeps only the edits that differ from what was sent', async () => {
    const put = deferred<ProjectModelRowsResponse>();
    putProjectModelRows.mockReturnValue(put.promise);
    const { result } = renderHook(() => useProjectHarness(projectRows()));
    act(() => result.current.drafts.setModels('endpoint', 'coder', ['b/two', 'a/one']));
    let pending!: Promise<unknown>;
    act(() => {
      pending = result.current.drafts.save(both);
    });
    expect(result.current.drafts.saving).toEqual(['endpoint', 'claude_code']);

    // Back at the saved order while the save runs: the draft stays, as the rows on screen.
    act(() => result.current.drafts.setModels('endpoint', 'coder', ['a/one', 'b/two']));
    // The clean channel is carried too: an edit there that comes back to the saved rows is kept as well.
    act(() => result.current.drafts.setRow('claude_code', 'coder', { models: ['opus'] }));
    act(() => result.current.drafts.dropRole('claude_code', 'coder'));
    expect(result.current.drafts.rowsFor('endpoint').coder?.models).toEqual(['a/one', 'b/two']);

    await act(async () => {
      put.resolve(projectAnswer({ endpoint: { coder: { models: ['b/two', 'a/one'] } }, claude_code: {} }));
      await pending;
    });

    expect(result.current.drafts.rowsFor('endpoint').coder?.models).toEqual(['a/one', 'b/two']);
    expect(result.current.drafts.isDirty('endpoint')).toBe(true);
    expect(result.current.drafts.isDirty('claude_code')).toBe(false);
    expect(result.current.drafts.saving).toEqual([]);
  });

  it('refuses Discard for every channel a save in flight carries', async () => {
    const put = deferred<ProjectModelRowsResponse>();
    putProjectModelRows.mockReturnValue(put.promise);
    const { result } = renderHook(() => useProjectHarness(projectRows()));
    act(() => result.current.drafts.setModels('endpoint', 'coder', ['b/two']));
    let pending!: Promise<unknown>;
    act(() => {
      pending = result.current.drafts.save(both);
    });
    act(() => result.current.drafts.setRow('claude_code', 'coder', { models: ['opus'] }));

    act(() => {
      result.current.drafts.discard('endpoint');
      result.current.drafts.discard('claude_code');
    });

    expect(result.current.drafts.rowsFor('endpoint').coder?.models).toEqual(['b/two']);
    expect(result.current.drafts.rowsFor('claude_code').coder?.models).toEqual(['opus']);
    await act(async () => {
      put.resolve(projectAnswer({ endpoint: { coder: { models: ['b/two'] } }, claude_code: {} }));
      await pending;
    });
  });

  it('a failed save resolves to what it threw and keeps the drafts', async () => {
    const refusal = { code: 'VALIDATION_ERROR', error: 'invalid model row', details: 'endpoint: coder row: "x/gone": blacklisted: broken' };
    putProjectModelRows.mockRejectedValue(refusal);
    const { result } = renderHook(() => useProjectHarness(projectRows()));
    act(() => result.current.drafts.setModels('endpoint', 'coder', ['x/gone']));

    let outcome: unknown;
    await act(async () => {
      outcome = await result.current.drafts.save(both);
    });

    expect(outcome).toEqual({ error: refusal });
    expect(result.current.drafts.rowsFor('endpoint').coder?.models).toEqual(['x/gone']);
    expect(result.current.drafts.isDirty('endpoint')).toBe(true);
    expect(result.current.drafts.saving).toEqual([]);
  });

  it('a save with nothing dirty sends nothing and resolves to null', async () => {
    const { result } = renderHook(() => useProjectHarness(projectRows()));
    let outcome: unknown;
    await act(async () => {
      outcome = await result.current.drafts.save(both);
    });
    expect(outcome).toBeNull();
    expect(putProjectModelRows).not.toHaveBeenCalled();
  });

  it.each([
    ['lands', (held: ReturnType<typeof deferred<void>>) => held.resolve()],
    ['fails', (held: ReturnType<typeof deferred<void>>) => held.reject({ code: 'VALIDATION_ERROR', error: 'invalid model row', details: 'stale' })],
  ])('reset drops every draft, and a save in flight that then %s leaves the new drafts alone', async (_outcome, settle) => {
    const held = deferred<void>();
    const saved = projectRows();
    // A put that shows no answer, so only the hook's own handling of the answer is in play.
    const { result } = renderHook(() => useChannelDrafts({ saved, same: sameProjectRows, put: () => held.promise }));
    act(() => result.current.setModels('endpoint', 'coder', ['b/two']));
    let pending!: Promise<unknown>;
    act(() => {
      pending = result.current.save(both);
    });

    act(() => result.current.reset());
    expect(result.current.isDirty('endpoint')).toBe(false);
    expect(result.current.saving).toEqual([]);
    // An edit after the reset that matches what the old save sent.
    act(() => result.current.setModels('endpoint', 'coder', ['b/two']));
    await act(async () => {
      settle(held);
      await pending;
    });

    expect(result.current.rowsFor('endpoint').coder?.models).toEqual(['b/two']);
    expect(result.current.isDirty('endpoint')).toBe(true);
    expect(result.current.saveErrors).toEqual({});
  });
});
