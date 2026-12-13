import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { act, render, screen, waitFor, fireEvent, within } from '@testing-library/react';
import type { Active } from '@dnd-kit/core';
import { AdminModelSelectionPage } from './AdminModelSelectionPage';
import { MODEL_ROW_DND_ACCESSIBILITY } from '../ModelRows/modelRowDnd';
import { MAX_ROW_MODELS } from '../../lib/modelRows';
import { resetChannelModelsCacheForTests } from '../../hooks/useChannelModels';
import type { ChannelDrafts } from '../ModelRows/useChannelDrafts';
import { EFFORTS } from '../../types';
import type { ChannelModel, ChannelModelList, LLMChannel, LLMChannelView, ModelBlacklistEntry, ModelRowsResponse } from '../../types';

const mocks = vi.hoisted(() => ({
  getModelRows: vi.fn(),
  putModelRows: vi.fn(),
  getChannelModels: vi.fn(),
  adminModelBlacklist: vi.fn(),
  adminBlacklistModel: vi.fn(),
  adminDelistModel: vi.fn(),
}));

const channel = vi.hoisted(() => ({ view: null as LLMChannelView | null }));

// Tests edit through the page's own draft hook, as the row editors do.
const drafts = vi.hoisted(() => ({ current: null as ChannelDrafts | null }));

vi.mock('../../hooks/useLLMChannel', () => ({
  useLLMChannel: () => ({ view: channel.view, setMode: async () => {}, error: null, clearError: () => {} }),
}));

vi.mock('../ModelRows/useChannelDrafts', async (importOriginal) => {
  const orig = await importOriginal<typeof import('../ModelRows/useChannelDrafts')>();
  return {
    ...orig,
    useChannelDrafts: (...args: Parameters<typeof orig.useChannelDrafts>) => {
      const result = orig.useChannelDrafts(...args);
      drafts.current = result;
      return result;
    },
  };
});

vi.mock('../../api/client', async (importOriginal) => {
  const orig = await importOriginal<typeof import('../../api/client')>();
  return {
    ...orig,
    api: {
      ...orig.api,
      getModelRows: mocks.getModelRows,
      putModelRows: mocks.putModelRows,
      getChannelModels: mocks.getChannelModels,
      adminModelBlacklist: mocks.adminModelBlacklist,
      adminBlacklistModel: mocks.adminBlacklistModel,
      adminDelistModel: mocks.adminDelistModel,
    },
  };
});

function channelView(mode: LLMChannel, overrides: Partial<LLMChannelView> = {}): LLMChannelView {
  return {
    mode,
    switchable: true,
    endpoint: { type: 'openrouter', label: 'OpenRouter' },
    claude_code: true,
    in_flight: { endpoint: { cards: 0, chats: 0, blueprints: 0 }, claude_code: { cards: 0, chats: 0, blueprints: 0 } },
    exceptions: [],
    usage: [],
    ...overrides,
  };
}

function rowsResponse(overrides: Partial<ModelRowsResponse> = {}): ModelRowsResponse {
  return {
    rows: {
      endpoint: {
        orchestrator: { models: ['anthropic/claude-sonnet-5.5'] },
        coder: { models: ['deepseek/deepseek-v4-flash', 'openrouter/pareto-code', 'x/not-listed'] },
        reviewer: { models: ['openai/gpt-5.5'] },
      },
      claude_code: { orchestrator: { models: ['opus'], effort: 'high' }, coder: { models: ['sonnet', 'claude-opus-5-5'] } },
    },
    defaults: { endpoint: { model: 'deepseek/deepseek-v4-flash' }, claude_code: { model: 'claude-sonnet-5-5', effort: '' } },
    channels: ['endpoint', 'claude_code'],
    ...overrides,
  };
}

function model(id: string, max_tokens: number, price: [number, number] | null): ChannelModel {
  return {
    id,
    max_tokens,
    prompt_price_per_tok: price ? price[0] / 1e6 : 0,
    completion_price_per_tok: price ? price[1] / 1e6 : 0,
    priced: price !== null,
  };
}

function endpointList(available = true): ChannelModelList {
  return available
    ? {
        source: 'openrouter',
        channel: 'endpoint',
        available: true,
        models: [
          model('anthropic/claude-sonnet-5.5', 1_000_000, [2, 10]),
          model('deepseek/deepseek-v4-flash', 1_048_576, [0.09, 0.18]),
          model('openrouter/pareto-code', 2_000_000, null),
          model('openai/gpt-5.5', 1_050_000, [5, 30]),
        ],
      }
    : { source: 'none', channel: 'endpoint', available: false, error: 'no gateway fetch has succeeded yet', models: [] };
}

function blacklistEntry(overrides: Partial<ModelBlacklistEntry> = {}): ModelBlacklistEntry {
  return {
    slug: 'moonshotai/kimi-k3',
    reason: 'tool calls failed to parse on 3 consecutive turns',
    sample_card: 'CM-101',
    reported_by: 'agent:worker-1',
    first_seen: 1756400000,
    last_seen: 1756500000,
    ...overrides,
  };
}

beforeEach(() => {
  vi.resetAllMocks();
  resetChannelModelsCacheForTests();
  drafts.current = null;
  channel.view = channelView('endpoint');
  mocks.getModelRows.mockResolvedValue(rowsResponse());
  mocks.getChannelModels.mockResolvedValue(endpointList());
  mocks.adminModelBlacklist.mockResolvedValue({ models: [] });
});

const tab = (name: string) => screen.getByRole('tab', { name: new RegExp(`^${name}`) });
const tabNames = () => screen.queryAllByRole('tab').map((t) => t.querySelector('span')?.textContent);
const status = () => screen.getByTestId('ms-status');
const region = (name: string) => screen.getByRole('region', { name });
const panelChannel = () => screen.getByRole('tabpanel').querySelector('section[data-channel]')?.getAttribute('data-channel');
const cell = (row: HTMLElement, cls: string) => row.querySelector(cls)?.textContent;
// By class: each reorderable list also renders dnd-kit's own status live region.
const listNotice = () => document.querySelector('p.ms-notice');

const live = () => screen.getByTestId('ms-live');

/** Runs the action and checks that it announced: the region's text node is replaced, and not by nothing. */
function expectAnnounced(action: () => void) {
  const before = live().firstElementChild;
  action();
  expect(live().firstElementChild).not.toBe(before);
  expect(live().textContent).not.toBe('');
}

async function renderLoaded() {
  const utils = render(<AdminModelSelectionPage />);
  await waitFor(() => expect(status()).toHaveAttribute('data-state', 'saved'));
  return utils;
}

/** Edits a row through the page's draft hook. */
function edit(ch: LLMChannel, role: 'orchestrator' | 'coder' | 'reviewer', models: string[]) {
  act(() => drafts.current!.setModels(ch, role, models));
}

describe('AdminModelSelectionPage - channel tabs', () => {
  it('shows a tab per channel in the rows response, named by the channel label', async () => {
    await renderLoaded();
    expect(tabNames()).toEqual(['OpenRouter', 'Claude Code']);
  });

  it('shows one tab on a one-channel install, whatever the view knows', async () => {
    mocks.getModelRows.mockResolvedValue(rowsResponse({ channels: ['endpoint'] }));
    await renderLoaded();
    expect(tabNames()).toEqual(['OpenRouter']);
  });

  it('falls back to the channels the view knows when the rows response names none', async () => {
    mocks.getModelRows.mockResolvedValue(rowsResponse({ channels: [] }));
    channel.view = channelView('claude_code', { endpoint: null, switchable: false });
    await renderLoaded();
    expect(tabNames()).toEqual(['Claude Code']);
  });

  it('names the endpoint by its type: Endpoint for an openai gateway, and before the view arrives', async () => {
    channel.view = channelView('endpoint', { endpoint: { type: 'openai', label: 'Endpoint' } });
    const { unmount } = await renderLoaded();
    expect(tabNames()).toEqual(['Endpoint', 'Claude Code']);
    unmount();

    channel.view = null;
    await renderLoaded();
    expect(tabNames()).toEqual(['Endpoint', 'Claude Code']);
  });

  it('opens on the active channel', async () => {
    channel.view = channelView('claude_code');
    await renderLoaded();
    expect(tab('Claude Code')).toHaveAttribute('aria-selected', 'true');
    expect(tab('Claude Code')).toHaveAttribute('tabindex', '0');
    expect(tab('OpenRouter')).toHaveAttribute('tabindex', '-1');
    expect(panelChannel()).toBe('claude_code');
  });

  it('follows the view as it arrives until a tab is picked, then stays', async () => {
    channel.view = null;
    const { rerender } = await renderLoaded();
    expect(tab('Endpoint')).toHaveAttribute('aria-selected', 'true');

    channel.view = channelView('claude_code');
    rerender(<AdminModelSelectionPage />);
    expect(tab('Claude Code')).toHaveAttribute('aria-selected', 'true');

    fireEvent.click(tab('OpenRouter'));
    channel.view = channelView('claude_code', { updated_at: 'later' });
    rerender(<AdminModelSelectionPage />);
    expect(tab('OpenRouter')).toHaveAttribute('aria-selected', 'true');
    expect(panelChannel()).toBe('endpoint');
  });

  it('arrow keys, Home and End move the selection and the focus, wrapping around', async () => {
    await renderLoaded();
    act(() => tab('OpenRouter').focus());

    fireEvent.keyDown(tab('OpenRouter'), { key: 'ArrowRight' });
    expect(tab('Claude Code')).toHaveAttribute('aria-selected', 'true');
    expect(tab('Claude Code')).toHaveFocus();
    expect(panelChannel()).toBe('claude_code');

    fireEvent.keyDown(tab('Claude Code'), { key: 'ArrowRight' });
    expect(tab('OpenRouter')).toHaveAttribute('aria-selected', 'true');
    expect(tab('OpenRouter')).toHaveFocus();

    fireEvent.keyDown(tab('OpenRouter'), { key: 'ArrowLeft' });
    expect(tab('Claude Code')).toHaveFocus();

    fireEvent.keyDown(tab('Claude Code'), { key: 'Home' });
    expect(tab('OpenRouter')).toHaveAttribute('aria-selected', 'true');
    expect(tab('OpenRouter')).toHaveFocus();

    fireEvent.keyDown(tab('OpenRouter'), { key: 'End' });
    expect(tab('Claude Code')).toHaveAttribute('aria-selected', 'true');
    expect(tab('Claude Code')).toHaveFocus();
  });

  it('puts the active mark on the active channel only', async () => {
    channel.view = channelView('claude_code');
    await renderLoaded();
    expect(tab('Claude Code').querySelector('.ms-active-mark')).not.toBeNull();
    expect(tab('OpenRouter').querySelector('.ms-active-mark')).toBeNull();
  });
});

describe('AdminModelSelectionPage - channel note', () => {
  const note = () => screen.getByRole('tabpanel').querySelector('.ms-channel-note');

  it('marks the active channel as the one card runs use', async () => {
    await renderLoaded();
    expect(note()?.querySelector('.ms-dot--on')).not.toBeNull();
  });

  it('marks an inactive tab with the hollow dot and names its channel when the channel can be switched', async () => {
    await renderLoaded();
    fireEvent.click(tab('Claude Code'));
    expect(note()?.querySelector('.ms-dot')).not.toBeNull();
    expect(note()?.querySelector('.ms-dot--on')).toBeNull();
    expect(note()).toHaveTextContent('Claude Code');
  });

  it('says nothing on an inactive tab when the channel cannot be switched', async () => {
    channel.view = channelView('endpoint', { switchable: false, claude_code: false });
    await renderLoaded();
    fireEvent.click(tab('Claude Code'));
    expect(note()).toBeNull();
  });
});

