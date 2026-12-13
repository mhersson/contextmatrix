import { describe, it, expect, vi, beforeEach } from 'vitest';
import { act, render, screen, waitFor, fireEvent, within } from '@testing-library/react';
import { AdminModelSelectionPage } from './AdminModelSelectionPage';
import { resetChannelModelsCacheForTests } from '../../hooks/useChannelModels';
import type { ChannelDrafts } from './useChannelDrafts';
import type { ChannelModel, ChannelModelList, LLMChannel, LLMChannelView, ModelBlacklistEntry, ModelRowsResponse } from '../../types';

const mocks = vi.hoisted(() => ({
  getModelRows: vi.fn(),
  putModelRows: vi.fn(),
  getChannelModels: vi.fn(),
  adminModelBlacklist: vi.fn(),
  adminDelistModel: vi.fn(),
}));

const channel = vi.hoisted(() => ({ view: null as LLMChannelView | null }));

// Tests edit through the page's own draft hook, as the row editors do.
const drafts = vi.hoisted(() => ({ current: null as ChannelDrafts | null }));

vi.mock('../../hooks/useLLMChannel', () => ({
  useLLMChannel: () => ({ view: channel.view, setMode: async () => {}, error: null, clearError: () => {} }),
}));

vi.mock('./useChannelDrafts', async (importOriginal) => {
  const orig = await importOriginal<typeof import('./useChannelDrafts')>();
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

  it('names the channel to switch to on an inactive tab when the channel can be switched', async () => {
    await renderLoaded();
    fireEvent.click(tab('Claude Code'));
    expect(note()).not.toBeNull();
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
    expect(screen.queryByRole('status')).not.toBeInTheDocument();
  });

  it('shows the list notice and no context or price while the endpoint list is unavailable', async () => {
    mocks.getChannelModels.mockResolvedValue(endpointList(false));
    await renderLoaded();

    expect(await screen.findByRole('status')).toBeInTheDocument();
    const first = within(region('Coder')).getAllByRole('listitem')[0];
    expect(cell(first, '.ms-ctx')).toBe('-');
    expect(cell(first, '.ms-price')).toBe('-');

    fireEvent.click(tab('Claude Code'));
    expect(screen.queryByRole('status')).not.toBeInTheDocument();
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
  const live = () => screen.getByTestId('ms-live');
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

  /** Runs the action and checks that it announced: the region's text node is replaced, and not by nothing. */
  function expectAnnounced(action: () => void) {
    const before = live().firstElementChild;
    action();
    expect(live().firstElementChild).not.toBe(before);
    expect(live().textContent).not.toBe('');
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
    await screen.findByRole('status');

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

  it('the Claude Code orchestrator slot has no Add button', async () => {
    channel.view = channelView('claude_code');
    await renderLoaded();
    expect(within(region('Orchestrator')).queryByRole('button', { name: /^Add a model/ })).not.toBeInTheDocument();
    expect(addButton('Reviewer')).toBeInTheDocument();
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

describe('AdminModelSelectionPage - blacklist', () => {
  it('sits under the endpoint tab only', async () => {
    mocks.adminModelBlacklist.mockResolvedValue({ models: [blacklistEntry()] });
    await renderLoaded();
    expect(await screen.findByText('moonshotai/kimi-k3')).toBeInTheDocument();

    fireEvent.click(tab('Claude Code'));
    expect(screen.queryByText('moonshotai/kimi-k3')).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Delist moonshotai/kimi-k3' })).not.toBeInTheDocument();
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
    fireEvent.click(screen.getByRole('button', { name: 'Delist moonshotai/kimi-k3' }));

    const dialog = await screen.findByRole('dialog');
    fireEvent.click(within(dialog).getByRole('button', { name: /delist/i }));

    await waitFor(() => expect(mocks.adminDelistModel).toHaveBeenCalledTimes(1));
    expect(await screen.findByText(/failed to delete blacklist entry/i)).toBeInTheDocument();
    expect(screen.getByText('moonshotai/kimi-k3')).toBeInTheDocument();
  });
});
