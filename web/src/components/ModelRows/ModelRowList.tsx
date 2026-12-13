import { useEffect, useRef, useState } from 'react';
import type { CSSProperties, ReactNode } from 'react';
import { closestCenter, DndContext, KeyboardSensor, PointerSensor, TouchSensor, useSensor, useSensors } from '@dnd-kit/core';
import type { DragEndEvent, Modifier } from '@dnd-kit/core';
import { arrayMove, SortableContext, sortableKeyboardCoordinates, useSortable, verticalListSortingStrategy } from '@dnd-kit/sortable';
import { CSS } from '@dnd-kit/utilities';
import { isClaudeCodeAlias } from '../../lib/claudeCodeModel';
import { formatContextWindow, formatModelPrice } from '../../lib/modelPrice';
import type { ChannelModel, LLMChannel } from '../../types';
import { isTouchDevice } from '../../utils/isTouchDevice';
import { BlacklistedChip } from '../BlacklistedChip';
import { modelRowDndAccessibility } from './modelRowDnd';

/** Why the agent skips an entry at run time; one flag per entry. */
type RowFlag = { kind: 'bl'; reason: string } | { kind: 'gone' } | null;

/**
 * Endpoint entries only. A blacklisted entry wins over a not-served one, and
 * not served needs the gateway's list: with it unavailable nothing is.
 */
function flagOf(channel: LLMChannel, id: string, endpointModels: ReadonlyMap<string, ChannelModel> | null, blacklist: ReadonlyMap<string, string>): RowFlag {
  if (channel !== 'endpoint') return null;
  const reason = blacklist.get(id);
  if (reason !== undefined) return { kind: 'bl', reason };
  if (endpointModels !== null && !endpointModels.has(id)) return { kind: 'gone' };
  return null;
}

const verticalOnly: Modifier = ({ transform }) => ({ ...transform, x: 0 });
const VERTICAL = [verticalOnly];

function GripIcon() {
  return (
    <svg width="10" height="16" viewBox="0 0 10 16" aria-hidden="true">
      <g fill="currentColor">
        <circle cx="2.5" cy="3" r="1.4" />
        <circle cx="7.5" cy="3" r="1.4" />
        <circle cx="2.5" cy="8" r="1.4" />
        <circle cx="7.5" cy="8" r="1.4" />
        <circle cx="2.5" cy="13" r="1.4" />
        <circle cx="7.5" cy="13" r="1.4" />
      </g>
    </svg>
  );
}

function RemoveIcon() {
  return (
    <svg width="12" height="12" viewBox="0 0 12 12" aria-hidden="true">
      <path d="M3 3l6 6M9 3l-6 6" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" />
    </svg>
  );
}

interface RowEntryProps {
  channel: LLMChannel;
  id: string;
  /** The role's title, for the labels. */
  title: string;
  flag: RowFlag;
  /** The entry on the endpoint's list, when the list holds it. */
  listed: ChannelModel | undefined;
  /** Absent on a row that cannot be edited here: no remove button. */
  onRemove?: () => void;
}

interface ModelRowViewProps extends RowEntryProps {
  /** 1-based; null in the one-model slot. */
  position: number | null;
  /** The grip, or an empty cell. */
  grip: ReactNode;
  rowRef?: (el: HTMLLIElement | null) => void;
  style?: CSSProperties;
  dragging?: boolean;
}

function ModelRowView({ channel, id, title, flag, listed, onRemove, position, grip, rowRef, style, dragging = false }: ModelRowViewProps) {
  const price = listed ? formatModelPrice(listed) : null;
  const cls = ['ms-row'];
  if (flag?.kind === 'bl') cls.push('ms-row--flag-bl');
  if (flag?.kind === 'gone') cls.push('ms-row--flag-gone');
  if (dragging) cls.push('is-dragging');
  return (
    <li ref={rowRef} className={cls.join(' ')} style={style}>
      {grip}
      <span className="ms-pos">{position ?? ''}</span>
      <span className="ms-model">
        <span className="ms-id">{id}</span>
        {flag?.kind === 'bl' && <BlacklistedChip />}
        {flag?.kind === 'gone' && <span className="chip-pill ms-chip-gone">not served</span>}
        {channel === 'claude_code' && <span className="chip-pill ms-kind">{isClaudeCodeAlias(id) ? 'alias' : 'exact version'}</span>}
        {flag && (
          <span className="ms-flag-line">
            <b>Skipped at run time.</b> {flag.kind === 'bl' ? `Blacklist reason: ${flag.reason}.` : 'The gateway no longer serves this model.'}
          </span>
        )}
      </span>
      {channel === 'endpoint' ? (
        <>
          <span className="ms-ctx">{listed ? formatContextWindow(listed.max_tokens) : '-'}</span>
          <span className="ms-price">{listed ? (price ?? <span className="ms-noprice">no price</span>) : '-'}</span>
        </>
      ) : (
        <span />
      )}
      <span className="ms-row-actions">
        {onRemove && (
          <button type="button" className="ms-icon-btn ms-icon-btn--remove" aria-label={`Remove ${id} from ${title}`} onClick={onRemove}>
            <RemoveIcon />
          </button>
        )}
      </span>
    </li>
  );
}

