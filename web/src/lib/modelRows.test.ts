import { describe, it, expect } from 'vitest';
import { channelDefaultModel, hasNoRows, isSingleModelRow, rowsToSave, sameRows } from './modelRows';
import type { ModelRowsDefaults } from '../types';

describe('rowsToSave', () => {
  it('keeps every role with a model, in role order, and drops empty rows', () => {
    expect(rowsToSave('endpoint', { reviewer: { models: ['b/two'] }, orchestrator: { models: [] }, coder: { models: ['a/one', 'c/three'] } })).toEqual({
      coder: { models: ['a/one', 'c/three'] },
      reviewer: { models: ['b/two'] },
    });
  });

  it('sends effort on Claude Code only, and only when set', () => {
    expect(rowsToSave('claude_code', { orchestrator: { models: ['opus'], effort: 'high' }, coder: { models: ['sonnet'] } })).toEqual({
      orchestrator: { models: ['opus'], effort: 'high' },
      coder: { models: ['sonnet'] },
    });
    expect(rowsToSave('endpoint', { coder: { models: ['a/one'], effort: 'high' } })).toEqual({ coder: { models: ['a/one'] } });
  });
});

describe('sameRows', () => {
  it('treats an empty row, with or without effort, as no row', () => {
    expect(sameRows('claude_code', { coder: { models: [], effort: 'low' } }, {})).toBe(true);
  });

  it('tells a reorder and an effort change apart from the saved rows', () => {
    const saved = { coder: { models: ['sonnet', 'opus'] } };
    expect(sameRows('claude_code', { coder: { models: ['opus', 'sonnet'] } }, saved)).toBe(false);
    expect(sameRows('claude_code', { coder: { models: ['sonnet', 'opus'], effort: 'max' } }, saved)).toBe(false);
    expect(sameRows('claude_code', { coder: { models: ['sonnet', 'opus'] } }, saved)).toBe(true);
  });
});

describe('hasNoRows', () => {
  it('is true only when no role holds a model', () => {
    expect(hasNoRows({})).toBe(true);
    expect(hasNoRows({ coder: { models: [] } })).toBe(true);
    expect(hasNoRows({ reviewer: { models: ['a/one'] } })).toBe(false);
  });
});

describe('channelDefaultModel and isSingleModelRow', () => {
  const defaults: ModelRowsDefaults = { endpoint: { model: 'a/one' }, claude_code: { model: 'claude-sonnet-5-5', effort: '' } };

  it('reads each channel its own default', () => {
    expect(channelDefaultModel(defaults, 'endpoint')).toBe('a/one');
    expect(channelDefaultModel(defaults, 'claude_code')).toBe('claude-sonnet-5-5');
  });

  it('marks only the Claude Code orchestrator as one model', () => {
    expect(isSingleModelRow('claude_code', 'orchestrator')).toBe(true);
    expect(isSingleModelRow('endpoint', 'orchestrator')).toBe(false);
    expect(isSingleModelRow('claude_code', 'coder')).toBe(false);
  });
});
