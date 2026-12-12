import { describe, it, expect, vi } from 'vitest';
import { render, screen, fireEvent } from '@testing-library/react';
import { MemoryRouter } from 'react-router';
import { AutomationCheckboxes, type AutomationCheckboxesProps } from './AutomationCheckboxes';

const baseProps = {
  autonomous: false,
  createPR: false,
  onAutonomousChange: vi.fn(),
  onCreatePRChange: vi.fn(),
  onModelPinChange: vi.fn(),
  onBaseBranchChange: vi.fn(),
  branches: ['main', 'develop'],
  awaitCI: false,
  awaitCopilotReview: false,
  onAwaitCIChange: vi.fn(),
  onAwaitCopilotReviewChange: vi.fn(),
  mergePR: false,
  onMergePRChange: vi.fn(),
};

function renderCheckboxes(overrides: Partial<AutomationCheckboxesProps> = {}) {
  return render(
    <MemoryRouter>
      <AutomationCheckboxes {...baseProps} {...overrides} />
    </MemoryRouter>,
  );
}

describe('AutomationCheckboxes - model steering', () => {
  it('renders the automatic-selection toggle with pins hidden when taskBackend is agent', () => {
    render(<AutomationCheckboxes {...baseProps} taskBackend="agent" />);
    expect(screen.getByLabelText('Automatic model selection')).toBeChecked();
    expect(screen.queryByLabelText('Orchestrator model pin')).not.toBeInTheDocument();
  });

  it('reveals the per-role model pins when the toggle is unchecked', () => {
    render(<AutomationCheckboxes {...baseProps} taskBackend="agent" />);
    fireEvent.click(screen.getByLabelText('Automatic model selection'));
    expect(screen.getByLabelText('Orchestrator model pin')).toBeInTheDocument();
  });

  it('shows the pins with the toggle off when a pin is already set', () => {
    render(<AutomationCheckboxes {...baseProps} taskBackend="agent" modelCoder="openrouter/auto" />);
    expect(screen.getByLabelText('Automatic model selection')).not.toBeChecked();
    expect(screen.getByLabelText('Coder model pin')).toHaveValue('openrouter/auto');
  });

  it('renders no model steering when taskBackend is empty', () => {
    render(<AutomationCheckboxes {...baseProps} />);
    expect(screen.queryByLabelText('Automatic model selection')).not.toBeInTheDocument();
    expect(screen.queryByLabelText('Orchestrator model pin')).not.toBeInTheDocument();
  });

  it('orders the rows autonomous, model selection, mob seats, branch, create PR', () => {
    render(<AutomationCheckboxes {...baseProps} taskBackend="agent" />);
    const rows = [
      screen.getByLabelText('Autonomous mode'),
      screen.getByLabelText('Automatic model selection'),
      screen.getByLabelText('Mob seats'),
      screen.getByText('Branch'),
      screen.getByLabelText('Create PR'),
    ];
    for (let i = 0; i < rows.length - 1; i++) {
      expect(
        rows[i].compareDocumentPosition(rows[i + 1]) & Node.DOCUMENT_POSITION_FOLLOWING,
        `row ${i} should precede row ${i + 1}`,
      ).toBeTruthy();
    }
  });
});

describe('PR gate checkboxes', () => {
  it('hides both gate rows when Create PR is off', () => {
    render(<AutomationCheckboxes {...baseProps} createPR={false} />);
    expect(screen.queryByLabelText('Wait for CI')).not.toBeInTheDocument();
    expect(screen.queryByLabelText('Request Copilot review')).not.toBeInTheDocument();
  });

  it('shows and toggles the gate rows when Create PR is on', () => {
    const onAwaitCIChange = vi.fn();
    const onAwaitCopilotReviewChange = vi.fn();
    render(
      <AutomationCheckboxes
        {...baseProps}
        createPR={true}
        awaitCI={false}
        awaitCopilotReview={true}
        onAwaitCIChange={onAwaitCIChange}
        onAwaitCopilotReviewChange={onAwaitCopilotReviewChange}
      />,
    );
    const ci = screen.getByLabelText('Wait for CI');
    const copilot = screen.getByLabelText('Request Copilot review');
    expect(ci).not.toBeChecked();
    expect(copilot).toBeChecked();
    fireEvent.click(ci);
    expect(onAwaitCIChange).toHaveBeenCalledWith(true);
    fireEvent.click(copilot);
    expect(onAwaitCopilotReviewChange).toHaveBeenCalledWith(false);
  });

  it('disables the gate rows when automation is locked', () => {
    render(<AutomationCheckboxes {...baseProps} createPR={true} disabled />);
    expect(screen.getByLabelText('Wait for CI')).toBeDisabled();
    expect(screen.getByLabelText('Request Copilot review')).toBeDisabled();
  });
});

