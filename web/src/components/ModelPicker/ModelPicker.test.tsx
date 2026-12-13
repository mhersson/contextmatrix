import { describe, it, expect, vi } from 'vitest';
import { act, fireEvent, render, screen } from '@testing-library/react';
import { useState } from 'react';
import { ModelPickerControl } from './ModelPickerControl';
import type { ModelPickerMode } from './pickerOptions';
import type { ChannelModel, LLMChannel } from '../../types';

function model(id: string, max_tokens = 200_000, price: [number, number] | null = [1, 2]): ChannelModel {
  return {
    id,
    max_tokens,
    prompt_price_per_tok: price ? price[0] / 1e6 : 0,
    completion_price_per_tok: price ? price[1] / 1e6 : 0,
    priced: price !== null,
  };
}

// In ID order, as GET /api/models?channel=endpoint serves it.
const MODELS = [
  model('mistralai/codestral-2508', 256_000, [0.3, 0.9]),
  model('moonshotai/kimi-k2.7-code', 262_000, [0.63, 3.5]),
  model('moonshotai/kimi-k3', 1_050_000, [1.5, 7.5]),
  model('moonshotai/kimi-k3.1-pro', 1_050_000, [0.25, 8.1]),
  model('openai/gpt-5.3-codex', 400_000, [1.75, 14]),
  model('openrouter/auto-code', 2_000_000, null),
];

interface HarnessProps {
  channel?: LLMChannel;
  mode?: ModelPickerMode;
  taken?: string[];
  blacklist?: [string, string][];
  disabled?: boolean;
  disabledReason?: string;
  onPick?: (id: string) => void;
  announce?: (message: string) => void;
}

/** The page's wiring: it owns which picker is open. */
function Harness({ channel = 'endpoint', mode = 'add', taken = [], blacklist = [], disabled, disabledReason, onPick = () => {}, announce = () => {} }: HarnessProps) {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button type="button">elsewhere</button>
      <ModelPickerControl
        channel={channel}
        mode={mode}
        title="Coder"
        taken={new Set(taken)}
        models={MODELS}
        blacklist={new Map(blacklist)}
        label="+ Add model"
        buttonLabel="Add a model to Coder"
        disabled={disabled}
        disabledReason={disabledReason}
        open={open}
        onOpen={() => setOpen(true)}
        onClose={() => setOpen(false)}
        onPick={(id) => {
          setOpen(false);
          onPick(id);
        }}
        announce={announce}
      />
    </>
  );
}

const addButton = () => screen.getByRole('button', { name: 'Add a model to Coder' });
const input = () => screen.getByRole('combobox', { name: 'Search models' });
const optionIds = () => screen.getAllByRole('option').map((o) => o.querySelector('.ms-opt-name')?.textContent);
const highlighted = () => {
  const id = input().getAttribute('aria-activedescendant');
  return id ? document.getElementById(id) : null;
};
const highlightedId = () => highlighted()?.querySelector('.ms-opt-name')?.textContent;
const option = (id: string) => screen.getAllByRole('option').find((o) => o.querySelector('.ms-opt-name')?.textContent === id)!;
const type = (text: string) => fireEvent.change(input(), { target: { value: text } });
const key = (k: string) => fireEvent.keyDown(input(), { key: k });

function openPicker(props: HarnessProps = {}) {
  render(<Harness {...props} />);
  fireEvent.click(addButton());
}

