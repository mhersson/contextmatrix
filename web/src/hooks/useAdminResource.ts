import { useCallback, useEffect, useRef, useState } from 'react';
import { errorMessage } from '../lib/errors';

interface AdminResource<T> {
  items: T;
  /**
   * Replaces the items, for a mutation whose answer is the resource itself. A
   * refetch or refresh already in flight then leaves the items as set here.
   */
  setItems: (items: T) => void;
  loading: boolean;
  listError: string | null;
  actionError: string | null;
  setActionError: (message: string | null) => void;
  refetch: () => Promise<void>;
  act: (fn: () => Promise<unknown>, failMessage: string) => Promise<void>;
  /**
   * Re-reads the resource after a mutation made elsewhere. Unlike refetch,
   * a failure keeps the loaded items on screen and reports through
   * actionError rather than replacing the view with listError.
   */
  refresh: (failMessage: string) => Promise<void>;
}

/**
 * Fetch/refetch/action plumbing shared by the admin CRUD pages: mount-only
 * load, separate list vs action errors, and act() for the common
 * mutate-then-refetch shape. Bespoke actions (busy flags, modal-scoped
 * errors, deliberate no-refetch) stay in the pages and use setActionError
 * directly. `fetcher` must be referentially stable - a module-level wrapper
 * around the api method - or the mount effect refires on every render.
 */
export function useAdminResource<T>(
  fetcher: () => Promise<T>,
  initial: T,
  loadFailMessage: string,
): AdminResource<T> {
  const [items, setItems] = useState<T>(initial);
  const [loading, setLoading] = useState(true);
  const [listError, setListError] = useState<string | null>(null);
  const [actionError, setActionError] = useState<string | null>(null);
  // Bumped by replaceItems: a fetch that started before it answers with older data.
  const replacedRef = useRef(0);
  // Bumped by every fetch: only the newest one may write, whichever answers last.
  const seqRef = useRef(0);

  const replaceItems = useCallback((next: T) => {
    replacedRef.current++;
    setItems(next);
  }, []);

  const refetch = useCallback(async () => {
    const seq = ++seqRef.current;
    const replaced = replacedRef.current;
    const current = () => seq === seqRef.current && replaced === replacedRef.current;
    try {
      const result = await fetcher();
      if (!current()) return;
      setItems(result);
      setListError(null);
    } catch (err) {
      if (!current()) return;
      setListError(errorMessage(err, loadFailMessage));
    } finally {
      // A newer fetch ends the loading state itself.
      if (seq === seqRef.current) setLoading(false);
    }
  }, [fetcher, loadFailMessage]);

  // Mount-only fetch, delegated to refetch (also reused after mutations).
  // setState-in-effect is intentional: this effect's whole purpose is to
  // trigger the initial load.
  useEffect(() => {
    // eslint-disable-next-line react-hooks/set-state-in-effect
    void refetch();
  }, [refetch]);

  const act = useCallback(
    async (fn: () => Promise<unknown>, failMessage: string) => {
      setActionError(null);
      try {
        await fn();
        await refetch();
      } catch (err) {
        setActionError(errorMessage(err, failMessage));
      }
    },
    [refetch],
  );

  const refresh = useCallback(
    async (failMessage: string) => {
      const seq = ++seqRef.current;
      const replaced = replacedRef.current;
      const current = () => seq === seqRef.current && replaced === replacedRef.current;
      try {
        const result = await fetcher();
        if (current()) setItems(result);
      } catch (err) {
        if (current()) setActionError(errorMessage(err, failMessage));
      } finally {
        if (seq === seqRef.current) setLoading(false);
      }
    },
    [fetcher],
  );

  return { items, setItems: replaceItems, loading, listError, actionError, setActionError, refetch, act, refresh };
}
