import { flushSync } from 'react-dom';
import { isSingleModelRow, MAX_ROW_MODELS, ROLE_TITLES, roleTitleId } from '../../lib/modelRows';
import type { ChannelModel, LLMChannel, ModelRole } from '../../types';
import { ModelPickerControl } from '../ModelPicker';

const ROW_FULL_REASON = `A row holds at most ${MAX_ROW_MODELS} models.`;

/** What the endpoint pickers offer, and whether they can open yet. */
export interface EndpointPicking {
  models: readonly ChannelModel[];
  /** Adding waits: for the list, and for anything else the page needs first. */
  notReady: boolean;
  /** Shown beside a disabled Add once the list answered unavailable. */
  downReason: string | undefined;
}

interface RowAddControlProps {
  channel: LLMChannel;
  role: ModelRole;
  /** The row's models on screen. */
  models: string[];
  endpoint: EndpointPicking;
  /** Blacklist reasons by model ID: those models are listed but cannot be added. */
  blacklist: ReadonlyMap<string, string>;
  open: boolean;
  onOpen: () => void;
  onClose: () => void;
  /** Takes the row's models with the pick added, or in the one-model slot put in place of the one there. */
  onModelsChange: (models: string[]) => void;
  announce: (text: string) => void;
  /** Read-only viewers: the button stays disabled and no picker opens. */
  locked?: boolean;
}

/** A role panel's last line: "+ Add model", or the one-model slot's "+ Choose model" and "Change model". */
export function RowAddControl({ channel, role, models, endpoint, blacklist, open, onOpen, onClose, onModelsChange, announce, locked = false }: RowAddControlProps) {
  const title = ROLE_TITLES[role];
  const single = isSingleModelRow(channel, role);
  const verb = models.length > 0 ? 'Change' : 'Choose';
  // Claude Code needs no list: its options are the aliases and the typed ID.
  const isEndpoint = channel === 'endpoint';
  const full = models.length >= MAX_ROW_MODELS;
  // The list reason wins: until the list loads, freeing a place adds nothing.
  const reason = (isEndpoint ? endpoint.downReason : undefined) ?? (full ? ROW_FULL_REASON : undefined);

  // The one-model slot's pick replaces its model, so its row never holds two.
  const pick = (id: string) => {
    onClose();
    if (models.includes(id)) return;
    const next = single ? [id] : [...models, id];
    if (next.length < MAX_ROW_MODELS) {
      onModelsChange(next);
      return;
    }
    // The pick disables the Add button that has focus, so the new entry's remove button takes it.
    flushSync(() => onModelsChange(next));
    const removes = document.getElementById(roleTitleId(channel, role))?.closest('section')?.querySelectorAll<HTMLButtonElement>('.ms-icon-btn--remove');
    removes?.[removes.length - 1]?.focus();
  };

  return (
    <ModelPickerControl
      channel={channel}
      mode={single ? 'replace' : 'add'}
      title={title}
      taken={new Set(models)}
      models={endpoint.models}
      blacklist={blacklist}
      label={single ? (models.length > 0 ? 'Change model' : '+ Choose model') : '+ Add model'}
      buttonLabel={single ? `${verb} the ${title} model` : `Add a model to ${title}`}
      disabled={locked || (isEndpoint && endpoint.notReady) || full}
      disabledReason={reason}
      open={open}
      onOpen={onOpen}
      onClose={onClose}
      onPick={pick}
      announce={announce}
    />
  );
}
