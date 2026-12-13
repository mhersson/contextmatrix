import { api } from '../api/client';
import type { ModelRowsResponse } from '../types';
import { useAdminResource } from './useAdminResource';

const fetchModelRows = () => api.getModelRows();

export interface ModelRowsState {
  /** null until the first answer. */
  response: ModelRowsResponse | null;
  loading: boolean;
  listError: string | null;
  /** Shows a PUT's answer, which is the GET body. */
  replace: (response: ModelRowsResponse) => void;
  refetch: () => Promise<void>;
}

/** The global model rows (GET /api/admin/model-rows). */
export function useModelRows(): ModelRowsState {
  const { items, setItems, loading, listError, refetch } = useAdminResource<ModelRowsResponse | null>(
    fetchModelRows,
    null,
    'Failed to load model rows.',
  );
  return { response: items, loading, listError, replace: setItems, refetch };
}
