import { useEffect, useId, useRef, useState } from 'react';
import type { ChangeEvent, KeyboardEvent, MouseEvent, ReactNode } from 'react';
import { normalizeClaudeCodeModel } from '../../lib/claudeCodeModel';
import { formatContextWindow, formatModelPrice } from '../../lib/modelPrice';
import type { LLMChannel } from '../../types';
import { BlacklistedChip } from '../BlacklistedChip';
import { initialHighlight, pickerOptions, whyNot } from './pickerOptions';
import type { ModelPickerMode, PickerOption, PickerSource } from './pickerOptions';

export interface ModelPickerProps extends PickerSource {
  id: string;
  /** The role's title, for the labels; unused in blacklist mode. */
  title: string;
  onPick: (id: string) => void;
  /** Escape. */
  onClose: () => void;
  announce: (message: string) => void;
}

const TAKEN_NOTE: Record<ModelPickerMode, string> = { add: 'in this row', replace: 'current', blacklist: 'blacklisted' };

const EXAMPLE_ID = 'claude-sonnet-5-5';

interface PickerMessage {
  info: boolean;
  /** What the live region reads. */
  text: string;
  node: ReactNode;
}

function pickerMessage(channel: LLMChannel, query: string, count: number): PickerMessage | null {
  if (channel === 'endpoint') {
    if (count > 0) return null;
    const text = `No tool-capable model matches "${query.trim()}".`;
    return { info: true, text, node: text };
  }
  const typed = normalizeClaudeCodeModel(query);
  if (typed.ok) return null;
  if (typed.error === 'incomplete') {
    return {
      info: false,
      text: `Type the rest of the ID, for example ${EXAMPLE_ID}.`,
      node: (
        <>
          Type the rest of the ID, for example <code>{EXAMPLE_ID}</code>.
        </>
      ),
    };
  }
  if (typed.error === 'bad-form') {
    return {
      info: false,
      text: `An ID uses lowercase letters, digits and hyphens, for example ${EXAMPLE_ID}.`,
      node: (
        <>
          An ID uses lowercase letters, digits and hyphens, for example <code>{EXAMPLE_ID}</code>.
        </>
      ),
    };
  }
  if (typed.error === 'not-claude' && count === 0) {
    return {
      info: false,
      text: 'No alias matches. To pin an exact version, type a full ID that starts with claude-.',
      node: (
        <>
          No alias matches. To pin an exact version, type a full ID that starts with <code>claude-</code>.
        </>
      ),
    };
  }
  return null;
}

function dialogLabel(mode: ModelPickerMode, title: string, hasModel: boolean): string {
  if (mode === 'blacklist') return 'Blacklist a model';
  if (mode === 'replace') return `${hasModel ? 'Change' : 'Choose'} the ${title} model`;
  return `Add a model to ${title}`;
}

function footer(mode: ModelPickerMode, channel: LLMChannel): string {
  if (mode === 'blacklist') return 'A model picked here is blacklisted at once, with the reason "blacklisted by operator", and skipped from the next run.';
  if (channel === 'claude_code') return 'Claude Code turns an alias into its current version. A typed ID is not checked against Claude Code: one it does not serve fails its run.';
  return 'Only tool-capable models the gateway serves are listed, by ID. A blacklisted model is listed but cannot be added.';
}

/** The ID with the first match of the typed text marked. */
function Highlighted({ text, query }: { text: string; query: string }) {
  const i = query ? text.toLowerCase().indexOf(query.toLowerCase()) : -1;
  if (i < 0) return <>{text}</>;
  return (
    <>
      {text.slice(0, i)}
      <span className="ms-hit">{text.slice(i, i + query.length)}</span>
      {text.slice(i + query.length)}
    </>
  );
}

/**
 * The searchable model picker: a popover dialog with a combobox over a
 * listbox. Focus stays in the field; the highlight is aria-activedescendant
 * and reaches the options that cannot be picked, so a screen reader reads why.
 */
