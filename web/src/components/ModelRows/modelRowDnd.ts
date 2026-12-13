import type { Active, Announcements, Over, ScreenReaderInstructions } from '@dnd-kit/core';
import { hasSortableData } from '@dnd-kit/sortable';

/** "<n> of <N>" for a row entry, from the sortable data dnd-kit keeps on it. */
function place(entry: Active | Over): string {
  if (!hasSortableData(entry)) return '';
  const { index, items } = entry.data.current.sortable;
  return `${index + 1} of ${items.length}`;
}

/** The grips' instructions and what dnd-kit's live region reads while an entry of a model row moves. */
export const MODEL_ROW_DND_ACCESSIBILITY: { screenReaderInstructions: ScreenReaderInstructions; announcements: Announcements } = {
  screenReaderInstructions: {
    draggable: 'Press Space or Enter to lift, the arrow keys to move, Space or Enter to drop, Escape to cancel.',
  },
  announcements: {
    onDragStart: ({ active }) => `Picked up ${active.id}, position ${place(active)}. Use the arrow keys to move, Space to drop, Escape to cancel.`,
    onDragOver: ({ active, over }) => (over ? `${active.id} moved to position ${place(over)}.` : undefined),
    onDragEnd: ({ active, over }) => `Dropped ${active.id} at position ${place(over ?? active)}.`,
    onDragCancel: ({ active }) => `Cancelled. ${active.id} is back at position ${place(active)}.`,
  },
};

/**
 * The accessibility prop for one row's list. Right after a pick-up dnd-kit
 * reports the entry as over its own place; that report is dropped, as
 * dnd-kit's docs advise, so it does not cut the pick-up announcement off.
 */
export function modelRowDndAccessibility(): typeof MODEL_ROW_DND_ACCESSIBILITY {
  const base = MODEL_ROW_DND_ACCESSIBILITY.announcements;
  let justPicked = false;
  return {
    screenReaderInstructions: MODEL_ROW_DND_ACCESSIBILITY.screenReaderInstructions,
    announcements: {
      ...base,
      onDragStart: (args) => {
        justPicked = true;
        return base.onDragStart(args);
      },
      onDragOver: (args) => {
        const echo = justPicked && args.over?.id === args.active.id;
        justPicked = false;
        return echo ? undefined : base.onDragOver(args);
      },
    },
  };
}
