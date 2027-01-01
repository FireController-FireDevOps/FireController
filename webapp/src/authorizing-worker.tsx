import { TryAgain } from './recovery-notice';
import { LoadMore, usePages } from './paged-read';
import { retryOverloaded } from './read-retry';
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
  const workers = usePages({
    queryKey: [...key, 'scheduling-workers'],
    read: (cursor, signal) =>
      session.api.workers({ limit: 100, ...(cursor ? { cursor } : {}) }, signalFor(session, signal)),
    enabled: load,
    staleTime: 30_000,
    retry: retryOverloaded,
  });
  const choices = workers.data?.items.filter((item) => !item.retired) ?? [];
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
      {workers.isPending && load && <small>Loading workers…</small>}
      {workers.error && !workers.data && (
        <p role="alert">
          Active workers could not be loaded. <TryAgain onClick={() => void workers.refetch()} />
        </p>
      )}
      <LoadMore read={workers} label="workers" />
    </>
  );
}
