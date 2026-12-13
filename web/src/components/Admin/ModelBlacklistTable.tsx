import type { CSSProperties, ReactNode } from 'react';
import type { ModelBlacklistEntry } from '../../types';

interface ModelBlacklistTableProps {
  models: ModelBlacklistEntry[];
  loading: boolean;
  error: string | null;
  onDelist: (slug: string) => void;
  /** The "+ Blacklist a model" control, under the table. */
  addControl: ReactNode;
  /** The endpoint channel's label, the one channel the blacklist applies to. */
  channelLabel: string;
  /** The panel title's id; the title takes focus when the add control cannot. */
  titleId: string;
}

function fmtSeen(ts: number): string {
  return ts > 0 ? new Date(ts * 1000).toLocaleString() : ' - ';
}

export function ModelBlacklistTable({ models, loading, error, onDelist, addControl, channelLabel, titleId }: ModelBlacklistTableProps) {
  const meta = loading
    ? 'loading'
    : error
      ? 'unavailable'
      : models.length === 0
        ? 'none blacklisted'
        : `${models.length} blacklisted · skipped wherever a row lists them`;

  return (
    <section className="apd-panel ms-bl" style={{ '--apd-acc': 'var(--red)' } as CSSProperties}>
      <div className="apd-panel-head">
        <h2 className="apd-panel-title" id={titleId} tabIndex={-1}>
          Blacklisted models
        </h2>
        <span className="apd-panel-meta">{meta}</span>
      </div>
      <div className="apd-panel-body">
        {loading ? (
          <div className="apd-panel-empty">Loading…</div>
        ) : error ? (
          <div className="apd-panel-empty tl-error" role="alert">
            {error}
          </div>
        ) : models.length === 0 ? (
          <div className="apd-panel-empty">No models are blacklisted.</div>
        ) : (
          <div className="tl-bl-scroll">
            <table className="tl-bl-table">
              <thead>
                <tr>
                  <th>Model</th>
                  <th>Reason</th>
                  <th>Sample card</th>
                  <th>Reported by</th>
                  <th>First seen</th>
                  <th>Last seen</th>
                  <th aria-label="Actions" />
                </tr>
              </thead>
              <tbody>
                {models.map((m) => (
                  <tr key={m.slug}>
                    <td>
                      <span className="tl-bl-slug">
                        <span className="chip-pill">blacklisted</span>
                        <span className="tl-bl-mono tl-bl-slug-text">{m.slug}</span>
                      </span>
                    </td>
                    <td className="tl-bl-reason">{m.reason}</td>
                    <td className="tl-bl-mono">{m.sample_card || ' - '}</td>
                    <td className="tl-bl-mono">{m.reported_by}</td>
                    <td className="tl-bl-mono">{fmtSeen(m.first_seen)}</td>
                    <td className="tl-bl-mono">{fmtSeen(m.last_seen)}</td>
                    <td className="tl-bl-actions">
                      <button type="button" className="bf-btn-danger bf-btn-sm" aria-label={`Delist ${m.slug}`} onClick={() => onDelist(m.slug)}>
                        Delist
                      </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>
      {addControl}
      <p className="tl-foot">
        Models the agent reported incapable of driving the tool loop, or that were blacklisted by hand. A blacklisted model cannot be added to a row,
        and one already in a row is skipped at run time. Only a card pin overrides the blacklist. The blacklist applies to the {channelLabel} channel
        only. Delisting makes the model usable again on the next run.
      </p>
    </section>
  );
}
