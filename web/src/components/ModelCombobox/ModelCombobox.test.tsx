import { describe, it, expect, vi } from 'vitest';
import { render, screen, fireEvent } from '@testing-library/react';
import { ModelCombobox } from './ModelCombobox';

const OPTIONS = ['anthropic/claude-sonnet-4.5', 'anthropic/claude-opus-4.8', 'qwen/qwen3-coder'];

type Props = Parameters<typeof ModelCombobox>[0];

function setup(props: Partial<Props> = {}) {
  const onChange = vi.fn();
  render(
    <ModelCombobox value="" onChange={onChange} options={OPTIONS} ariaLabel="Model" {...props} />,
  );
  return { onChange, input: screen.getByLabelText('Model') };
}

describe('ModelCombobox', () => {
  it('filters options as the user types', () => {
    const { input } = setup();
    fireEvent.focus(input);
    fireEvent.change(input, { target: { value: 'opus' } });
    const options = screen.getAllByRole('option');
    expect(options).toHaveLength(1);
    expect(options[0]).toHaveTextContent('anthropic/claude-opus-4.8');
  });

  it('commits a clicked option', () => {
    const { onChange, input } = setup();
    fireEvent.focus(input);
    fireEvent.change(input, { target: { value: 'qwen' } });
    fireEvent.mouseDown(screen.getByRole('option', { name: 'qwen/qwen3-coder' }));
    expect(onChange).toHaveBeenCalledWith('qwen/qwen3-coder');
  });

  it('commits the highlighted option on Enter', () => {
    const { onChange, input } = setup();
    fireEvent.focus(input);
    fireEvent.change(input, { target: { value: 'sonnet' } });
    fireEvent.keyDown(input, { key: 'ArrowDown' });
    fireEvent.keyDown(input, { key: 'Enter' });
    expect(onChange).toHaveBeenCalledWith('anthropic/claude-sonnet-4.5');
  });

  it('never commits free text: blur with a non-match reverts', () => {
    const { onChange, input } = setup({ value: 'qwen/qwen3-coder' });
    fireEvent.focus(input);
    fireEvent.change(input, { target: { value: 'not-a-model' } });
    fireEvent.blur(input);
    expect(onChange).not.toHaveBeenCalled();
    expect(input).toHaveValue('qwen/qwen3-coder');
  });

  it('clearing the input commits the empty string', () => {
    const { onChange, input } = setup({ value: 'qwen/qwen3-coder' });
    fireEvent.focus(input);
    fireEvent.change(input, { target: { value: '' } });
    fireEvent.blur(input);
    expect(onChange).toHaveBeenCalledWith('');
  });

  it('falls back to free text when options are empty', () => {
    const { onChange, input } = setup({ options: [] });
    fireEvent.change(input, { target: { value: 'any/slug' } });
    expect(onChange).toHaveBeenCalledWith('any/slug');
  });

  it('flags a value that is not in the catalog', () => {
    setup({ value: 'legacy/delisted-model' });
    expect(screen.getByTitle('Not in the model catalog')).toBeInTheDocument();
  });

  it('sets aria-controls only while the listbox is open, and clears it (with aria-activedescendant) on Escape', () => {
    const { input } = setup();
    fireEvent.focus(input);
    fireEvent.change(input, { target: { value: 'sonnet' } });
    fireEvent.keyDown(input, { key: 'ArrowDown' });
    expect(input).toHaveAttribute('aria-controls');
    expect(input).toHaveAttribute('aria-activedescendant');

    fireEvent.keyDown(input, { key: 'Escape' });
    expect(input).not.toHaveAttribute('aria-controls');
    expect(input).not.toHaveAttribute('aria-activedescendant');
  });

  it('does not set aria-controls on a fresh render before the listbox has ever opened', () => {
    const { input } = setup();
    expect(input).not.toHaveAttribute('aria-controls');
  });

  it('applies wrapperClassName to the combobox wrapper', () => {
    render(
      <ModelCombobox
        value=""
        onChange={vi.fn()}
        options={OPTIONS}
        ariaLabel="Model"
        wrapperClassName="relative flex-1 min-w-0"
      />,
    );
    const input = screen.getByRole('combobox');
    expect(input.parentElement).toHaveClass('flex-1');
    expect(input.parentElement).toHaveClass('relative');
  });

  it('defaults wrapperClassName to "relative"', () => {
    render(
      <ModelCombobox value="" onChange={vi.fn()} options={OPTIONS} ariaLabel="Model" />,
    );
    const input = screen.getByRole('combobox');
    expect(input.parentElement).toHaveClass('relative');
    expect(input.parentElement).not.toHaveClass('flex-1');
  });
});

