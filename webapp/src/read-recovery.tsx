import { useEffect, useState } from 'react';
import { useQueryClient, type Query } from '@tanstack/react-query';
import { isRecoverableRead } from './read-retry';

const staleAfter = 120_000;

export function staleRead(query: Pick<Query, 'state'>, now: number) {
  const { data, dataUpdatedAt, error } = query.state;
  return data !== undefined && isRecoverableRead(error) && now - dataUpdatedAt >= staleAfter;
}

// The query client owns retries. The workspace only needs a timer when
// a failed read still has useful content and is about to cross the age limit.
export function StaleReadNotice({ scope }: { scope: readonly string[] }) {
  const client = useQueryClient();
  const [stale, setStale] = useState(false);
  useEffect(() => {
    const cache = client.getQueryCache();
    let timer: number | undefined;
    let watching = false;
    const check = () => {
      window.clearTimeout(timer);
      const failed = cache.findAll({
        queryKey: scope,
        type: 'active',
        predicate: (q) => q.state.data !== undefined && isRecoverableRead(q.state.error),
      });
      watching = failed.length > 0;
      const now = Date.now();
      const visible = failed.some((q) => staleRead(q, now));
      setStale(visible);
      if (watching && !visible) {
        const oldest = Math.min(...failed.map((q) => q.state.dataUpdatedAt));
        timer = window.setTimeout(check, oldest + staleAfter - now);
      }
    };
    const unsubscribe = cache.subscribe((event) => {
      if (!watching && !event.query.state.error) return;
      if (
        event.type === 'removed' ||
        event.type === 'observerAdded' ||
        event.type === 'observerRemoved' ||
        (event.type === 'updated' && (event.action.type === 'success' || event.action.type === 'error'))
      )
        check();
    });
    check();
    return () => {
      unsubscribe();
      window.clearTimeout(timer);
    };
  }, [client, scope]);
  return stale ? (
    <p className="empty-line" role="status">
      Some information may be out of date. We’ll keep trying.
    </p>
  ) : null;
}
