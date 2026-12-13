import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { Link, MemoryRouter, Route, Routes, useLocation } from 'react-router';
import { SessionsPage } from './SessionsPage';
import { api } from '../../api/client';
import { PlaybooksProvider } from '../../hooks/usePlaybooks';
import type { AttentionItem, ChatSession, PlaybookSummary } from '../../types';
import { SUBSCRIPTION_TOOLTIP, UNPRICED_MARK, markTitle } from '../../lib/subscription';

/** An amount followed by the unpriced mark, e.g. "$0.42+". */
const markedAmount = (text: string) => text.includes('$') && text.endsWith(UNPRICED_MARK);

const toast = vi.hoisted(() => ({ showToast: vi.fn() }));
vi.mock('../../hooks/useToast', () => ({ useToast: () => toast }));

vi.mock('../../context/MobileSidebarContext', () => ({
  useMobileSidebar: () => ({ isOpen: false, toggle: () => {}, close: () => {} }),
}));

vi.mock('../../hooks/useSSEBus', () => ({
  useSSEBus: () => ({ subscribe: () => () => {}, connected: true, reconnectEpoch: 0 }),
}));

const attention = vi.hoisted(() => ({ blueprints: new Map<string, unknown>() }));
vi.mock('../../hooks/useAttention', () => ({
  useAttention: () => ({ blueprints: attention.blueprints, playbooks: new Map() }),
}));

vi.mock('../../hooks/useTheme', () => ({ useTheme: () => ({ boardsRepos: [] }) }));

const playbook = (id: string, title: string): PlaybookSummary => ({
  id,
  title,
  complete: 0,
  total: 1,
  segments: ['pending'],
  projects: 0,
  project_names: [],
  updated_at: '2026-10-01T10:00:00Z',
});

function sess(o: Partial<ChatSession> & { id: string }): ChatSession {
  return {
    title: o.id,
    status: 'cold',
    created_at: '2026-10-01T10:00:00Z',
    last_active: '2026-10-01T10:00:00Z',
    created_by: 'human:alice',
    ...o,
  };
}

const TITLES = ['Fix login', 'Shopping list', 'Recipe box', 'Uptime endpoint'];

let store: ChatSession[] = [];

beforeEach(() => {
  toast.showToast.mockReset();
  attention.blueprints = new Map();
  store = [
    sess({ id: 'c1', title: 'Fix login', project: 'api', estimated_cost_usd: 0.5, last_active: '2026-10-20T10:00:00Z' }),
    sess({
      id: 'b1',
      title: 'Shopping list',
      kind: 'architect',
      mode: 'yolo',
      workspace: ['shop'],
      spent_usd: 1.42,
      estimated_cost_usd: 9.99,
      last_active: '2026-10-22T10:00:00Z',
    }),
    sess({
      id: 'b2',
      title: 'Recipe box',
      kind: 'architect',
      mode: 'default',
      workspace: ['recipes'],
      estimated_cost_usd: 7.77,
      last_active: '2026-10-23T10:00:00Z',
    }),
    sess({
      id: 'b3',
      title: 'Uptime endpoint',
      kind: 'architect',
      mode: 'auto',
      workspace: ['homelander'],
      spent_usd: 0.38,
      last_active: '2026-10-21T10:00:00Z',
    }),
  ];
  vi.spyOn(api, 'listChats').mockImplementation(async () => store.map((s) => ({ ...s })));
  vi.spyOn(api, 'updateChat').mockImplementation(async (id, patch) => {
    store = store.map((s) => (s.id === id ? { ...s, pinned: patch.pinned } : s));
    return store.find((s) => s.id === id)!;
  });
  vi.spyOn(api, 'deleteChat').mockImplementation(async (id) => {
    store = store.filter((s) => s.id !== id);
  });
  vi.spyOn(api, 'listPlaybooks').mockResolvedValue([playbook('p1', 'Rollout'), playbook('p2', 'Docs refresh')]);
});

afterEach(() => {
  vi.restoreAllMocks();
});

function Where() {
  const loc = useLocation();
  return <div data-testid="where">{loc.pathname + loc.search}</div>;
}

