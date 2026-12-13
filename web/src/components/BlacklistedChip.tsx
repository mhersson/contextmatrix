/**
 * Marks a blacklisted model wherever a model is listed. Role pickers (the
 * Model selection page and the project Models tab) refuse a blacklisted
 * model; card pin pickers accept one, since a card pin overrides the
 * blacklist. The chip itself never disables anything.
 */
export function BlacklistedChip() {
  return (
    <span
      className="chip-pill"
      title="Blacklisted; a card pin overrides the blacklist"
      style={{
        background: 'color-mix(in oklab, var(--bg-red) 70%, transparent)',
        color: 'var(--red)',
        border: '1px solid color-mix(in oklab, var(--red) 30%, transparent)',
        fontSize: '10px',
        padding: '1px 6px',
        flexShrink: 0,
      }}
    >
      blacklisted
    </span>
  );
}
