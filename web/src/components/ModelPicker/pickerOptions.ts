import { CLAUDE_CODE_ALIASES, normalizeClaudeCodeModel } from '../../lib/claudeCodeModel';
import type { ChannelModel, LLMChannel } from '../../types';

/** What a pick does: add to a role row, replace a one-model slot's model, or blacklist the model. */
export type ModelPickerMode = 'add' | 'replace' | 'blacklist';

export interface PickerOption {
  id: string;
  /** An endpoint model, a Claude Code alias, or the exact Claude Code version typed. */
  kind: 'model' | 'alias' | 'exact';
  /** kind model. */
  model?: ChannelModel;
  /** kind exact: what was typed, which differs from id when dots became hyphens. */
  typed?: string;
  /** In the row (add), the current model (replace), or already blacklisted (blacklist). */
  taken: boolean;
  /** The blacklist reason when that is why the model cannot be picked. */
  blocked: string | null;
  disabled: boolean;
}

export interface PickerSource {
  channel: LLMChannel;
  mode: ModelPickerMode;
  taken: ReadonlySet<string>;
  models: readonly ChannelModel[];
  blacklist: ReadonlyMap<string, string>;
}

/** The options for the typed text: endpoint models in list (ID) order, or the exact version above the matching aliases. */
export function pickerOptions({ channel, mode, taken, models, blacklist }: PickerSource, query: string): PickerOption[] {
  const q = query.trim().toLowerCase();
  if (channel === 'endpoint') {
    return models
      .filter((m) => !q || m.id.toLowerCase().includes(q))
      .map((m) => {
        const blocked = mode === 'blacklist' ? null : (blacklist.get(m.id) ?? null);
        const isTaken = taken.has(m.id);
        return { id: m.id, kind: 'model', model: m, taken: isTaken, blocked, disabled: isTaken || blocked !== null };
      });
  }
  const opts: PickerOption[] = CLAUDE_CODE_ALIASES.filter((a) => !q || a.includes(q)).map((a) => ({
    id: a,
    kind: 'alias',
    taken: taken.has(a),
    blocked: null,
    disabled: taken.has(a),
  }));
  const typed = normalizeClaudeCodeModel(query);
  if (typed.ok && typed.kind === 'exact') {
    opts.unshift({ id: typed.id, kind: 'exact', typed: typed.typed, taken: taken.has(typed.id), blocked: null, disabled: taken.has(typed.id) });
  }
  return opts;
}

/**
 * Where the highlight goes: the option that is what was typed, even one that
 * cannot be picked, else the first that can. A Claude Code exact version is
 * the typed text in its stored form, so it counts as typed.
 */
export function initialHighlight(opts: readonly PickerOption[], query: string): number {
  const q = query.trim();
  const exact = q ? opts.findIndex((o) => o.kind === 'exact' || o.id === q) : -1;
  return exact >= 0 ? exact : opts.findIndex((o) => !o.disabled);
}

/** Why an option cannot be picked, for the live region. */
export function whyNot(o: PickerOption, mode: ModelPickerMode): string {
  if (o.blocked !== null) return `${o.taken ? 'In this row. ' : 'Cannot be added. '}Blacklist reason: ${o.blocked}.`;
  if (mode === 'blacklist') return 'Already blacklisted.';
  return mode === 'replace' ? 'Already the current model.' : 'Already in this row.';
}

/** The announcement after a pick. In add mode taken is the row, so the new model lands one past it. */
export function pickedMessage(mode: ModelPickerMode, id: string, title: string, taken: ReadonlySet<string>): string {
  if (mode === 'blacklist') return `Blacklisted ${id}.`;
  if (mode === 'replace') return `${title} now runs ${id}.`;
  return `Added ${id} to ${title} at position ${taken.size + 1}.`;
}