function renderAt(url = '/sessions?tab=blueprints') {
  return render(
    <MemoryRouter initialEntries={[url]}>
      <PlaybooksProvider>
        <Routes>
          <Route path="/sessions" element={<SessionsPage />} />
          <Route path="*" element={null} />
        </Routes>
        <Where />
      </PlaybooksProvider>
    </MemoryRouter>,
  );
}

const where = () => screen.getByTestId('where').textContent;
const row = (title: string) => screen.getByText(title).closest('tr') as HTMLElement;
const listedTitles = () =>
  screen
    .queryAllByRole('row')
    .map((r) => TITLES.find((t) => within(r).queryByText(t)))
    .filter(Boolean);
const tick = (title: string) => fireEvent.click(within(row(title)).getByRole('checkbox'));
const bulkBar = () => screen.queryByRole('toolbar');

describe('SessionsPage', () => {
  it('a waiting blueprint badges the Blueprints tab and its row', async () => {
    const waiting: AttentionItem = { kind: 'blueprint', id: 'b2', title: 'Recipe box', reason: 'Asked a question', since: '2026-01-01T00:00:00Z' };
    attention.blueprints = new Map([['b2', waiting]]);
    renderAt();
    await screen.findByText('Recipe box');
    expect(within(screen.getByRole('tab', { name: /Blueprints/ })).getByText('!')).toBeInTheDocument();
    expect(within(row('Recipe box')).getByText(waiting.reason)).toBeInTheDocument();
    expect(within(row('Shopping list')).queryByText('!')).toBeNull();
  });

  it('Status waiting does not carry over to Chats when the URL changes the tab', async () => {
    attention.blueprints = new Map([['b2', { kind: 'blueprint', id: 'b2', title: 'Recipe box', reason: 'r', since: '2026-01-01T00:00:00Z' }]]);
    render(
      <MemoryRouter initialEntries={['/sessions?tab=blueprints']}>
        <PlaybooksProvider>
          <Routes>
            <Route path="/sessions" element={<SessionsPage />} />
          </Routes>
          <Link to="/sessions?tab=chats">all chats</Link>
        </PlaybooksProvider>
      </MemoryRouter>,
    );
    await screen.findByText('Recipe box');
    fireEvent.change(screen.getByLabelText(/Status/), { target: { value: 'waiting' } });
    expect(listedTitles()).toEqual(['Recipe box']);
    fireEvent.click(screen.getByText('all chats'));
    await screen.findByText('Fix login');
    expect((screen.getByLabelText(/Status/) as HTMLSelectElement).value).toBe('any');
  });


  it('opens on the tab in the URL and shows both counts', async () => {
    renderAt();
    await screen.findByText('Recipe box');

    const blueprints = screen.getByRole('tab', { name: /blueprints/i });
    const chats = screen.getByRole('tab', { name: /chats/i });
    expect(blueprints).toHaveAttribute('aria-selected', 'true');
    expect(chats).toHaveAttribute('aria-selected', 'false');
    expect(within(blueprints).getByText('3')).toBeInTheDocument();
    expect(within(chats).getByText('1')).toBeInTheDocument();
    expect(listedTitles()).toHaveLength(3);
    expect(screen.queryByText('Fix login')).toBeNull();
  });

  it('opens the Playbooks tab from the URL, listing the playbooks and counting them', async () => {
    renderAt('/sessions?tab=playbooks');
    await screen.findByText('Rollout');

    const playbooks = screen.getByRole('tab', { name: /playbooks/i });
    expect(playbooks).toHaveAttribute('aria-selected', 'true');
    expect(within(playbooks).getByText('2')).toBeInTheDocument();
    await waitFor(() =>
      expect(within(screen.getByRole('tab', { name: /blueprints/i })).getByText('3')).toBeInTheDocument(),
    );
    expect(screen.getByText('Docs refresh')).toBeInTheDocument();
    expect(screen.queryByText('Recipe box')).toBeNull();
  });

  it('switching to the Playbooks tab writes it to the URL and drops the session ticks', async () => {
    renderAt();
    await screen.findByText('Recipe box');
    tick('Recipe box');

    fireEvent.click(screen.getByRole('tab', { name: /playbooks/i }));
    expect(where()).toBe('/sessions?tab=playbooks');
    expect(await screen.findByText('Rollout')).toBeInTheDocument();
    expect(bulkBar()).toBeNull();

    fireEvent.click(screen.getByRole('tab', { name: /blueprints/i }));
    expect(within(row('Recipe box')).getByRole('checkbox')).not.toBeChecked();
  });

  it('a failed playbook load shows an alert and leaves the panel not busy', async () => {
    vi.mocked(api.listPlaybooks).mockRejectedValueOnce(new Error('boom'));
    renderAt('/sessions?tab=playbooks');

    expect(await screen.findByRole('alert')).toBeInTheDocument();
    expect(screen.getByRole('tabpanel')).toHaveAttribute('aria-busy', 'false');
  });

  it('the Playbooks filter survives a tab round trip and stays out of the session tabs', async () => {
    renderAt('/sessions?tab=playbooks');
    await screen.findByText('Rollout');
    fireEvent.change(screen.getByRole('searchbox'), { target: { value: 'docs' } });

    fireEvent.click(screen.getByRole('tab', { name: /chats/i }));
    await screen.findByText('Fix login');
    expect(screen.getByRole('searchbox')).toHaveValue('');

    fireEvent.click(screen.getByRole('tab', { name: /playbooks/i }));
    expect(screen.getByRole('searchbox')).toHaveValue('docs');
    expect(screen.getByText('Docs refresh')).toBeInTheDocument();
    expect(screen.queryByText('Rollout')).toBeNull();
  });

  it('an unknown tab opens the chats tab', async () => {
    renderAt('/sessions?tab=bogus');
    await screen.findByText('Fix login');

    expect(screen.getByRole('tab', { name: /chats/i })).toHaveAttribute('aria-selected', 'true');
    expect(listedTitles()).toEqual(['Fix login']);
  });

  it('switching tabs writes the tab to the URL', async () => {
    renderAt();
    await screen.findByText('Recipe box');

    fireEvent.click(screen.getByRole('tab', { name: /chats/i }));

    expect(where()).toBe('/sessions?tab=chats');
    expect(listedTitles()).toEqual(['Fix login']);
  });

  it('rows are newest activity first and clicking one opens its pane', async () => {
    renderAt();
    await screen.findByText('Recipe box');

    expect(listedTitles()).toEqual(['Recipe box', 'Shopping list', 'Uptime endpoint']);

    fireEvent.click(screen.getByText('Shopping list'));
    expect(where()).toBe('/chat/b1');
  });

  it('a blueprint row shows its recorded spend and its mode; one without spend shows no amount', async () => {
    renderAt();
    await screen.findByText('Recipe box');

    const spent = row('Shopping list');
    expect(within(spent).getByText('$1.42')).toBeInTheDocument();
    expect(within(spent).queryByText('$9.99')).toBeNull();
    expect(within(spent).getByText('yolo')).toBeInTheDocument();

    const unrecorded = row('Recipe box');
    expect(within(unrecorded).queryByText(/\$/)).toBeNull();
    expect(within(unrecorded).getByText('default')).toBeInTheDocument();
  });

  it('a blueprint on Claude Code reads its spend as an API-equivalent estimate', async () => {
    store = store.map((s) => (s.id === 'b1' ? { ...s, llm_channel: 'claude_code', subscription_cost_usd: 1.2 } : s));
    renderAt();
    await screen.findByText('Recipe box');

    expect(within(row('Shopping list')).getByText('≈ $1.42')).toHaveAttribute('title', SUBSCRIPTION_TOOLTIP);
  });

  it('a blueprint whose usage had no price reads "no price", and one with a priced part carries the mark', async () => {
    store = store.map((s) =>
      s.id === 'b1' ? { ...s, spent_usd: 0, has_unpriced: true } : s.id === 'b3' ? { ...s, has_unpriced: true } : s,
    );
    renderAt();
    await screen.findByText('Recipe box');

    const unpriced = row('Shopping list');
    expect(within(unpriced).getByTestId('no-price')).toBeInTheDocument();
    expect(within(unpriced).queryByText(/\$/)).toBeNull();

    const mixed = within(row('Uptime endpoint')).getByText(`$0.38${UNPRICED_MARK}`);
    expect(mixed).toHaveAttribute('title', markTitle(UNPRICED_MARK));
    expect(within(row('Uptime endpoint')).queryByTestId('no-price')).toBeNull();

    // Unrecorded spend stays unknown whatever the flag.
    expect(within(row('Recipe box')).queryByTestId('no-price')).toBeNull();
  });

  it('a chat whose usage had no price reads "no price" instead of $0', async () => {
    store = store.map((s) => (s.id === 'c1' ? { ...s, estimated_cost_usd: undefined, has_unpriced: true } : s));
    renderAt('/sessions?tab=chats');
    const fix = await screen.findByText('Fix login');
    const r = fix.closest('tr') as HTMLElement;
    expect(within(r).getByTestId('no-price')).toBeInTheDocument();
    expect(within(r).queryByText(/\$/)).toBeNull();
  });

  it('shows no "no price" state or mark without the flag', async () => {
    renderAt();
    await screen.findByText('Recipe box');
    expect(screen.queryByTestId('no-price')).toBeNull();
    expect(screen.queryByText(markedAmount)).toBeNull();
  });

  it('the pin toggle patches the session without opening it', async () => {
    renderAt();
    await screen.findByText('Recipe box');

    fireEvent.click(within(row('Recipe box')).getByRole('button', { pressed: false }));

    await waitFor(() => expect(api.updateChat).toHaveBeenCalledWith('b2', { pinned: true }));
    expect(api.updateChat).toHaveBeenCalledTimes(1);
    expect(where()).toBe('/sessions?tab=blueprints');
    await waitFor(() => expect(within(row('Recipe box')).getByRole('button', { pressed: true })).toBeInTheDocument());
  });

  it('bulk delete asks first, naming the count, then deletes each ticked session', async () => {
    renderAt();
    await screen.findByText('Recipe box');

    tick('Recipe box');
    tick('Uptime endpoint');
    fireEvent.click(within(bulkBar()!).getByRole('button', { name: /delete/i }));

    const dialog = screen.getByRole('dialog');
    expect(dialog.textContent).toContain('2');
    expect(api.deleteChat).not.toHaveBeenCalled();

    fireEvent.click(within(dialog).getByRole('button', { name: /delete/i }));

    await waitFor(() => expect(api.deleteChat).toHaveBeenCalledTimes(2));
    expect(api.deleteChat).toHaveBeenCalledWith('b2');
    expect(api.deleteChat).toHaveBeenCalledWith('b3');
    await waitFor(() => expect(listedTitles()).toEqual(['Shopping list']));
    expect(bulkBar()).toBeNull();
  });

  it('bulk delete reports failures and keeps them ticked', async () => {
    vi.mocked(api.deleteChat).mockImplementation(async (id) => {
      if (id === 'b3') throw new Error('not found');
      store = store.filter((s) => s.id !== id);
    });
    renderAt();
    await screen.findByText('Recipe box');

    tick('Recipe box');
    tick('Uptime endpoint');
    fireEvent.click(within(bulkBar()!).getByRole('button', { name: /delete/i }));
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: /delete/i }));

    await waitFor(() => expect(screen.queryByText('Recipe box')).toBeNull());
    expect(api.listChats).toHaveBeenCalledTimes(2);
    expect(within(row('Uptime endpoint')).getByRole('checkbox')).toBeChecked();
    expect(within(row('Shopping list')).getByRole('checkbox')).not.toBeChecked();
    expect(within(bulkBar()!).getByText('1')).toBeInTheDocument();
    expect(toast.showToast).toHaveBeenCalledTimes(1);
    expect(toast.showToast.mock.calls[0][1]).toBe('error');
  });

  it('bulk actions apply only to visible ticked rows', async () => {
    renderAt();
    await screen.findByText('Recipe box');

    tick('Recipe box');
    tick('Shopping list');
    expect(within(bulkBar()!).getByText('2')).toBeInTheDocument();

    fireEvent.change(screen.getByRole('searchbox'), { target: { value: 'recipe' } });
    expect(within(bulkBar()!).getByText('1')).toBeInTheDocument();

    fireEvent.click(within(bulkBar()!).getByRole('button', { name: 'Pin' }));
    await waitFor(() => expect(api.updateChat).toHaveBeenCalledTimes(1));
    expect(api.updateChat).toHaveBeenCalledWith('b2', { pinned: true });

    fireEvent.change(screen.getByRole('searchbox'), { target: { value: '' } });
    expect(within(row('Shopping list')).getByRole('checkbox')).not.toBeChecked();

    fireEvent.click(screen.getByRole('tab', { name: /chats/i }));
    fireEvent.click(screen.getByRole('tab', { name: /blueprints/i }));
    expect(bulkBar()).toBeNull();
    expect(screen.getAllByRole('checkbox').filter((c) => (c as HTMLInputElement).checked)).toHaveLength(0);
  });

  it('the header tick box selects every visible row', async () => {
    renderAt();
    await screen.findByText('Recipe box');

    fireEvent.change(screen.getByRole('searchbox'), { target: { value: 'list' } });
    fireEvent.click(screen.getByRole('checkbox', { name: /all/i }));
    fireEvent.click(within(bulkBar()!).getByRole('button', { name: 'Unpin' }));

    await waitFor(() => expect(api.updateChat).toHaveBeenCalledTimes(1));
    expect(api.updateChat).toHaveBeenCalledWith('b1', { pinned: false });
  });

  it('a tick on a row that a refresh hides does not come back', async () => {
    store = store.map((s) => (s.kind === 'architect' ? { ...s, pinned: true } : s));
    renderAt();
    await screen.findByText('Recipe box');

    fireEvent.click(screen.getByRole('button', { name: 'Pinned only' }));
    fireEvent.click(screen.getByRole('checkbox', { name: /all/i }));
    fireEvent.click(within(bulkBar()!).getByRole('button', { name: 'Unpin' }));
    const noMatch = await screen.findByRole('status');
    fireEvent.click(within(noMatch).getByRole('button', { name: /clear filters/i }));

    expect(listedTitles()).toHaveLength(3);
    expect(screen.getAllByRole('checkbox').filter((c) => (c as HTMLInputElement).checked)).toHaveLength(0);
    expect(bulkBar()).toBeNull();
  });

  it('a failed load shows an alert and no empty state', async () => {
    vi.mocked(api.listChats).mockRejectedValueOnce(new Error('boom'));
    renderAt();

    expect(await screen.findByRole('alert')).toBeInTheDocument();
    expect(screen.queryByRole('status')).toBeNull();
  });

  it('an empty tab and a filter with no matches each show an empty state', async () => {
    let resolve!: (list: ChatSession[]) => void;
    vi.mocked(api.listChats).mockImplementationOnce(() => new Promise((r) => { resolve = r; }));
    const { unmount } = renderAt();
    await waitFor(() => expect(api.listChats).toHaveBeenCalled());
    expect(screen.queryByRole('status')).toBeNull();

    await act(async () => resolve(store.filter((s) => s.kind !== 'architect')));
    const empty = screen.getByRole('status');
    expect(within(empty).queryByRole('button')).toBeNull();
    expect(listedTitles()).toHaveLength(0);
    unmount();

    renderAt('/sessions?tab=chats');
    await screen.findByText('Fix login');
    fireEvent.change(screen.getByRole('searchbox'), { target: { value: 'zzz' } });

    const noMatch = screen.getByRole('status');
    expect(listedTitles()).toHaveLength(0);
    fireEvent.click(within(noMatch).getByRole('button', { name: /clear filters/i }));

    expect(listedTitles()).toEqual(['Fix login']);
    expect(screen.getByRole('searchbox')).toHaveValue('');
  });
});