describe('AdminModelSelectionPage - status and Save', () => {
  it('shows no tab until the rows answer, so a channel the agent cannot use never shows', async () => {
    let answer!: (r: ModelRowsResponse) => void;
    mocks.getModelRows.mockReturnValue(new Promise((resolve) => (answer = resolve)));
    channel.view = channelView('claude_code');
    render(<AdminModelSelectionPage />);
    expect(screen.getByTestId('ms-placeholder')).toHaveAttribute('data-state', 'loading');
    expect(screen.queryAllByRole('tab')).toHaveLength(0);

    await act(async () => answer(rowsResponse({ channels: ['endpoint'] })));
    expect(tabNames()).toEqual(['OpenRouter']);
    expect(tab('OpenRouter')).toHaveAttribute('aria-selected', 'true');
  });

  it('reads unavailable on the channels the view knows when the rows fail to load', async () => {
    mocks.getModelRows.mockRejectedValue({ code: 'INTERNAL_ERROR', error: 'failed to read model rows' });
    render(<AdminModelSelectionPage />);

    await waitFor(() => expect(status()).toHaveAttribute('data-state', 'unavailable'));
    expect(tabNames()).toEqual(['OpenRouter', 'Claude Code']);
    expect(screen.getByRole('alert')).toHaveTextContent('failed to read model rows');
    expect(screen.queryByRole('region', { name: 'Coder' })).not.toBeInTheDocument();
  });

  it('says no channel is configured once neither the rows nor the view name one', async () => {
    mocks.getModelRows.mockResolvedValue(rowsResponse({ channels: [] }));
    channel.view = null;
    const { rerender } = render(<AdminModelSelectionPage />);
    await waitFor(() => expect(mocks.getModelRows).toHaveBeenCalled());
    expect(screen.getByTestId('ms-placeholder')).toHaveAttribute('data-state', 'loading');

    channel.view = channelView('endpoint', { endpoint: null, claude_code: false, switchable: false });
    rerender(<AdminModelSelectionPage />);
    await waitFor(() => expect(screen.getByTestId('ms-placeholder')).toHaveAttribute('data-state', 'no-channel'));
    expect(screen.queryAllByRole('tab')).toHaveLength(0);
  });

  it('reads saved for a channel with rows, and names what runs on an empty one', async () => {
    const res = rowsResponse();
    res.rows.claude_code = {};
    mocks.getModelRows.mockResolvedValue(res);
    await renderLoaded();

    fireEvent.click(tab('Claude Code'));
    expect(status()).toHaveAttribute('data-state', 'empty-default');
  });

  it('reads empty-agent-default when the empty channel has no default either', async () => {
    const res = rowsResponse();
    res.rows.endpoint = {};
    res.defaults.endpoint.model = '';
    mocks.getModelRows.mockResolvedValue(res);
    render(<AdminModelSelectionPage />);
    await waitFor(() => expect(status()).toHaveAttribute('data-state', 'empty-agent-default'));
  });

  it('names the channel on Save and keeps it disabled while the channel is clean', async () => {
    await renderLoaded();
    expect(screen.getByRole('button', { name: 'Save OpenRouter rows' })).toBeDisabled();
    expect(screen.queryByRole('button', { name: 'Discard' })).not.toBeInTheDocument();

    fireEvent.click(tab('Claude Code'));
    expect(screen.getByRole('button', { name: 'Save Claude Code rows' })).toBeDisabled();
  });
});

describe('AdminModelSelectionPage - the status pill on the inactive channel', () => {
  // The pill's run-time clause follows a middle dot.
  const RUN_CLAUSE = '·';

  /** Makes Claude Code the active channel, keeping the picked tab. */
  function activateClaudeCode(rerender: ReturnType<typeof render>['rerender']) {
    channel.view = channelView('claude_code');
    rerender(<AdminModelSelectionPage />);
    expect(tab('Claude Code').querySelector('.ms-active-mark')).not.toBeNull();
  }

  it('saved: the inactive tab reads otherwise, and as the active tab once its channel is active', async () => {
    const { rerender } = await renderLoaded();
    const activeSaved = status().textContent;

    fireEvent.click(tab('Claude Code'));
    expect(status()).toHaveAttribute('data-state', 'saved');
    expect(status().textContent).not.toBe(activeSaved);

    activateClaudeCode(rerender);
    expect(status()).toHaveAttribute('data-state', 'saved');
    expect(status().textContent).toBe(activeSaved);
  });

  it('unsaved: only the active tab says what the next run uses', async () => {
    const { rerender } = await renderLoaded();
    edit('claude_code', 'coder', ['fable']);
    fireEvent.click(tab('Claude Code'));
    expect(status()).toHaveAttribute('data-state', 'unsaved');
    expect(status()).not.toHaveTextContent(RUN_CLAUSE);

    activateClaudeCode(rerender);
    expect(status()).toHaveAttribute('data-state', 'unsaved');
    expect(status()).toHaveTextContent(RUN_CLAUSE);
  });

  it.each([
    ['empty-default', 'claude-sonnet-5-5'],
    ['empty-agent-default', ''],
  ])('%s: only the active tab says what runs', async (state, defaultModel) => {
    const res = rowsResponse();
    res.rows.claude_code = {};
    res.defaults.claude_code.model = defaultModel;
    mocks.getModelRows.mockResolvedValue(res);
    const { rerender } = await renderLoaded();
    fireEvent.click(tab('Claude Code'));
    expect(status()).toHaveAttribute('data-state', state);
    expect(status()).not.toHaveTextContent(RUN_CLAUSE);

    activateClaudeCode(rerender);
    expect(status()).toHaveAttribute('data-state', state);
    expect(status()).toHaveTextContent(RUN_CLAUSE);
  });
});

describe('AdminModelSelectionPage - the active channel: mark, note and pill agree', () => {
  const note = () => screen.getByRole('tabpanel').querySelector('.ms-channel-note');
  const markedTabs = () => screen.queryAllByRole('tab').filter((t) => t.querySelector('.ms-active-mark'));

  /** The saved pill's text on the active tab of the default two-channel install. */
  async function activeSavedText() {
    const { unmount } = await renderLoaded();
    const text = status().textContent;
    unmount();
    return text;
  }

  it('one listed channel is active in all three, before the view answers and while the mode names another channel', async () => {
    const activeSaved = await activeSavedText();
    mocks.getModelRows.mockResolvedValue(rowsResponse({ channels: ['endpoint'] }));
    channel.view = null;
    const { rerender } = await renderLoaded();
    expect(markedTabs()).toEqual([tab('Endpoint')]);
    expect(note()?.querySelector('.ms-dot--on')).not.toBeNull();
    expect(status().textContent).toBe(activeSaved);

    // Claude Code can be the mode for chats while the agent runs on the endpoint.
    channel.view = channelView('claude_code');
    rerender(<AdminModelSelectionPage />);
    expect(markedTabs()).toEqual([tab('OpenRouter')]);
    expect(note()?.querySelector('.ms-dot--on')).not.toBeNull();
    expect(status().textContent).toBe(activeSaved);
  });

  it('with two channels, no tab is marked, noted or reads inactive until the view answers', async () => {
    const activeSaved = await activeSavedText();
    channel.view = null;
    const { rerender } = await renderLoaded();
    for (const name of ['Endpoint', 'Claude Code']) {
      fireEvent.click(tab(name));
      expect(markedTabs()).toHaveLength(0);
      expect(note()).toBeNull();
      expect(status().textContent).toBe(activeSaved);
    }

    channel.view = channelView('endpoint');
    rerender(<AdminModelSelectionPage />);
    expect(markedTabs()).toEqual([tab('OpenRouter')]);
    expect(note()?.querySelector('.ms-dot')).not.toBeNull();
    expect(note()?.querySelector('.ms-dot--on')).toBeNull();
    expect(status().textContent).not.toBe(activeSaved);
  });
});

