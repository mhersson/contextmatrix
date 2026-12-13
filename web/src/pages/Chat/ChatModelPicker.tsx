import { useId } from 'react';
import { BlacklistedChip } from '../../components/BlacklistedChip';
import { ModelCombobox } from '../../components/ModelCombobox';
import { formatTokens } from '../../lib/format';
import type { ChatModel, ChatModelList } from '../../types';

interface ChatModelPickerProps {
  /** Which picker to render - driven by GET /api/chats/models `source`. */
  source: ChatModelList['source'];
  /** Current model value: a gateway model ID, or a Claude Code alias or ID. */
  model: string;
  /** The model a session of this kind starts on when it names none; marked in the select. */
  defaultModel: string;
  /** The list GET /api/chats/models serves for this session kind. */
  models: ChatModel[];
  onChange: (value: string) => void;
}

/**
 * Model selector for the New chat dialog's chat and blueprint picks:
 *  - 'openrouter': a strict combobox (`ModelCombobox`) over every tool-capable
 *    model OpenRouter lists. Degrades to a free-text input while the list is
 *    empty (it could not be loaded), so it always renders.
 *  - 'endpoint': a <select> over every tool-capable model the endpoint lists.
 *    Renders nothing when the list is empty - new sessions then start on the
 *    server default.
 *  - 'claude_code': the same <select> over the four aliases and
 *    claude_code.default_model, with no prices.
 * A blacklisted model is marked but stays selectable: the blacklist steers
 * card runs only, and a chat or blueprint runs on the model it was given.
 */
export function ChatModelPicker({
  source,
  model,
  defaultModel,
  models,
  onChange,
}: ChatModelPickerProps) {
  const fieldId = useId();
  const blacklistedSlugs = models.filter((m) => m.blacklisted).map((m) => m.id);
  const current = models.find((m) => m.id === model);

  const label = (
    <label htmlFor={fieldId} className="nd-label">
      Model
    </label>
  );

  if (source !== 'openrouter') {
    if (models.length === 0) return null;
    return (
      <div className="nd-field">
        {label}
        <select id={fieldId} value={model} onChange={(e) => onChange(e.target.value)} className="bf-input w-full">
          {models.map((m) => (
            <option key={m.id} value={m.id}>
              {m.label} ({formatTokens(m.max_tokens)} context)
              {m.blacklisted ? ' - blacklisted' : ''}
              {m.id === defaultModel ? ' - default' : ''}
            </option>
          ))}
        </select>
      </div>
    );
  }

  return (
    <div className="nd-field">
      {label}
      <div>
        <div className="flex items-center gap-2 min-w-0">
          <ModelCombobox
            id={fieldId}
            value={model}
            onChange={onChange}
            options={models.map((m) => m.id)}
            flaggedSlugs={blacklistedSlugs}
            placeholder="OpenRouter slug, e.g. anthropic/claude-sonnet-4"
            ariaLabel="Model"
            className="bf-input w-full font-mono flex-1 min-w-0"
            wrapperClassName="relative flex-1 min-w-0"
          />
          {current && current.blacklisted && <BlacklistedChip />}
        </div>
      </div>
    </div>
  );
}