function SortableModelRow({ count, disabled, ...entry }: RowEntryProps & { count: number; disabled: boolean }) {
  // A disabled fieldset disables the grip button but not dnd-kit's pointer listeners, so the sortable is disabled too.
  const { attributes, listeners, setNodeRef, setActivatorNodeRef, transform, transition, isDragging, newIndex } = useSortable({ id: entry.id, disabled });
  // Where the entry lands if dropped now, so the positions read 1 to N down the list during a move too.
  const position = newIndex + 1;
  const grip = (
    <button
      type="button"
      ref={setActivatorNodeRef}
      className="ms-grip"
      {...attributes}
      {...listeners}
      aria-label={`Reorder ${entry.id}, position ${position} of ${count}`}
    >
      <GripIcon />
    </button>
  );
  return (
    <ModelRowView
      {...entry}
      position={position}
      grip={grip}
      rowRef={setNodeRef}
      style={{ transform: CSS.Translate.toString(transform), transition }}
      dragging={isDragging}
    />
  );
}

interface ModelRowListProps {
  channel: LLMChannel;
  title: string;
  models: string[];
  /** The one-model slot: no grip and no position. */
  single: boolean;
  /** False for a row shown but not edited here: no grips and no remove buttons. */
  editable?: boolean;
  /** For read-only viewers: the grips cannot lift an entry. */
  disabled?: boolean;
  /** The endpoint's model list by ID; null while it loads or when it is unavailable. */
  endpointModels: ReadonlyMap<string, ChannelModel> | null;
  /** Blacklist reasons by model ID. */
  blacklist: ReadonlyMap<string, string>;
  onReorder: (models: string[]) => void;
  onRemove: (index: number) => void;
}

/**
 * A role's models in order, each with its run-time flag and, when the row is
 * editable, a remove button. Outside the one-model slot each entry of an
 * editable row has a grip that reorders it: a pointer drag, or the keyboard
 * through dnd-kit's stock keyboard sensor.
 */
export function ModelRowList({
  channel,
  title,
  models,
  single,
  editable = true,
  disabled = false,
  endpointModels,
  blacklist,
  onReorder,
  onRemove,
}: ModelRowListProps) {
  // The board's sensors (web/AGENTS.md), plus the keyboard: every hook runs, isTouchDevice picks the pointer-style one.
  const pointerSensor = useSensor(PointerSensor, { activationConstraint: { distance: 5 } });
  const touchSensor = useSensor(TouchSensor, { activationConstraint: { delay: 250, tolerance: 5 } });
  const keyboardSensor = useSensor(KeyboardSensor, { coordinateGetter: sortableKeyboardCoordinates });
  const sensors = useSensors(isTouchDevice() ? touchSensor : pointerSensor, keyboardSensor);
  const [accessibility] = useState(modelRowDndAccessibility);
  // dnd-kit keeps a lifted entry's keyboard listener after its list unmounts
  // (a channel tab switch); a drop from there must not reach the hidden draft.
  const mounted = useRef(false);
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);

  const entry = (id: string, i: number): RowEntryProps => ({
    channel,
    id,
    title,
    flag: flagOf(channel, id, endpointModels, blacklist),
    listed: channel === 'endpoint' ? endpointModels?.get(id) : undefined,
    onRemove: editable ? () => onRemove(i) : undefined,
  });

  if (single) {
    return (
      <ul className="ms-list" aria-label={`${title} model`}>
        {models.map((id, i) => (
          <ModelRowView key={id} {...entry(id, i)} position={null} grip={<span />} />
        ))}
      </ul>
    );
  }

  if (!editable) {
    return (
      <ol className="ms-list" aria-label={`${title} models, in order`}>
        {models.map((id, i) => (
          <ModelRowView key={id} {...entry(id, i)} position={i + 1} grip={<span />} />
        ))}
      </ol>
    );
  }

  const onDragEnd = ({ active, over }: DragEndEvent) => {
    if (!mounted.current || !over || active.id === over.id) return;
    const from = models.indexOf(String(active.id));
    const to = models.indexOf(String(over.id));
    // The entry can have left the row while it was lifted.
    if (from < 0 || to < 0) return;
    onReorder(arrayMove(models, from, to));
  };

  return (
    <DndContext sensors={sensors} collisionDetection={closestCenter} modifiers={VERTICAL} accessibility={accessibility} onDragEnd={onDragEnd}>
      <SortableContext items={models} strategy={verticalListSortingStrategy}>
        <ol className="ms-list" aria-label={`${title} models, in order`}>
          {models.map((id, i) => (
            <SortableModelRow key={id} {...entry(id, i)} count={models.length} disabled={disabled} />
          ))}
        </ol>
      </SortableContext>
    </DndContext>
  );
}
