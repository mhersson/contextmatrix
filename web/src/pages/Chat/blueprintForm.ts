import { BLUEPRINT_MESSAGE_MAX_BYTES, formatBytes, utf8Length } from '../../components/ChatPanel/chatEntryUtils';
import { safeReadBool, safeWriteBool } from '../../utils/safeStorage';
import type { ChatModelList } from '../../types';

export type BlueprintMode = 'default' | 'auto' | 'auto+emit' | 'yolo';

export interface BlueprintForm {
  projects: string[];
  mode: BlueprintMode;
  /** USD; 0 means no blueprint cap. */
  capUSD: number;
  plainLanguage: boolean;
  unattended: boolean;
  /** Set once the person flips Unattended; a later mode pick then leaves it alone. */
  unattendedTouched: boolean;
}

export const EMPTY_BLUEPRINT_FORM: BlueprintForm = { projects: [], mode: 'default', capUSD: 0,
  plainLanguage: false,
  unattended: false,
  unattendedTouched: false,
};

export const BLUEPRINT_MODES: { value: BlueprintMode; label: string; description: string }[] = [
  {
    value: 'default',
    label: 'Default',
    description:
      'You answer the questions and decide the gates that need you. Cards go on the board when you approve the sign-off; you start them.',
  },
  {
    value: 'auto',
    label: 'Auto',
    description:
      'An AI responder answers questions and gates for you. Stops at the sign-off; nothing reaches the board.',
  },
  {
    value: 'auto+emit',
    label: 'Auto + emit',
    description: 'The responder answers everything and the cards go on the board. Nothing runs until you start them.',
  },
  {
    value: 'yolo',
    label: 'Yolo',
    description: 'The responder answers everything; the cards go on the board and start running.',
  },
];

export const PLAIN_LANGUAGE = {
  label: 'Plain language',
  description:
    'You are asked what you want and how it should look and work; the architect makes the technical decisions and tells you what they mean for you.',
};

export const UNATTENDED = {
  label: 'Unattended',
  description:
    "Plan so the run never waits for you; checks for a person go to the playbook's follow-ups at the end.",
};

export function unattendedDefault(mode: BlueprintMode): boolean {
  return mode === 'yolo';
}

export function withMode(form: BlueprintForm, mode: BlueprintMode): BlueprintForm {
  return { ...form, mode, unattended: form.unattendedTouched ? form.unattended : unattendedDefault(mode) };
}

export function withUnattended(form: BlueprintForm, on: boolean): BlueprintForm {
  return { ...form, unattended: on, unattendedTouched: true };
}

export function plainLanguageKey(identity: string): string {
  return `blueprint_plain_language:${identity}`;
}

export function readPlainLanguage(identity: string | null): boolean {
  return identity ? safeReadBool(plainLanguageKey(identity)) === true : false;
}

export function rememberPlainLanguage(identity: string | null, on: boolean): void {
  if (identity) safeWriteBool(plainLanguageKey(identity), on);
}

/** Cap presets in USD; 0 is No cap. */
export const CAP_PRESETS: readonly number[] = [1, 2, 5, 10, 0];

export function capLabel(cap: number): string {
  return cap > 0 ? `$${cap}` : 'No cap';
}

/** Said of a blueprint cap on an endpoint model CM has no price for. */
export const CAP_NOT_APPLIED = 'Cost cap not applied: no price.';

/** Said of a blueprint cap on a Claude Code session, which Claude Code applies to each run. */
export const CAP_PER_RUN = 'Applied by Claude Code per run.';

/** `unpriced` is true when the list flags the picked model; Claude Code ignores it. */
export function capSentence(cap: number, source: ChatModelList['source'], unpriced: boolean): string {
  if (cap <= 0) return "No blueprint cap; each stage run keeps the architect's own limit.";
  if (source === 'claude_code') {
    return `Claude Code applies the cap per run: each run gets at most what is left of $${cap}, and the spend moves when a run ends.`;
  }
  if (unpriced) return CAP_NOT_APPLIED;
  return `The architect stops before it spends more than $${cap} on this blueprint.`;
}

/** Why Create is disabled, or null when it is enabled. */
export function disabledReason(blueprint: boolean, form: BlueprintForm): string | null {
  if (!blueprint) return null;
  if (form.projects.length === 0) return 'Pick at least one project to create the blueprint.';
  return null;
}

/** Why a handed-over need cannot be posted as the blueprint's first message, or null when it can. */
export function needReason(need: string): string | null {
  if (need.trim() === '') return 'Write the need to create the blueprint.';
  if (utf8Length(need) > BLUEPRINT_MESSAGE_MAX_BYTES) {
    return `The need is over ${formatBytes(BLUEPRINT_MESSAGE_MAX_BYTES)}; shorten it to create the blueprint.`;
  }
  return null;
}

/** Why a hand-off's Create waits: its projects are checked against the project list first. */
export function projectListReason(failed: boolean): string {
  return failed
    ? 'The project list did not load; reload the page to create the blueprint.'
    : "Loading the project list to check the hand-off's projects.";
}

export function createLabel(blueprint: boolean, mode: BlueprintMode, creating: boolean): string {
  if (creating) return blueprint ? 'Starting the architect' : 'Starting';
  if (!blueprint) return 'Create chat';
  return mode === 'yolo' ? 'Create and run' : 'Create blueprint';
}
