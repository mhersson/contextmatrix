import { Fragment, useRef } from 'react';
import type { CSSProperties, ReactNode } from 'react';
import { flushSync } from 'react-dom';
import { channelDefaultModel, effortDefaultLabel, isSingleModelRow, ROLE_TITLES, roleScopeButtonId, roleTitleId } from '../../lib/modelRows';
import { EFFORTS } from '../../types';
import type { ChannelModel, Effort, LLMChannel, ModelRole, ModelRowsDefaults } from '../../types';
import { ModelRowList } from './ModelRowList';

interface RoleCopy {
  tone: string;
  order: Record<LLMChannel, string>;
  uses: string;
}

const ROLE_COPY: Record<ModelRole, RoleCopy> = {
  orchestrator: {
    tone: 'var(--green)',
    order: {
      endpoint: 'The first model runs; later models are used only when a model is reported incapable.',
      claude_code: 'One model runs. Claude Code reports no incapable models, so a second model would never run.',
    },
    uses: 'planning, plan gate, review gate and synthesis, mob moderator, documentation, PR body, Copilot triage, Sentinel runs',
  },
  coder: {
    tone: 'var(--blue)',
    order: {
      endpoint: 'Every subtask starts on the first model and moves to the next when it fails. Review fixes do the same.',
      claude_code: 'Every subtask starts on the first model and moves to the next when it fails. Review fixes do the same.',
    },
    uses: 'subtasks, verify fixes, review fixes, CI and Copilot gate fixes, cleanup fixes',
  },
  reviewer: {
    tone: 'var(--purple)',
    order: {
      endpoint: 'The list fills review and mob seats in order, and repeats when it is shorter than the seats.',
      claude_code: 'The list fills review and mob seats in order, and repeats when it is shorter than the seats.',
    },
    uses: 'review panel, final review, mob seats, verify-command proposer',
  },
};

const DEFAULT_KEY: Record<LLMChannel, string> = {
  endpoint: 'backends.agent.default_model',
  claude_code: 'claude_code.default_model',
};

const toEffort = (value: string): Effort | '' => EFFORTS.find((e) => e === value) ?? '';

interface EffortSelectProps {
  id: string;
  title: string;
  effort: Effort | '';
  defaults: ModelRowsDefaults;
  onChange: (effort: Effort | '') => void;
}

/** A Claude Code row's effort; unset leaves it to claude_code.effort. */
function EffortSelect({ id, title, effort, defaults, onChange }: EffortSelectProps) {
  return (
    <label className="ms-effort" htmlFor={id}>
      Effort
      <span className={`ms-select${effort === '' ? ' ms-select--unset' : ''}`}>
        <select
          id={id}
          aria-label={`${title} effort`}
          title="Unset uses the channel-wide effort, claude_code.effort"
          value={effort}
          onChange={(e) => onChange(toEffort(e.target.value))}
        >
          <option value="">{effortDefaultLabel(defaults)}</option>
          {EFFORTS.map((e) => (
            <option key={e} value={e}>
              {e}
            </option>
          ))}
        </select>
      </span>
    </label>
  );
}

/**
 * Where a panel renders: a global row on the admin page, or on a project's
 * Models tab the project's own row or the global row the role inherits.
 */
export type RoleScope =
  | { kind: 'global' }
  /** The project's row; globalModels is the global row it replaces, [] when there is none. */
  | { kind: 'project'; globalModels: string[]; onUseGlobal: () => void }
  /** The global row (or none), read-only; models and effort are the global row's. */
  | { kind: 'inherited'; onOverride: () => void };

const GLOBAL: RoleScope = { kind: 'global' };

