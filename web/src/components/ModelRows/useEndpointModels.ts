import { useMemo } from 'react';
import { useChannelModels } from '../../hooks/useChannelModels';
import type { ChannelModel, ChannelModelList } from '../../types';

export interface EndpointModels {
  /** null without the endpoint channel, and while the first answer loads. */
  list: ChannelModelList | null;
  /** Refetches the list for every consumer. */
  refresh: () => void;
  /** The list by ID while it is available; null while it loads or is unavailable. */
  byId: ReadonlyMap<string, ChannelModel> | null;
  /** What a picker offers: the list's models once it is available, else none. */
  pickable: readonly ChannelModel[];
  /** Why adding waits, once the list answered unavailable. */
  downReason: string | undefined;
  /** Blacklist reasons from the list's own entries, which any session may read. */
  blacklist: ReadonlyMap<string, string>;
}

const NO_MODELS: readonly ChannelModel[] = [];

/** The endpoint channel's model list (GET /api/models?channel=endpoint) as the row editors read it; none while not listed. */
export function useEndpointModels(listed: boolean): EndpointModels {
  const { list, refresh } = useChannelModels(listed ? 'endpoint' : null);
  const available = list?.available === true;
  const byId = useMemo(() => (list?.available ? new Map(list.models.map((m) => [m.id, m])) : null), [list]);
  const blacklist = useMemo(
    () => new Map((list?.models ?? []).filter((m) => m.blacklisted).map((m) => [m.id, m.blacklist_reason ?? ''])),
    [list],
  );
  return {
    list,
    refresh,
    byId,
    pickable: available && list ? list.models : NO_MODELS,
    downReason: list?.available === false ? "Needs the gateway's model list." : undefined,
    blacklist,
  };
}
