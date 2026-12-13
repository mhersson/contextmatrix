import { useState } from 'react';
import type { ReactNode } from 'react';
import { useAnnouncer } from '../../hooks/useAnnouncer';
import { useLLMChannel } from '../../hooks/useLLMChannel';
import { channelLabel } from '../../lib/llmChannel';
import { activeChannel, channelDefaultModel, isSingleModelRow, shownChannel } from '../../lib/modelRows';
import { MODEL_ROLES } from '../../types';
import type { LLMChannel, ModelRole, ProjectModelRowsResponse } from '../../types';
import { ModelRolePanel } from '../ModelRows/ModelRolePanel';
import { RowAddControl } from '../ModelRows/RowAddControl';
import type { ChannelDrafts } from '../ModelRows/useChannelDrafts';
import { useEndpointModels } from '../ModelRows/useEndpointModels';
import { SettingsSection } from './SettingsSection';

interface ModelsSectionProps {
  /** null while the rows load, and when they could not be loaded. */
  rows: ProjectModelRowsResponse | null;
  loadError: string | null;
  /** The project rows' drafts, which the page's Save changes and Discard act on. */
  drafts: ChannelDrafts;
  /** Read-only viewers can switch the channel but edit nothing. */
  readOnly: boolean;
}

const noop = () => {};

/** What a project row saved empty gives way to. */
function emptyProjectRowText(rows: ProjectModelRowsResponse, channel: LLMChannel, role: ModelRole): string {
  const back =
    (rows.global[channel]?.[role]?.models.length ?? 0) > 0
      ? 'the global row'
      : channelDefaultModel(rows.defaults, channel)
        ? 'the channel default'
        : "the agent's own default model";
  return `A project row needs ${isSingleModelRow(channel, role) ? 'a model' : 'at least one model'}. Saved empty, this role goes back to ${back}.`;
}

/**
 * The project settings Models tab: per channel the agent can run on, each
 * role's project row in the row editor, or the global row it uses instead.
 */
export function ModelsSection({ rows, loadError, drafts, readOnly }: ModelsSectionProps) {
  const { view } = useLLMChannel();
  const channels = rows?.channels ?? [];
  const active = activeChannel(channels, view);
  const [picked, setPicked] = useState<LLMChannel | null>(null);
  const selected = shownChannel(channels, picked, active);
  // The one open picker in the tab, as channel:role.
  const [openPicker, setOpenPicker] = useState<string | null>(null);
  // Any change of the shown channel closes the picker, also one the view makes before a channel is picked.
  const [pickerChannel, setPickerChannel] = useState(selected);
  if (pickerChannel !== selected) {
    setPickerChannel(selected);
    setOpenPicker(null);
  }
  const endpoint = useEndpointModels(channels.includes('endpoint'));
  const picking = { models: endpoint.pickable, notReady: endpoint.list?.available !== true, downReason: endpoint.downReason };
  const { announcement, announce } = useAnnouncer();

  const panel = (data: ProjectModelRowsResponse, channel: LLMChannel, role: ModelRole) => {
    const own = drafts.rowsFor(channel)[role];
    if (own === undefined) {
      const global = data.global[channel]?.[role];
      return (
        <ModelRolePanel
          key={`${channel}-${role}`}
          channel={channel}
          role={role}
          models={global?.models ?? []}
          effort={global?.effort ?? ''}
          defaults={data.defaults}
          endpointModels={endpoint.byId}
          blacklist={endpoint.blacklist}
          onModelsChange={noop}
          onEffortChange={noop}
          announce={announce}
          editable={false}
          headingLevel={4}
        />
      );
    }
    const key = `${channel}:${role}`;
    const setModels = (models: string[]) => drafts.setModels(channel, role, models);
    return (
      <ModelRolePanel
        key={`${channel}-${role}`}
        channel={channel}
        role={role}
        models={own.models}
        effort={own.effort ?? ''}
        defaults={data.defaults}
        endpointModels={endpoint.byId}
        blacklist={endpoint.blacklist}
        onModelsChange={setModels}
        onEffortChange={(effort) => drafts.setEffort(channel, role, effort)}
        announce={announce}
        headingLevel={4}
        disabled={readOnly}
        emptyText={emptyProjectRowText(data, channel, role)}
        addControl={
          <RowAddControl
            channel={channel}
            role={role}
            models={own.models}
            endpoint={picking}
            blacklist={endpoint.blacklist}
            open={openPicker === key}
            onOpen={() => setOpenPicker(key)}
            onClose={() => setOpenPicker((k) => (k === key ? null : k))}
            onModelsChange={setModels}
            announce={announce}
            locked={readOnly}
          />
        }
      />
    );
  };

  let body: ReactNode;
  if (loadError !== null) {
    body = (
      <p className="ps-hint ps-hint--alert" role="alert">
        {loadError}
      </p>
    );
  } else if (rows === null) {
    body = (
      <p className="ps-hint" data-testid="ms-proj-placeholder" data-state="loading">
        Loading…
      </p>
    );
  } else if (selected === null) {
    body = (
      <p className="ps-hint" data-testid="ms-proj-placeholder" data-state="no-channel">
        No LLM channel is configured for the agent backend.
      </p>
    );
  } else {
    body = (
      <>
        <div className="ms-proj-bar">
          {channels.length > 1 && (
            <span className="mk-seg" role="group" aria-label="LLM channel">
              {channels.map((channel) => (
                <button key={channel} type="button" aria-pressed={channel === selected} onClick={() => setPicked(channel)}>
                  {channelLabel(view, channel)}
                  {drafts.isDirty(channel) && (
                    <>
                      <span className="ps-tab-dot" aria-hidden="true" />
                      <span className="sr-only"> (unsaved changes)</span>
                    </>
                  )}
                </button>
              ))}
            </span>
          )}
          {active !== null && (
            <span className="ms-proj-note">
              <span className="ms-dot ms-dot--on" aria-hidden="true" />
              {channelLabel(view, active)} is the active channel.
            </span>
          )}
        </div>
        {/* The page leaves this tab out of its own disabled fieldset, so the channel switch above works for read-only viewers. */}
        <fieldset disabled={readOnly} className="contents">
          <div className="ms-proj-roles" data-channel={selected}>
            {MODEL_ROLES.map((role) => panel(rows, selected, role))}
          </div>
        </fieldset>
      </>
    );
  }

  return (
    <SettingsSection
      title="Models"
      lead="Which models run this project's cards. A role without a project row uses the global row from Admin, Model selection. Card pins still win over these rows."
    >
      <div className="ms-proj">
        {body}
        <p className="ps-hint ms-proj-foot">
          Project rows are saved on this ContextMatrix instance, not in the board repo: on a shared board, each instance keeps its own.
        </p>
      </div>
      <div className="sr-only" aria-live="assertive" data-testid="ms-live">
        <span key={announcement.seq}>{announcement.text}</span>
      </div>
    </SettingsSection>
  );
}