describe('Merge PR checkbox', () => {
  const warning = 'Merges into the base branch automatically once CI passes - no human review before merge';

  it('is hidden unless Wait for CI is on', () => {
    render(<AutomationCheckboxes {...baseProps} createPR={true} awaitCI={false} />);
    expect(screen.queryByLabelText('Merge PR')).not.toBeInTheDocument();
    expect(screen.queryByText(warning)).not.toBeInTheDocument();
  });

  it('shows under Wait for CI and toggles', () => {
    const onMergePRChange = vi.fn();
    render(
      <AutomationCheckboxes
        {...baseProps}
        createPR={true}
        awaitCI={true}
        mergePR={false}
        onMergePRChange={onMergePRChange}
      />,
    );
    const merge = screen.getByLabelText('Merge PR');
    expect(merge).not.toBeChecked();
    expect(screen.queryByText(warning)).not.toBeInTheDocument();
    fireEvent.click(merge);
    expect(onMergePRChange).toHaveBeenCalledWith(true);
  });

  it('renders the warning banner while checked', () => {
    render(<AutomationCheckboxes {...baseProps} createPR={true} awaitCI={true} mergePR={true} />);
    expect(screen.getByLabelText('Merge PR')).toBeChecked();
    expect(screen.getByRole('alert')).toHaveTextContent(warning);
  });

  it('disables the row when automation is locked', () => {
    render(<AutomationCheckboxes {...baseProps} createPR={true} awaitCI={true} disabled />);
    expect(screen.getByLabelText('Merge PR')).toBeDisabled();
  });
});

describe('AutomationCheckboxes - base branch selector', () => {
  it('renders branch options', () => {
    render(
      <AutomationCheckboxes
        {...baseProps}
        branches={['main', 'develop']}
      />,
    );
    expect(screen.getByRole('option', { name: 'main' })).toBeInTheDocument();
    expect(screen.getByRole('option', { name: 'develop' })).toBeInTheDocument();
  });
});

