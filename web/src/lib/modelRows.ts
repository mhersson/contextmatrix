import { MODEL_ROLES } from '../types';
import type { ChannelRows, LLMChannel, LLMChannelView, ModelRole, ModelRowsDefaults } from '../types';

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

/** The id of a project role panel's scope button: "Override for this project", or once overridden "Use the global row" ("Remove project row" with no global row). */
export function roleScopeButtonId(channel: LLMChannel, role: ModelRole): string {
  return `ms-scope-${channel}-${role}`;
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

/**
 * Whether two sets of a project's rows are the same: the same roles have a
 * project row and they save the same. A role with a project row but no model
 * differs from no row, though it saves as none.
 */
export function sameProjectRows(channel: LLMChannel, a: ChannelRows, b: ChannelRows): boolean {
  return MODEL_ROLES.every((role) => (a[role] === undefined) === (b[role] === undefined)) && sameRows(channel, a, b);
}

/**
 * The channel card runs use, from the channels a page lists. A lone channel is
 * active whatever the mode, which can name a channel only chats and blueprints
 * use. With more, it is the LLM channel's mode, unknown until the view answers.
 */
export function activeChannel(channels: readonly LLMChannel[], view: LLMChannelView | null): LLMChannel | null {
  return channels.length === 1 ? channels[0] : (view?.mode ?? null);
}

/** The channel a page shows: the one picked, else the active one, else the first listed. */
export function shownChannel(channels: readonly LLMChannel[], picked: LLMChannel | null, active: LLMChannel | null): LLMChannel | null {
  if (picked !== null && channels.includes(picked)) return picked;
  if (active !== null && channels.includes(active)) return active;
  return channels[0] ?? null;
}

/** Whether the channel has no row with a model. */
export function hasNoRows(rows: ChannelRows): boolean {
  return MODEL_ROLES.every((role) => (rows[role]?.models.length ?? 0) === 0);
}
