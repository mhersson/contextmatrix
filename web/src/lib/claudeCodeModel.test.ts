import { describe, it, expect } from 'vitest';
import { CLAUDE_CODE_ALIASES, claudeCodeModelID, goTrimSpace, normalizeClaudeCodeModel } from './claudeCodeModel';

// Copied from the protocol's selection/claudecode_test.go TestClaudeCodeModelID, so the client and the server agree.
const protocolCases: [slug: string, want: string, ok: boolean][] = [
  ['anthropic/claude-opus-5.5', 'claude-opus-5-5', true],
  ['anthropic/claude-sonnet-5-5', 'claude-sonnet-5-5', true],
  ['anthropic/claude-haiku-5.5:thinking', 'claude-haiku-5-5', true],
  ['claude-sonnet-5-5', 'claude-sonnet-5-5', true],
  ['claude-opus-5.5', 'claude-opus-5-5', true],
  ['claude-opus-5-5:thinking', 'claude-opus-5-5', true],
  ['claude-opus-5-5:a:b', 'claude-opus-5-5', true],
  ['anthropic/claude-', '', false],
  ['anthropic/claude-:thinking', '', false],
  ['claude-', '', false],
  ['anthropic/gpt-oss', '', false],
  ['openai/gpt-6', '', false],
  ['z-ai/claude-lookalike', '', false],
  ['Anthropic/Claude-Opus-5.5', '', false],
  ['', '', false],

  ['opus', 'opus', true],
  ['sonnet', 'sonnet', true],
  ['haiku', 'haiku', true],
  ['fable', 'fable', true],
  ['anthropic/opus', '', false],
  ['anthropic/anthropic/claude-opus-5-5', '', false],
  ['Opus', '', false],
  ['opus:thinking', '', false],
  ['default', '', false],
  ['claude-x_y', '', false],
  ['claude--x', '', false],
  ['claude-x-', '', false],
  ['claude-Opus-5', '', false],
  ['claude-opus-5..5', '', false],
  [' claude-opus-5-5', '', false],
];

// Copied from CM's internal/modelrows/modelrows_test.go Normalize cases on the claude_code channel (trim, then the check).
const serverNormalizeCases: [typed: string, want: string, ok: boolean][] = [
  ['opus', 'opus', true],
  ['claude-sonnet-5.5', 'claude-sonnet-5-5', true],
  ['anthropic/claude-opus-5.5:thinking', 'claude-opus-5-5', true],
  ['claude-haiku-5-1', 'claude-haiku-5-1', true],
  ['claude-', '', false],
  ['Opus', '', false],
  ['anthropic/opus', '', false],
  ['claude-opus-4-7[1m]', '', false],
  ['gpt-5', '', false],
  [' Opus ', '', false],
  ['  sonnet ', 'sonnet', true],
  ['\tclaude-sonnet-5.5\n', 'claude-sonnet-5-5', true],
  ['   ', '', false],
];

describe('claudeCodeModelID', () => {
  it.each(protocolCases)('%j gives (%j, %s)', (slug, want, ok) => {
    const got = claudeCodeModelID(slug);
    expect(got.ok).toBe(ok);
    expect(got.ok ? got.id : '').toBe(want);
  });

  it('accepts each alias as itself, in the protocol order', () => {
    expect(CLAUDE_CODE_ALIASES).toEqual(['opus', 'sonnet', 'haiku', 'fable']);
    for (const alias of CLAUDE_CODE_ALIASES) expect(claudeCodeModelID(alias)).toEqual({ id: alias, ok: true });
  });
});

