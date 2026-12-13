import { useId } from 'react';
import type { LLMChannel } from '../../types';
import { BlacklistedChip } from '../BlacklistedChip';
import { ModelCombobox } from '../ModelCombobox';

export type ModelPinField = 'model_orchestrator' | 'model_coder' | 'model_reviewer';

interface ModelPinsSectionProps {
  orchestrator: string;
  coder: string;
  reviewer: string;
  onChange: (field: ModelPinField, value: string) => void;
  disabled?: boolean;
  /** Model IDs of the channel card runs use; [] on the endpoint channel = list unavailable → free text. */
  models: string[];
  /** The channel `models` belongs to; defaults to endpoint. */
  channel?: LLMChannel;
  /** Blacklisted model IDs, marked with a BlacklistedChip; they stay pickable. */
  blacklistedSlugs?: string[];
}

const ROWS: { field: ModelPinField; label: string }[] = [
  { field: 'model_orchestrator', label: 'Orchestrator' },
  { field: 'model_coder', label: 'Coder' },
  { field: 'model_reviewer', label: 'Reviewer' },
];

/**
 * Per-card model pins for the agent backend: one row per role (Orchestrator,
 * Coder, Reviewer) in the automation rail's `.bf-spread` row style. Each row
 * is a strict `ModelCombobox` over the model list of the channel card runs
 * use; on Claude Code it also takes a typed alias or claude-* ID. Without an
 * endpoint list the rows take free text. An empty pin leaves the role to its
 * model row. A blacklisted model stays pickable, since a pin overrides the
 * blacklist.
 *
 * The locked-state banner is owned by the parent (AutomationCheckboxes); this
 * component only honors `disabled`.
 */
export function ModelPinsSection({
  orchestrator,
  coder,
  reviewer,
  onChange,
  disabled = false,
  models,
  channel = 'endpoint',
  blacklistedSlugs,
}: ModelPinsSectionProps) {
  // CardPanel and CreateCardPanel can be mounted simultaneously
  // (ProjectShell renders both independently), so each row's input id must be
  // instance-unique - a hardcoded id would be duplicated and one panel's
  // label association would break.
  const listId = useId();
  const values: Record<ModelPinField, string> = {
    model_orchestrator: orchestrator,
    model_coder: coder,
    model_reviewer: reviewer,
  };
  const blacklisted = new Set(blacklistedSlugs ?? []);

  return (
    <>
      {ROWS.map(({ field, label }) => {
        const value = values[field];
        const inputId = `${listId}-${field}`;
        return (
          <div className="bf-spread" key={field}>
            <label
              className="bf-switch-label"
              htmlFor={inputId}
              style={{ flexShrink: 0 }}
            >
              {label}
            </label>
            <div className="flex items-center gap-2 min-w-0">
              <ModelCombobox
                id={inputId}
                value={value}
                onChange={(v) => onChange(field, v)}
                options={models}
                channel={channel}
                flaggedSlugs={blacklistedSlugs}
                disabled={disabled}
                placeholder="model row decides"
                ariaLabel={`${label} model pin`}
                inputStyle={{ width: 'auto', minWidth: '180px', fontSize: '11.5px' }}
              />
              {blacklisted.has(value) && <BlacklistedChip />}
            </div>
          </div>
        );
      })}
    </>
  );
}
