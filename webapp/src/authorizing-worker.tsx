import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { retryOverloaded } from './read-retry';
import type { Worker } from './types';
import { signalFor, useWorkspace } from './workspace';

/** Picks the active worker that automatic reviews are started as. */
export function AuthorizingWorker({
  value,
  change,
  disabled,
  load = true,
}: {
  value: string;
  change(worker: string): void;
  disabled: boolean;
  /** False puts off reading the workers, for an editor that is still closed. */
  load?: boolean;
}) {
  const { session, key } = useWorkspace();
  const [cursor, setCursor] = useState('');
  const [loaded, setLoaded] = useState<Worker[]>([]);
  const workers = useQuery({
    queryKey: [...key, 'scheduling-workers', cursor],
    queryFn: ({ signal }) =>
      session.api.workers({ limit: 100, ...(cursor ? { cursor } : {}) }, signalFor(session, signal)),
    enabled: load,
    staleTime: 30_000,
    retry: retryOverloaded,
  });
  const choices = [...loaded, ...(workers.data?.items ?? [])].filter(
    (item, index, items) => !item.retired && items.findIndex((other) => other.id === item.id) === index,
  );
  return (
    <>
      <label>
        Authorizing worker
        <select
          aria-label="Authorizing worker"
          value={value}
          disabled={disabled}
          required
          onChange={(event) => change(event.target.value)}
        >
          <option value="">Choose an active worker</option>
          {choices.map((item) => (
            <option key={item.id} value={item.id}>
              {item.name}
            </option>
          ))}
        </select>
      </label>
      {workers.isFetching && <small>Loading workers…</small>}
      {workers.error && (
        <p role="alert">
          Active workers could not be loaded.{' '}
          <button type="button" onClick={() => void workers.refetch()}>
            Retry workers
          </button>
        </p>
      )}
      {workers.data?.has_more && (
        <button
          type="button"
          disabled={workers.isFetching}
          onClick={() => {
            setLoaded(choices);
            setCursor(workers.data?.cursor ?? '');
          }}
        >
          Load more workers
        </button>
      )}
    </>
  );
}