describe('ModelPicker - endpoint', () => {
  it('opens with focus in the field and the first model highlighted', () => {
    openPicker();
    expect(screen.getByRole('dialog', { name: 'Add a model to Coder' })).toBeInTheDocument();
    expect(input()).toHaveFocus();
    expect(addButton()).toHaveAttribute('aria-expanded', 'true');
    expect(addButton()).toHaveAttribute('aria-controls', screen.getByRole('dialog').id);
    expect(input()).toHaveAttribute('aria-controls', screen.getByRole('listbox').id);
    expect(highlightedId()).toBe('mistralai/codestral-2508');
    expect(highlighted()).toHaveAttribute('aria-selected', 'true');
    expect(highlighted()).toHaveClass('is-hi');
  });

  it('filters by a case-insensitive substring and keeps the list order', () => {
    openPicker();
    type('  KIMI ');
    expect(optionIds()).toEqual(['moonshotai/kimi-k2.7-code', 'moonshotai/kimi-k3', 'moonshotai/kimi-k3.1-pro']);
    type('code');
    expect(optionIds()).toEqual(['mistralai/codestral-2508', 'moonshotai/kimi-k2.7-code', 'openai/gpt-5.3-codex', 'openrouter/auto-code']);
  });

  it('marks the matched part of each ID', () => {
    openPicker();
    type('Code');
    expect(screen.getAllByRole('option').map((o) => o.querySelector('.ms-hit')?.textContent)).toEqual(['code', 'code', 'code', 'code']);
  });

  it('shows context and price, or no price', () => {
    openPicker();
    expect(option('moonshotai/kimi-k3').querySelector('.ms-opt-ctx')?.textContent).toBe('1.05M');
    expect(option('moonshotai/kimi-k3').querySelector('.ms-opt-price')?.textContent).toBe('$1.50 / $7.50');
    expect(option('openrouter/auto-code').querySelector('.ms-opt-price .ms-noprice')).not.toBeNull();
  });

  it('a model in the row and a blacklisted model are listed but disabled; the highlight skips them on open', () => {
    openPicker({ taken: ['mistralai/codestral-2508'], blacklist: [['moonshotai/kimi-k2.7-code', 'no tool calls']] });
    expect(option('mistralai/codestral-2508')).toHaveAttribute('aria-disabled', 'true');
    expect(option('mistralai/codestral-2508').querySelector('.ms-opt-note')).not.toBeNull();
    expect(option('moonshotai/kimi-k2.7-code')).toHaveAttribute('aria-disabled', 'true');
    expect(option('moonshotai/kimi-k2.7-code').querySelector('.ms-opt-why')).toHaveTextContent('no tool calls');
    expect(option('moonshotai/kimi-k3')).not.toHaveAttribute('aria-disabled');
    expect(highlightedId()).toBe('moonshotai/kimi-k3');
  });

  it('ArrowDown and ArrowUp move through every option, the disabled ones too, wrapping around', () => {
    openPicker({ taken: ['mistralai/codestral-2508'], blacklist: [['moonshotai/kimi-k2.7-code', 'no tool calls']] });
    key('ArrowUp');
    expect(highlightedId()).toBe('moonshotai/kimi-k2.7-code');
    expect(highlighted()).toHaveAttribute('aria-disabled', 'true');
    key('ArrowUp');
    expect(highlightedId()).toBe('mistralai/codestral-2508');
    expect(highlighted()).toHaveAttribute('aria-disabled', 'true');
    key('ArrowUp');
    expect(highlightedId()).toBe('openrouter/auto-code');
    key('ArrowDown');
    expect(highlightedId()).toBe('mistralai/codestral-2508');
    expect(screen.getAllByRole('option').filter((o) => o.getAttribute('aria-selected') === 'true')).toHaveLength(1);
  });

  it('Enter picks the highlighted model, closes, focuses the button and announces', () => {
    const onPick = vi.fn();
    const announce = vi.fn();
    openPicker({ onPick, announce });
    key('ArrowDown');
    key('Enter');
    expect(onPick).toHaveBeenCalledWith('moonshotai/kimi-k2.7-code');
    expect(announce).toHaveBeenCalledOnce();
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(addButton()).toHaveFocus();
    expect(addButton()).toHaveAttribute('aria-expanded', 'false');
    expect(addButton()).not.toHaveAttribute('aria-controls');
  });

  it('Enter on a disabled model picks nothing, keeps the picker open and announces why', () => {
    const onPick = vi.fn();
    const announce = vi.fn();
    openPicker({ taken: ['moonshotai/kimi-k3'], blacklist: [['openai/gpt-5.3-codex', 'no tool calls']], onPick, announce });

    type('moonshotai/kimi-k3');
    key('Enter');
    type('openai/gpt-5.3-codex');
    key('Enter');

    expect(onPick).not.toHaveBeenCalled();
    expect(announce).toHaveBeenCalledTimes(2);
    expect(screen.getByRole('dialog')).toBeInTheDocument();
  });

  it("typing a model's exact ID highlights it, even when it cannot be picked", () => {
    openPicker({ taken: ['moonshotai/kimi-k3'] });
    type('moonshotai/kimi-k3');
    expect(highlightedId()).toBe('moonshotai/kimi-k3');
    expect(highlighted()).toHaveAttribute('aria-disabled', 'true');
    type('moonshotai/kimi-k');
    expect(highlightedId()).toBe('moonshotai/kimi-k2.7-code');
  });

  it('typing moves the highlight even when the highlighted model is still listed', () => {
    openPicker({ taken: ['moonshotai/kimi-k3'] });
    key('ArrowDown');
    key('ArrowDown');
    key('ArrowDown');
    expect(highlightedId()).toBe('moonshotai/kimi-k3.1-pro');

    // The exact ID wins over the highlight the arrows left.
    type('moonshotai/kimi-k3');
    expect(optionIds()).toEqual(['moonshotai/kimi-k3', 'moonshotai/kimi-k3.1-pro']);
    expect(highlightedId()).toBe('moonshotai/kimi-k3');

    // Without an exact ID, the first model that can be picked.
    key('ArrowDown');
    type('kimi');
    expect(highlightedId()).toBe('moonshotai/kimi-k2.7-code');
  });

  it('a mousedown in the picker keeps focus in the field, except on the field itself', () => {
    openPicker({ taken: ['moonshotai/kimi-k3'] });
    // fireEvent returns false when the default was prevented.
    expect(fireEvent.mouseDown(option('moonshotai/kimi-k3'))).toBe(false);
    expect(fireEvent.mouseDown(option('openai/gpt-5.3-codex'))).toBe(false);
    expect(fireEvent.mouseDown(screen.getByRole('listbox'))).toBe(false);
    expect(fireEvent.mouseDown(input())).toBe(true);
  });

  it('a click picks an enabled model; a click on a disabled one does nothing', () => {
    const onPick = vi.fn();
    openPicker({ taken: ['moonshotai/kimi-k3'], onPick });
    fireEvent.click(option('moonshotai/kimi-k3'));
    expect(onPick).not.toHaveBeenCalled();
    expect(screen.getByRole('dialog')).toBeInTheDocument();

    fireEvent.click(option('openai/gpt-5.3-codex'));
    expect(onPick).toHaveBeenCalledWith('openai/gpt-5.3-codex');
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });

  it('a search with no match lists nothing and links its message to the field', () => {
    const announce = vi.fn();
    openPicker({ announce });
    type('zzz');
    expect(screen.queryAllByRole('option')).toHaveLength(0);
    expect(input()).not.toHaveAttribute('aria-activedescendant');
    const msg = document.getElementById(input().getAttribute('aria-describedby')!);
    expect(msg).toHaveClass('ms-picker-msg--info');
    expect(announce).toHaveBeenCalledOnce();
  });
});