describe('AutomationCheckboxes - inline status hints', () => {
  it('renders "not created yet" when branchName is absent', () => {
    render(<AutomationCheckboxes {...baseProps} />);
    expect(screen.getByText(/not created yet/)).toBeInTheDocument();
  });

  it('renders the branch name when set', () => {
    render(<AutomationCheckboxes {...baseProps} branchName="ctxmax-123/foo" />);
    expect(screen.getByText('ctxmax-123/foo')).toBeInTheDocument();
  });

  it('renders the PR as a `PR #N ↗` link when prUrl matches the PR pattern', () => {
    render(<AutomationCheckboxes {...baseProps} prUrl="https://example.com/pr/1" />);
    const link = screen.getByRole('link', { name: /PR #1/ });
    expect(link).toHaveAttribute('href', 'https://example.com/pr/1');
    // Crucially: the visible text is the short label, NOT the full URL.
    expect(link).not.toHaveTextContent('https://example.com/pr/1');
  });

  it('renders the review-attempts line when reviewAttempts > 0', () => {
    render(<AutomationCheckboxes {...baseProps} reviewAttempts={1} />);
    expect(screen.getByText(/1 review attempt · max 5/)).toBeInTheDocument();
  });

  it('renders the locked banner when disabled', () => {
    render(<AutomationCheckboxes {...baseProps} disabled />);
    expect(screen.getByText(/Automation locked during remote run/)).toBeInTheDocument();
  });

  it('keeps the PR link clickable when the section is disabled (e.g. card in done state)', () => {
    const { container } = render(
      <AutomationCheckboxes {...baseProps} disabled prUrl="https://example.com/pr/42" />,
    );
    // The link itself must render with the correct href.
    const link = screen.getByRole('link', { name: /PR #42/ });
    expect(link).toHaveAttribute('href', 'https://example.com/pr/42');
    // The outer automation stack must NOT apply `pointer-events-none`, which
    // would otherwise swallow the link's click.
    const stack = container.querySelector('.bf-auto-stack');
    expect(stack?.className).not.toMatch(/pointer-events-none/);
    // Checkboxes still disabled - the wrapper's opacity cue is enough.
    expect(screen.getByLabelText('Autonomous mode')).toBeDisabled();
    expect(screen.getByLabelText('Create PR')).toBeDisabled();
  });

  it('enables the Create PR checkbox whenever the section is enabled', () => {
    render(<AutomationCheckboxes {...baseProps} />);
    const box = screen.getByLabelText('Create PR');
    expect(box).toBeEnabled();
    fireEvent.click(box);
    expect(baseProps.onCreatePRChange).toHaveBeenCalledWith(true);
  });
});

describe('AutomationCheckboxes - maximum capability', () => {
  it('passes maxCapability to ModelPinsSection and fires the change handler', () => {
    const onMaxCapabilityChange = vi.fn();
    const { rerender } = render(
      <AutomationCheckboxes
        {...baseProps}
        taskBackend="agent"
        maxCapability
        onMaxCapabilityChange={onMaxCapabilityChange}
      />,
    );
    // maxCapability is true, so the checkbox should be checked
    const maxCapCheckbox = screen.getByLabelText('Maximum capability');
    expect(maxCapCheckbox).toBeChecked();

    // Toggle it off
    fireEvent.click(maxCapCheckbox);
    expect(onMaxCapabilityChange).toHaveBeenCalledWith(false);

    // Verify it reflects external change
    rerender(
      <AutomationCheckboxes
        {...baseProps}
        taskBackend="agent"
        maxCapability={false}
        onMaxCapabilityChange={onMaxCapabilityChange}
      />,
    );
    expect(maxCapCheckbox).not.toBeChecked();
  });
});

describe('AutomationCheckboxes - Mob block', () => {
  it('renders the "Mob seats" select when taskBackend is agent', () => {
    render(<AutomationCheckboxes {...baseProps} taskBackend="agent" />);
    expect(screen.getByLabelText('Mob seats')).toBeInTheDocument();
  });

  it('hides the Mob block when taskBackend is not agent', () => {
    render(<AutomationCheckboxes {...baseProps} />);
    expect(screen.queryByLabelText('Mob seats')).not.toBeInTheDocument();
  });

  it('hides the Mob block in create mode when taskBackend is not agent', () => {
    render(<AutomationCheckboxes {...baseProps} mode="create" />);
    expect(screen.queryByLabelText('Mob seats')).not.toBeInTheDocument();
  });

  it('renders the "Mob seats" select in create mode when taskBackend is agent', () => {
    // Mob fields wire through CreateCardInput, so create mode offers the
    // selector.
    render(<AutomationCheckboxes {...baseProps} taskBackend="agent" mode="create" />);
    expect(screen.getByLabelText('Mob seats')).toBeInTheDocument();
  });

  it('offers Off, 2, 3, 4, 5 for the default max of 5', () => {
    render(<AutomationCheckboxes {...baseProps} taskBackend="agent" />);
    const select = screen.getByLabelText('Mob seats');
    const values = Array.from(select.querySelectorAll('option')).map((o) => o.textContent);
    expect(values).toEqual(['Off', '2', '3', '4', '5']);
  });

  it('respects mobMaxParticipants for the option range', () => {
    render(<AutomationCheckboxes {...baseProps} taskBackend="agent" mobMaxParticipants={3} />);
    const select = screen.getByLabelText('Mob seats');
    const values = Array.from(select.querySelectorAll('option')).map((o) => o.textContent);
    expect(values).toEqual(['Off', '2', '3']);
  });

  it('enabling from Off defaults phases to review only', () => {
    const onParticipants = vi.fn();
    const onPhases = vi.fn();
    render(
      <AutomationCheckboxes
        {...baseProps}
        taskBackend="agent"
        onMobParticipantsChange={onParticipants}
        onMobPhasesChange={onPhases}
      />,
    );
    fireEvent.change(screen.getByLabelText('Mob seats'), { target: { value: '3' } });
    expect(onParticipants).toHaveBeenCalledWith(3);
    expect(onPhases).toHaveBeenCalledWith(['review']);
  });

  it('turning Off clears phases and guests', () => {
    const onPhases = vi.fn();
    const onGuests = vi.fn();
    render(
      <AutomationCheckboxes
        {...baseProps}
        taskBackend="agent"
        mobParticipants={3}
        mobPhases={['plan']}
        mobGuests={['laptop']}
        mobGuestNames={['laptop']}
        onMobParticipantsChange={vi.fn()}
        onMobPhasesChange={onPhases}
        onMobGuestsChange={onGuests}
      />,
    );
    fireEvent.change(screen.getByLabelText('Mob seats'), { target: { value: '0' } });
    expect(onPhases).toHaveBeenCalledWith([]);
    expect(onGuests).toHaveBeenCalledWith([]);
  });

  it('phase chips render only while mob is on and toggle the phase list', () => {
    const onPhases = vi.fn();
    const { rerender } = render(
      <AutomationCheckboxes {...baseProps} taskBackend="agent" mobParticipants={0} />,
    );
    expect(screen.queryByLabelText('Mob phase plan')).not.toBeInTheDocument();

    rerender(
      <AutomationCheckboxes
        {...baseProps}
        taskBackend="agent"
        mobParticipants={3}
        mobPhases={['plan', 'review']}
        mobExecuteCheckpoints
        onMobPhasesChange={onPhases}
      />,
    );
    expect(screen.getByLabelText('Mob phase plan')).toHaveAttribute('aria-pressed', 'true');
    expect(screen.getByLabelText('Mob phase execute')).toHaveAttribute('aria-pressed', 'false');

    fireEvent.click(screen.getByLabelText('Mob phase review'));
    expect(onPhases).toHaveBeenCalledWith(['plan']);

    fireEvent.click(screen.getByLabelText('Mob phase execute'));
    expect(onPhases).toHaveBeenCalledWith(['plan', 'review', 'execute']);
  });

  it('guest chips render from the registry names and toggle selection', () => {
    const onGuests = vi.fn();
    render(
      <AutomationCheckboxes
        {...baseProps}
        taskBackend="agent"
        mobParticipants={3}
        mobGuests={['laptop']}
        mobGuestNames={['laptop', 'desk']}
        onMobGuestsChange={onGuests}
      />,
    );
    expect(screen.getByLabelText('Mob guest laptop')).toHaveAttribute('aria-pressed', 'true');
    expect(screen.getByLabelText('Mob guest desk')).toHaveAttribute('aria-pressed', 'false');

    fireEvent.click(screen.getByLabelText('Mob guest desk'));
    expect(onGuests).toHaveBeenCalledWith(['laptop', 'desk']);

    fireEvent.click(screen.getByLabelText('Mob guest laptop'));
    expect(onGuests).toHaveBeenCalledWith([]);
  });

  it('renders no guest row when the registry is empty', () => {
    render(
      <AutomationCheckboxes {...baseProps} taskBackend="agent" mobParticipants={3} />,
    );
    expect(screen.queryByText('Mob guests')).not.toBeInTheDocument();
  });
});

describe('AutomationCheckboxes - mob execute phase', () => {
  const noop = () => {};
  const base = {
    autonomous: false,
    createPR: false,
    onAutonomousChange: noop,
    onCreatePRChange: noop,
    onModelPinChange: noop,
    onBaseBranchChange: noop,
    branches: [] as string[],
    awaitCI: false,
    awaitCopilotReview: false,
    onAwaitCIChange: noop,
    onAwaitCopilotReviewChange: noop,
    mergePR: false,
    onMergePRChange: noop,
    taskBackend: 'agent',
    mobParticipants: 3,
    mobExecuteCheckpoints: true,
  };

  it('disables the execute pill when the server has checkpoints off', () => {
    render(
      <AutomationCheckboxes
        {...base}
        mobExecuteCheckpoints={false}
        mobPhases={['plan', 'execute']}
      />,
    );
    expect(screen.getByLabelText('Mob phase execute')).toBeDisabled();
    expect(screen.getByLabelText('Mob phase execute')).toHaveAttribute(
      'title',
      'Execute checkpoints are disabled on this server',
    );
  });
});

describe('AutomationCheckboxes - playbook lock', () => {
  it('locks only the five playbook-owned fields', () => {
    renderCheckboxes({
      autonomous: true, createPR: true, awaitCI: true, mergePR: true, baseBranch: 'playbook/roll',
      playbookLock: { id: 'roll', title: 'Roll' },
    });
    expect(screen.getByRole('checkbox', { name: 'Autonomous mode' })).toBeDisabled();
    expect(screen.getByRole('checkbox', { name: 'Create PR' })).toBeDisabled();
    expect(screen.getByRole('checkbox', { name: 'Wait for CI' })).toBeDisabled();
    expect(screen.getByRole('checkbox', { name: 'Merge PR' })).toBeDisabled();
    expect(screen.getByRole('checkbox', { name: /copilot/i })).not.toBeDisabled();
    expect(screen.queryByRole('combobox', { name: 'Base branch' })).not.toBeInTheDocument();
    expect(screen.getByText('playbook/roll')).toBeInTheDocument();
    expect(screen.getByText(/set by playbook Roll/i)).toBeInTheDocument();
    expect(screen.getByRole('link', { name: /set by playbook Roll/i })).toHaveAttribute('href', '/playbooks/roll');
  });

  it('does not dim the stack for a playbook lock alone', () => {
    const { container } = renderCheckboxes({ disabled: false, playbookLock: { id: 'roll', title: 'Roll' } });
    const stack = container.querySelector('.bf-auto-stack');
    expect(stack).not.toBeNull();
    expect(stack).not.toHaveClass('opacity-60');
  });
});
