import type { Station } from './types';
import { useCallback, useEffect, useState } from 'react';
import { isSyntheticDemo } from './syntheticDemo';
import { getPatchDashboard, getStationData } from './api';

function usePolling<T>(load: () => Promise<T>) {
  const [state, setState] = useState<{ data: T | null; error: string | null; loading: boolean }>({
    data: null,
    error: null,
    loading: true,
  });
  const refresh = useCallback(async () => {
    try {
      const data = await load();
      setState({ data, error: null, loading: false });
    } catch (error) {
      setState({
        data: null,
        error: error instanceof Error ? error.message : String(error),
        loading: false,
      });
    }
  }, [load]);
  useEffect(() => {
    const initial = setTimeout(() => void refresh(), 0);
    const timer = setInterval(() => void refresh(), isSyntheticDemo ? 2000 : 10000);
    return () => {
      clearTimeout(initial);
      clearInterval(timer);
    };
  }, [refresh]);
  return { ...state, refresh };
}

export function useStationData(station: Station) {
  const load = useCallback(() => getStationData(station), [station]);
  return usePolling(load);
}

export function usePatchData() {
  const load = useCallback(() => getPatchDashboard(), []);
  return usePolling(load);
}