describe('ModelPicker - Claude Code', () => {
  it('offers the aliases, filtered by the typed text', () => {
    openPicker({ channel: 'claude_code' });
    expect(optionIds()).toEqual(['opus', 'sonnet', 'haiku', 'fable']);
    type('o');
    expect(optionIds()).toEqual(['opus', 'sonnet']);
  });

  it('offers a typed ID in the form it is stored, above the aliases, and Enter picks that form', () => {
    const onPick = vi.fn();
    openPicker({ channel: 'claude_code', onPick });
    type('claude-sonnet-5.5');
    const groups = screen.getAllByRole('group');
    expect(groups).toHaveLength(1);
    expect(optionIds()).toEqual(['claude-sonnet-5-5']);
    expect(highlightedId()).toBe('claude-sonnet-5-5');
    key('Enter');
    expect(onPick).toHaveBeenCalledWith('claude-sonnet-5-5');
  });

  it('drops anthropic/ and a :suffix from a typed ID', () => {
    openPicker({ channel: 'claude_code' });
    type(' anthropic/claude-opus-5.5:beta ');
    expect(optionIds()).toEqual(['claude-opus-5-5']);
  });

  it.each([
    ['claude- alone', 'claude-'],
    ['a bad form', 'claude-Sonnet_5'],
    ['no alias and no claude- ID', 'gpt'],
  ])('%s gives a message linked to the field and no option', (_, text) => {
    const announce = vi.fn();
    openPicker({ channel: 'claude_code', announce });
    type(text);
    expect(screen.queryAllByRole('option')).toHaveLength(0);
    const msg = document.getElementById(input().getAttribute('aria-describedby')!);
    expect(msg).toHaveClass('ms-picker-msg');
    expect(msg).not.toHaveClass('ms-picker-msg--info');
    expect(announce).toHaveBeenCalledOnce();
  });

  it('announces a message when it changes, not on every keystroke', () => {
    const announce = vi.fn();
    openPicker({ channel: 'claude_code', announce });
    type('claude-');
    type('claude-S');
    type('claude-SO');
    expect(announce).toHaveBeenCalledTimes(2);
    type('claude-so');
    expect(input()).not.toHaveAttribute('aria-describedby');
  });

  it('highlights a typed ID already in the row, so Enter says why instead of nothing', () => {
    const onPick = vi.fn();
    const announce = vi.fn();
    openPicker({ channel: 'claude_code', taken: ['claude-sonnet-5-5'], onPick, announce });
    type('claude-sonnet-5.5');
    expect(highlightedId()).toBe('claude-sonnet-5-5');
    expect(highlighted()).toHaveAttribute('aria-disabled', 'true');
    key('Enter');
    expect(onPick).not.toHaveBeenCalled();
    expect(announce).toHaveBeenCalledOnce();
  });

  it('marks an alias already in the row as disabled', () => {
    openPicker({ channel: 'claude_code', taken: ['sonnet'] });
    expect(option('sonnet')).toHaveAttribute('aria-disabled', 'true');
    expect(option('opus')).not.toHaveAttribute('aria-disabled');
  });
});