describe('goTrimSpace', () => {
  it.each([
    [' opus', 'opus'],
    ['\t opus \n', 'opus'],
    ['\u0085opus\u0085', 'opus'],
    ['\u00a0\u1680\u2000\u200a\u2028\u2029\u202f\u205f\u3000opus\u3000\v\f\r', 'opus'],
    ['\ufeffopus', '\ufeffopus'],
    ['op us', 'op us'],
    ['  ', ''],
  ])('%j trims to %j', (input, want) => {
    expect(goTrimSpace(input)).toBe(want);
  });

  it("trims exactly Go's unicode.IsSpace code points", () => {
    const goSpaces = [0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x20, 0x85, 0xa0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000];
    for (let c = 0x2000; c <= 0x200a; c++) goSpaces.push(c);
    const trimmed: number[] = [];
    for (let c = 0; c <= 0xffff; c++) {
      if (c >= 0xd800 && c <= 0xdfff) continue;
      const ch = String.fromCharCode(c);
      if (goTrimSpace(ch + 'x' + ch) === 'x') trimmed.push(c);
    }
    expect(trimmed).toEqual(goSpaces.sort((a, b) => a - b));
  });

  it('keeps a long inner run of spaces and trims the ends', () => {
    const inner = 'a' + ' '.repeat(100_000) + 'b';
    expect(goTrimSpace('\u0020\t' + inner + '\u3000')).toBe(inner);
  });
});

describe('normalizeClaudeCodeModel', () => {
  it.each(serverNormalizeCases)('%j gives (%j, %s) as the server stores it', (typed, want, ok) => {
    const got = normalizeClaudeCodeModel(typed);
    expect(got.ok).toBe(ok);
    expect(got.ok ? got.id : '').toBe(want);
  });

  it.each(protocolCases)('agrees with claudeCodeModelID on %j', (slug) => {
    const got = normalizeClaudeCodeModel(slug);
    const want = claudeCodeModelID(goTrimSpace(slug));
    expect(got.ok).toBe(want.ok);
    if (got.ok && want.ok) expect(got.id).toBe(want.id);
  });

  it('keeps the byte-order mark Go keeps, so the alias behind it is refused', () => {
    expect(normalizeClaudeCodeModel('\ufeffopus').ok).toBe(false);
  });

  it('trims U+0085 as Go does, so the alias inside it is accepted', () => {
    expect(normalizeClaudeCodeModel('\u0085opus\u0085')).toEqual({ ok: true, id: 'opus', kind: 'alias', typed: 'opus' });
  });

  it('marks an alias as alias and an ID as exact', () => {
    expect(normalizeClaudeCodeModel(' sonnet\t')).toMatchObject({ ok: true, id: 'sonnet', kind: 'alias' });
    expect(normalizeClaudeCodeModel('claude-opus-5-5')).toMatchObject({ ok: true, id: 'claude-opus-5-5', kind: 'exact' });
  });

  it.each([
    ['claude-sonnet-5.5', 'claude-sonnet-5-5', 'claude-sonnet-5.5'],
    ['anthropic/claude-opus-5.5:thinking', 'claude-opus-5-5', 'claude-opus-5.5'],
    ['claude-opus-5-5', 'claude-opus-5-5', 'claude-opus-5-5'],
    ['claude-haiku-5.1.2', 'claude-haiku-5-1-2', 'claude-haiku-5.1.2'],
  ])('%j gives id %j typed as %j', (input, id, typed) => {
    expect(normalizeClaudeCodeModel(input)).toEqual({ ok: true, id, kind: 'exact', typed });
  });

  it.each([
    ['', 'empty'],
    [' \t ', 'empty'],
    ['op', 'not-claude'],
    ['Opus', 'not-claude'],
    ['anthropic/opus', 'not-claude'],
    ['openai/gpt-6', 'not-claude'],
    ['Claude-opus-5', 'not-claude'],
    ['anthropic/anthropic/claude-opus-5-5', 'not-claude'],
    ['claude-', 'incomplete'],
    ['claude-:thinking', 'incomplete'],
    ['anthropic/claude-', 'incomplete'],
    ['claude-Opus-5', 'bad-form'],
    ['claude-x_y', 'bad-form'],
    ['claude--x', 'bad-form'],
    ['claude-x-', 'bad-form'],
    ['claude-opus-5..5', 'bad-form'],
    ['claude-opus-4-7[1m]', 'bad-form'],
  ])('%j is refused as %s', (input, error) => {
    expect(normalizeClaudeCodeModel(input)).toEqual({ ok: false, error });
  });
});