interface ModelRolePanelProps {
  channel: LLMChannel;
  role: ModelRole;
  models: string[];
  /** The row's own effort, "" when unset; read on Claude Code only. */
  effort: Effort | '';
  defaults: ModelRowsDefaults;
  /** The endpoint's model list by ID; null while it loads or when it is unavailable. */
  endpointModels: ReadonlyMap<string, ChannelModel> | null;
  /** Blacklist reasons by model ID. */
  blacklist: ReadonlyMap<string, string>;
  /** Takes the row's models in their new order, or without a removed one. */
  onModelsChange: (models: string[]) => void;
  onEffortChange: (effort: Effort | '') => void;
  /** The page's live region. */
  announce: (text: string) => void;
  /** The panel's last line: its Add control, or the one-model slot's Choose or Change control. */
  addControl?: ReactNode;
  /** An inherited row is shown, not edited: no grips, no remove buttons, no effort select and no Add control. */
  scope?: RoleScope;
  /** For read-only viewers: the grips cannot lift an entry and the scope button is disabled. */
  disabled?: boolean;
  /** The role title's heading level, under the page's own headings; the look stays the same. */
  headingLevel?: 2 | 3 | 4;
}

/** What a project row replaces: the global row, else the channel default, else the agent's own default model. */
function ReplacesHint({ globalModels, defaultModel, defaultCode }: { globalModels: string[]; defaultModel: string; defaultCode: ReactNode }) {
  if (globalModels.length > 0) {
    return (
      <p className="ms-hint">
        Replaces the global row:{' '}
        {globalModels.map((id, i) => (
          <Fragment key={id}>
            {i > 0 && ', '}
            <code>{id}</code>
          </Fragment>
        ))}
        .
      </p>
    );
  }
  if (defaultModel) return <p className="ms-hint">Replaces the channel default, {defaultCode}; there is no global row.</p>;
  return <p className="ms-hint">Replaces the agent&apos;s own default model; there is no global row and no channel default.</p>;
}

/** After a remove: the remove button now at that position, else the last one, else the Add button, else the title. */
function focusAfterRemove(section: HTMLElement, index: number) {
  const removes = section.querySelectorAll<HTMLButtonElement>('.ms-icon-btn--remove');
  const target =
    removes[Math.min(index, removes.length - 1)] ??
    section.querySelector<HTMLButtonElement>('.ms-add button:not(:disabled)') ??
    section.querySelector<HTMLElement>('.apd-panel-title');
  target?.focus();
}

