import { useCallback, useState } from 'react';

export interface Announcement {
  text: string;
  /** Changes on every announcement: render the text in an element keyed by it, so a repeat is read again. */
  seq: number;
}

export interface Announcer {
  announcement: Announcement;
  announce: (text: string) => void;
}

/** The text of one page-wide assertive live region, for its components to announce through. */
export function useAnnouncer(): Announcer {
  const [announcement, setAnnouncement] = useState<Announcement>({ text: '', seq: 0 });
  const announce = useCallback((text: string) => setAnnouncement((a) => ({ text, seq: a.seq + 1 })), []);
  return { announcement, announce };
}
