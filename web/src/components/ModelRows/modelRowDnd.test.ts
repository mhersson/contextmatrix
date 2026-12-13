import { describe, it, expect } from 'vitest';
import type { Active, Over } from '@dnd-kit/core';
import { MODEL_ROW_DND_ACCESSIBILITY, modelRowDndAccessibility } from './modelRowDnd';

const items = ['a/one', 'b/two', 'c/three'];
const data = (index: number) => ({ current: { sortable: { containerId: 'coder', index, items } } });
const active = { id: items[0], data: data(0), rect: { current: { initial: null, translated: null } } } as Active;
const over = (index: number) => ({ id: items[index], data: data(index), rect: { width: 0, height: 0, top: 0, left: 0, right: 0, bottom: 0 }, disabled: false }) as Over;
const base = MODEL_ROW_DND_ACCESSIBILITY.announcements;

describe('modelRowDndAccessibility', () => {
  it('drops only the report of the entry over its own place that follows a pick-up', () => {
    const { announcements } = modelRowDndAccessibility();
    expect(announcements.onDragStart({ active })).toBe(base.onDragStart({ active }));
    expect(announcements.onDragOver({ active, over: over(0) })).toBeUndefined();

    expect(announcements.onDragOver({ active, over: over(1) })).toBe(base.onDragOver({ active, over: over(1) }));
    // Moved back to where it started: a real move, so it is read.
    expect(announcements.onDragOver({ active, over: over(0) })).toBe(base.onDragOver({ active, over: over(0) }));
  });

  it('reads the first report after a pick-up when it is another entry', () => {
    const { announcements } = modelRowDndAccessibility();
    announcements.onDragStart({ active });
    expect(announcements.onDragOver({ active, over: over(2) })).toBe(base.onDragOver({ active, over: over(2) }));
  });

  it('each list keeps its own pick-up state', () => {
    const first = modelRowDndAccessibility().announcements;
    const second = modelRowDndAccessibility().announcements;
    first.onDragStart({ active });
    expect(second.onDragOver({ active, over: over(0) })).toBe(base.onDragOver({ active, over: over(0) }));
  });

  it('places a drop at the entry it is over, and at its own place when over none', () => {
    expect(base.onDragEnd({ active, over: over(2) })).toBe(base.onDragEnd({ active: { ...active, data: data(2) } as Active, over: null }));
    expect(base.onDragEnd({ active, over: null })).not.toBe(base.onDragEnd({ active, over: over(2) }));
  });
});
