import { useRef } from 'react';
import type { CSSProperties, ReactNode } from 'react';
import { flushSync } from 'react-dom';
import { channelDefaultModel, effortDefaultLabel, isSingleModelRow, ROLE_TITLES, roleTitleId } from '../../lib/modelRows';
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
  /** False for a row shown but not edited here: no grips, no remove buttons and no effort select. */
  editable?: boolean;
  /** For read-only viewers: the grips cannot lift an entry. */
  disabled?: boolean;
  /** Replaces the text a row without models shows. */
  emptyText?: ReactNode;
  /** The role title's heading level, under the page's own headings; the look stays the same. */
  headingLevel?: 2 | 3 | 4;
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
  editable = true,
  disabled = false,
  emptyText,
  headingLevel = 2,
}: ModelRolePanelProps) {
  const Title = `h${headingLevel}` as const;
  const sectionRef = useRef<HTMLElement>(null);
  const copy = ROLE_COPY[role];
  const title = ROLE_TITLES[role];
  const single = isSingleModelRow(channel, role);
  const titleId = roleTitleId(channel, role);
  const n = models.length;
  const defaultModel = channelDefaultModel(defaults, channel);
  const noun = single ? 'No model' : 'No models';

  const remove = (index: number) => {
    const id = models[index];
    // Renders the row without the entry first, so the focus target is in the DOM.
    flushSync(() => onModelsChange(models.filter((_, i) => i !== index)));
    if (sectionRef.current) focusAfterRemove(sectionRef.current, index);
    announce(`Removed ${id} from ${title}.`);
  };

  let body;
  if (n === 0) {
    const fallback = defaultModel ? (
      <>
        {noun}. The channel default runs instead: <code title={`Set by ${DEFAULT_KEY[channel]}`}>{defaultModel}</code>.
      </>
    ) : (
      `${noun}, and no channel default is set, so the agent's own default model runs.`
    );
    body = <div className="ms-empty">{emptyText ?? fallback}</div>;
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
        <ModelRowList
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
      className={`apd-panel ms-role${channel === 'claude_code' ? ' ms-role--cc' : ''}${editable ? '' : ' ms-role--readonly'}`}
      style={{ '--apd-acc': copy.tone } as CSSProperties}
      aria-labelledby={titleId}
      data-channel={channel}
      data-role={role}
    >
      <div className="ms-role-head">
        <div className="ms-role-titles">
          <div className="ms-role-title-row">
            <Title className="apd-panel-title" id={titleId} tabIndex={-1}>
              {title}
            </Title>
          </div>
          <p className="ms-role-order">{copy.order[channel]}</p>
        </div>
        <div className="ms-role-tools">
          {/* An empty role has no row to keep an effort on. */}
          {editable && channel === 'claude_code' && n > 0 && (
            <EffortSelect id={`ms-effort-${channel}-${role}`} title={title} effort={effort} defaults={defaults} onChange={onEffortChange} />
          )}
        </div>
      </div>
      <p className="ms-role-uses">
        <b>Used for</b>
        {copy.uses}
      </p>
      {body}
      {role === 'reviewer' && n > 0 && (
        <p className="ms-hint">Seats prefer a model that did not write the code under review. When the list has no such model, it is used anyway.</p>
      )}
      {role === 'coder' && n === 1 && <p className="ms-hint">With one model, a retry runs the same model.</p>}
      {addControl}
    </section>
  );
}