export function ModelPicker({ id, channel, mode, taken, models, blacklist, title, onPick, onClose, announce }: ModelPickerProps) {
  const source: PickerSource = { channel, mode, taken, models, blacklist };
  const listboxId = useId();
  const msgId = useId();
  const inputRef = useRef<HTMLInputElement>(null);
  const lastMsg = useRef('');
  const [query, setQuery] = useState('');
  const [hiId, setHiId] = useState<string | null>(() => {
    const opts = pickerOptions(source, '');
    return opts[initialHighlight(opts, '')]?.id ?? null;
  });

  useEffect(() => {
    inputRef.current?.focus();
  }, []);

  const opts = pickerOptions(source, query);
  // The highlighted option can leave the list when the list itself changes.
  const kept = hiId === null ? -1 : opts.findIndex((o) => o.id === hiId);
  const hi = kept >= 0 ? kept : initialHighlight(opts, query);
  const msg = pickerMessage(channel, query, opts.length);
  const cc = channel === 'claude_code';
  const q = query.trim();
  const optionId = (i: number) => `${listboxId}-${i}`;

  const onChange = (e: ChangeEvent<HTMLInputElement>) => {
    const next = e.target.value;
    const nextOpts = pickerOptions(source, next);
    setQuery(next);
    setHiId(nextOpts[initialHighlight(nextOpts, next)]?.id ?? null);
    const text = pickerMessage(channel, next, nextOpts.length)?.text ?? '';
    if (text && text !== lastMsg.current) announce(text);
    lastMsg.current = text;
  };

  const onKeyDown = (e: KeyboardEvent<HTMLInputElement>) => {
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      e.preventDefault();
      if (opts.length === 0) return;
      const step = e.key === 'ArrowDown' ? 1 : -1;
      const next = hi < 0 ? (step > 0 ? 0 : opts.length - 1) : (hi + step + opts.length) % opts.length;
      setHiId(opts[next].id);
      document.getElementById(optionId(next))?.scrollIntoView?.({ block: 'nearest' });
    } else if (e.key === 'Enter') {
      e.preventDefault();
      const o = opts[hi];
      if (!o) return;
      if (o.disabled) announce(whyNot(o, mode));
      else onPick(o.id);
    } else if (e.key === 'Escape') {
      e.preventDefault();
      // The picker owns this Escape: nothing around it closes as well.
      e.stopPropagation();
      onClose();
    }
  };

  // Keeps focus in the field on a click anywhere else in the picker.
  const keepFocus = (e: MouseEvent<HTMLDivElement>) => {
    if (e.target !== inputRef.current) e.preventDefault();
  };

  const option = (o: PickerOption, i: number) => {
    const isHi = i === hi;
    let inner: ReactNode;
    if (o.kind === 'model' && o.model) {
      const price = formatModelPrice(o.model);
      inner = (
        <>
          <span className="ms-opt-id">
            <span className="ms-opt-name">
              <Highlighted text={o.id} query={q} />
            </span>
            {o.blocked !== null && <BlacklistedChip />}
            {o.taken && <span className="ms-opt-note">{TAKEN_NOTE[mode]}</span>}
            {o.blocked !== null && (
              <span className="ms-opt-why">
                {o.taken ? '' : 'Cannot be added. '}Blacklist reason: {o.blocked}.
              </span>
            )}
          </span>
          <span className="ms-opt-ctx">{formatContextWindow(o.model.max_tokens)}</span>
          <span className="ms-opt-price">{price ?? <span className="ms-noprice">no price</span>}</span>
        </>
      );
    } else if (o.kind === 'alias') {
      inner = (
        <>
          <span className="ms-opt-id">
            <span className="ms-opt-name">
              <Highlighted text={o.id} query={q} />
            </span>
          </span>
          <span className="ms-opt-note">{o.taken ? TAKEN_NOTE[mode] : 'alias · Claude Code picks the version'}</span>
        </>
      );
    } else {
      const from = o.typed !== undefined && o.typed !== o.id ? ` · from ${o.typed}` : '';
      inner = (
        <>
          <span className="ms-opt-id">
            <span className="ms-opt-name">{o.id}</span>
          </span>
          <span className="ms-opt-note">{o.taken ? TAKEN_NOTE[mode] : `exact version${from}`}</span>
        </>
      );
    }
    return (
      <li key={o.id} role="presentation">
        <button
          type="button"
          tabIndex={-1}
          role="option"
          id={optionId(i)}
          className={`ms-opt-btn${isHi ? ' is-hi' : ''}`}
          aria-selected={isHi}
          aria-disabled={o.disabled ? true : undefined}
          onClick={() => {
            if (!o.disabled) onPick(o.id);
          }}
        >
          {inner}
        </button>
      </li>
    );
  };

  const group = (key: string, label: string, items: PickerOption[], start: number) => (
    <li role="presentation">
      <ul role="group" aria-labelledby={`${listboxId}-${key}`}>
        <li role="presentation" className="ms-opt-group" id={`${listboxId}-${key}`}>
          {label}
        </li>
        {items.map((o, k) => option(o, start + k))}
      </ul>
    </li>
  );

  let list: ReactNode;
  if (cc) {
    const exact = opts.filter((o) => o.kind === 'exact');
    const aliases = opts.filter((o) => o.kind === 'alias');
    list = (
      <>
        {exact.length > 0 && group('exact', 'Exact version', exact, 0)}
        {aliases.length > 0 && group('aliases', 'Aliases', aliases, exact.length)}
      </>
    );
  } else {
    list = opts.map(option);
  }

  return (
    <div className={`ms-picker${cc ? ' ms-picker--cc' : ''}`} id={id} role="dialog" aria-label={dialogLabel(mode, title, taken.size > 0)} onMouseDown={keepFocus}>
      <input
        ref={inputRef}
        type="text"
        className="bf-input ms-picker-input"
        role="combobox"
        aria-expanded="true"
        aria-autocomplete="list"
        aria-controls={listboxId}
        aria-activedescendant={hi >= 0 ? optionId(hi) : undefined}
        aria-describedby={msg ? msgId : undefined}
        aria-label="Search models"
        placeholder={cc ? 'An alias, or a claude-* ID for an exact version' : 'Search the models the gateway serves'}
        value={query}
        onChange={onChange}
        onKeyDown={onKeyDown}
        autoComplete="off"
        spellCheck={false}
      />
      {!cc && opts.length > 0 && (
        <div className="ms-opt-head" aria-hidden="true">
          <span>Model</span>
          <span>Context</span>
          <span>Price per 1M, in / out</span>
        </div>
      )}
      <ul className="ms-opts" role="listbox" id={listboxId} aria-label="Models">
        {list}
      </ul>
      {msg && (
        <p className={`ms-picker-msg${msg.info ? ' ms-picker-msg--info' : ''}`} id={msgId}>
          {msg.node}
        </p>
      )}
      <p className="ms-picker-foot">{footer(mode, channel)}</p>
    </div>
  );
}
