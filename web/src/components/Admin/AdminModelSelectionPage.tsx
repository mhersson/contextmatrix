import { useMemo, useRef, useState } from 'react';
import { flushSync } from 'react-dom';
import type { KeyboardEvent } from 'react';
import { api } from '../../api/client';
import { useAdminResource } from '../../hooks/useAdminResource';
import { useAnnouncer } from '../../hooks/useAnnouncer';
import { useChannelModels } from '../../hooks/useChannelModels';
import { useLLMChannel } from '../../hooks/useLLMChannel';
import { useModelRows } from '../../hooks/useModelRows';
import { errorMessage } from '../../lib/errors';
import { channelLabel } from '../../lib/llmChannel';
import { channelDefaultModel, hasNoRows, isSingleModelRow, MAX_ROW_MODELS, ROLE_TITLES, roleTitleId } from '../../lib/modelRows';
import { MODEL_ROLES } from '../../types';
import type { ChannelModel, LLMChannel, LLMChannelView, ModelBlacklist, ModelRole } from '../../types';
import { ConfirmModal } from '../ConfirmModal/ConfirmModal';
import { ModelPickerControl } from '../ModelPicker';
import { ModelBlacklistTable } from './ModelBlacklistTable';
import { ModelRolePanel } from './ModelRolePanel';
import { useChannelDrafts } from './useChannelDrafts';

const EMPTY_BLACKLIST: ModelBlacklist = { models: [] };

const fetchBlacklist = () => api.adminModelBlacklist();

const BLACKLIST_PICKER = 'endpoint:blacklist';
const BLACKLIST_TITLE_ID = 'ms-blacklist-title';

const ROW_FULL_REASON = `A row holds at most ${MAX_ROW_MODELS} models.`;

type StatusState = 'unavailable' | 'unsaved' | 'empty-default' | 'empty-agent-default' | 'saved';

// Card runs use only the active channel, so the other tab's pill claims no run-time effect.
const STATUS_TEXT: Record<StatusState, { active: string; inactive: string }> = {
  unavailable: { active: 'rows unavailable', inactive: 'rows unavailable' },
  unsaved: { active: 'unsaved changes · the next run still uses the saved rows', inactive: 'unsaved changes' },
  'empty-default': { active: 'no rows · every role runs the channel default', inactive: 'no rows' },
  'empty-agent-default': { active: "no rows · every role runs the agent's default model", inactive: 'no rows' },
  saved: { active: 'saved · in effect for the next run', inactive: 'saved · used once this channel is active' },
};

const tabId = (channel: LLMChannel) => `ms-tab-${channel}`;
const panelId = (channel: LLMChannel) => `ms-panel-${channel}`;

/** The channels the LLM channel view says are configured. */
function viewChannels(view: LLMChannelView | null): LLMChannel[] {
  const out: LLMChannel[] = [];
  if (view?.endpoint) out.push('endpoint');
  if (view?.claude_code) out.push('claude_code');
  return out;
}

/** Admin-only model selection page: per LLM channel, the global model rows
 * for each role, saved one channel at a time, and the endpoint blacklist.
 * Open in none mode (see AdminGuard), admin-gated in multi mode. */
