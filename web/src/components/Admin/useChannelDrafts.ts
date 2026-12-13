import { useCallback, useState } from 'react';
import { api } from '../../api/client';
import { errorWithDetails } from '../../lib/errors';
import { rowsToSave, sameRows } from '../../lib/modelRows';
import type { ChannelRows, Effort, LLMChannel, ModelRole, ModelRow, ModelRowsResponse } from '../../types';

type PerChannel<T> = Partial<Record<LLMChannel, T>>;

function without<T>(byChannel: PerChannel<T>, channel: LLMChannel): PerChannel<T> {
  const next = { ...byChannel };
  delete next[channel];
  return next;
}

export interface ChannelDrafts {
  /** The rows on screen for a channel: its draft, else the saved rows. */
  rowsFor: (channel: LLMChannel) => ChannelRows;
  /** The channel's draft saves differently from its saved rows. */
  isDirty: (channel: LLMChannel) => boolean;
  /** Replaces a role's models, in order; emptying the row drops its effort. */
  setModels: (channel: LLMChannel, role: ModelRole, models: string[]) => void;
  /** Sets a role's effort; "" leaves the row without one. */
  setEffort: (channel: LLMChannel, role: ModelRole, effort: Effort | '') => void;
  /** Drops the channel's draft and error; refused while that channel's PUT is in flight. */
  discard: (channel: LLMChannel) => void;
  /** PUTs the channel's draft and takes the answer as the saved rows; an edit made meanwhile stays as a draft. */
  save: (channel: LLMChannel) => Promise<void>;
  /** The channel whose PUT is in flight. */
  saving: LLMChannel | null;
  /** Each channel's last failed save, kept while the channel has a draft and until it is saved again. */
  saveErrors: PerChannel<string>;
}

/**
 * Per-channel drafts of the global model rows. Each draft is an override over
 * the saved rows, so a refetch never clobbers an edit and discarding drops the
 * override; drafts of other channels survive a save or a discard.
 */
export function useChannelDrafts(saved: ModelRowsResponse | null, onSaved: (response: ModelRowsResponse) => void): ChannelDrafts {
  const [drafts, setDrafts] = useState<PerChannel<ChannelRows>>({});
  const [saving, setSaving] = useState<LLMChannel | null>(null);
  const [saveErrors, setSaveErrors] = useState<PerChannel<string>>({});

  // A draft gone back to the saved rows takes its save error with it.
  const orphaned = (Object.keys(saveErrors) as LLMChannel[]).filter((channel) => drafts[channel] === undefined);
  if (orphaned.length > 0) setSaveErrors((e) => orphaned.reduce(without, e));

  const savedRows = useCallback((channel: LLMChannel): ChannelRows => saved?.rows[channel] ?? {}, [saved]);

  const rowsFor = useCallback((channel: LLMChannel) => drafts[channel] ?? savedRows(channel), [drafts, savedRows]);

  const isDirty = useCallback(
    (channel: LLMChannel) => {
      const draft = drafts[channel];
      return draft !== undefined && saved !== null && !sameRows(channel, draft, savedRows(channel));
    },
    [drafts, saved, savedRows],
  );

  const edit = useCallback(
    (channel: LLMChannel, role: ModelRole, change: (row: ModelRow) => ModelRow) => {
      if (!saved) return;
      setDrafts((d) => {
        const savedChannel = saved.rows[channel] ?? {};
        const base = d[channel] ?? savedChannel;
        const next = { ...base, [role]: change(base[role] ?? { models: [] }) };
        // A draft equal to the saved rows would hide rows a later answer brings.
        return sameRows(channel, next, savedChannel) ? without(d, channel) : { ...d, [channel]: next };
      });
    },
    [saved],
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

  const discard = useCallback(
    (channel: LLMChannel) => {
      // The PUT has gone; its answer would show the discarded rows as saved.
      if (saving === channel) return;
      setDrafts((d) => without(d, channel));
      setSaveErrors((e) => without(e, channel));
    },
    [saving],
  );

  const save = useCallback(
    async (channel: LLMChannel) => {
      const draft = drafts[channel];
      if (!draft || !isDirty(channel) || saving !== null) return;
      // An edit during the PUT that lands on these rows drops the draft; the rows on screen are then these.
      const before = savedRows(channel);
      setSaving(channel);
      setSaveErrors((e) => without(e, channel));
      try {
        const response = await api.putModelRows(channel, rowsToSave(channel, draft));
        onSaved(response);
        // The draft goes only when the rows on screen are still what was sent (not the answer, which normalises IDs);
        // otherwise they stay as a draft over the new rows.
        setDrafts((d) => {
          const onScreen = d[channel] ?? before;
          return sameRows(channel, onScreen, draft) ? without(d, channel) : { ...d, [channel]: onScreen };
        });
      } catch (err) {
        const message = errorWithDetails(err, 'Failed to save the model rows.');
        setSaveErrors((e) => ({ ...e, [channel]: message }));
      } finally {
        setSaving(null);
      }
    },
    [drafts, isDirty, saving, savedRows, onSaved],
  );

  return { rowsFor, isDirty, setModels, setEffort, discard, save, saving, saveErrors };
}
