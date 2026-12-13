import { MODEL_ROLES } from '../types';
import type { ChannelRows, LLMChannel, ModelRole, ModelRowsDefaults } from '../types';

export const ROLE_TITLES: Record<ModelRole, string> = {
  orchestrator: 'Orchestrator',
  coder: 'Coder',
  reviewer: 'Reviewer',
};

/** The most models a role row holds. */
export const MAX_ROW_MODELS = 20;

/** The channel's default model from the config; "" when unset. */
export function channelDefaultModel(defaults: ModelRowsDefaults, channel: LLMChannel): string {
  return channel === 'endpoint' ? defaults.endpoint.model : defaults.claude_code.model;
}

/** The label of a Claude Code row's unset effort, which names what runs instead. */
export function effortDefaultLabel(defaults: ModelRowsDefaults): string {
  return defaults.claude_code.effort ? `Channel default (${defaults.claude_code.effort})` : "Channel default (Claude Code's own)";
}

/** The id of a role panel's title, which also takes focus when nothing in the panel can. */
export function roleTitleId(channel: LLMChannel, role: ModelRole): string {
  return `ms-role-${channel}-${role}`;
}

/** The Claude Code orchestrator row holds exactly one model. */
export function isSingleModelRow(channel: LLMChannel, role: ModelRole): boolean {
  return channel === 'claude_code' && role === 'orchestrator';
}

/** The body a save sends: every role with at least one model, `effort` only where set on Claude Code. */
export function rowsToSave(channel: LLMChannel, rows: ChannelRows): ChannelRows {
  const out: ChannelRows = {};
  for (const role of MODEL_ROLES) {
    const row = rows[role];
    if (!row || row.models.length === 0) continue;
    out[role] = channel === 'claude_code' && row.effort ? { models: [...row.models], effort: row.effort } : { models: [...row.models] };
  }
  return out;
}

/** Whether two sets of rows save the same; an empty row equals no row. */
export function sameRows(channel: LLMChannel, a: ChannelRows, b: ChannelRows): boolean {
  return JSON.stringify(rowsToSave(channel, a)) === JSON.stringify(rowsToSave(channel, b));
}

/** Whether the channel has no row with a model. */
export function hasNoRows(rows: ChannelRows): boolean {
  return MODEL_ROLES.every((role) => (rows[role]?.models.length ?? 0) === 0);
}