export function AdminModelSelectionPage() {
  const rows = useModelRows();
  const drafts = useChannelDrafts(rows.response, rows.replace);
  const { view } = useLLMChannel();
  const blacklist = useAdminResource(fetchBlacklist, EMPTY_BLACKLIST, 'Failed to load model blacklist.');
  const [picked, setPicked] = useState<LLMChannel | null>(null);
  const [delistSlug, setDelistSlug] = useState<string | null>(null);
  // The one open picker on the page, as channel:role, or BLACKLIST_PICKER.
  const [openPicker, setOpenPicker] = useState<string | null>(null);
  // Slugs whose blacklist write has not settled yet.
  const [posting, setPosting] = useState<ReadonlySet<string>>(() => new Set());
  const { announcement, announce } = useAnnouncer();
  const tabRefs = useRef(new Map<LLMChannel, HTMLButtonElement>());

  const response = rows.response;
  // The rows response lists the channels the agent can run on, which is what
  // this page edits. The view, which may know of a channel the agent cannot
  // use, fills in only when the answer names none or the rows failed to load.
  const channels = response ? (response.channels.length > 0 ? response.channels : viewChannels(view)) : rows.listError ? viewChannels(view) : [];
  // A lone tab is active whatever the mode, which can name a channel only chats and blueprints use: from the rows it
  // is the channel the agent runs on, from the view the only one configured. With more, it is unknown until the view answers.
  const active = channels.length === 1 ? channels[0] : (view?.mode ?? null);
  // False while the active channel is unknown: no tab reads as inactive then.
  const isInactive = (channel: LLMChannel) => active !== null && channel !== active;
  const selected = picked !== null && channels.includes(picked) ? picked : active !== null && channels.includes(active) ? active : (channels[0] ?? null);

  // Any change of the shown channel closes the picker, not only a tab click:
  // the view can move the page to the active channel before a tab is picked.
  const [pickerChannel, setPickerChannel] = useState(selected);
  if (pickerChannel !== selected) {
    setPickerChannel(selected);
    setOpenPicker(null);
  }

  const { list: endpointList, refresh: refreshEndpointModels } = useChannelModels(channels.includes('endpoint') ? 'endpoint' : null);
  const endpointModels = useMemo(
    () => (endpointList?.available ? new Map<string, ChannelModel>(endpointList.models.map((m) => [m.id, m])) : null),
    [endpointList],
  );
  // From the blacklist the table shows, so the picker, the row flags and the table agree, also while the gateway's list is down.
  const blacklistReasons = useMemo(() => new Map(blacklist.items.models.map((m) => [m.slug, m.reason])), [blacklist.items]);
  // A slug still being written counts as blacklisted, so the picker never offers it twice.
  const blacklistTaken = useMemo(() => new Set([...blacklistReasons.keys(), ...posting]), [blacklistReasons, posting]);
  // Until the blacklist answers, a blacklisted model would look addable.
  const endpointNotReady = endpointList?.available !== true || blacklist.loading;
  const endpointDownReason = endpointList?.available === false ? "Needs the gateway's model list." : undefined;
  const endpointPickable = endpointList?.available ? endpointList.models : [];

  const label = (channel: LLMChannel) => (view ? channelLabel(view, channel) : channel === 'claude_code' ? 'Claude Code' : 'Endpoint');

  const statusOf = (channel: LLMChannel): StatusState => {
    if (!response) return 'unavailable';
    if (drafts.isDirty(channel)) return 'unsaved';
    if (hasNoRows(response.rows[channel] ?? {})) return channelDefaultModel(response.defaults, channel) ? 'empty-default' : 'empty-agent-default';
    return 'saved';
  };

  const selectTab = (channel: LLMChannel) => {
    setPicked(channel);
    tabRefs.current.get(channel)?.focus();
  };

  /** Focuses the channel's tab, unless another tab was picked meanwhile. */
  const focusTab = (channel: LLMChannel) => {
    const tab = tabRefs.current.get(channel);
    if (tab?.getAttribute('aria-selected') === 'true') tab.focus();
  };

  // Save is disabled while its PUT runs and once the channel is clean, and Discard unmounts: the tab takes focus.
  const saveChannel = async (channel: LLMChannel) => {
    await drafts.save(channel);
    // Only when the Save button's focus went nowhere: focus moved during the PUT stays where the operator put it.
    const active = document.activeElement;
    if (active === null || active === document.body || active.closest('.ms-save')) focusTab(channel);
  };

  const discardChannel = (channel: LLMChannel) => {
    drafts.discard(channel);
    focusTab(channel);
  };

  // The one-model slot's pick replaces its model, so its row never holds two.
  const pickModel = (channel: LLMChannel, role: ModelRole, id: string) => {
    const models = drafts.rowsFor(channel)[role]?.models ?? [];
    setOpenPicker(null);
    if (models.includes(id)) return;
    const next = isSingleModelRow(channel, role) ? [id] : [...models, id];
    if (next.length < MAX_ROW_MODELS) {
      drafts.setModels(channel, role, next);
      return;
    }
    // The pick disables the Add button that has focus, so the new entry's remove button takes it.
    flushSync(() => drafts.setModels(channel, role, next));
    const removes = document.getElementById(roleTitleId(channel, role))?.closest('section')?.querySelectorAll<HTMLButtonElement>('.ms-icon-btn--remove');
    removes?.[removes.length - 1]?.focus();
  };

  const addControl = (channel: LLMChannel, role: ModelRole) => {
    const key = `${channel}:${role}`;
    const title = ROLE_TITLES[role];
    const models = drafts.rowsFor(channel)[role]?.models ?? [];
    const single = isSingleModelRow(channel, role);
    const verb = models.length > 0 ? 'Change' : 'Choose';
    // Claude Code needs no list: its options are the aliases and the typed ID.
    const endpoint = channel === 'endpoint';
    const full = models.length >= MAX_ROW_MODELS;
    // The list reason wins: until the list loads, freeing a place adds nothing.
    const reason = (endpoint ? endpointDownReason : undefined) ?? (full ? ROW_FULL_REASON : undefined);
    return (
      <ModelPickerControl
        channel={channel}
        mode={single ? 'replace' : 'add'}
        title={title}
        taken={new Set(models)}
        models={endpointPickable}
        blacklist={blacklistReasons}
        label={single ? (models.length > 0 ? 'Change model' : '+ Choose model') : '+ Add model'}
        buttonLabel={single ? `${verb} the ${title} model` : `Add a model to ${title}`}
        disabled={(endpoint && endpointNotReady) || full}
        disabledReason={reason}
        open={openPicker === key}
        onOpen={() => setOpenPicker(key)}
        onClose={() => setOpenPicker((k) => (k === key ? null : k))}
        onPick={(id) => pickModel(channel, role, id)}
        announce={announce}
      />
    );
  };

  // Writes at once, outside the drafts. The announcement waits for the write, so a refused one is never read as done.
  const blacklistModel = async (id: string) => {
    setOpenPicker(null);
    blacklist.setActionError(null);
    setPosting((s) => new Set(s).add(id));
    const posted = await api.adminBlacklistModel(id).then(
      () => true,
      (err: unknown) => {
        blacklist.setActionError(errorMessage(err, 'Failed to blacklist model.'));
        return false;
      },
    );
    if (posted) {
      announce(`Blacklisted ${id}.`);
      // The endpoint list carries the blacklist flags.
      refreshEndpointModels();
      // Held as taken until the refetched blacklist holds it.
      await blacklist.refetch();
    }
    setPosting((s) => {
      const next = new Set(s);
      next.delete(id);
      return next;
    });
  };

  const blacklistControl = (
    <ModelPickerControl
      channel="endpoint"
      mode="blacklist"
      title="Blacklist"
      taken={blacklistTaken}
      models={endpointPickable}
      blacklist={blacklistReasons}
      label="+ Blacklist a model"
      buttonLabel="Blacklist a model"
      disabled={endpointNotReady}
      disabledReason={endpointDownReason}
      open={openPicker === BLACKLIST_PICKER}
      onOpen={() => setOpenPicker(BLACKLIST_PICKER)}
      onClose={() => setOpenPicker((k) => (k === BLACKLIST_PICKER ? null : k))}
      onPick={(id) => void blacklistModel(id)}
      announce={announce}
    />
  );

  const onTabKeyDown = (e: KeyboardEvent<HTMLButtonElement>, index: number) => {
    const last = channels.length - 1;
    let next: number;
    if (e.key === 'ArrowRight') next = index === last ? 0 : index + 1;
    else if (e.key === 'ArrowLeft') next = index === 0 ? last : index - 1;
    else if (e.key === 'Home') next = 0;
    else if (e.key === 'End') next = last;
    else return;
    e.preventDefault();
    selectTab(channels[next]);
  };

  const confirmDelist = async () => {
    const slug = delistSlug;
    setDelistSlug(null);
    if (!slug) return;
    blacklist.setActionError(null);
    try {
      await api.adminDelistModel(slug);
    } catch (err) {
      blacklist.setActionError(errorMessage(err, 'Failed to delist model.'));
      return;
    }
    // The dialog gave focus back to the row's Delist button, which the refetch removes.
    const title = document.getElementById(BLACKLIST_TITLE_ID);
    (title?.closest('section')?.querySelector<HTMLButtonElement>('.ms-add button:not(:disabled)') ?? title)?.focus();
    // The endpoint list carries the blacklist flags.
    refreshEndpointModels();
    await blacklist.refetch();
  };

  return (
    <div className="apd-root tl-page">
      <header className="apd-strip">
        <div className="min-w-0 shrink-0">
          <p className="apd-strip-eyebrow">
            Admin <span aria-hidden="true">·</span> Model selection
          </p>
          <h1 className="apd-strip-title">Model selection</h1>
        </div>
        <p className="apd-strip-summary tl-summary">
          The models each role runs, per LLM channel.
        </p>
      </header>

      <div className="tl-body">
        <div className="ms-col">
          {channels.length > 0 && (
            <div className="ps-tabs ms-tabs" role="tablist" aria-label="LLM channel">
              {channels.map((channel, i) => {
                const isSelected = channel === selected;
                return (
                  <button
                    key={channel}
                    ref={(el) => {
                      if (el) tabRefs.current.set(channel, el);
                      else tabRefs.current.delete(channel);
                    }}
                    id={tabId(channel)}
                    type="button"
                    role="tab"
                    aria-selected={isSelected}
                    aria-controls={isSelected ? panelId(channel) : undefined}
                    tabIndex={isSelected ? 0 : -1}
                    className={`bf-rail-tab${isSelected ? ' bf-rail-tab--active' : ''}`}
                    onClick={() => setPicked(channel)}
                    onKeyDown={(e) => onTabKeyDown(e, i)}
                  >
                    <span>{label(channel)}</span>
                    {channel === active && (
                      <span className="ms-active-mark">
                        <span className="ms-dot ms-dot--on" aria-hidden="true" />
                        active
                      </span>
                    )}
                    {drafts.isDirty(channel) && (
                      <>
                        <span className="ps-tab-dot" aria-hidden="true" />
                        <span className="sr-only"> (unsaved changes)</span>
                      </>
                    )}
                  </button>
                );
              })}
            </div>
          )}

          {selected === null ? (
            rows.listError ? (
              <p className="tl-error" role="alert">
                {rows.listError}
              </p>
            ) : response && view ? (
              <p className="ms-channel-note" data-testid="ms-placeholder" data-state="no-channel">
                No LLM channel is configured for the agent backend.
              </p>
            ) : (
              <p className="ms-channel-note" data-testid="ms-placeholder" data-state="loading">
                Loading…
              </p>
            )
          ) : (
            <div className="ms-channel" role="tabpanel" id={panelId(selected)} aria-labelledby={tabId(selected)}>
              <div className="ms-channel-head">
                {selected === active ? (
                  <p className="ms-channel-note">
                    <span className="ms-dot ms-dot--on" aria-hidden="true" />
                    Card runs use this channel now.
                  </p>
                ) : (
                  isInactive(selected) &&
                  view?.switchable && (
                    <p className="ms-channel-note">
                      <span className="ms-dot" aria-hidden="true" />
                      Not the active channel. These rows apply once the LLM channel is switched to {label(selected)}.
                    </p>
                  )
                )}
                <SaveCluster
                  status={statusOf(selected)}
                  inactive={isInactive(selected)}
                  dirty={drafts.isDirty(selected)}
                  saving={drafts.saving}
                  channel={selected}
                  label={label(selected)}
                  error={drafts.saveErrors[selected] ?? null}
                  onDiscard={() => discardChannel(selected)}
                  onSave={() => void saveChannel(selected)}
                />
              </div>

              {selected === 'endpoint' && endpointList?.available === false && (
                <p className="ms-notice" role="status">
                  The gateway&apos;s model list could not be loaded. The entries below are not checked, context and price are not shown, and models
                  can be added once the list loads.
                </p>
              )}

              {response
                ? MODEL_ROLES.map((role) => (
                    <ModelRolePanel
                      key={`${selected}-${role}`}
                      channel={selected}
                      role={role}
                      models={drafts.rowsFor(selected)[role]?.models ?? []}
                      effort={drafts.rowsFor(selected)[role]?.effort ?? ''}
                      defaults={response.defaults}
                      endpointModels={endpointModels}
                      blacklist={blacklistReasons}
                      onModelsChange={(models) => drafts.setModels(selected, role, models)}
                      onEffortChange={(effort) => drafts.setEffort(selected, role, effort)}
                      announce={announce}
                      addControl={addControl(selected, role)}
                    />
                  ))
                : rows.listError && (
                    <p className="tl-error" role="alert">
                      {rows.listError}
                    </p>
                  )}

              {selected === 'endpoint' && (
                <>
                  {blacklist.actionError && (
                    <p className="tl-error" role="alert">
                      {blacklist.actionError}
                    </p>
                  )}
                  <ModelBlacklistTable
                    models={blacklist.items.models}
                    loading={blacklist.loading}
                    error={blacklist.listError}
                    onDelist={setDelistSlug}
                    addControl={blacklistControl}
                    channelLabel={label('endpoint')}
                    titleId={BLACKLIST_TITLE_ID}
                  />
                </>
              )}
            </div>
          )}
        </div>
      </div>

      <div className="sr-only" aria-live="assertive" data-testid="ms-live">
        <span key={announcement.seq}>{announcement.text}</span>
      </div>

      <ConfirmModal
        open={delistSlug !== null}
        title="Delist model?"
        message={`Remove ${delistSlug ?? ''} from the blacklist? It can be added to rows again, and rows that list it use it from the next run.`}
        confirmLabel="Delist"
        onConfirm={() => void confirmDelist()}
        onCancel={() => setDelistSlug(null)}
      />
    </div>
  );
}

