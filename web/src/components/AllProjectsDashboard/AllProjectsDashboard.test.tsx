import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { render, waitFor, act } from '@testing-library/react';
import { MemoryRouter } from 'react-router';
import { AllProjectsDashboard } from './AllProjectsDashboard';
import { UNPRICED_MARK, subscriptionShareText } from '../../lib/subscription';
import { formatUsd } from './utils';
import { ToastContext, useToastState } from '../../hooks/useToast';
import { SSEProvider } from '../../hooks/useSSEBus';
import { ProjectsProvider } from '../../hooks/useProjects';
import { ProjectSummariesProvider } from '../../hooks/ProjectSummariesProvider';
import { MobileSidebarProvider } from '../../context/MobileSidebarContext';
import { api } from '../../api/client';
import type { ReactNode } from 'react';

vi.mock('../../api/client', () => ({
  api: {
    getAppConfig: vi.fn(),
    getProjects: vi.fn(),
    getDashboard: vi.fn(),
  },
  isAPIError: () => false,
}));

vi.mock('../../hooks/useTheme', () => ({
  useTheme: () => ({ boardsRepos: [] }),
}));

vi.mock('../../hooks/useSync', () => ({
  useSync: () => ({
    syncStatuses: [], syncStatus: null, statusFor: () => null, triggerSync: async () => {}, refresh: async () => {},
  }),
}));

class FakeEventSource {
  url: string;
  readyState = 0;
  onopen: ((ev: Event) => void) | null = null;
  onmessage: ((ev: MessageEvent) => void) | null = null;
  onerror: ((ev: Event) => void) | null = null;
  constructor(url: string) {
    this.url = url;
    setTimeout(() => {
      this.readyState = 1;
      this.onopen?.(new Event('open'));
    }, 0);
  }
  close() {
    this.readyState = 2;
  }
  addEventListener() {}
  removeEventListener() {}
  dispatchEvent() {
    return true;
  }
}

function ToastWrap({ children }: { children: ReactNode }) {
  const toastState = useToastState();
  return <ToastContext.Provider value={toastState}>{children}</ToastContext.Provider>;
}

describe('AllProjectsDashboard - mount fetch count', () => {
  beforeEach(() => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    // @ts-expect-error stub for tests
    globalThis.EventSource = FakeEventSource;
    vi.mocked(api.getAppConfig).mockResolvedValue({ theme: 'everforest', version: 'v1.0.0' });
    vi.mocked(api.getProjects).mockResolvedValue([]);
    vi.mocked(api.getDashboard).mockResolvedValue({
      state_counts: {},
      state_counts_parents: {},
      active_agents: [],
      total_cost_usd: 0,
      total_cost_usd_last_30d: 0,
      total_cost_usd_prior_30d: 0,
      cost_series_30d: Array(30).fill(0),
      cards_completed_today: 0,
      cards_completed_today_parents: 0,
      cards_completed_last_7d: 0,
      cards_completed_last_7d_parents: 0,
      cards_completed_prior_7d: 0,
      cards_completed_prior_7d_parents: 0,
      metric_series: {
        active_agents: [],
        in_flight: [],
        stalled: [],
        shipped: [],
        in_flight_parents: [],
        stalled_parents: [],
        shipped_parents: [],
      },
    });
  });

  afterEach(() => {
    vi.useRealTimers();
    vi.clearAllMocks();
  });

  it('fetches app config exactly once on mount (no render loop)', async () => {
    render(
      <MemoryRouter>
        <ToastWrap>
          <MobileSidebarProvider>
            <SSEProvider>
              <ProjectsProvider>
                <ProjectSummariesProvider>
                  <AllProjectsDashboard />
                </ProjectSummariesProvider>
              </ProjectsProvider>
            </SSEProvider>
          </MobileSidebarProvider>
        </ToastWrap>
      </MemoryRouter>,
    );

    // Let effects + promise resolution settle.
    await waitFor(() => {
      expect(vi.mocked(api.getAppConfig)).toHaveBeenCalled();
    });

    // Allow several render-flush cycles to pass.
    for (let i = 0; i < 5; i++) {
      await act(async () => {
        await Promise.resolve();
      });
    }

    expect(vi.mocked(api.getAppConfig)).toHaveBeenCalledTimes(1);
  });
});

