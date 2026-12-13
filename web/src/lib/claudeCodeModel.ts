// A copy of the protocol's selection.ClaudeCodeModelID and of the trimming CM's
// server applies before it, so the picker accepts exactly what a save accepts.

export const CLAUDE_CODE_ALIASES = ['opus', 'sonnet', 'haiku', 'fable'] as const;

export type ClaudeCodeAlias = (typeof CLAUDE_CODE_ALIASES)[number];

const ANTHROPIC_PREFIX = 'anthropic/';
const CLAUDE_PREFIX = 'claude-';
const ID_PATTERN = /^claude-[a-z0-9]+(-[a-z0-9]+)*$/;

// Go's unicode.IsSpace set, all in the BMP. String.prototype.trim differs: it
// trims U+FEFF, which Go keeps, and keeps U+0085, which Go trims.
const GO_SPACES = new Set([
  0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x20, 0x85, 0xa0, 0x1680,
  0x2000, 0x2001, 0x2002, 0x2003, 0x2004, 0x2005, 0x2006, 0x2007, 0x2008, 0x2009, 0x200a,
  0x2028, 0x2029, 0x202f, 0x205f, 0x3000,
]);

/** Trims exactly what Go's strings.TrimSpace trims. */
export function goTrimSpace(s: string): string {
  let start = 0;
  let end = s.length;
  while (start < end && GO_SPACES.has(s.charCodeAt(start))) start++;
  while (end > start && GO_SPACES.has(s.charCodeAt(end - 1))) end--;
  return s.slice(start, end);
}

export function isClaudeCodeAlias(s: string): s is ClaudeCodeAlias {
  return (CLAUDE_CODE_ALIASES as readonly string[]).includes(s);
}

function cutColon(s: string): string {
  const i = s.indexOf(':');
  return i < 0 ? s : s.slice(0, i);
}

/**
 * The name Claude Code runs for a slug, with selection.ClaudeCodeModelID's
 * contract: no trimming or case folding; an alias maps to itself; otherwise one
 * leading "anthropic/" is dropped, "claude-" is required, the first ":" and
 * all after it are cut, and dots become hyphens.
 */
export function claudeCodeModelID(slug: string): { id: string; ok: true } | { ok: false } {
  if (isClaudeCodeAlias(slug)) return { id: slug, ok: true };
  const unprefixed = slug.startsWith(ANTHROPIC_PREFIX) ? slug.slice(ANTHROPIC_PREFIX.length) : slug;
  if (!unprefixed.startsWith(CLAUDE_PREFIX)) return { ok: false };
  const id = CLAUDE_PREFIX + cutColon(unprefixed.slice(CLAUDE_PREFIX.length)).replace(/\./g, '-');
  return ID_PATTERN.test(id) ? { id, ok: true } : { ok: false };
}

/**
 * Why typed text is not a Claude Code model: nothing typed; not an alias or a
 * claude- ID; "claude-" with nothing after it; or a claude- ID in a form the
 * pattern refuses.
 */
export type ClaudeCodeModelError = 'empty' | 'not-claude' | 'incomplete' | 'bad-form';

export type NormalizedClaudeCodeModel =
  | {
      ok: true;
      /** The stored form. */
      id: string;
      kind: 'alias' | 'exact';
      /** What was typed, after dropping "anthropic/" and the ":suffix"; differs from id when dots were turned into hyphens. */
      typed: string;
    }
  | { ok: false; error: ClaudeCodeModelError };

/** The picker's check of typed text: the server's trim, then claudeCodeModelID. */
export function normalizeClaudeCodeModel(input: string): NormalizedClaudeCodeModel {
  const s = goTrimSpace(input);
  if (s === '') return { ok: false, error: 'empty' };
  if (isClaudeCodeAlias(s)) return { ok: true, id: s, kind: 'alias', typed: s };
  const typed = cutColon(s.startsWith(ANTHROPIC_PREFIX) ? s.slice(ANTHROPIC_PREFIX.length) : s);
  if (!typed.startsWith(CLAUDE_PREFIX)) return { ok: false, error: 'not-claude' };
  if (typed === CLAUDE_PREFIX) return { ok: false, error: 'incomplete' };
  const result = claudeCodeModelID(s);
  if (!result.ok) return { ok: false, error: 'bad-form' };
  return { ok: true, id: result.id, kind: 'exact', typed };
}