describe('AdminModelSelectionPage - drafts', () => {
  it('an edit dirties its channel: the tab dot, the pill, Discard and Save', async () => {
    await renderLoaded();
    edit('endpoint', 'coder', ['openai/gpt-5.5']);

    expect(tab('OpenRouter').querySelector('.ps-tab-dot')).not.toBeNull();
    expect(tab('Claude Code').querySelector('.ps-tab-dot')).toBeNull();
    expect(status()).toHaveAttribute('data-state', 'unsaved');
    expect(screen.getByRole('button', { name: 'Discard' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Save OpenRouter rows' })).toBeEnabled();
    expect(within(region('Coder')).getAllByRole('listitem').map((li) => cell(li, '.ms-id'))).toEqual(['openai/gpt-5.5']);
  });

  it('keeps a draft across tab switches', async () => {
    await renderLoaded();
    edit('endpoint', 'coder', ['openai/gpt-5.5']);
    fireEvent.click(tab('Claude Code'));
    expect(status()).toHaveAttribute('data-state', 'saved');

    fireEvent.click(tab('OpenRouter'));
    expect(status()).toHaveAttribute('data-state', 'unsaved');
    expect(within(region('Coder')).getAllByRole('listitem').map((li) => cell(li, '.ms-id'))).toEqual(['openai/gpt-5.5']);
  });

  it('Save sends one PUT for the selected channel and keeps the other channel draft', async () => {
    const answer = rowsResponse();
    answer.rows.endpoint.coder = { models: ['openai/gpt-5.5'] };
    mocks.putModelRows.mockResolvedValue(answer);
    await renderLoaded();
    edit('endpoint', 'coder', ['openai/gpt-5.5']);
    edit('claude_code', 'coder', ['fable']);

    fireEvent.click(screen.getByRole('button', { name: 'Save OpenRouter rows' }));

    await waitFor(() => expect(status()).toHaveAttribute('data-state', 'saved'));
    expect(mocks.putModelRows).toHaveBeenCalledOnce();
    expect(mocks.putModelRows).toHaveBeenCalledWith('endpoint', {
      orchestrator: { models: ['anthropic/claude-sonnet-5.5'] },
      coder: { models: ['openai/gpt-5.5'] },
      reviewer: { models: ['openai/gpt-5.5'] },
    });
    expect(tab('OpenRouter').querySelector('.ps-tab-dot')).toBeNull();
    expect(tab('Claude Code').querySelector('.ps-tab-dot')).not.toBeNull();
    expect(mocks.getModelRows).toHaveBeenCalledOnce();
  });

  it('shows the rows as the PUT answered them, not the draft', async () => {
    const answer = rowsResponse();
    answer.rows.claude_code.coder = { models: ['claude-opus-5-5'] };
    mocks.putModelRows.mockResolvedValue(answer);
    channel.view = channelView('claude_code');
    await renderLoaded();
    edit('claude_code', 'coder', ['claude-opus-5.5']);

    fireEvent.click(screen.getByRole('button', { name: 'Save Claude Code rows' }));

    await waitFor(() => expect(status()).toHaveAttribute('data-state', 'saved'));
    // The server stores the form Claude Code runs; the saved rows were sonnet, claude-opus-5-5.
    expect(within(region('Coder')).getAllByRole('listitem').map((li) => cell(li, '.ms-id'))).toEqual(['claude-opus-5-5']);
  });

  it('the first edit on an empty channel reads unsaved', async () => {
    const res = rowsResponse();
    res.rows.claude_code = {};
    mocks.getModelRows.mockResolvedValue(res);
    await renderLoaded();
    fireEvent.click(tab('Claude Code'));
    expect(status()).toHaveAttribute('data-state', 'empty-default');

    edit('claude_code', 'coder', ['sonnet']);

    expect(status()).toHaveAttribute('data-state', 'unsaved');
    expect(screen.getByRole('button', { name: 'Save Claude Code rows' })).toBeEnabled();
  });

  it('shows Saving while the PUT is in flight', async () => {
    let answer!: (r: ModelRowsResponse) => void;
    mocks.putModelRows.mockReturnValue(new Promise((resolve) => (answer = resolve)));
    await renderLoaded();
    edit('endpoint', 'coder', ['openai/gpt-5.5']);

    fireEvent.click(screen.getByRole('button', { name: 'Save OpenRouter rows' }));
    expect(screen.getByRole('button', { name: 'Saving…' })).toBeDisabled();
    expect(screen.getByRole('button', { name: 'Discard' })).toBeDisabled();

    await act(async () => answer(rowsResponse()));
    expect(screen.getByRole('button', { name: 'Save OpenRouter rows' })).toBeInTheDocument();
  });

  it('Discard restores the saved rows of the selected channel without a request', async () => {
    await renderLoaded();
    edit('endpoint', 'coder', ['openai/gpt-5.5']);
    fireEvent.click(screen.getByRole('button', { name: 'Discard' }));

    expect(status()).toHaveAttribute('data-state', 'saved');
    expect(within(region('Coder')).getAllByRole('listitem').map((li) => cell(li, '.ms-id'))).toEqual([
      'deepseek/deepseek-v4-flash',
      'openrouter/pareto-code',
      'x/not-listed',
    ]);
    expect(mocks.putModelRows).not.toHaveBeenCalled();
  });

  it('a 422 shows the server details beside Save and keeps the draft', async () => {
    mocks.putModelRows.mockRejectedValue({ code: 'VALIDATION_ERROR', error: 'invalid model rows', details: 'coder: "x/gone" is not on the gateway list' });
    await renderLoaded();
    edit('endpoint', 'coder', ['x/gone']);

    fireEvent.click(screen.getByRole('button', { name: 'Save OpenRouter rows' }));

    expect(await screen.findByRole('alert')).toHaveTextContent('coder: "x/gone" is not on the gateway list');
    expect(status()).toHaveAttribute('data-state', 'unsaved');
    expect(within(region('Coder')).getAllByRole('listitem').map((li) => cell(li, '.ms-id'))).toEqual(['x/gone']);

    fireEvent.click(tab('Claude Code'));
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
  });

  it("keeps one channel's save error when the other channel saves", async () => {
    mocks.putModelRows
      .mockRejectedValueOnce({ code: 'VALIDATION_ERROR', error: 'invalid model rows', details: 'coder: "x/gone" is not on the gateway list' })
      .mockResolvedValueOnce(rowsResponse());
    await renderLoaded();
    edit('endpoint', 'coder', ['x/gone']);
    fireEvent.click(screen.getByRole('button', { name: 'Save OpenRouter rows' }));
    await screen.findByRole('alert');

    fireEvent.click(tab('Claude Code'));
    edit('claude_code', 'coder', ['fable']);
    fireEvent.click(screen.getByRole('button', { name: 'Save Claude Code rows' }));
    await waitFor(() => expect(mocks.putModelRows).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(screen.getByRole('button', { name: 'Save Claude Code rows' })).toBeDisabled());

    fireEvent.click(tab('OpenRouter'));
    expect(screen.getByRole('alert')).toHaveTextContent('coder: "x/gone" is not on the gateway list');
    expect(status()).toHaveAttribute('data-state', 'unsaved');
  });
});

describe('AdminModelSelectionPage - an edit made while a save is in flight', () => {
  const ORIGINAL = ['deepseek/deepseek-v4-flash', 'openrouter/pareto-code', 'x/not-listed'];
  const REORDERED = ['openrouter/pareto-code', 'deepseek/deepseek-v4-flash', 'x/not-listed'];
  const rowsOf = (ch: LLMChannel) => drafts.current!.rowsFor(ch);

  /** Starts a save of the selected channel and returns the PUT's answer function. */
  function startSave(label: string) {
    let answer!: (r: ModelRowsResponse) => void;
    mocks.putModelRows.mockReturnValue(new Promise((resolve) => (answer = resolve)));
    fireEvent.click(screen.getByRole('button', { name: `Save ${label} rows` }));
    expect(mocks.putModelRows).toHaveBeenCalledOnce();
    return (r: ModelRowsResponse) => act(async () => answer(r));
  }

  function expectUnsaved(tabName: string, label: string) {
    expect(status()).toHaveAttribute('data-state', 'unsaved');
    expect(tab(tabName).querySelector('.ps-tab-dot')).not.toBeNull();
    expect(screen.getByRole('button', { name: `Save ${label} rows` })).toBeEnabled();
  }

  it('an order changed back during the save stays as the draft, unsaved against the answer, and Discard shows the answer', async () => {
    await renderLoaded();
    edit('endpoint', 'coder', REORDERED);
    const answer = startSave('OpenRouter');

    edit('endpoint', 'coder', ORIGINAL);
    const saved = rowsResponse();
    saved.rows.endpoint.coder = { models: REORDERED };
    await answer(saved);

    expect(rowsOf('endpoint').coder?.models).toEqual(ORIGINAL);
    expectUnsaved('OpenRouter', 'OpenRouter');

    fireEvent.click(screen.getByRole('button', { name: 'Discard' }));
    expect(rowsOf('endpoint').coder?.models).toEqual(REORDERED);
    expect(status()).toHaveAttribute('data-state', 'saved');
  });

  it('an edit to another role during the save stays as the draft, unsaved against the answer', async () => {
    await renderLoaded();
    edit('endpoint', 'coder', REORDERED);
    const answer = startSave('OpenRouter');

    edit('endpoint', 'reviewer', ['openai/gpt-5.5', 'anthropic/claude-sonnet-5.5']);
    const saved = rowsResponse();
    saved.rows.endpoint.coder = { models: REORDERED };
    await answer(saved);

    expect(rowsOf('endpoint').coder?.models).toEqual(REORDERED);
    expect(rowsOf('endpoint').reviewer?.models).toEqual(['openai/gpt-5.5', 'anthropic/claude-sonnet-5.5']);
    expectUnsaved('OpenRouter', 'OpenRouter');
  });

  it('a Claude Code effort set during the save stays as the draft, unsaved against the answer', async () => {
    channel.view = channelView('claude_code');
    await renderLoaded();
    edit('claude_code', 'coder', ['claude-opus-5-5', 'sonnet']);
    const answer = startSave('Claude Code');

    act(() => drafts.current!.setEffort('claude_code', 'coder', 'high'));
    const saved = rowsResponse();
    saved.rows.claude_code.coder = { models: ['claude-opus-5-5', 'sonnet'] };
    await answer(saved);

    expect(rowsOf('claude_code').coder).toEqual({ models: ['claude-opus-5-5', 'sonnet'], effort: 'high' });
    expectUnsaved('Claude Code', 'Claude Code');
  });

  it('a Claude Code effort changed back during the save stays as the draft, unsaved against the answer', async () => {
    channel.view = channelView('claude_code');
    await renderLoaded();
    act(() => drafts.current!.setEffort('claude_code', 'orchestrator', 'low'));
    const answer = startSave('Claude Code');

    act(() => drafts.current!.setEffort('claude_code', 'orchestrator', 'high'));
    const saved = rowsResponse();
    saved.rows.claude_code.orchestrator = { models: ['opus'], effort: 'low' };
    await answer(saved);

    expect(rowsOf('claude_code').orchestrator).toEqual({ models: ['opus'], effort: 'high' });
    expectUnsaved('Claude Code', 'Claude Code');
  });
});

describe('AdminModelSelectionPage - focus after Save and Discard', () => {
  const saveButton = () => screen.getByRole('button', { name: 'Save OpenRouter rows' });

  it('a save moves focus to the channel tab, whether it succeeds or fails', async () => {
    mocks.putModelRows
      .mockRejectedValueOnce({ code: 'VALIDATION_ERROR', error: 'invalid model rows', details: 'coder: "x/gone" is not on the gateway list' })
      .mockResolvedValueOnce(rowsResponse());
    await renderLoaded();
    edit('endpoint', 'coder', ['x/gone']);

    saveButton().focus();
    fireEvent.click(saveButton());
    await screen.findByRole('alert');
    expect(tab('OpenRouter')).toHaveFocus();

    edit('endpoint', 'coder', ['openai/gpt-5.5']);
    saveButton().focus();
    fireEvent.click(saveButton());
    await waitFor(() => expect(status()).toHaveAttribute('data-state', 'saved'));
    expect(tab('OpenRouter')).toHaveFocus();
  });

  it('a save leaves focus alone when another tab was picked while it ran', async () => {
    let answer!: (r: ModelRowsResponse) => void;
    mocks.putModelRows.mockReturnValue(new Promise((resolve) => (answer = resolve)));
    await renderLoaded();
    edit('endpoint', 'coder', ['openai/gpt-5.5']);
    fireEvent.click(saveButton());

    fireEvent.click(tab('Claude Code'));
    tab('Claude Code').focus();
    await act(async () => answer(rowsResponse()));

    expect(tab('Claude Code')).toHaveFocus();
  });

  it('a save leaves focus where the operator moved it while the PUT ran, an open picker included', async () => {
    let answer!: (r: ModelRowsResponse) => void;
    mocks.putModelRows.mockImplementation(() => new Promise((resolve) => (answer = resolve)));
    await renderLoaded();
    await waitFor(() => expect(within(region('Reviewer')).getByRole('button', { name: 'Add a model to Reviewer' })).toBeEnabled());

    edit('endpoint', 'coder', ['openai/gpt-5.5']);
    saveButton().focus();
    fireEvent.click(saveButton());
    const remove = within(region('Reviewer')).getByRole('button', { name: 'Remove openai/gpt-5.5 from Reviewer' });
    remove.focus();
    await act(async () => answer(rowsResponse()));
    expect(remove).toHaveFocus();

    edit('endpoint', 'coder', ['deepseek/deepseek-v4-flash']);
    saveButton().focus();
    fireEvent.click(saveButton());
    fireEvent.click(within(region('Reviewer')).getByRole('button', { name: 'Add a model to Reviewer' }));
    const input = screen.getByRole('combobox', { name: 'Search models' });
    expect(input).toHaveFocus();
    await act(async () => answer(rowsResponse()));
    expect(screen.getByRole('dialog', { name: 'Add a model to Reviewer' })).toBeInTheDocument();
    expect(input).toHaveFocus();
  });

  it('Discard moves focus to the channel tab', async () => {
    await renderLoaded();
    edit('endpoint', 'coder', ['openai/gpt-5.5']);
    const discard = screen.getByRole('button', { name: 'Discard' });
    discard.focus();
    fireEvent.click(discard);

    expect(screen.queryByRole('button', { name: 'Discard' })).not.toBeInTheDocument();
    expect(tab('OpenRouter')).toHaveFocus();
  });

  it('a save error leaves with its draft: undoing the edit clears the alert', async () => {
    mocks.putModelRows.mockRejectedValue({ code: 'VALIDATION_ERROR', error: 'invalid model rows', details: 'coder: "x/gone" is not on the gateway list' });
    await renderLoaded();
    edit('endpoint', 'coder', ['deepseek/deepseek-v4-flash', 'openrouter/pareto-code', 'x/not-listed', 'x/gone']);
    fireEvent.click(saveButton());
    await screen.findByRole('alert');

    edit('endpoint', 'coder', ['deepseek/deepseek-v4-flash', 'openrouter/pareto-code', 'x/not-listed']);

    expect(status()).toHaveAttribute('data-state', 'saved');
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
  });
});

describe('AdminModelSelectionPage - role panels', () => {
  it('renders the three roles in order with their models and positions', async () => {
    await renderLoaded();
    const sections = screen.getByRole('tabpanel').querySelectorAll('section[data-role]');
    expect([...sections].map((s) => s.getAttribute('data-role'))).toEqual(['orchestrator', 'coder', 'reviewer']);
    expect(within(region('Coder')).getAllByRole('listitem').map((li) => cell(li, '.ms-pos'))).toEqual(['1', '2', '3']);
  });

  it('takes context and price from the endpoint list, with no price and absent models marked', async () => {
    await renderLoaded();
    await waitFor(() => expect(mocks.getChannelModels).toHaveBeenCalledWith('endpoint'));
    const rows = await waitFor(() => {
      const items = within(region('Coder')).getAllByRole('listitem');
      expect(cell(items[0], '.ms-ctx')).toBe('1.05M');
      return items;
    });
    expect(cell(rows[0], '.ms-price')).toBe('$0.09 / $0.18');
    expect(cell(rows[1], '.ms-ctx')).toBe('2M');
    expect(rows[1].querySelector('.ms-price .ms-noprice')).not.toBeNull();
    expect(cell(rows[2], '.ms-ctx')).toBe('-');
    expect(cell(rows[2], '.ms-price')).toBe('-');
    expect(listNotice()).toBeNull();
  });

  it('shows the list notice and no context or price while the endpoint list is unavailable', async () => {
    mocks.getChannelModels.mockResolvedValue(endpointList(false));
    await renderLoaded();

    await waitFor(() => expect(listNotice()).not.toBeNull());
    const first = within(region('Coder')).getAllByRole('listitem')[0];
    expect(cell(first, '.ms-ctx')).toBe('-');
    expect(cell(first, '.ms-price')).toBe('-');

    fireEvent.click(tab('Claude Code'));
    expect(listNotice()).toBeNull();
  });

  it('marks Claude Code entries as alias or exact version', async () => {
    channel.view = channelView('claude_code');
    await renderLoaded();
    expect(within(region('Coder')).getAllByRole('listitem').map((li) => cell(li, '.ms-kind'))).toEqual(['alias', 'exact version']);
    expect(within(region('Orchestrator')).getByRole('listitem').querySelector('.ms-pos')?.textContent).toBe('');
  });

  it('names the channel default an empty row falls back to', async () => {
    channel.view = channelView('claude_code');
    await renderLoaded();
    expect(within(region('Reviewer')).queryByRole('listitem')).not.toBeInTheDocument();
    expect(region('Reviewer').querySelector('.ms-empty code')).toHaveTextContent('claude-sonnet-5-5');
  });
});

describe('AdminModelSelectionPage - adding a model', () => {
  const addButton = (role: string) => within(region(role)).getByRole('button', { name: `Add a model to ${role}` });
  const pickerInput = () => screen.getByRole('combobox', { name: 'Search models' });
  const rowIds = (role: string) => within(region(role)).getAllByRole('listitem').map((li) => cell(li, '.ms-id'));
  const highlighted = () => document.getElementById(pickerInput().getAttribute('aria-activedescendant') ?? '');

  async function openPicker(role: string) {
    await waitFor(() => expect(addButton(role)).toBeEnabled());
    fireEvent.click(addButton(role));
    return screen.getByRole('dialog', { name: `Add a model to ${role}` });
  }

  function typeAndEnter(text: string) {
    fireEvent.change(pickerInput(), { target: { value: text } });
    fireEvent.keyDown(pickerInput(), { key: 'Enter' });
  }

  it('Enter adds the highlighted model at the end of the draft row, and Save sends it', async () => {
    mocks.putModelRows.mockResolvedValue(rowsResponse());
    await renderLoaded();
    await openPicker('Coder');

    expectAnnounced(() => typeAndEnter('gpt'));

    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(addButton('Coder')).toHaveFocus();
    expect(rowIds('Coder')).toEqual(['deepseek/deepseek-v4-flash', 'openrouter/pareto-code', 'x/not-listed', 'openai/gpt-5.5']);
    const added = within(region('Coder')).getAllByRole('listitem')[3];
    expect(cell(added, '.ms-pos')).toBe('4');
    expect(cell(added, '.ms-ctx')).toBe('1.05M');
    expect(cell(added, '.ms-price')).toBe('$5.00 / $30.00');
    expect(tab('OpenRouter').querySelector('.ps-tab-dot')).not.toBeNull();
    expect(status()).toHaveAttribute('data-state', 'unsaved');

    fireEvent.click(screen.getByRole('button', { name: 'Save OpenRouter rows' }));
    await waitFor(() => expect(mocks.putModelRows).toHaveBeenCalledOnce());
    expect(mocks.putModelRows).toHaveBeenCalledWith('endpoint', {
      orchestrator: { models: ['anthropic/claude-sonnet-5.5'] },
      coder: { models: ['deepseek/deepseek-v4-flash', 'openrouter/pareto-code', 'x/not-listed', 'openai/gpt-5.5'] },
      reviewer: { models: ['openai/gpt-5.5'] },
    });
  });

  it('Enter on a model already in the row adds nothing and announces why', async () => {
    await renderLoaded();
    await openPicker('Coder');

    expectAnnounced(() => typeAndEnter('openrouter/pareto-code'));

    expect(highlighted()).toHaveAttribute('aria-disabled', 'true');
    expect(screen.getByRole('dialog')).toBeInTheDocument();
    expect(rowIds('Coder')).toEqual(['deepseek/deepseek-v4-flash', 'openrouter/pareto-code', 'x/not-listed']);
    expect(status()).toHaveAttribute('data-state', 'saved');
  });

  it('a model on the blacklist the table shows is listed with its reason but cannot be added', async () => {
    mocks.adminModelBlacklist.mockResolvedValue({ models: [blacklistEntry({ slug: 'openai/gpt-5.5', reason: 'no tool calls' })] });
    await renderLoaded();
    await waitFor(() => expect(screen.getByRole('button', { name: 'Delist openai/gpt-5.5' })).toBeInTheDocument());
    await openPicker('Coder');

    expectAnnounced(() => typeAndEnter('openai/gpt-5.5'));

    expect(highlighted()).toHaveAttribute('aria-disabled', 'true');
    expect(highlighted()?.querySelector('.ms-opt-why')).toHaveTextContent('no tool calls');
    expect(rowIds('Coder')).toEqual(['deepseek/deepseek-v4-flash', 'openrouter/pareto-code', 'x/not-listed']);
    expect(status()).toHaveAttribute('data-state', 'saved');
  });

  it('a typed Claude Code ID is added in the form it is stored', async () => {
    mocks.putModelRows.mockResolvedValue(rowsResponse());
    channel.view = channelView('claude_code');
    await renderLoaded();
    await openPicker('Coder');

    typeAndEnter('claude-sonnet-5.5');

    expect(rowIds('Coder')).toEqual(['sonnet', 'claude-opus-5-5', 'claude-sonnet-5-5']);
    fireEvent.click(screen.getByRole('button', { name: 'Save Claude Code rows' }));
    await waitFor(() => expect(mocks.putModelRows).toHaveBeenCalledOnce());
    expect(mocks.putModelRows).toHaveBeenCalledWith('claude_code', {
      orchestrator: { models: ['opus'], effort: 'high' },
      coder: { models: ['sonnet', 'claude-opus-5-5', 'claude-sonnet-5-5'] },
    });
  });

  it('Add is disabled on the endpoint tab while the gateway list is unavailable, and not on Claude Code', async () => {
    mocks.getChannelModels.mockResolvedValue(endpointList(false));
    await renderLoaded();
    await waitFor(() => expect(listNotice()).not.toBeNull());

    for (const role of ['Orchestrator', 'Coder', 'Reviewer']) {
      expect(addButton(role)).toBeDisabled();
      expect(document.getElementById(addButton(role).getAttribute('aria-describedby') ?? '')).toHaveClass('ms-add-reason');
    }

    fireEvent.click(tab('Claude Code'));
    expect(addButton('Coder')).toBeEnabled();
    expect(addButton('Coder')).not.toHaveAttribute('aria-describedby');
  });

  it('keeps the endpoint Add buttons disabled, with no reason, until the blacklist answers', async () => {
    let answer!: (b: { models: ModelBlacklistEntry[] }) => void;
    mocks.adminModelBlacklist.mockReturnValue(new Promise((resolve) => (answer = resolve)));
    await renderLoaded();
    // The gateway's list is in: context shows.
    await waitFor(() => expect(cell(within(region('Coder')).getAllByRole('listitem')[0], '.ms-ctx')).toBe('1.05M'));

    expect(addButton('Coder')).toBeDisabled();
    expect(addButton('Coder')).not.toHaveAttribute('aria-describedby');

    await act(async () => answer({ models: [blacklistEntry({ slug: 'openai/gpt-5.5', reason: 'no tool calls' })] }));
    await openPicker('Coder');
    fireEvent.change(pickerInput(), { target: { value: 'openai/gpt-5.5' } });
    expect(highlighted()).toHaveAttribute('aria-disabled', 'true');
  });

  it('closes the picker when the shown channel changes without a tab click', async () => {
    channel.view = null;
    const { rerender } = await renderLoaded();
    await openPicker('Coder');

    channel.view = channelView('claude_code');
    rerender(<AdminModelSelectionPage />);
    expect(panelChannel()).toBe('claude_code');
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();

    channel.view = channelView('endpoint');
    rerender(<AdminModelSelectionPage />);
    expect(panelChannel()).toBe('endpoint');
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });

  it('keeps one picker open at a time, and a tab switch closes it', async () => {
    await renderLoaded();
    await openPicker('Coder');

    fireEvent.click(addButton('Reviewer'));
    expect(screen.getAllByRole('dialog')).toHaveLength(1);
    expect(screen.getByRole('dialog', { name: 'Add a model to Reviewer' })).toBeInTheDocument();
    expect(addButton('Coder')).toHaveAttribute('aria-expanded', 'false');

    fireEvent.click(tab('Claude Code'));
    fireEvent.click(tab('OpenRouter'));
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });

  it('Escape closes the picker and focuses its Add button; a click outside closes it', async () => {
    await renderLoaded();
    await openPicker('Coder');
    fireEvent.keyDown(pickerInput(), { key: 'Escape' });
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(addButton('Coder')).toHaveFocus();

    fireEvent.click(addButton('Coder'));
    fireEvent.mouseDown(region('Orchestrator'));
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });
});

describe('AdminModelSelectionPage - row length cap', () => {
  const addButton = (role: string) => within(region(role)).getByRole('button', { name: `Add a model to ${role}` });
  const reasonOf = (button: HTMLElement) => document.getElementById(button.getAttribute('aria-describedby') ?? '');
  const ids = (n: number, prefix = 'x/m-') => Array.from({ length: n }, (_, i) => `${prefix}${i}`);
  const draftModels = (ch: LLMChannel, role: 'orchestrator' | 'coder' | 'reviewer') => drafts.current!.rowsFor(ch)[role]?.models ?? [];

  async function renderReady() {
    await renderLoaded();
    await waitFor(() => expect(addButton('Coder')).toBeEnabled());
  }

  it('a full row disables its Add button with the reason; removing an entry enables it again', async () => {
    await renderReady();
    edit('endpoint', 'coder', ids(MAX_ROW_MODELS));

    expect(addButton('Coder')).toBeDisabled();
    expect(reasonOf(addButton('Coder'))).toHaveClass('ms-add-reason');
    expect(addButton('Reviewer')).toBeEnabled();

    fireEvent.click(within(region('Coder')).getByRole('button', { name: 'Remove x/m-0 from Coder' }));

    expect(draftModels('endpoint', 'coder')).toHaveLength(MAX_ROW_MODELS - 1);
    expect(addButton('Coder')).toBeEnabled();
    expect(addButton('Coder')).not.toHaveAttribute('aria-describedby');
  });

  it('a row one short of full takes one more model, then its Add button is disabled', async () => {
    await renderReady();
    edit('endpoint', 'coder', ids(MAX_ROW_MODELS - 1));

    fireEvent.click(addButton('Coder'));
    const input = screen.getByRole('combobox', { name: 'Search models' });
    fireEvent.change(input, { target: { value: 'gpt' } });
    fireEvent.keyDown(input, { key: 'Enter' });

    expect(draftModels('endpoint', 'coder')).toEqual([...ids(MAX_ROW_MODELS - 1), 'openai/gpt-5.5']);
    expect(addButton('Coder')).toBeDisabled();
    expect(reasonOf(addButton('Coder'))).toHaveClass('ms-add-reason');
    // The disabled Add button cannot keep focus: the new entry's remove button takes it.
    expect(within(region('Coder')).getByRole('button', { name: 'Remove openai/gpt-5.5 from Coder' })).toHaveFocus();
  });

  it("the gateway list's reason wins over the full row's while the list is unavailable", async () => {
    mocks.getChannelModels.mockResolvedValue(endpointList(false));
    await renderLoaded();
    await waitFor(() => expect(listNotice()).not.toBeNull());
    edit('endpoint', 'coder', ids(MAX_ROW_MODELS));

    expect(addButton('Coder')).toBeDisabled();
    // The reviewer row is not full, so its reason is the list's.
    expect(reasonOf(addButton('Coder'))?.textContent).toBe(reasonOf(addButton('Reviewer'))?.textContent);
  });

  it('a full row names its reason while the blacklist is still loading', async () => {
    mocks.adminModelBlacklist.mockReturnValue(new Promise(() => {}));
    await renderLoaded();
    await waitFor(() => expect(cell(within(region('Coder')).getAllByRole('listitem')[0], '.ms-ctx')).toBe('1.05M'));
    edit('endpoint', 'coder', ids(MAX_ROW_MODELS));

    expect(reasonOf(addButton('Coder'))).toHaveClass('ms-add-reason');
    expect(addButton('Reviewer')).toBeDisabled();
    expect(addButton('Reviewer')).not.toHaveAttribute('aria-describedby');
  });

  it('caps Claude Code rows too, but not the orchestrator slot beside a full row, nor the Blacklist button', async () => {
    mocks.adminModelBlacklist.mockResolvedValue({ models: ids(MAX_ROW_MODELS, 'y/bl-').map((slug) => blacklistEntry({ slug })) });
    await renderReady();
    edit('endpoint', 'coder', ids(MAX_ROW_MODELS));
    expect(screen.getByRole('button', { name: 'Blacklist a model' })).toBeEnabled();

    fireEvent.click(tab('Claude Code'));
    edit('claude_code', 'coder', ids(MAX_ROW_MODELS, 'claude-m-'));
    expect(addButton('Coder')).toBeDisabled();
    expect(reasonOf(addButton('Coder'))).toHaveClass('ms-add-reason');
    expect(within(region('Orchestrator')).getByRole('button', { name: 'Change the Orchestrator model' })).toBeEnabled();
  });
});

describe('AdminModelSelectionPage - the endpoint list loading', () => {
  const addButton = (role: string) => within(region(role)).getByRole('button', { name: `Add a model to ${role}` });

  it('while the list loads, every endpoint Add and the Blacklist button are disabled with no reason, and no list notice shows', async () => {
    mocks.getChannelModels.mockReturnValue(new Promise(() => {}));
    mocks.adminModelBlacklist.mockResolvedValue({ models: [blacklistEntry()] });
    await renderLoaded();
    await waitFor(() => expect(screen.getByRole('button', { name: 'Delist moonshotai/kimi-k3' })).toBeInTheDocument());

    const buttons = [...['Orchestrator', 'Coder', 'Reviewer'].map(addButton), screen.getByRole('button', { name: 'Blacklist a model' })];
    for (const b of buttons) {
      expect(b).toBeDisabled();
      expect(b).not.toHaveAttribute('aria-describedby');
    }
    expect(listNotice()).toBeNull();
  });

  it("a full Claude Code row never gives the gateway list's reason, even while that list is down", async () => {
    mocks.getChannelModels.mockResolvedValue(endpointList(false));
    await renderLoaded();
    await waitFor(() => expect(listNotice()).not.toBeNull());
    const listReason = document.getElementById(addButton('Coder').getAttribute('aria-describedby') ?? '')?.textContent;
    expect(listReason).toBeTruthy();

    fireEvent.click(tab('Claude Code'));
    edit('claude_code', 'coder', Array.from({ length: MAX_ROW_MODELS }, (_, i) => `claude-m-${i}`));

    const ccReason = document.getElementById(addButton('Coder').getAttribute('aria-describedby') ?? '');
    expect(ccReason).toHaveClass('ms-add-reason');
    expect(ccReason?.textContent).not.toBe(listReason);
  });

  it('an install whose only channel is Claude Code never asks for the endpoint list', async () => {
    mocks.getModelRows.mockResolvedValue(rowsResponse({ channels: ['claude_code'] }));
    channel.view = channelView('claude_code', { endpoint: null, switchable: false });
    await renderLoaded();
    await waitFor(() => expect(mocks.adminModelBlacklist).toHaveBeenCalled());

    expect(panelChannel()).toBe('claude_code');
    expect(mocks.getChannelModels).not.toHaveBeenCalledWith('endpoint');
  });
});

describe('AdminModelSelectionPage - the Claude Code orchestrator slot', () => {
  const slotButton = (verb: 'Choose' | 'Change') => within(region('Orchestrator')).queryByRole('button', { name: `${verb} the Orchestrator model` });
  const pickerInput = () => screen.getByRole('combobox', { name: 'Search models' });
  const highlighted = () => document.getElementById(pickerInput().getAttribute('aria-activedescendant') ?? '');
  const slotModels = () => drafts.current!.rowsFor('claude_code').orchestrator?.models ?? [];

  function typeAndEnter(text: string) {
    fireEvent.change(pickerInput(), { target: { value: text } });
    fireEvent.keyDown(pickerInput(), { key: 'Enter' });
  }

  beforeEach(() => {
    channel.view = channelView('claude_code');
  });

  it('offers Change while the slot holds its model and Choose once it is empty, never Add', async () => {
    await renderLoaded();
    expect(slotButton('Change')).toHaveClass('bf-btn-ghost', 'bf-btn-sm');
    expect(slotButton('Choose')).toBeNull();
    expect(within(region('Orchestrator')).queryByRole('button', { name: /^Add a model/ })).toBeNull();

    edit('claude_code', 'orchestrator', []);

    expect(slotButton('Choose')).toHaveClass('bf-btn-ghost', 'bf-btn-sm');
    expect(slotButton('Change')).toBeNull();
  });

  it('a pick replaces the one model, closes the picker, focuses the button and announces; Save sends one model', async () => {
    mocks.putModelRows.mockResolvedValue(rowsResponse());
    await renderLoaded();
    fireEvent.click(slotButton('Change')!);
    expect(slotButton('Change')).toHaveAttribute('aria-expanded', 'true');
    expect(screen.getByRole('dialog', { name: 'Change the Orchestrator model' })).toBeInTheDocument();

    expectAnnounced(() => typeAndEnter('sonnet'));

    expect(slotModels()).toEqual(['sonnet']);
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(slotButton('Change')).toHaveFocus();
    expect(within(region('Orchestrator')).getAllByRole('listitem').map((li) => cell(li, '.ms-id'))).toEqual(['sonnet']);
    expect(status()).toHaveAttribute('data-state', 'unsaved');

    // A typed exact version replaces it too, in its stored form.
    fireEvent.click(slotButton('Change')!);
    typeAndEnter('claude-opus-5.5');
    expect(slotModels()).toEqual(['claude-opus-5-5']);

    fireEvent.click(screen.getByRole('button', { name: 'Save Claude Code rows' }));
    await waitFor(() => expect(mocks.putModelRows).toHaveBeenCalledOnce());
    expect(mocks.putModelRows.mock.calls[0][1].orchestrator).toEqual({ models: ['claude-opus-5-5'], effort: 'high' });
  });

  it('Choose fills an empty slot with one model and becomes Change', async () => {
    const res = rowsResponse();
    delete res.rows.claude_code.orchestrator;
    mocks.getModelRows.mockResolvedValue(res);
    await renderLoaded();
    expect(region('Orchestrator').querySelector('.ms-empty')).not.toBeNull();

    fireEvent.click(slotButton('Choose')!);
    typeAndEnter('opus');

    expect(slotModels()).toEqual(['opus']);
    expect(slotButton('Change')).toHaveFocus();
    expect(region('Orchestrator').querySelector('.ms-empty')).toBeNull();
  });

  it('lists the current model as disabled: Enter on it changes nothing and says why', async () => {
    await renderLoaded();
    fireEvent.click(slotButton('Change')!);

    expectAnnounced(() => typeAndEnter('opus'));

    expect(highlighted()).toHaveAttribute('aria-disabled', 'true');
    expect(screen.getByRole('dialog')).toBeInTheDocument();
    expect(slotModels()).toEqual(['opus']);
    expect(status()).toHaveAttribute('data-state', 'saved');
  });
});

describe('AdminModelSelectionPage - Claude Code effort', () => {
  const effortSelect = (role: string) => within(region(role)).queryByRole<HTMLSelectElement>('combobox', { name: `${role} effort` });
  const saveClaudeCode = async () => {
    fireEvent.click(screen.getByRole('button', { name: 'Save Claude Code rows' }));
    await waitFor(() => expect(mocks.putModelRows).toHaveBeenCalledOnce());
    expect(mocks.putModelRows.mock.calls[0][0]).toBe('claude_code');
    return mocks.putModelRows.mock.calls[0][1] as Record<string, Record<string, unknown>>;
  };

  beforeEach(() => {
    channel.view = channelView('claude_code');
    mocks.putModelRows.mockResolvedValue(rowsResponse());
  });

  it("shows each row's effort, unset where the row has none", async () => {
    await renderLoaded();
    expect(effortSelect('Orchestrator')).toHaveValue('high');
    expect(effortSelect('Orchestrator')!.parentElement).not.toHaveClass('ms-select--unset');
    expect(effortSelect('Coder')).toHaveValue('');
    expect(effortSelect('Coder')!.parentElement).toHaveClass('ms-select--unset');
    expect([...effortSelect('Coder')!.options].map((o) => o.value)).toEqual(['', 'low', 'medium', 'high', 'xhigh', 'max']);
  });

  it("an effort change dirties the tab, Discard puts the select back, and Save sends that role's effort", async () => {
    await renderLoaded();

    fireEvent.change(effortSelect('Coder')!, { target: { value: 'max' } });

    expect(drafts.current!.rowsFor('claude_code').coder?.effort).toBe('max');
    expect(effortSelect('Coder')).toHaveValue('max');
    expect(effortSelect('Coder')!.parentElement).not.toHaveClass('ms-select--unset');
    expect(tab('Claude Code').querySelector('.ps-tab-dot')).not.toBeNull();
    expect(status()).toHaveAttribute('data-state', 'unsaved');

    fireEvent.click(screen.getByRole('button', { name: 'Discard' }));

    expect(effortSelect('Coder')).toHaveValue('');
    expect(effortSelect('Coder')!.parentElement).toHaveClass('ms-select--unset');
    expect(Object.keys(drafts.current!.rowsFor('claude_code').coder!)).toEqual(['models']);
    expect(status()).toHaveAttribute('data-state', 'saved');

    fireEvent.change(effortSelect('Coder')!, { target: { value: 'max' } });
    expect(await saveClaudeCode()).toEqual({
      orchestrator: { models: ['opus'], effort: 'high' },
      coder: { models: ['sonnet', 'claude-opus-5-5'], effort: 'max' },
    });
  });

  it('the unset option sends no effort key', async () => {
    await renderLoaded();

    fireEvent.change(effortSelect('Orchestrator')!, { target: { value: '' } });

    expect(effortSelect('Orchestrator')!.parentElement).toHaveClass('ms-select--unset');
    expect(status()).toHaveAttribute('data-state', 'unsaved');
    const body = await saveClaudeCode();
    expect(Object.keys(body.orchestrator)).toEqual(['models']);
    expect(Object.keys(body.coder)).toEqual(['models']);
  });

  it('shows no effort select on an empty row or on the endpoint tab', async () => {
    await renderLoaded();
    expect(effortSelect('Reviewer')).toBeNull();
    expect(effortSelect('Coder')).not.toBeNull();

    edit('claude_code', 'coder', []);
    expect(effortSelect('Coder')).toBeNull();

    fireEvent.click(tab('OpenRouter'));
    expect(screen.getByRole('tabpanel').querySelector('select')).toBeNull();
  });

  it('the unset option names the channel effort when one is set, and no level when none is', async () => {
    const defaults = rowsResponse().defaults;
    mocks.getModelRows.mockResolvedValue(rowsResponse({ defaults: { ...defaults, claude_code: { ...defaults.claude_code, effort: 'medium' } } }));
    const { unmount } = await renderLoaded();
    let unset = effortSelect('Coder')!.selectedOptions[0];
    expect(unset.value).toBe('');
    expect(unset.textContent).toContain('medium');
    unmount();

    mocks.getModelRows.mockResolvedValue(rowsResponse());
    await renderLoaded();
    unset = effortSelect('Coder')!.selectedOptions[0];
    expect(unset.value).toBe('');
    expect(EFFORTS.some((level) => unset.textContent?.includes(level))).toBe(false);
  });

  it('a row emptied and filled again starts with its effort unset', async () => {
    await renderLoaded();
    fireEvent.click(region('Orchestrator').querySelector<HTMLButtonElement>('button.ms-icon-btn--remove')!);
    expect(effortSelect('Orchestrator')).toBeNull();

    fireEvent.click(within(region('Orchestrator')).getByRole('button', { name: 'Choose the Orchestrator model' }));
    fireEvent.change(screen.getByRole('combobox', { name: 'Search models' }), { target: { value: 'opus' } });
    fireEvent.keyDown(screen.getByRole('combobox', { name: 'Search models' }), { key: 'Enter' });

    expect(drafts.current!.rowsFor('claude_code').orchestrator).toEqual({ models: ['opus'] });
    expect(effortSelect('Orchestrator')).toHaveValue('');
    expect(status()).toHaveAttribute('data-state', 'unsaved');
  });
});

describe('AdminModelSelectionPage - reordering', () => {
  const ROW_HEIGHT = 40;
  const rows = (role: string) => within(region(role)).getAllByRole('listitem');
  const rowIds = (role: string) => rows(role).map((li) => cell(li, '.ms-id'));
  const grip = (role: string, i: number) => rows(role)[i].querySelector<HTMLButtonElement>('button.ms-grip')!;
  const draftModels = (ch: LLMChannel, role: 'orchestrator' | 'coder' | 'reviewer') => drafts.current!.rowsFor(ch)[role]?.models;

  // dnd-kit's keyboard sorting reads the rows' rects; jsdom lays nothing out, so rows stack in DOM order.
  beforeEach(() => {
    Object.defineProperty(HTMLElement.prototype, 'getBoundingClientRect', {
      configurable: true,
      value(this: HTMLElement) {
        const parent = this.parentElement;
        const index = this.matches('li.ms-row') && parent ? [...parent.children].indexOf(this) : -1;
        const top = index < 0 ? 0 : 40 + index * ROW_HEIGHT;
        const height = index < 0 ? 0 : ROW_HEIGHT;
        const width = index < 0 ? 0 : 600;
        return { x: 0, y: top, top, left: 0, width, height, right: width, bottom: top + height, toJSON: () => ({}) };
      },
    });
  });
  afterEach(() => {
    Reflect.deleteProperty(HTMLElement.prototype, 'getBoundingClientRect');
  });

  const key = (code: string, k = code) => fireEvent.keyDown(document.activeElement ?? document.body, { key: k, code });

  /** Focuses the grip and presses Space; the keyboard sensor takes the next keys from a timeout. */
  async function lift(el: HTMLElement) {
    act(() => el.focus());
    key('Space', ' ');
    await act(() => new Promise((resolve) => setTimeout(resolve, 0)));
  }

  it('Space, ArrowDown, Space moves an entry down one place in the draft, and Save sends the new order', async () => {
    mocks.putModelRows.mockResolvedValue(rowsResponse());
    await renderLoaded();
    await waitFor(() => expect(cell(rows('Coder')[0], '.ms-ctx')).toBe('1.05M'));

    await lift(grip('Coder', 0));
    expect(grip('Coder', 0)).toHaveAttribute('aria-pressed', 'true');
    expect(rows('Coder')[0]).toHaveClass('is-dragging');

    key('ArrowDown');
    key('Space', ' ');

    expect(draftModels('endpoint', 'coder')).toEqual(['openrouter/pareto-code', 'deepseek/deepseek-v4-flash', 'x/not-listed']);
    expect(rowIds('Coder')).toEqual(['openrouter/pareto-code', 'deepseek/deepseek-v4-flash', 'x/not-listed']);
    expect(rows('Coder').map((li) => cell(li, '.ms-pos'))).toEqual(['1', '2', '3']);
    expect(rows('Coder').some((li) => li.classList.contains('is-dragging'))).toBe(false);
    expect(grip('Coder', 1).getAttribute('aria-label')).toContain('position 2 of 3');
    expect(tab('OpenRouter').querySelector('.ps-tab-dot')).not.toBeNull();
    expect(status()).toHaveAttribute('data-state', 'unsaved');
    // dnd-kit puts focus back on the moved entry's grip.
    await waitFor(() => expect(grip('Coder', 1)).toHaveFocus());

    fireEvent.click(screen.getByRole('button', { name: 'Save OpenRouter rows' }));
    await waitFor(() => expect(mocks.putModelRows).toHaveBeenCalledOnce());
    expect(mocks.putModelRows).toHaveBeenCalledWith('endpoint', {
      orchestrator: { models: ['anthropic/claude-sonnet-5.5'] },
      coder: { models: ['openrouter/pareto-code', 'deepseek/deepseek-v4-flash', 'x/not-listed'] },
      reviewer: { models: ['openai/gpt-5.5'] },
    });
  });

  /** A primary-button pointer at y on the stubbed rows (the first coder row spans 40 to 80). */
  const pointer = (clientY: number) => ({ isPrimary: true, button: 0, pointerId: 1, clientX: 10, clientY });

  async function pointerMove(clientY: number) {
    fireEvent.pointerMove(document, pointer(clientY));
    await act(async () => {});
  }

  it('a pointer drag on the grip lifts the entry past 5 px and the drop reorders the draft', async () => {
    await renderLoaded();
    fireEvent.pointerDown(grip('Coder', 0), pointer(60));

    await pointerMove(63);
    expect(rows('Coder')[0]).not.toHaveClass('is-dragging');
    await pointerMove(66);
    expect(rows('Coder')[0]).toHaveClass('is-dragging');

    await pointerMove(105);
    fireEvent.pointerUp(document, pointer(105));
    await act(async () => {});

    expect(draftModels('endpoint', 'coder')).toEqual(['openrouter/pareto-code', 'deepseek/deepseek-v4-flash', 'x/not-listed']);
    expect(status()).toHaveAttribute('data-state', 'unsaved');
  });

  it('a pointer drag starts only on the grip, not on the rest of the row', async () => {
    await renderLoaded();
    fireEvent.pointerDown(rows('Coder')[0].querySelector('.ms-id')!, pointer(60));

    await pointerMove(80);
    expect(rows('Coder')[0]).not.toHaveClass('is-dragging');
    fireEvent.pointerUp(document, pointer(80));
    await act(async () => {});

    expect(draftModels('endpoint', 'coder')).toEqual(['deepseek/deepseek-v4-flash', 'openrouter/pareto-code', 'x/not-listed']);
    expect(status()).toHaveAttribute('data-state', 'saved');
  });

  it('two ArrowUps from the last place move an entry to the top', async () => {
    await renderLoaded();
    await lift(grip('Coder', 2));
    key('ArrowUp');
    key('ArrowUp');
    key('Enter');

    expect(draftModels('endpoint', 'coder')).toEqual(['x/not-listed', 'deepseek/deepseek-v4-flash', 'openrouter/pareto-code']);
  });

  it('Escape after a move puts the entry back and leaves the draft clean', async () => {
    await renderLoaded();
    await lift(grip('Coder', 0));
    key('ArrowDown');
    // The move shows before the drop: the entry below shifts up into the lifted entry's place, and the positions follow.
    expect(rows('Coder')[1].style.transform).toContain(`-${ROW_HEIGHT}px`);
    expect(rows('Coder').map((li) => cell(li, '.ms-pos'))).toEqual(['2', '1', '3']);

    key('Escape');

    expect(rows('Coder').some((li) => li.classList.contains('is-dragging'))).toBe(false);
    expect(rows('Coder').map((li) => cell(li, '.ms-pos'))).toEqual(['1', '2', '3']);
    expect(rowIds('Coder')).toEqual(['deepseek/deepseek-v4-flash', 'openrouter/pareto-code', 'x/not-listed']);
    expect(draftModels('endpoint', 'coder')).toEqual(['deepseek/deepseek-v4-flash', 'openrouter/pareto-code', 'x/not-listed']);
    expect(status()).toHaveAttribute('data-state', 'saved');
    expect(tab('OpenRouter').querySelector('.ps-tab-dot')).toBeNull();
  });

  it('a lifted entry stays lifted when focus moves away, and the next Tab drops it in place', async () => {
    await renderLoaded();
    await lift(grip('Coder', 0));
    act(() => tab('OpenRouter').focus());
    fireEvent.mouseDown(region('Reviewer'));
    fireEvent.click(region('Reviewer'));
    expect(grip('Coder', 0)).toHaveAttribute('aria-pressed', 'true');

    key('Tab');

    expect(grip('Coder', 0)).not.toHaveAttribute('aria-pressed');
    expect(rows('Coder')[0]).not.toHaveClass('is-dragging');
    expect(status()).toHaveAttribute('data-state', 'saved');
  });

  it('switching tabs abandons a lifted move: a later drop changes no draft', async () => {
    await renderLoaded();
    await lift(grip('Coder', 0));
    key('ArrowDown');
    fireEvent.click(tab('Claude Code'));

    fireEvent.keyDown(document.body, { key: 'Enter', code: 'Enter' });

    expect(drafts.current!.isDirty('endpoint')).toBe(false);
    expect(drafts.current!.isDirty('claude_code')).toBe(false);
    expect(draftModels('endpoint', 'coder')).toEqual(['deepseek/deepseek-v4-flash', 'openrouter/pareto-code', 'x/not-listed']);
    expect(tab('OpenRouter').querySelector('.ps-tab-dot')).toBeNull();
    expect(status()).toHaveAttribute('data-state', 'saved');
  });

  it('dnd-kit reads the pick-up through its own live region, not cut off by the entry being over its own place', async () => {
    await renderLoaded();
    await lift(grip('Coder', 1));

    const items = ['deepseek/deepseek-v4-flash', 'openrouter/pareto-code', 'x/not-listed'];
    const active = { id: items[1], data: { current: { sortable: { containerId: 'coder', index: 1, items } } }, rect: { current: { initial: null, translated: null } } } as Active;
    const dndRegion = region('Coder').querySelector('[id^="DndLiveRegion"]');
    expect(dndRegion?.textContent).toBe(MODEL_ROW_DND_ACCESSIBILITY.announcements.onDragStart({ active }));
    expect(live().textContent).toBe('');
  });

  it('gives each grip the sortable attributes and the instructions', async () => {
    await renderLoaded();
    const g = grip('Coder', 2);
    expect(g).toHaveAttribute('aria-roledescription', 'sortable');
    expect(g.getAttribute('aria-label')).toContain('x/not-listed');
    expect(g.getAttribute('aria-label')).toContain('3 of 3');
    // dnd-kit renders the instructions from an effect after it mounts.
    await waitFor(() =>
      expect(document.getElementById(g.getAttribute('aria-describedby') ?? '')?.textContent).toBe(MODEL_ROW_DND_ACCESSIBILITY.screenReaderInstructions.draggable),
    );
  });

  it('the Claude Code orchestrator slot has no grip but can be removed; the other rows have grips', async () => {
    channel.view = channelView('claude_code');
    await renderLoaded();
    const slot = within(region('Orchestrator')).getByRole('listitem');
    expect(slot.querySelector('.ms-grip')).toBeNull();
    expect(slot.querySelector('.ms-icon-btn--remove')).not.toBeNull();
    expect(rows('Coder').every((li) => li.querySelector('.ms-grip') !== null)).toBe(true);

    fireEvent.click(tab('OpenRouter'));
    expect(within(region('Orchestrator')).getByRole('listitem').querySelector('.ms-grip')).not.toBeNull();
  });
});

describe('AdminModelSelectionPage - removing', () => {
  const rows = (role: string) => within(region(role)).queryAllByRole('listitem');
  const removeButtons = (role: string) => [...region(role).querySelectorAll<HTMLButtonElement>('button.ms-icon-btn--remove')];
  const draftModels = (ch: LLMChannel, role: 'orchestrator' | 'coder' | 'reviewer') => drafts.current!.rowsFor(ch)[role]?.models ?? [];

  it('takes the entry out of the draft, renumbers, keeps focus at that position and announces', async () => {
    await renderLoaded();
    const second = removeButtons('Coder')[1];
    expect(second.getAttribute('aria-label')).toContain('openrouter/pareto-code');

    expectAnnounced(() => fireEvent.click(second));

    expect(draftModels('endpoint', 'coder')).toEqual(['deepseek/deepseek-v4-flash', 'x/not-listed']);
    expect(rows('Coder').map((li) => cell(li, '.ms-id'))).toEqual(['deepseek/deepseek-v4-flash', 'x/not-listed']);
    expect(rows('Coder').map((li) => cell(li, '.ms-pos'))).toEqual(['1', '2']);
    expect(removeButtons('Coder')[1]).toHaveFocus();
    expect(tab('OpenRouter').querySelector('.ps-tab-dot')).not.toBeNull();
    expect(status()).toHaveAttribute('data-state', 'unsaved');
  });

  it('removing the last entry focuses the remove button now last, then the Add button once the row is empty', async () => {
    mocks.putModelRows.mockResolvedValue(rowsResponse());
    await renderLoaded();
    await waitFor(() => expect(within(region('Coder')).getByRole('button', { name: 'Add a model to Coder' })).toBeEnabled());

    fireEvent.click(removeButtons('Coder')[2]);
    expect(removeButtons('Coder')[1]).toHaveFocus();
    fireEvent.click(removeButtons('Coder')[1]);
    fireEvent.click(removeButtons('Coder')[0]);

    expect(draftModels('endpoint', 'coder')).toEqual([]);
    expect(rows('Coder')).toHaveLength(0);
    expect(region('Coder').querySelector('.ms-empty')).not.toBeNull();
    expect(within(region('Coder')).getByRole('button', { name: 'Add a model to Coder' })).toHaveFocus();

    fireEvent.click(screen.getByRole('button', { name: 'Save OpenRouter rows' }));
    await waitFor(() => expect(mocks.putModelRows).toHaveBeenCalledOnce());
    expect(mocks.putModelRows).toHaveBeenCalledWith('endpoint', {
      orchestrator: { models: ['anthropic/claude-sonnet-5.5'] },
      reviewer: { models: ['openai/gpt-5.5'] },
    });
  });

  it('keeps focus in the panel when no Add button can take it', async () => {
    mocks.getChannelModels.mockResolvedValue(endpointList(false));
    await renderLoaded();
    await waitFor(() => expect(listNotice()).not.toBeNull());

    fireEvent.click(removeButtons('Orchestrator')[0]);

    expect(draftModels('endpoint', 'orchestrator')).toEqual([]);
    expect(region('Orchestrator').contains(document.activeElement)).toBe(true);
  });

  it('empties the Claude Code orchestrator slot, leaving the empty text and focus on Choose', async () => {
    channel.view = channelView('claude_code');
    await renderLoaded();

    expectAnnounced(() => fireEvent.click(removeButtons('Orchestrator')[0]));

    expect(draftModels('claude_code', 'orchestrator')).toEqual([]);
    expect(region('Orchestrator').querySelector('.ms-empty')).not.toBeNull();
    expect(within(region('Orchestrator')).getByRole('button', { name: 'Choose the Orchestrator model' })).toHaveFocus();
    expect(status()).toHaveAttribute('data-state', 'unsaved');
  });
});

describe('AdminModelSelectionPage - row flags', () => {
  const row = (role: string, id: string) => within(region(role)).getAllByRole('listitem').find((li) => cell(li, '.ms-id') === id)!;
  const flagged = (role: string) =>
    within(region(role))
      .queryAllByRole('listitem')
      .filter((li) => li.querySelector('.ms-flag-line'))
      .map((li) => cell(li, '.ms-id'));
  const chips = (li: HTMLElement) => [...li.querySelectorAll('.ms-model > .chip-pill')];

  async function renderWithBlacklist(entries: ModelBlacklistEntry[]) {
    mocks.adminModelBlacklist.mockResolvedValue({ models: entries });
    const utils = await renderLoaded();
    if (entries.length > 0) await waitFor(() => expect(screen.getByRole('button', { name: `Delist ${entries[0].slug}` })).toBeInTheDocument());
    return utils;
  }

  it('flags a blacklisted endpoint entry with the chip and its reason, keeping its context and price', async () => {
    await renderWithBlacklist([blacklistEntry({ slug: 'openrouter/pareto-code', reason: 'no tool calls' })]);
    await waitFor(() => expect(cell(row('Coder', 'deepseek/deepseek-v4-flash'), '.ms-ctx')).toBe('1.05M'));

    const li = row('Coder', 'openrouter/pareto-code');
    expect(li).toHaveClass('ms-row--flag-bl');
    expect(li).not.toHaveClass('ms-row--flag-gone');
    expect(chips(li)).toHaveLength(1);
    expect(chips(li)[0]).not.toHaveClass('ms-chip-gone');
    expect(li.querySelector('.ms-flag-line')).toHaveTextContent('no tool calls');
    expect(cell(li, '.ms-ctx')).toBe('2M');
    expect(row('Coder', 'deepseek/deepseek-v4-flash').className).toBe('ms-row');
  });

  it('never flags on the Claude Code tab, even an ID blacklisted and flagged on the endpoint tab', async () => {
    const res = rowsResponse();
    res.rows.endpoint.reviewer = { models: ['openai/gpt-5.5', 'claude-opus-5-5'] };
    mocks.getModelRows.mockResolvedValue(res);
    const list = endpointList();
    list.models.push(model('claude-opus-5-5', 1_000_000, [15, 75]));
    mocks.getChannelModels.mockResolvedValue(list);
    await renderWithBlacklist([blacklistEntry({ slug: 'claude-opus-5-5', reason: 'no tool calls' })]);

    await waitFor(() => expect(row('Reviewer', 'claude-opus-5-5')).toHaveClass('ms-row--flag-bl'));

    fireEvent.click(tab('Claude Code'));
    expect(row('Coder', 'claude-opus-5-5')).not.toHaveClass('ms-row--flag-bl');
    for (const role of ['Orchestrator', 'Coder']) expect(flagged(role)).toEqual([]);
  });

  it('flags an entry the available gateway list no longer serves, with context and price "-"', async () => {
    await renderLoaded();
    await waitFor(() => expect(row('Coder', 'x/not-listed')).toHaveClass('ms-row--flag-gone'));

    const li = row('Coder', 'x/not-listed');
    expect(chips(li).map((c) => c.classList.contains('ms-chip-gone'))).toEqual([true]);
    expect(li.querySelector('.ms-flag-line')).not.toBeNull();
    expect(cell(li, '.ms-ctx')).toBe('-');
    expect(cell(li, '.ms-price')).toBe('-');
    for (const role of ['Orchestrator', 'Coder', 'Reviewer']) expect(flagged(role).filter((id) => id !== 'x/not-listed')).toEqual([]);
  });

  it('flags nothing as not served while the list is unavailable, but still flags a blacklisted entry', async () => {
    mocks.getChannelModels.mockResolvedValue(endpointList(false));
    await renderWithBlacklist([blacklistEntry({ slug: 'openai/gpt-5.5', reason: 'no tool calls' })]);
    await waitFor(() => expect(listNotice()).not.toBeNull());

    expect(document.querySelectorAll('.ms-row--flag-gone')).toHaveLength(0);
    expect(row('Reviewer', 'openai/gpt-5.5')).toHaveClass('ms-row--flag-bl');
    expect(flagged('Coder')).toEqual([]);
  });

  it('a blacklisted entry the list no longer serves carries the blacklist flag only', async () => {
    await renderWithBlacklist([blacklistEntry({ slug: 'x/not-listed', reason: 'no tool calls' })]);
    await waitFor(() => expect(cell(row('Coder', 'deepseek/deepseek-v4-flash'), '.ms-ctx')).toBe('1.05M'));

    const li = row('Coder', 'x/not-listed');
    expect(li).toHaveClass('ms-row--flag-bl');
    expect(li).not.toHaveClass('ms-row--flag-gone');
    expect(li.querySelector('.ms-chip-gone')).toBeNull();
    expect(li.querySelectorAll('.ms-flag-line')).toHaveLength(1);
  });
});

describe('AdminModelSelectionPage - blacklist', () => {
  const blacklistButton = () => screen.getByRole('button', { name: 'Blacklist a model' });
  const pickerInput = () => screen.getByRole('combobox', { name: 'Search models' });
  const highlighted = () => document.getElementById(pickerInput().getAttribute('aria-activedescendant') ?? '');

  async function openBlacklistPicker() {
    await waitFor(() => expect(blacklistButton()).toBeEnabled());
    fireEvent.click(blacklistButton());
    return screen.getByRole('dialog', { name: 'Blacklist a model' });
  }

  function typeAndEnter(text: string) {
    fireEvent.change(pickerInput(), { target: { value: text } });
    fireEvent.keyDown(pickerInput(), { key: 'Enter' });
  }

  it('sits under the endpoint tab only, with its Blacklist button', async () => {
    mocks.adminModelBlacklist.mockResolvedValue({ models: [blacklistEntry()] });
    await renderLoaded();
    expect(await screen.findByText('moonshotai/kimi-k3')).toBeInTheDocument();
    expect(blacklistButton()).toBeInTheDocument();

    fireEvent.click(tab('Claude Code'));
    expect(screen.queryByText('moonshotai/kimi-k3')).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Delist moonshotai/kimi-k3' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Blacklist a model' })).not.toBeInTheDocument();
  });

  it('a pick posts the slug once, closes the picker onto its button, and refreshes the table, the row flags and the endpoint list', async () => {
    const added = blacklistEntry({ slug: 'openai/gpt-5.5', reason: 'blacklisted by operator', sample_card: '', reported_by: 'operator' });
    mocks.adminModelBlacklist.mockResolvedValueOnce({ models: [] }).mockResolvedValue({ models: [added] });
    mocks.adminBlacklistModel.mockResolvedValue({ slug: 'openai/gpt-5.5', created: true });
    await renderLoaded();
    await waitFor(() => expect(mocks.getChannelModels).toHaveBeenCalledTimes(1));
    expect(blacklistButton()).toHaveAttribute('aria-haspopup', 'dialog');
    expect(blacklistButton()).toHaveAttribute('aria-expanded', 'false');

    const dialog = await openBlacklistPicker();
    expect(blacklistButton()).toHaveAttribute('aria-expanded', 'true');
    expect(blacklistButton()).toHaveAttribute('aria-controls', dialog.id);

    const before = live().firstElementChild;
    typeAndEnter('gpt');

    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(blacklistButton()).toHaveFocus();
    await waitFor(() => expect(screen.getByRole('button', { name: 'Delist openai/gpt-5.5' })).toBeInTheDocument());
    expect(mocks.adminBlacklistModel).toHaveBeenCalledOnce();
    expect(mocks.adminBlacklistModel).toHaveBeenCalledWith('openai/gpt-5.5');
    expect(mocks.adminModelBlacklist).toHaveBeenCalledTimes(2);
    // The endpoint list carries the blacklist flags.
    await waitFor(() => expect(mocks.getChannelModels).toHaveBeenCalledTimes(2));
    expect(live().firstElementChild).not.toBe(before);
    expect(live().textContent).not.toBe('');
    const reviewerEntry = within(region('Reviewer'))
      .getAllByRole('listitem')
      .find((li) => cell(li, '.ms-id') === 'openai/gpt-5.5');
    expect(reviewerEntry).toHaveClass('ms-row--flag-bl');
    expect(status()).toHaveAttribute('data-state', 'saved');
  });

  it('a model already blacklisted is disabled in the picker; Enter on it posts nothing and says why', async () => {
    mocks.adminModelBlacklist.mockResolvedValue({ models: [blacklistEntry({ slug: 'openai/gpt-5.5', reason: 'no tool calls' })] });
    await renderLoaded();
    await waitFor(() => expect(screen.getByRole('button', { name: 'Delist openai/gpt-5.5' })).toBeInTheDocument());
    await openBlacklistPicker();

    expectAnnounced(() => typeAndEnter('openai/gpt-5.5'));

    expect(highlighted()).toHaveAttribute('aria-disabled', 'true');
    expect(screen.getByRole('dialog', { name: 'Blacklist a model' })).toBeInTheDocument();
    fireEvent.click(highlighted()!);
    expect(mocks.adminBlacklistModel).not.toHaveBeenCalled();
  });

  it('the Blacklist button is disabled with its reason while the endpoint list is unavailable', async () => {
    mocks.getChannelModels.mockResolvedValue(endpointList(false));
    await renderLoaded();
    await waitFor(() => expect(listNotice()).not.toBeNull());

    expect(blacklistButton()).toBeDisabled();
    expect(document.getElementById(blacklistButton().getAttribute('aria-describedby') ?? '')).toHaveClass('ms-add-reason');
    fireEvent.click(blacklistButton());
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });

  it('the Blacklist button stays disabled, with no reason, until the blacklist answers', async () => {
    let answer!: (b: { models: ModelBlacklistEntry[] }) => void;
    mocks.adminModelBlacklist.mockReturnValue(new Promise((resolve) => (answer = resolve)));
    await renderLoaded();
    await waitFor(() => expect(cell(within(region('Coder')).getAllByRole('listitem')[0], '.ms-ctx')).toBe('1.05M'));

    expect(blacklistButton()).toBeDisabled();
    expect(blacklistButton()).not.toHaveAttribute('aria-describedby');

    await act(async () => answer({ models: [blacklistEntry({ slug: 'openai/gpt-5.5' })] }));
    await openBlacklistPicker();
    fireEvent.change(pickerInput(), { target: { value: 'openai/gpt-5.5' } });
    expect(highlighted()).toHaveAttribute('aria-disabled', 'true');
  });

  it('a slug whose write has not settled cannot be picked again: a second pick sends no second POST', async () => {
    let settle!: (v: { slug: string; created: boolean }) => void;
    let reread!: (b: { models: ModelBlacklistEntry[] }) => void;
    mocks.adminModelBlacklist.mockResolvedValueOnce({ models: [] }).mockReturnValue(new Promise((resolve) => (reread = resolve)));
    mocks.adminBlacklistModel.mockReturnValue(new Promise((resolve) => (settle = resolve)));
    await renderLoaded();
    await openBlacklistPicker();
    typeAndEnter('openai/gpt-5.5');
    expect(mocks.adminBlacklistModel).toHaveBeenCalledOnce();

    const pickAgain = async () => {
      await openBlacklistPicker();
      expectAnnounced(() => typeAndEnter('openai/gpt-5.5'));
      expect(highlighted()).toHaveAttribute('aria-disabled', 'true');
      fireEvent.click(highlighted()!);
      fireEvent.keyDown(pickerInput(), { key: 'Escape' });
    };
    await pickAgain();

    // The POST has settled; the blacklist is still being read again.
    await act(async () => settle({ slug: 'openai/gpt-5.5', created: true }));
    expect(mocks.adminModelBlacklist).toHaveBeenCalledTimes(2);
    await pickAgain();

    await act(async () => reread({ models: [blacklistEntry({ slug: 'openai/gpt-5.5', reason: 'blacklisted by operator' })] }));
    expect(screen.getByRole('button', { name: 'Delist openai/gpt-5.5' })).toBeInTheDocument();
    expect(mocks.adminBlacklistModel).toHaveBeenCalledOnce();
  });

  it('a failed blacklist write shows the alert, keeps the table and announces nothing', async () => {
    mocks.adminModelBlacklist.mockResolvedValue({ models: [blacklistEntry()] });
    mocks.adminBlacklistModel.mockRejectedValue({ code: 'INTERNAL_ERROR', error: 'failed to write blacklist entry' });
    await renderLoaded();
    await waitFor(() => expect(screen.getByRole('button', { name: 'Delist moonshotai/kimi-k3' })).toBeInTheDocument());
    await waitFor(() => expect(mocks.getChannelModels).toHaveBeenCalledTimes(1));
    await openBlacklistPicker();

    const before = live().firstElementChild;
    typeAndEnter('gpt');

    expect(await screen.findByRole('alert')).toHaveTextContent('failed to write blacklist entry');
    expect(mocks.adminBlacklistModel).toHaveBeenCalledOnce();
    expect(screen.getByRole('button', { name: 'Delist moonshotai/kimi-k3' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Delist openai/gpt-5.5' })).not.toBeInTheDocument();
    expect(mocks.adminModelBlacklist).toHaveBeenCalledOnce();
    expect(mocks.getChannelModels).toHaveBeenCalledOnce();
    expect(live().firstElementChild).toBe(before);

    // The refused slug can be picked again.
    await openBlacklistPicker();
    fireEvent.change(pickerInput(), { target: { value: 'openai/gpt-5.5' } });
    expect(highlighted()).not.toHaveAttribute('aria-disabled');
  });

  it('renders a row per blacklisted model with slug, reason, sample card, and reporter', async () => {
    mocks.adminModelBlacklist.mockResolvedValue({
      models: [blacklistEntry(), blacklistEntry({ slug: 'x-ai/grok-5-mini', reason: 'no forward progress', sample_card: '', reported_by: 'agent:worker-2' })],
    });
    render(<AdminModelSelectionPage />);

    await waitFor(() => expect(screen.getByText('moonshotai/kimi-k3')).toBeInTheDocument());
    expect(screen.getByText('x-ai/grok-5-mini')).toBeInTheDocument();
    expect(screen.getByText('tool calls failed to parse on 3 consecutive turns')).toBeInTheDocument();
    expect(screen.getByText('CM-101')).toBeInTheDocument();
    expect(screen.getByText('agent:worker-1')).toBeInTheDocument();
  });

  it('delist opens a confirm dialog, then deletes the slug, refetches and refreshes the model list on confirm', async () => {
    mocks.adminModelBlacklist.mockResolvedValueOnce({ models: [blacklistEntry()] }).mockResolvedValueOnce({ models: [] });
    mocks.adminDelistModel.mockResolvedValue({ deleted: 'moonshotai/kimi-k3' });
    render(<AdminModelSelectionPage />);
    await waitFor(() => expect(screen.getByText('moonshotai/kimi-k3')).toBeInTheDocument());
    await waitFor(() => expect(mocks.getChannelModels).toHaveBeenCalledTimes(1));

    fireEvent.click(screen.getByRole('button', { name: 'Delist moonshotai/kimi-k3' }));
    const dialog = await screen.findByRole('dialog');
    expect(mocks.adminDelistModel).not.toHaveBeenCalled();

    fireEvent.click(within(dialog).getByRole('button', { name: /delist/i }));

    await waitFor(() => expect(mocks.adminDelistModel).toHaveBeenCalledWith('moonshotai/kimi-k3'));
    await waitFor(() => expect(mocks.adminModelBlacklist).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(screen.queryByText('moonshotai/kimi-k3')).not.toBeInTheDocument());
    // The endpoint list carries the blacklist flags.
    await waitFor(() => expect(mocks.getChannelModels).toHaveBeenCalledTimes(2));
  });

  it('a confirmed delist moves focus to the Blacklist button', async () => {
    mocks.adminModelBlacklist.mockResolvedValueOnce({ models: [blacklistEntry()] }).mockResolvedValue({ models: [] });
    mocks.adminDelistModel.mockResolvedValue({ deleted: 'moonshotai/kimi-k3' });
    await renderLoaded();
    await waitFor(() => expect(blacklistButton()).toBeEnabled());
    const delist = screen.getByRole('button', { name: 'Delist moonshotai/kimi-k3' });
    delist.focus();
    fireEvent.click(delist);
    fireEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: /delist/i }));

    await waitFor(() => expect(screen.queryByRole('button', { name: 'Delist moonshotai/kimi-k3' })).not.toBeInTheDocument());
    expect(blacklistButton()).toHaveFocus();
  });

  it('with the list down, a confirmed delist focuses the blacklist panel title', async () => {
    mocks.getChannelModels.mockResolvedValue(endpointList(false));
    mocks.adminModelBlacklist.mockResolvedValueOnce({ models: [blacklistEntry()] }).mockResolvedValue({ models: [] });
    mocks.adminDelistModel.mockResolvedValue({ deleted: 'moonshotai/kimi-k3' });
    await renderLoaded();
    await waitFor(() => expect(listNotice()).not.toBeNull());
    const delist = await screen.findByRole('button', { name: 'Delist moonshotai/kimi-k3' });
    delist.focus();
    fireEvent.click(delist);
    fireEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: /delist/i }));

    await waitFor(() => expect(screen.queryByRole('button', { name: 'Delist moonshotai/kimi-k3' })).not.toBeInTheDocument());
    expect(blacklistButton()).toBeDisabled();
    expect(document.activeElement).toHaveClass('apd-panel-title');
    expect(document.activeElement?.closest('section')).toHaveClass('ms-bl');
  });

  it('cancelling the delist dialog does not delete', async () => {
    mocks.adminModelBlacklist.mockResolvedValue({ models: [blacklistEntry()] });
    render(<AdminModelSelectionPage />);

    await waitFor(() => expect(screen.getByText('moonshotai/kimi-k3')).toBeInTheDocument());
    fireEvent.click(screen.getByRole('button', { name: 'Delist moonshotai/kimi-k3' }));

    const dialog = await screen.findByRole('dialog');
    fireEvent.click(within(dialog).getByRole('button', { name: /cancel/i }));

    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(mocks.adminDelistModel).not.toHaveBeenCalled();
  });

  it('surfaces a delist failure as an inline error without crashing', async () => {
    mocks.adminModelBlacklist.mockResolvedValue({ models: [blacklistEntry()] });
    mocks.adminDelistModel.mockRejectedValue({ code: 'INTERNAL_ERROR', error: 'failed to delete blacklist entry' });
    render(<AdminModelSelectionPage />);

    await waitFor(() => expect(screen.getByText('moonshotai/kimi-k3')).toBeInTheDocument());
    await waitFor(() => expect(mocks.getChannelModels).toHaveBeenCalledOnce());
    fireEvent.click(screen.getByRole('button', { name: 'Delist moonshotai/kimi-k3' }));

    const dialog = await screen.findByRole('dialog');
    fireEvent.click(within(dialog).getByRole('button', { name: /delist/i }));

    await waitFor(() => expect(mocks.adminDelistModel).toHaveBeenCalledTimes(1));
    expect(await screen.findByText(/failed to delete blacklist entry/i)).toBeInTheDocument();
    expect(screen.getByText('moonshotai/kimi-k3')).toBeInTheDocument();
    // A refused delist changes nothing to read again.
    expect(mocks.getChannelModels).toHaveBeenCalledOnce();
    expect(mocks.adminModelBlacklist).toHaveBeenCalledOnce();
  });
});
