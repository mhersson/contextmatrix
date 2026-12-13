import { describe, it, expect } from 'vitest';
import { activeChannel, channelDefaultModel, hasNoRows, isSingleModelRow, rowsToSave, sameProjectRows, sameRows, shownChannel } from './modelRows';
import type { LLMChannelView, ModelRowsDefaults } from '../types';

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

describe('sameProjectRows', () => {
  it('tells a role with a project row but no model from a role with no project row', () => {
    expect(sameProjectRows('endpoint', { coder: { models: [] } }, {})).toBe(false);
    expect(sameRows('endpoint', { coder: { models: [] } }, {})).toBe(true);
  });

  it('is true for the same roles saving the same, and false for a reorder', () => {
    const saved = { coder: { models: ['a/one', 'b/two'] } };
    expect(sameProjectRows('endpoint', { coder: { models: ['a/one', 'b/two'] } }, saved)).toBe(true);
    expect(sameProjectRows('endpoint', { coder: { models: ['b/two', 'a/one'] } }, saved)).toBe(false);
    expect(sameProjectRows('claude_code', { coder: { models: ['sonnet'], effort: 'low' } }, { coder: { models: ['sonnet'] } })).toBe(false);
  });
});

describe('activeChannel and shownChannel', () => {
  const view = (mode: LLMChannelView['mode']) => ({ mode }) as LLMChannelView;

  it('takes a lone channel whatever the mode, else the mode once the view answers', () => {
    expect(activeChannel(['endpoint'], view('claude_code'))).toBe('endpoint');
    expect(activeChannel(['endpoint', 'claude_code'], view('claude_code'))).toBe('claude_code');
    expect(activeChannel(['endpoint', 'claude_code'], null)).toBeNull();
  });

  it('shows the picked channel, else the active one, else the first listed', () => {
    expect(shownChannel(['endpoint', 'claude_code'], 'endpoint', 'claude_code')).toBe('endpoint');
    expect(shownChannel(['endpoint'], 'claude_code', 'endpoint')).toBe('endpoint');
    expect(shownChannel(['endpoint', 'claude_code'], null, 'claude_code')).toBe('claude_code');
    expect(shownChannel(['endpoint', 'claude_code'], null, null)).toBe('endpoint');
    expect(shownChannel([], null, null)).toBeNull();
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