describe('AllProjectsDashboard - subscription estimates', () => {
  beforeEach(() => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    // @ts-expect-error stub for tests
    globalThis.EventSource = FakeEventSource;
    vi.mocked(api.getAppConfig).mockResolvedValue({ theme: 'everforest', version: 'v1.0.0' });
    vi.mocked(api.getProjects).mockResolvedValue([
      {
        name: 'alpha',
        prefix: 'ALP',
        next_id: 1,
        states: ['todo', 'done'],
        types: ['task'],
        priorities: ['medium'],
        transitions: { todo: ['done'], done: [] },
      },
    ]);
    vi.mocked(api.getDashboard).mockResolvedValue({
      state_counts: {},
      state_counts_parents: {},
      active_agents: [],
      total_cost_usd: 10,
      total_cost_usd_last_30d: 10,
      total_cost_usd_prior_30d: 0,
      cost_series_30d: Array(30).fill(0),
      cards_completed_today: 0,
      cards_completed_today_parents: 0,
      cards_completed_last_7d: 0,
      cards_completed_last_7d_parents: 0,
      cards_completed_prior_7d: 0,
      cards_completed_prior_7d_parents: 0,
      metric_series: {
        active_agents: [],
        in_flight: [],
        stalled: [],
        shipped: [],
        in_flight_parents: [],
        stalled_parents: [],
        shipped_parents: [],
      },
      card_costs_30d: [
        { card_id: 'ALP-1', card_title: 'One', prompt_tokens: 1, completion_tokens: 1, estimated_cost_usd: 6, subscription_cost_usd: 4 },
        { card_id: 'ALP-2', card_title: 'Two', prompt_tokens: 1, completion_tokens: 1, estimated_cost_usd: 4 },
      ],
      chat_cost_usd_last_30d: 3,
      chat_subscription_cost_usd: 1,
      total_cost_has_unpriced_last_30d: true,
      chat_cost_has_unpriced_last_30d: true,
    });
  });

  afterEach(() => {
    vi.useRealTimers();
    vi.clearAllMocks();
  });

  it("feeds the 30-day card rows' subscription part and the chat part into the cost tiles", async () => {
    const { container } = render(
      <MemoryRouter>
        <ToastWrap>
          <MobileSidebarProvider>
            <SSEProvider>
              <ProjectsProvider>
                <ProjectSummariesProvider>
                  <AllProjectsDashboard />
                </ProjectSummariesProvider>
              </ProjectsProvider>
            </SSEProvider>
          </MobileSidebarProvider>
        </ToastWrap>
      </MemoryRouter>,
    );
    const tile = (label: string) =>
      Array.from(container.querySelectorAll('.apd-kpi')).find((t) => t.textContent?.startsWith(label));
    await waitFor(() =>
      expect(tile('Cost · 30d')?.getAttribute('title')).toContain(`${formatUsd(10)} ${subscriptionShareText(4, formatUsd)}`),
    );
    expect(tile('Chat cost · 30d')?.getAttribute('title')).toContain(`${formatUsd(3)} ${subscriptionShareText(1, formatUsd)}`);
  });

  it('feeds the flags for usage with no price into the cost tiles', async () => {
    const { container } = render(
      <MemoryRouter>
        <ToastWrap>
          <MobileSidebarProvider>
            <SSEProvider>
              <ProjectsProvider>
                <ProjectSummariesProvider>
                  <AllProjectsDashboard />
                </ProjectSummariesProvider>
              </ProjectsProvider>
            </SSEProvider>
          </MobileSidebarProvider>
        </ToastWrap>
      </MemoryRouter>,
    );
    const value = (label: string) =>
      Array.from(container.querySelectorAll('.apd-kpi'))
        .find((t) => t.textContent?.startsWith(label))
        ?.querySelector('.apd-kpi-value')?.textContent;
    await waitFor(() => expect(value('Cost · 30d')).toBe(`$10.00≈${UNPRICED_MARK}`));
    expect(value('Chat cost · 30d')).toBe(`$3.00≈${UNPRICED_MARK}`);
  });
});

