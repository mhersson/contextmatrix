import { describe, it, expect } from 'vitest';
import { render, screen, within } from '@testing-library/react';
import { MemoryRouter } from 'react-router';
import { ProjectsTable } from './ProjectsTable';
import type { ProjectConfig, DashboardData } from '../../types';
import { UNPRICED_MARK, markTitle, subscriptionShareTitle } from '../../lib/subscription';
import { formatUsd } from './utils';

function project(name: string, prefix: string): ProjectConfig {
  return {
    name,
    prefix,
    next_id: 1,
    states: ['todo', 'done'],
    types: ['task'],
    priorities: ['medium'],
    transitions: { todo: ['done'], done: [] },
  } as ProjectConfig;
}

function summary(total: number): DashboardData {
  return {
    state_counts: { todo: total, done: 0 },
    active_agents: [],
    total_cost_usd: 0,
    cards_completed_today: 0,
    cards_completed_last_7d: 0,
    cards_completed_prior_7d: 0,
    metric_series: { points: [] },
  } as unknown as DashboardData;
}

describe('ProjectsTable', () => {
  // Totals are chosen so card-count sort (charlie=5 > bravo=3 > alpha=1)
  // produces a DIFFERENT order than alphabetical (alpha → bravo → charlie).
  const projects = [project('charlie', 'CHA'), project('alpha', 'ALP'), project('bravo', 'BRA')];
  const summaries = new Map<string, DashboardData>([
    ['charlie', summary(5)],
    ['alpha', summary(1)],
    ['bravo', summary(3)],
  ]);

  function renderTable() {
    return render(
      <MemoryRouter>
        <ProjectsTable projects={projects} summaries={summaries} />
      </MemoryRouter>,
    );
  }

  it('sorts projects alphabetically by name', () => {
    renderTable();
    const links = screen.getAllByRole('link');
    const names = links.map((l) => l.textContent ?? '');
    const idxAlpha = names.findIndex((n) => n.includes('alpha'));
    const idxBravo = names.findIndex((n) => n.includes('bravo'));
    const idxCharlie = names.findIndex((n) => n.includes('charlie'));
    expect(idxAlpha).toBeLessThan(idxBravo);
    expect(idxBravo).toBeLessThan(idxCharlie);
  });

  it('row link points at the project board, not the cost dashboard', () => {
    renderTable();
    const alphaLink = screen.getAllByRole('link').find((l) => l.textContent?.includes('alpha'));
    expect(alphaLink).toBeDefined();
    expect(alphaLink!.getAttribute('href')).toBe('/projects/alpha');
  });

  it('does not render a Status column', () => {
    renderTable();
    expect(screen.queryByText(/status/i)).toBeNull();
    expect(screen.queryByText(/on track/i)).toBeNull();
  });

  it('does not render an Active agents column', () => {
    renderTable();
    expect(screen.queryByText(/active agents/i)).toBeNull();
  });
});