interface SaveClusterProps {
  status: StatusState;
  /** Whether the channel is known not to be the one card runs use. */
  inactive: boolean;
  dirty: boolean;
  /** The channel whose save is in flight, if any. */
  saving: LLMChannel | null;
  channel: LLMChannel;
  label: string;
  error: string | null;
  onDiscard: () => void;
  onSave: () => void;
}

function SaveCluster({ status, inactive, dirty, saving, channel, label, error, onDiscard, onSave }: SaveClusterProps) {
  return (
    <div className="ms-save">
      {error && (
        <span className="tl-error" role="alert">
          {error}
        </span>
      )}
      <span className={`tl-status${dirty ? ' dirty' : ''}`} data-testid="ms-status" data-state={status} aria-live="polite">
        <span className="tl-status-dot" aria-hidden="true" />
        {STATUS_TEXT[status][inactive ? 'inactive' : 'active']}
      </span>
      {dirty && (
        <button type="button" className="bf-btn-ghost bf-btn-sm" onClick={onDiscard} disabled={saving !== null}>
          Discard
        </button>
      )}
      {/* One save at a time: each answer carries both channels' rows. */}
      <button type="button" className="bf-btn-primary bf-btn-sm" onClick={onSave} disabled={!dirty || saving !== null}>
        {saving === channel ? 'Saving…' : `Save ${label} rows`}
      </button>
    </div>
  );
}
