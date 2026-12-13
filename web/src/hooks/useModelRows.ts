import { api } from '../api/client';
import type { ModelRowsResponse } from '../types';
import { useAdminResource } from './useAdminResource';

const fetchModelRows = () => api.getModelRows();

export interface ModelRowsState {
  /** null until the first answer. */
  response: ModelRowsResponse | null;
  listError: string | null;
  /** Shows a PUT's answer, which is the GET body. */
  replace: (response: ModelRowsResponse) => void;
}

/** The global model rows (GET /api/admin/model-rows). */
export function useModelRows(): ModelRowsState {
  const { items, setItems, listError } = useAdminResource<ModelRowsResponse | null>(
    fetchModelRows,
    null,
    'Failed to load model rows.',
  );
  return { response: items, listError, replace: setItems };
}