describe('ModelPicker - modes', () => {
  it('replace: the current model is disabled and the dialog says Change', () => {
    openPicker({ channel: 'claude_code', mode: 'replace', taken: ['opus'] });
    expect(screen.getByRole('dialog', { name: 'Change the Coder model' })).toBeInTheDocument();
    expect(option('opus')).toHaveAttribute('aria-disabled', 'true');
  });

  it('blacklist: a blacklisted model is not blocked by its reason, only by being taken', () => {
    const onPick = vi.fn();
    openPicker({ mode: 'blacklist', taken: ['moonshotai/kimi-k3'], blacklist: [['openai/gpt-5.3-codex', 'no tool calls']], onPick });
    expect(screen.getByRole('dialog', { name: 'Blacklist a model' })).toBeInTheDocument();
    expect(option('moonshotai/kimi-k3')).toHaveAttribute('aria-disabled', 'true');
    expect(option('openai/gpt-5.3-codex')).not.toHaveAttribute('aria-disabled');
    expect(option('openai/gpt-5.3-codex').querySelector('.ms-opt-why')).toBeNull();
    fireEvent.click(option('openai/gpt-5.3-codex'));
    expect(onPick).toHaveBeenCalledWith('openai/gpt-5.3-codex');
  });

  it('blacklist: a pick focuses the button but announces nothing, leaving the outcome to the caller', () => {
    const onPick = vi.fn();
    const announce = vi.fn();
    openPicker({ mode: 'blacklist', onPick, announce });
    key('Enter');
    expect(onPick).toHaveBeenCalledWith('mistralai/codestral-2508');
    expect(addButton()).toHaveFocus();
    expect(announce).not.toHaveBeenCalled();
  });
});

describe('ModelPickerControl - closing', () => {
  it('Escape closes and returns focus to the button', () => {
    openPicker();
    key('Escape');
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(addButton()).toHaveFocus();
  });

  it('a click outside closes without moving focus', () => {
    openPicker();
    fireEvent.mouseDown(document.body);
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(addButton()).not.toHaveFocus();
  });

  it('a click inside the picker keeps it open', () => {
    openPicker();
    fireEvent.mouseDown(screen.getByRole('listbox'));
    fireEvent.mouseDown(input());
    expect(screen.getByRole('dialog')).toBeInTheDocument();
  });

  it('focus moving elsewhere closes it; focus moving to its button does not', () => {
    openPicker();
    act(() => addButton().focus());
    expect(screen.getByRole('dialog')).toBeInTheDocument();

    act(() => input().focus());
    act(() => screen.getByRole('button', { name: 'elsewhere' }).focus());
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });

  it('the button toggles the picker', () => {
    openPicker();
    fireEvent.click(addButton());
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });

  it('a disabled button names its reason and opens nothing', () => {
    render(<Harness disabled disabledReason="Needs the gateway's model list." />);
    expect(addButton()).toBeDisabled();
    expect(document.getElementById(addButton().getAttribute('aria-describedby')!)).toHaveClass('ms-add-reason');
    fireEvent.click(addButton());
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });
});
