import { useCallback, useState } from 'react';
import { errorWithDetails } from '../../lib/errors';
import type { ChannelRows, Effort, LLMChannel, ModelRole, ModelRow, ModelRowScope } from '../../types';

type PerChannel<T> = Partial<Record<LLMChannel, T>>;

/** Rows for some of the channels, keyed by channel. */
export type RowsByChannel = PerChannel<ChannelRows>;

/** A scope's equality: whether two sets of a channel's rows are the same. */
export type SameRows = (channel: LLMChannel, a: ChannelRows, b: ChannelRows) => boolean;

export interface ChannelDraftsSource {
  /** The saved rows; null while they load, and edits wait for them. */
  saved: ModelRowScope | null;
  same: SameRows;
  /** Sends the rows on screen for each channel a save carries, and shows the answer as the saved rows. */
  put: (rows: RowsByChannel) => Promise<void>;
}

/** A save that did not land, with what it threw. */
export interface FailedSave {
  error: unknown;
}

export interface ChannelDrafts {
  /** The rows on screen for a channel: its draft, else the saved rows. */
  rowsFor: (channel: LLMChannel) => ChannelRows;
  /** The channel's draft differs from its saved rows. */
  isDirty: (channel: LLMChannel) => boolean;
  /** Replaces a role's models, in order; emptying the row drops its effort. */
  setModels: (channel: LLMChannel, role: ModelRole, models: string[]) => void;
  /** Sets a role's effort; "" leaves the row without one. */
  setEffort: (channel: LLMChannel, role: ModelRole, effort: Effort | '') => void;
  /** Gives a role this row, models and effort. */
  setRow: (channel: LLMChannel, role: ModelRole, row: ModelRow) => void;
  /** Takes a role out of the channel's rows. */
  dropRole: (channel: LLMChannel, role: ModelRole) => void;
  /** Drops the channel's draft and error; refused while a save carrying that channel is in flight. */
  discard: (channel: LLMChannel) => void;
  /** Drops every draft and error; a save in flight then changes nothing when it answers. */
  reset: () => void;
  /**
   * Saves the rows on screen for these channels when one of them is dirty, and
   * resolves to null once the answer is shown or when nothing needed saving.
   * An edit made meanwhile stays as a draft unless it ends at the rows sent.
   */
  save: (channels: readonly LLMChannel[]) => Promise<FailedSave | null>;
  /** The channels whose save is in flight; empty when none is. */
  saving: readonly LLMChannel[];
  /** Each channel's last failed save, kept while the channel has a draft and until it is saved again. */
  saveErrors: PerChannel<string>;
}

interface DraftState {
  /** Bumped by reset, so a save that started before it leaves the state alone. */
  epoch: number;
  drafts: RowsByChannel;
  saving: readonly LLMChannel[];
  errors: PerChannel<string>;
}

const INITIAL: DraftState = { epoch: 0, drafts: {}, saving: [], errors: {} };

function channelsOf<T>(byChannel: PerChannel<T>): LLMChannel[] {
  return Object.keys(byChannel) as LLMChannel[];
}

function without<T>(byChannel: PerChannel<T>, channel: LLMChannel): PerChannel<T> {
  const next = { ...byChannel };
  delete next[channel];
  return next;
}

/**
 * A draft equal to the saved rows would hide rows a later answer brings, so it
 * goes, but not during a save that carries its channel: until the answer, the
 * draft is the rows on screen, whatever happens to the saved rows meanwhile. A
 * draft gone takes its save error with it.
 */
function tidy(state: DraftState, saved: ModelRowScope | null, same: SameRows): DraftState {
  const settled = channelsOf(state.drafts).filter(
    (channel) => !state.saving.includes(channel) && saved !== null && same(channel, state.drafts[channel] ?? {}, saved[channel] ?? {}),
  );
  const drafts = settled.reduce(without, state.drafts);
  const orphaned = channelsOf(state.errors).filter((channel) => drafts[channel] === undefined);
  if (settled.length === 0 && orphaned.length === 0) return state;
  return { ...state, drafts, errors: orphaned.reduce(without, state.errors) };
}

/**
 * Per-channel drafts of one scope's model rows (the global rows, or a
 * project's). Each draft is an override over the saved rows, so a refetch never
 * clobbers an edit and discarding drops the override; drafts of channels a
 * save does not carry survive it, and a discard touches its channel only.
 */
