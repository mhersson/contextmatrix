import type { CSSProperties, ReactNode } from 'react';
import { isClaudeCodeAlias } from '../../lib/claudeCodeModel';
import { formatContextWindow, formatModelPrice } from '../../lib/modelPrice';
import { channelDefaultModel, isSingleModelRow, ROLE_TITLES } from '../../lib/modelRows';
import type { ChannelModel, LLMChannel, ModelRole, ModelRowsDefaults } from '../../types';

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

interface ModelRolePanelProps {
  channel: LLMChannel;
  role: ModelRole;
  models: string[];
  defaults: ModelRowsDefaults;
  /** The endpoint's model list by ID; null while it loads or when it is unavailable. */
  endpointModels: ReadonlyMap<string, ChannelModel> | null;
  /** The panel's last line: its Add control, when the row has one. */
  addControl?: ReactNode;
}

/** One role's row on one channel: what it drives, its models in order, or what runs without them. */
export function ModelRolePanel({ channel, role, models, defaults, endpointModels, addControl }: ModelRolePanelProps) {
  const copy = ROLE_COPY[role];
  const title = ROLE_TITLES[role];
  const single = isSingleModelRow(channel, role);
  const titleId = `ms-role-${channel}-${role}`;
  const n = models.length;
  const defaultModel = channelDefaultModel(defaults, channel);
  const noun = single ? 'No model' : 'No models';

  let body;
  if (n === 0) {
    body = (
      <div className="ms-empty">
        {defaultModel ? (
          <>
            {noun}. The channel default runs instead: <code title={`Set by ${DEFAULT_KEY[channel]}`}>{defaultModel}</code>.
          </>
        ) : (
          `${noun}, and no channel default is set, so the agent's own default model runs.`
        )}
      </div>
    );
  } else {
    const ListTag = single ? 'ul' : 'ol';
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
        <ListTag className="ms-list" aria-label={single ? `${title} model` : `${title} models, in order`}>
          {models.map((id, i) => (
            <ModelRowItem key={id} channel={channel} id={id} position={single ? null : i + 1} endpointModels={endpointModels} />
          ))}
        </ListTag>
      </>
    );
  }

  return (
    <section
      className={`apd-panel ms-role${channel === 'claude_code' ? ' ms-role--cc' : ''}`}
      style={{ '--apd-acc': copy.tone } as CSSProperties}
      aria-labelledby={titleId}
      data-channel={channel}
      data-role={role}
    >
      <div className="ms-role-head">
        <div className="ms-role-titles">
          <div className="ms-role-title-row">
            <h2 className="apd-panel-title" id={titleId}>
              {title}
            </h2>
          </div>
          <p className="ms-role-order">{copy.order[channel]}</p>
        </div>
        <div className="ms-role-tools" />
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
      {addControl ?? <div className="h-2.5" aria-hidden="true" />}
    </section>
  );
}

interface ModelRowItemProps {
  channel: LLMChannel;
  id: string;
  /** 1-based; null in the one-model slot. */
  position: number | null;
  endpointModels: ReadonlyMap<string, ChannelModel> | null;
}

function ModelRowItem({ channel, id, position, endpointModels }: ModelRowItemProps) {
  const listed = channel === 'endpoint' ? endpointModels?.get(id) : undefined;
  const price = listed ? formatModelPrice(listed) : null;
  return (
    <li className="ms-row">
      <span />
      <span className="ms-pos">{position ?? ''}</span>
      <span className="ms-model">
        <span className="ms-id">{id}</span>
        {channel === 'claude_code' && <span className="chip-pill ms-kind">{isClaudeCodeAlias(id) ? 'alias' : 'exact version'}</span>}
      </span>
      {channel === 'endpoint' ? (
        <>
          <span className="ms-ctx">{listed ? formatContextWindow(listed.max_tokens) : '-'}</span>
          <span className="ms-price">{listed ? (price ?? <span className="ms-noprice">no price</span>) : '-'}</span>
        </>
      ) : (
        <span />
      )}
      <span className="ms-row-actions" />
    </li>
  );
}