describe('ModelCombobox - Claude Code channel', () => {
  const CC_OPTIONS = ['opus', 'sonnet', 'haiku', 'fable', 'claude-opus-5-5'];

  function setupCC(props: Partial<Props> = {}) {
    return setup({ options: CC_OPTIONS, channel: 'claude_code', ...props });
  }

  function typeAndBlur(input: HTMLElement, text: string) {
    fireEvent.focus(input);
    fireEvent.change(input, { target: { value: text } });
    fireEvent.blur(input);
  }

  it('commits a typed alias', () => {
    const { onChange, input } = setupCC();
    typeAndBlur(input, 'haiku');
    expect(onChange).toHaveBeenCalledWith('haiku');
  });

  it('commits a typed ID in its stored form', () => {
    const { onChange, input } = setupCC();
    typeAndBlur(input, 'anthropic/claude-sonnet-5.5');
    expect(onChange).toHaveBeenCalledWith('claude-sonnet-5-5');
    expect(input).toHaveValue('claude-sonnet-5-5');
  });

  it('lists the stored form of a typed ID and commits it on Enter', () => {
    const { onChange, input } = setupCC();
    fireEvent.focus(input);
    fireEvent.change(input, { target: { value: 'claude-sonnet-5.5' } });
    expect(screen.getAllByRole('option').map((o) => o.textContent)).toEqual(['claude-sonnet-5-5']);
    fireEvent.keyDown(input, { key: 'ArrowDown' });
    fireEvent.keyDown(input, { key: 'Enter' });
    expect(onChange).toHaveBeenCalledWith('claude-sonnet-5-5');
  });

  it.each(['gpt-5', 'claude-', 'claude-Sonnet-5', 'Opus'])('commits nothing for %j and reverts', (text) => {
    const { onChange, input } = setupCC({ value: 'sonnet' });
    typeAndBlur(input, text);
    expect(onChange).not.toHaveBeenCalled();
    expect(input).toHaveValue('sonnet');
  });

  it('leaves an untouched stored slug as it is', () => {
    const { onChange, input } = setupCC({ value: 'anthropic/claude-sonnet-4.5' });
    fireEvent.focus(input);
    fireEvent.blur(input);
    expect(onChange).not.toHaveBeenCalled();
    expect(input).toHaveValue('anthropic/claude-sonnet-4.5');
  });

  it('flags a stored value only when it is not a Claude Code model', () => {
    const { unmount } = render(
      <ModelCombobox value="claude-opus-4-1" onChange={vi.fn()} options={CC_OPTIONS} channel="claude_code" ariaLabel="Pin" />,
    );
    expect(screen.queryByTitle('Not in the model catalog')).not.toBeInTheDocument();
    unmount();
    setupCC({ value: 'qwen/qwen3-coder' });
    expect(screen.getByTitle('Not in the model catalog')).toBeInTheDocument();
  });

  it('keeps the typed-ID check with an empty list', () => {
    const { onChange, input } = setupCC({ options: [] });
    expect(input).toHaveAttribute('role', 'combobox');
    typeAndBlur(input, 'not a model');
    expect(onChange).not.toHaveBeenCalled();
    typeAndBlur(input, 'claude-haiku-5.5');
    expect(onChange).toHaveBeenCalledWith('claude-haiku-5-5');
  });
});