describe('ProjectsTable - repo groups', () => {
  it('groups rows under repo headings in config order', () => {
    const projects = [
      { ...project('zebra', 'Z'), boards_repo: 'private' },
      { ...project('alpha', 'A'), boards_repo: 'team' },
    ];
    const { container } = render(
      <MemoryRouter>
        <ProjectsTable projects={projects} summaries={new Map()} boardsRepos={[{ name: 'team', shared: true }, { name: 'private', shared: false }]} />
      </MemoryRouter>,
    );
    const text = container.textContent ?? '';
    expect(text.indexOf('team')).toBeGreaterThan(-1);
    expect(text.indexOf('team')).toBeLessThan(text.indexOf('alpha'));
    expect(text.indexOf('alpha')).toBeLessThan(text.indexOf('private'));
    expect(text.indexOf('private')).toBeLessThan(text.indexOf('zebra'));
  });

  it('renders "by repo" meta when rows are grouped', () => {
    const projects = [
      { ...project('zebra', 'Z'), boards_repo: 'private' },
      { ...project('alpha', 'A'), boards_repo: 'team' },
    ];
    const { container } = render(
      <MemoryRouter>
        <ProjectsTable projects={projects} summaries={new Map()} boardsRepos={[{ name: 'team', shared: true }, { name: 'private', shared: false }]} />
      </MemoryRouter>,
    );
    expect(container.querySelector('.apd-panel-meta')?.textContent).toBe('2 · by repo');
  });

  it('renders no headings with one repo', () => {
    const { container } = render(
      <MemoryRouter>
        <ProjectsTable projects={[project('alpha', 'A')]} summaries={new Map()} boardsRepos={[{ name: 'boards', shared: false }]} />
      </MemoryRouter>,
    );
    expect(container.querySelector('.apd-group-row')).toBeNull();
    expect(container.querySelector('.apd-panel-meta')?.textContent).toBe('1 · A→Z');
  });

  it('renders a row with an unknown boards_repo under the first repo heading', () => {
    const projects = [
      { ...project('zebra', 'Z'), boards_repo: 'private' },
      { ...project('ghost', 'G'), boards_repo: 'ghost' },
    ];
    const { container } = render(
      <MemoryRouter>
        <ProjectsTable projects={projects} summaries={new Map()} boardsRepos={[{ name: 'team', shared: true }, { name: 'private', shared: false }]} />
      </MemoryRouter>,
    );
    const text = container.textContent ?? '';
    expect(text.indexOf('team')).toBeGreaterThan(-1);
    expect(text.indexOf('team')).toBeLessThan(text.indexOf('ghost'));
    expect(text.indexOf('ghost')).toBeLessThan(text.indexOf('private'));
    expect(text.indexOf('private')).toBeLessThan(text.indexOf('zebra'));
  });
});

describe('ProjectsTable - subscription estimates', () => {
  it("marks a project's subscription part with ≈ and names it in the tooltip", () => {
    const data = { ...summary(1), total_cost_usd: 5, total_subscription_cost_usd: 2 } as DashboardData;
    render(
      <MemoryRouter>
        <ProjectsTable
          projects={[project('alpha', 'ALP')]}
          summaries={new Map([['alpha', data]])}
          boardsRepos={[]}
        />
      </MemoryRouter>,
    );
    expect(screen.getByText('$5.00≈')).toHaveAttribute(
      'title',
      subscriptionShareTitle(2, formatUsd),
    );
  });
});

describe('ProjectsTable - usage with no price', () => {
  function renderOne(data: DashboardData) {
    return render(
      <MemoryRouter>
        <ProjectsTable projects={[project('alpha', 'ALP')]} summaries={new Map([['alpha', data]])} boardsRepos={[]} />
      </MemoryRouter>,
    );
  }
  const costCell = (container: HTMLElement) => container.querySelector<HTMLElement>('.apd-project-row td:last-child')!;

  it("marks a project's cost when its total leaves usage with no price out", () => {
    const { unmount } = renderOne({ ...summary(1), total_cost_usd: 5, total_cost_has_unpriced: true } as DashboardData);
    expect(screen.getByText(`$5.00${UNPRICED_MARK}`).getAttribute('title')).toContain(markTitle(UNPRICED_MARK));
    unmount();

    renderOne({
      ...summary(1),
      total_cost_usd: 5,
      total_subscription_cost_usd: 2,
      total_cost_has_unpriced: true,
    } as DashboardData);
    const title = screen.getByText(`$5.00≈${UNPRICED_MARK}`).getAttribute('title');
    expect(title).toContain(subscriptionShareTitle(2, formatUsd));
    expect(title).toContain(markTitle(UNPRICED_MARK));
  });

  it('shows no price for a project whose only usage had none', () => {
    const { container } = renderOne({ ...summary(1), total_cost_usd: 0, total_cost_has_unpriced: true } as DashboardData);
    expect(within(costCell(container)).getByTestId('no-price')).toBeInTheDocument();
    expect(costCell(container).textContent).not.toContain('$');
  });

  it('marks nothing without the flag', () => {
    const { container } = renderOne({ ...summary(1), total_cost_usd: 5, total_cost_has_estimates: true } as DashboardData);
    expect(costCell(container).textContent).toBe('$5.00');
    expect(within(costCell(container)).queryByTestId('no-price')).toBeNull();
  });
});