export function useChannelDrafts({ saved, same, put }: ChannelDraftsSource): ChannelDrafts {
  const [state, setState] = useState<DraftState>(INITIAL);
  const { epoch, drafts, saving, errors } = state;

  if (tidy(state, saved, same) !== state) setState((s) => tidy(s, saved, same));

  const rowsFor = useCallback((channel: LLMChannel) => drafts[channel] ?? saved?.[channel] ?? {}, [drafts, saved]);

  const isDirty = useCallback(
    (channel: LLMChannel) => {
      const draft = drafts[channel];
      return draft !== undefined && saved !== null && !same(channel, draft, saved[channel] ?? {});
    },
    [drafts, saved, same],
  );

  const editRows = useCallback(
    (channel: LLMChannel, change: (rows: ChannelRows) => ChannelRows) => {
      if (!saved) return;
      setState((s) => ({ ...s, drafts: { ...s.drafts, [channel]: change(s.drafts[channel] ?? saved[channel] ?? {}) } }));
    },
    [saved],
  );

  const edit = useCallback(
    (channel: LLMChannel, role: ModelRole, change: (row: ModelRow) => ModelRow) =>
      editRows(channel, (rows) => ({ ...rows, [role]: change(rows[role] ?? { models: [] }) })),
    [editRows],
  );

  const setModels = useCallback(
    // An empty role has no row to keep an effort on, so a row added again starts unset.
    (channel: LLMChannel, role: ModelRole, models: string[]) => edit(channel, role, (row) => (models.length === 0 ? { models: [] } : { ...row, models: [...models] })),
    [edit],
  );

  const setEffort = useCallback(
    (channel: LLMChannel, role: ModelRole, effort: Effort | '') =>
      edit(channel, role, (row) => (effort ? { models: row.models, effort } : { models: row.models })),
    [edit],
  );

  const setRow = useCallback(
    (channel: LLMChannel, role: ModelRole, row: ModelRow) =>
      edit(channel, role, () => (row.effort ? { models: [...row.models], effort: row.effort } : { models: [...row.models] })),
    [edit],
  );

  const dropRole = useCallback(
    (channel: LLMChannel, role: ModelRole) =>
      editRows(channel, (rows) => {
        const next = { ...rows };
        delete next[role];
        return next;
      }),
    [editRows],
  );

  // The PUT has gone; its answer would show the discarded rows as saved.
  const discard = useCallback(
    (channel: LLMChannel) =>
      setState((s) => (s.saving.includes(channel) ? s : { ...s, drafts: without(s.drafts, channel), errors: without(s.errors, channel) })),
    [],
  );

  const reset = useCallback(() => setState((s) => ({ ...INITIAL, epoch: s.epoch + 1 })), []);

  const save = useCallback(
    async (channels: readonly LLMChannel[]): Promise<FailedSave | null> => {
      if (saving.length > 0 || !channels.some(isDirty)) return null;
      const sent: RowsByChannel = {};
      for (const channel of channels) sent[channel] = rowsFor(channel);
      const current = (s: DraftState) => s.epoch === epoch;
      setState((s) => ({ ...s, saving: [...channels], errors: channels.reduce(without, s.errors) }));
      try {
        await put(sent);
        // A draft goes when it is still what was sent (not the answer, which normalises IDs); one equal to the
        // answer goes on the next render, as any draft equal to the saved rows does.
        setState((s) => {
          if (!current(s)) return s;
          const sentAsShown = channels.filter((channel) => {
            const onScreen = s.drafts[channel];
            return onScreen !== undefined && same(channel, onScreen, sent[channel] ?? {});
          });
          return { ...s, drafts: sentAsShown.reduce(without, s.drafts), saving: [] };
        });
        return null;
      } catch (error) {
        const message = errorWithDetails(error, 'Failed to save the model rows.');
        setState((s) => (current(s) ? { ...s, saving: [], errors: channels.reduce((e, c) => ({ ...e, [c]: message }), s.errors) } : s));
        return { error };
      }
    },
    [epoch, saving, isDirty, rowsFor, put, same],
  );

  return { rowsFor, isDirty, setModels, setEffort, setRow, dropRole, discard, reset, save, saving, saveErrors: errors };
}