/** One role's row on one channel: what it drives, its models in order, or what runs without them. */
export function ModelRolePanel({
  channel,
  role,
  models,
  effort,
  defaults,
  endpointModels,
  blacklist,
  onModelsChange,
  onEffortChange,
  announce,
  addControl,
  scope = GLOBAL,
  disabled = false,
  headingLevel = 2,
}: ModelRolePanelProps) {
  const Title = `h${headingLevel}` as const;
  const editable = scope.kind !== 'inherited';
  const sectionRef = useRef<HTMLElement>(null);
  const copy = ROLE_COPY[role];
  const title = ROLE_TITLES[role];
  const single = isSingleModelRow(channel, role);
  const titleId = roleTitleId(channel, role);
  const n = models.length;
  const defaultModel = channelDefaultModel(defaults, channel);
  const noun = single ? 'No model' : 'No models';
  const defaultCode = <code title={`Set by ${DEFAULT_KEY[channel]}`}>{defaultModel}</code>;

  const remove = (index: number) => {
    const id = models[index];
    // Renders the row without the entry first, so the focus target is in the DOM.
    flushSync(() => onModelsChange(models.filter((_, i) => i !== index)));
    if (sectionRef.current) focusAfterRemove(sectionRef.current, index);
    announce(`Removed ${id} from ${title}.`);
  };

  let body;
  if (n === 0) {
    let empty: ReactNode;
    if (scope.kind === 'project') {
      // Saving an empty project row removes it, so the role falls back as one without a project row does.
      const back = scope.globalModels.length > 0 ? 'the global row' : defaultModel ? 'the channel default' : "the agent's own default model";
      empty = `A project row needs ${single ? 'a model' : 'at least one model'}. Saved empty, this role goes back to ${back}.`;
    } else if (scope.kind === 'inherited') {
      empty = defaultModel ? (
        <>No global row either, so the channel default runs: {defaultCode}.</>
      ) : (
        "No global row and no channel default, so the agent's own default model runs."
      );
    } else {
      empty = defaultModel ? (
        <>
          {noun}. The channel default runs instead: {defaultCode}.
        </>
      ) : (
        `${noun}, and no channel default is set, so the agent's own default model runs.`
      );
    }
    body = <div className="ms-empty">{empty}</div>;
  } else {
    body = (
      <>
        {channel === 'endpoint' && (
          <div className="ms-list-head" aria-hidden="true">
            <span />
            <span />
            <span>Model</span>
            <span>Context</span>
            <span>Price per 1M, in / out</span>
            <span />
          </div>
        )}
        {/* Leaving edit mode unmounts the list, so a keyboard move still lifted there cannot write the project row back. */}
        <ModelRowList
          key={editable ? 'edit' : 'view'}
          channel={channel}
          title={title}
          models={models}
          single={single}
          editable={editable}
          disabled={disabled}
          endpointModels={endpointModels}
          blacklist={blacklist}
          onReorder={onModelsChange}
          onRemove={remove}
        />
      </>
    );
  }

  return (
    <section
      ref={sectionRef}
      className={`apd-panel ms-role${channel === 'claude_code' ? ' ms-role--cc' : ''}${editable ? '' : ' ms-role--readonly ms-role--inherited'}`}
      style={{ '--apd-acc': copy.tone } as CSSProperties}
      aria-labelledby={titleId}
      data-channel={channel}
      data-role={role}
      data-scope={scope.kind === 'global' ? undefined : scope.kind}
    >
      <div className="ms-role-head">
        <div className="ms-role-titles">
          <div className="ms-role-title-row">
            <Title className="apd-panel-title" id={titleId} tabIndex={-1}>
              {title}
            </Title>
            {scope.kind === 'inherited' && <span className="chip-pill ms-scope-chip ms-scope-chip--inherited">inherited from global</span>}
            {scope.kind === 'project' && <span className="chip-pill ms-scope-chip ms-scope-chip--project">project row</span>}
          </div>
          <p className="ms-role-order">{copy.order[channel]}</p>
        </div>
        <div className="ms-role-tools">
          {/* An empty role has no row to keep an effort on. */}
          {editable && channel === 'claude_code' && n > 0 && (
            <EffortSelect id={`ms-effort-${channel}-${role}`} title={title} effort={effort} defaults={defaults} onChange={onEffortChange} />
          )}
          {scope.kind === 'inherited' && (
            <button
              type="button"
              id={roleScopeButtonId(channel, role)}
              className="bf-btn-ghost bf-btn-sm"
              aria-label={`Override ${title} for this project`}
              disabled={disabled}
              onClick={scope.onOverride}
            >
              Override for this project
            </button>
          )}
          {scope.kind === 'project' && (
            <button
              type="button"
              id={roleScopeButtonId(channel, role)}
              className="bf-btn-ghost bf-btn-sm"
              aria-label={scope.globalModels.length > 0 ? `Use the global ${title} row` : `Remove the project ${title} row`}
              disabled={disabled}
              onClick={scope.onUseGlobal}
            >
              {scope.globalModels.length > 0 ? 'Use the global row' : 'Remove project row'}
            </button>
          )}
        </div>
      </div>
      <p className="ms-role-uses">
        <b>Used for</b>
        {copy.uses}
      </p>
      {scope.kind === 'inherited' && channel === 'claude_code' && n > 0 && (
        <p className="ms-effort-line">Effort: {effort || effortDefaultLabel(defaults)}</p>
      )}
      {body}
      {role === 'reviewer' && n > 0 && (
        <p className="ms-hint">Seats prefer a model that did not write the code under review. When the list has no such model, it is used anyway.</p>
      )}
      {role === 'coder' && n === 1 && <p className="ms-hint">With one model, a retry runs the same model.</p>}
      {scope.kind === 'project' && <ReplacesHint globalModels={scope.globalModels} defaultModel={defaultModel} defaultCode={defaultCode} />}
      {addControl}
    </section>
  );
}
