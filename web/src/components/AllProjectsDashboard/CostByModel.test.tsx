import { describe, it, expect } from 'vitest';
import { render, screen, within } from '@testing-library/react';
import { CostByModel } from './CostByModel';
import type { ModelCost } from '../../types';
import { SUBSCRIPTION_TOOLTIP, UNPRICED_MARK, markTitle } from '../../lib/subscription';

function mc(model: string, cost: number): ModelCost {
  return {
    model,
    prompt_tokens: 0,
    completion_tokens: 0,
    estimated_cost_usd: cost,
    card_count: 1,
  };
}

describe('CostByModel', () => {
  it('renders one row per model, sorted by cost desc', () => {
    const { container } = render(
      <CostByModel
        modelCosts={[mc('claude-haiku-4-5', 2.5), mc('claude-opus-4-7', 9.1), mc('unknown', 0.4)]}
      />,
    );
    const rowModels = Array.from(container.querySelectorAll('.apd-cost-row')).map(
      (row) => row.querySelector('.apd-model-pill')?.textContent,
    );
    expect(rowModels).toEqual(['claude-opus-4-7', 'claude-haiku-4-5', 'unknown']);
  });

  it('renders every model, not a truncated top-N', () => {
    const many = Array.from({ length: 12 }, (_, i) => mc(`model-${i}`, i + 1));
    const { container } = render(<CostByModel modelCosts={many} />);
    expect(container.querySelectorAll('.apd-cost-row')).toHaveLength(12);
  });

  it('exposes the attribution note to keyboard and AT users', () => {
    render(<CostByModel modelCosts={[mc('claude-opus-4-7', 1)]} />);
    const note = screen.getByRole('note');
    expect(note).toHaveAttribute('tabindex', '0');
  });

  it('renders an empty state when no costs are reported', () => {
    render(<CostByModel modelCosts={[]} />);
    expect(screen.getByText(/No cost in the last 30 days/i)).toBeInTheDocument();
  });

  it('marks a model row that includes subscription usage with ≈ and the subscription tooltip', () => {
    render(
      <CostByModel
        modelCosts={[
          { ...mc('claude-sonnet-5-5', 2.5), has_estimates: true, subscription: true },
          mc('openai/model-1', 1),
        ]}
      />,
    );
    expect(screen.getByText('$2.50≈')).toHaveAttribute('title', SUBSCRIPTION_TOOLTIP);
    expect(screen.getByText('$1.00')).not.toHaveAttribute('title');
  });
});

describe('CostByModel - usage with no price', () => {
  const row = (container: HTMLElement, model: string) =>
    Array.from(container.querySelectorAll<HTMLElement>('.apd-cost-row')).find(
      (r) => r.querySelector('.apd-model-pill')?.textContent === model,
    )!;
  const barWidth = (r: HTMLElement) => r.querySelector<HTMLElement>('.apd-bar')!.style.width;
  const unpriced = (model: string, cost: number): ModelCost => ({ ...mc(model, cost), has_unpriced: true });

  it('shows a wholly unpriced model as no price, with the minimum bar', () => {
    const { container } = render(
      <CostByModel modelCosts={[mc('acme/priced', 100), mc('acme/tiny', 0.001), unpriced('acme/no-price', 0)]} />,
    );
    const r = row(container, 'acme/no-price');
    expect(within(r).getByTestId('no-price')).toBeInTheDocument();
    expect(r.textContent).not.toContain('$');
    expect(r.textContent).not.toContain(UNPRICED_MARK);
    expect(barWidth(r)).toBe(barWidth(row(container, 'acme/tiny')));
  });

  it('keeps a bar for unpriced models when no model costs anything', () => {
    const { container } = render(<CostByModel modelCosts={[unpriced('acme/no-price', 0)]} />);
    expect(parseFloat(barWidth(row(container, 'acme/no-price')))).toBeGreaterThan(0);
  });

  it('shows the amount and the mark for a model with priced and unpriced usage', () => {
    const { container } = render(
      <CostByModel
        modelCosts={[unpriced('acme/mixed', 2), { ...unpriced('claude-sonnet-5-5', 2.5), subscription: true }]}
      />,
    );
    expect(screen.getByText(`$2.00${UNPRICED_MARK}`).getAttribute('title')).toContain(markTitle(UNPRICED_MARK));
    const subscription = screen.getByText(`$2.50≈${UNPRICED_MARK}`).getAttribute('title');
    expect(subscription).toContain(SUBSCRIPTION_TOOLTIP);
    expect(subscription).toContain(markTitle(UNPRICED_MARK));
    expect(within(container).queryByTestId('no-price')).toBeNull();
  });

  it('marks no row without the flag', () => {
    const { container } = render(
      <CostByModel modelCosts={[mc('acme/free', 0), { ...mc('acme/estimated', 1), has_estimates: true }]} />,
    );
    expect(container.textContent).not.toContain(UNPRICED_MARK);
    expect(within(container).queryByTestId('no-price')).toBeNull();
  });
});
