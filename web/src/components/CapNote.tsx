import { CAP_NOTE } from '../lib/sentinel';

/** The line a Sentinel row or the daily line carries when usage had no price, which the cost cap could not count. */
export function CapNote() {
  return (
    <p className="snt-cap-note" data-testid="sentinel-cap-note">
      {CAP_NOTE}
    </p>
  );
}
