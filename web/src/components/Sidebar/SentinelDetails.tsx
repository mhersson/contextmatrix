import { Link } from 'react-router';
import { spendLine, spendNote, stripText, windowLines } from '../../lib/sentinel';
import type { SentinelStatus } from '../../types';
import { CapNote } from '../CapNote';

/** Popover body: state, spend (with the cap note) or windows by channel, the day's heals and, for admins, the settings link. */
export function SentinelDetails({ status, isAdmin }: { status: SentinelStatus; isAdmin: boolean }) {
  const lines = status.mode === 'claude_code' ? windowLines(status) : status.mode === 'endpoint' ? [spendLine(status)] : [];
  const note = status.mode === 'endpoint' ? spendNote(status) : null;
  return (
    <>
      <p className="llm-line">
        <b>Sentinel</b> {stripText(status)}
      </p>
      {lines.map((line) => (
        <p key={line} className="llm-line">
          {line}
        </p>
      ))}
      {note && <CapNote />}
      <p className="llm-line">
        <b>{status.healed_today}</b> {status.healed_today === 1 ? 'card' : 'cards'} healed today
      </p>
      {isAdmin && (
        <Link to="/admin/sentinel" className="llm-line">
          Sentinel settings
        </Link>
      )}
    </>
  );
}
