import { useId, useState } from 'react';
import type { CSSProperties, KeyboardEvent } from 'react';
import { normalizeClaudeCodeModel } from '../../lib/claudeCodeModel';
import type { LLMChannel } from '../../types';
import { BlacklistedChip } from '../BlacklistedChip';

interface ModelComboboxProps {
  value: string;
  onChange: (value: string) => void;
  /** Model IDs. Empty on the endpoint channel = list unavailable → plain free-text input. */
  options: string[];
  /** The channel the options belong to; defaults to endpoint. */
  channel?: LLMChannel;
  /** Slugs on the model blacklist; matching options render a BlacklistedChip (purely informational - selection stays enabled). */
  flaggedSlugs?: string[];
  placeholder?: string;
  disabled?: boolean;
  ariaLabel?: string;
  id?: string;
  className?: string;
  inputStyle?: CSSProperties;
  /**
   * Class(es) for the outer wrapper <div> when the combobox is rendered
   * (options non-empty). Defaults to "relative" to leave the existing
   * ModelPinsSection layout unchanged. Pass a flex-grow value (e.g.
   * "relative flex-1 min-w-0") in a flex context so the combobox fills its
   * row.
   */
  wrapperClassName?: string;
}

/**
 * Strict searchable combobox for model IDs: typing filters the option list,
 * but only a listed option (or the empty string) can be committed - free text
 * never reaches onChange. On the endpoint channel an empty option list
 * degrades it to a plain input, mirroring the server's fail-open validation.
 * On claude_code it also commits typed text that passes the server's Claude
 * Code check (an alias or a claude-* ID) in its stored form, and lists that
 * form while it is typed. A committed value the channel does not offer
 * (legacy pin, delisted model) is flagged but preserved.
 */
export function ModelCombobox({
  value,
  onChange,
  options,
  channel = 'endpoint',
  flaggedSlugs,
  placeholder,
  disabled = false,
  ariaLabel,
  id,
  className = 'bf-input font-mono',
  inputStyle,
  wrapperClassName = 'relative',
}: ModelComboboxProps) {
  const listboxId = useId();
  const [draft, setDraft] = useState(value);
  const [open, setOpen] = useState(false);
  const [highlight, setHighlight] = useState(-1);
  // In-render sync marker (project convention, see useRailSync): external
  // value changes (SSE refresh, discard) reset the draft synchronously.
  const [prevValue, setPrevValue] = useState(value);
  if (prevValue !== value) {
    setPrevValue(value);
    setDraft(value);
    setHighlight(-1);
  }

  const claudeCode = channel === 'claude_code';

  if (!claudeCode && options.length === 0) {
    return (
      <input
        id={id}
        type="text"
        aria-label={ariaLabel}
        value={value}
        disabled={disabled}
        placeholder={placeholder}
        onChange={(e) => onChange(e.target.value)}
        className={className}
        style={inputStyle}
      />
    );
  }

  const q = draft.trim().toLowerCase();
  const listed = q === '' ? options : options.filter((o) => o.toLowerCase().includes(q));
  // Only edited text: a focus and blur must not rewrite a stored slug such as
  // anthropic/claude-sonnet-4.5 into its Claude Code form.
  const typed = claudeCode && draft !== value ? normalizeClaudeCodeModel(draft) : null;
  const filtered = typed?.ok && !listed.includes(typed.id) ? [typed.id, ...listed] : listed;
  const unknown =
    value !== '' && !options.includes(value) && !(claudeCode && normalizeClaudeCodeModel(value).ok);
  const flagged = new Set(flaggedSlugs ?? []);

  function commit(slug: string) {
    setDraft(slug);
    setOpen(false);
    setHighlight(-1);
    if (slug !== value) onChange(slug);
  }

  function handleKeyDown(e: KeyboardEvent<HTMLInputElement>) {
    if (e.key === 'ArrowDown') {
      e.preventDefault();
      setOpen(true);
      setHighlight((h) => Math.min(h + 1, filtered.length - 1));
    } else if (e.key === 'ArrowUp') {
      e.preventDefault();
      setHighlight((h) => Math.max(h - 1, 0));
    } else if (e.key === 'Enter' && !e.nativeEvent.isComposing) {
      if (open && highlight >= 0 && filtered[highlight]) {
        e.preventDefault();
        commit(filtered[highlight]);
      }
    } else if (e.key === 'Escape') {
      setOpen(false);
      setDraft(value);
      setHighlight(-1);
    }
  }

  function handleBlur() {
    setOpen(false);
    setHighlight(-1);
    const trimmed = draft.trim();
    if (trimmed === '') {
      setDraft('');
      if (value !== '') onChange('');
      return;
    }
    if (options.includes(trimmed)) {
      commit(trimmed);
      return;
    }
    if (typed?.ok) {
      commit(typed.id);
      return;
    }
    setDraft(value); // strict: never commit free text
  }

  return (
    <div className={wrapperClassName} style={{ minWidth: 0 }}>
      <input
        id={id}
        type="text"
        role="combobox"
        aria-label={ariaLabel}
        aria-expanded={open}
        aria-controls={open && filtered.length > 0 ? listboxId : undefined}
        aria-autocomplete="list"
        aria-activedescendant={highlight >= 0 ? `${listboxId}-${highlight}` : undefined}
        value={draft}
        disabled={disabled}
        placeholder={placeholder}
        onFocus={() => setOpen(true)}
        onChange={(e) => {
          setDraft(e.target.value);
          setOpen(true);
          setHighlight(-1);
        }}
        onKeyDown={handleKeyDown}
        onBlur={handleBlur}
        className={className}
        style={inputStyle}
      />
      {unknown && (
        <span
          title="Not in the model catalog"
          className="absolute right-1 top-1/2 -translate-y-1/2 text-[10px]"
          style={{ color: 'var(--yellow)' }}
        >
          ⚠
        </span>
      )}
      {open && filtered.length > 0 && (
        <ul
          id={listboxId}
          role="listbox"
          className="absolute z-50 mt-1 w-full overflow-y-auto rounded border font-mono text-[11.5px]"
          style={{
            maxHeight: '240px',
            background: 'var(--bg2)',
            borderColor: 'var(--bg3)',
            color: 'var(--fg)',
          }}
        >
          {filtered.map((slug, i) => (
            <li
              key={slug}
              id={`${listboxId}-${i}`}
              role="option"
              aria-selected={slug === value}
              onMouseDown={(e) => {
                e.preventDefault(); // keep focus so blur does not revert first
                commit(slug);
              }}
              className="cursor-pointer px-2 py-1"
              style={{ background: i === highlight ? 'var(--bg-visual)' : undefined }}
            >
              <span className="inline-flex items-center gap-1.5">
                {slug}
                {flagged.has(slug) && <BlacklistedChip />}
              </span>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}
