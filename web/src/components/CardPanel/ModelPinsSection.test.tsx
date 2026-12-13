import { useState } from 'react';
import { describe, it, expect, vi } from 'vitest';
import { render, screen, fireEvent } from '@testing-library/react';
import { ModelPinsSection, type ModelPinField } from './ModelPinsSection';

/**
 * Stateful harness echoing onChange back into props, the way AutomationTab
 * and CreateCardPanel do - required for behaviors that only manifest when
 * the parent re-renders with the values the section just committed.
 */
function StatefulPins({ initial = {}, ...props }: {
  initial?: Partial<Record<ModelPinField, string>>;
} & Partial<Parameters<typeof ModelPinsSection>[0]>) {
  const [pins, setPins] = useState<Record<ModelPinField, string>>({
    model_orchestrator: initial.model_orchestrator ?? '',
    model_coder: initial.model_coder ?? '',
    model_reviewer: initial.model_reviewer ?? '',
  });
  return (
    <ModelPinsSection
      models={[]}
      {...props}
      orchestrator={pins.model_orchestrator}
      coder={pins.model_coder}
      reviewer={pins.model_reviewer}
      onChange={(field, value) => setPins((prev) => ({ ...prev, [field]: value }))}
    />
  );
}

const baseProps = {
  orchestrator: '',
  coder: '',
  reviewer: '',
  onChange: vi.fn(),
  models: [] as string[],
};

const CLAUDE_CODE_MODELS = ['opus', 'sonnet', 'haiku', 'fable', 'claude-opus-5-5'];

function typeAndBlur(label: string, text: string) {
  const input = screen.getByLabelText(label);
  fireEvent.focus(input);
  fireEvent.change(input, { target: { value: text } });
  fireEvent.blur(input);
}

describe('ModelPinsSection', () => {
  it('renders the three pickers with every pin empty', () => {
    render(<ModelPinsSection {...baseProps} />);
    expect(screen.getByLabelText('Orchestrator model pin')).toHaveValue('');
    expect(screen.getByLabelText('Coder model pin')).toHaveValue('');
    expect(screen.getByLabelText('Reviewer model pin')).toHaveValue('');
  });

  it('accepts free text per field when the endpoint list is empty', () => {
    const onChange = vi.fn();
    render(<ModelPinsSection {...baseProps} onChange={onChange} />);
    expect(screen.getByLabelText('Orchestrator model pin')).toHaveAttribute('type', 'text');
    expect(screen.queryByRole('combobox')).not.toBeInTheDocument();
    fireEvent.change(screen.getByLabelText('Orchestrator model pin'), {
      target: { value: 'some/custom-slug' },
    });
    fireEvent.change(screen.getByLabelText('Reviewer model pin'), {
      target: { value: 'google/gemini-2.5-pro' },
    });
    expect(onChange).toHaveBeenCalledWith('model_orchestrator', 'some/custom-slug');
    expect(onChange).toHaveBeenCalledWith('model_reviewer', 'google/gemini-2.5-pro');
  });

  it('renders comboboxes when a list is supplied and commits only listed models', () => {
    const onChange = vi.fn();
    render(<ModelPinsSection {...baseProps} onChange={onChange} models={['anthropic/claude-opus-4.8', 'qwen/qwen3-coder']} />);
    const input = screen.getByRole('combobox', { name: 'Coder model pin' });
    fireEvent.focus(input);
    fireEvent.change(input, { target: { value: 'qwen' } });
    fireEvent.mouseDown(screen.getByRole('option', { name: 'qwen/qwen3-coder' }));
    expect(onChange).toHaveBeenCalledWith('model_coder', 'qwen/qwen3-coder');
  });

  it('does not commit free text when an endpoint list is supplied', () => {
    const onChange = vi.fn();
    render(<ModelPinsSection {...baseProps} onChange={onChange} models={['anthropic/claude-opus-4.8']} />);
    typeAndBlur('Reviewer model pin', 'typo/model');
    expect(onChange).not.toHaveBeenCalled();
  });

  it('reflects the bound pin values', () => {
    render(<ModelPinsSection {...baseProps} orchestrator="anthropic/claude-opus-4" coder="openrouter/auto" />);
    expect(screen.getByLabelText('Orchestrator model pin')).toHaveValue('anthropic/claude-opus-4');
    expect(screen.getByLabelText('Coder model pin')).toHaveValue('openrouter/auto');
    expect(screen.getByLabelText('Reviewer model pin')).toHaveValue('');
  });

  it('disables all inputs when disabled', () => {
    render(<ModelPinsSection {...baseProps} disabled />);
    expect(screen.getByLabelText('Orchestrator model pin')).toBeDisabled();
    expect(screen.getByLabelText('Coder model pin')).toBeDisabled();
    expect(screen.getByLabelText('Reviewer model pin')).toBeDisabled();
  });
});

describe('ModelPinsSection - blacklisted models', () => {
  const models = ['vendor/good-model', 'vendor/bad-model'];
  const blacklistedSlugs = ['vendor/bad-model'];

  it('marks the flagged entry in the dropdown options', () => {
    render(<ModelPinsSection {...baseProps} models={models} blacklistedSlugs={blacklistedSlugs} />);
    fireEvent.focus(screen.getByRole('combobox', { name: 'Orchestrator model pin' }));
    expect(screen.getByRole('option', { name: /vendor\/bad-model/ })).toHaveTextContent('blacklisted');
    expect(screen.getByRole('option', { name: /vendor\/good-model/ })).not.toHaveTextContent('blacklisted');
  });

  it('still commits a blacklisted model and marks the pin', () => {
    render(<StatefulPins models={models} blacklistedSlugs={blacklistedSlugs} />);
    const input = screen.getByRole('combobox', { name: 'Coder model pin' });
    fireEvent.focus(input);
    fireEvent.mouseDown(screen.getByRole('option', { name: /vendor\/bad-model/ }));
    expect(input).toHaveValue('vendor/bad-model');
    expect(screen.getAllByText('blacklisted')).toHaveLength(1);
  });
});

describe('ModelPinsSection - Claude Code channel', () => {
  const ccProps = { ...baseProps, models: CLAUDE_CODE_MODELS, channel: 'claude_code' as const };

  it('commits a typed alias', () => {
    const onChange = vi.fn();
    render(<ModelPinsSection {...ccProps} onChange={onChange} />);
    typeAndBlur('Orchestrator model pin', 'sonnet');
    expect(onChange).toHaveBeenCalledWith('model_orchestrator', 'sonnet');
  });

  it('commits a typed ID in its stored form', () => {
    render(<StatefulPins models={CLAUDE_CODE_MODELS} channel="claude_code" />);
    typeAndBlur('Coder model pin', 'claude-sonnet-5.5');
    expect(screen.getByLabelText('Coder model pin')).toHaveValue('claude-sonnet-5-5');
  });

  it('commits nothing for text that is not a Claude Code model', () => {
    const onChange = vi.fn();
    render(<ModelPinsSection {...ccProps} onChange={onChange} reviewer="opus" />);
    typeAndBlur('Reviewer model pin', 'qwen/qwen3-coder');
    typeAndBlur('Reviewer model pin', 'claude-Sonnet-5');
    expect(onChange).not.toHaveBeenCalled();
    expect(screen.getByLabelText('Reviewer model pin')).toHaveValue('opus');
  });
});
