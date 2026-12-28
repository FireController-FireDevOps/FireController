import { useState } from 'react';
import { exactTime, UpcomingTime, useMinuteRefresh } from './relative-time';
import { useQuery } from '@tanstack/react-query';
import { refreshEvery, retryOverloaded } from './read-retry';
import { useWorkspace } from './workspace';

/** Hover for the local clock time, or tap on a phone. */
export function ResetTime({ seconds }: { seconds: number }) {
  const [expanded, setExpanded] = useState(false);
  return (
    <>
      <button
        type="button"
        className="text-button"
        aria-expanded={expanded}
        onClick={() => setExpanded((value) => !value)}
      >
        <UpcomingTime value={new Date(seconds * 1000).toISOString()} />
      </button>
      {expanded && <span> ({exactTime(seconds * 1000)})</span>}
    </>
  );
}

export function CodexWaitText({ until, expected }: { until?: number; expected?: number }) {
  useMinuteRefresh(!!until);
  if (!until || until <= Date.now() / 1000) return null;
  return (
    <p className="notice" role="status">
      <strong>Codex is out of usage.</strong>{' '}
      {expected ? (
        <>
          Expected back <ResetTime seconds={expected} />.{' '}
        </>
      ) : null}
      Your message waits in the inbox. The worker will wake when usage returns.
    </p>
  );
}

/** The computers this project's agents run on. Any reader of the project sees them. */
export function useComputers() {
  const { session } = useWorkspace();
  return useQuery({
    enabled: !session.visitor,
    queryKey: ['fc', session.nonce, session.instanceId, session.project.id, 'computers'],
    queryFn: ({ signal }) => session.api.computers(signal),
    staleTime: 30000,
    refetchInterval: refreshEvery(60000),
    retry: retryOverloaded,
  });
}

export function CodexWait({ worker }: { worker: string }) {
  const query = useComputers();
  const computer = query.data?.items.find((item) => item.waiting_workers?.includes(worker));
  return !query.error && computer?.codex?.held ? (
    <CodexWaitText until={computer.hold_until} expected={computer.codex.expected} />
  ) : null;
}
