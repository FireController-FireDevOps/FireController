import { useEffect, useId, useState } from 'react';
import { queryOptions, useQuery } from '@tanstack/react-query';
import { signalFor, useWorkspace } from './workspace';
import { retryOverloaded } from './read-retry';
import { RelativeTime } from './relative-time';

export type HostedAttemptDiagnostic = {
  attempt_id: string;
  pull_number: number;
  head_sha: string;
} & (
  | { state: 'check_observed'; observed_at: string }
  | {
      state:
        | 'not_observed'
        | 'check_evidence_unavailable'
        | 'result_unavailable'
        | 'abandoned_locally'
        | 'closed_by_administrator';
    }
);

// The display consumes the retained timestamp, whether the staged API still
// names it check_observed_at or the composed API already names it observed_at.
type HostedAttemptDisplayRead = Pick<HostedAttemptDiagnostic, 'attempt_id' | 'pull_number' | 'head_sha' | 'state'> & {
  check_observed_at?: string;
  observed_at?: string;
};

export function hostedAttemptDisplayValue(value: HostedAttemptDisplayRead): HostedAttemptDiagnostic {
  const identity = { attempt_id: value.attempt_id, pull_number: value.pull_number, head_sha: value.head_sha };
  if (value.state !== 'check_observed') return { ...identity, state: value.state };
  const observed_at = value.observed_at ?? value.check_observed_at;
  return observed_at
    ? { ...identity, state: 'check_observed', observed_at }
    : { ...identity, state: 'check_evidence_unavailable' };
}

type Attempt = { source: string; channel: string; source_attempt_id: string; head_sha: string };

export function HostedAttemptObservation({ value }: { value: HostedAttemptDiagnostic }) {
  const copy = {
    not_observed: 'No stored Hosted diagnostic is available for this attempt.',
    check_evidence_unavailable: 'No exact observation can be shown for this attempt.',
    result_unavailable: 'A finished result was reported, but findings were not imported.',
    abandoned_locally: 'Abandoned locally. The provider’s current status is unknown.',
    closed_by_administrator: 'Closed by an administrator. This is not a completed review.',
  } as const;
  return (
    <section aria-label="Original Hosted attempt">
      <p>
        Stored attempt head <code>{value.head_sha.slice(0, 12)}</code>
      </p>
      {value.state === 'check_observed' ? (
        <p>
          Provider activity was observed for this attempt <RelativeTime value={value.observed_at} />. This does not
          confirm a review result.
        </p>
      ) : (
        <p>{copy[value.state]}</p>
      )}
    </section>
  );
}

// A new user opening owns a new read, not a cache hit from the last drawer.
export function hostedAttemptReadOptions(
  key: readonly unknown[],
  opening: string,
  request: (signal: AbortSignal) => Promise<HostedAttemptDiagnostic>,
  enabled: boolean,
) {
  return queryOptions({
    queryKey: [...key, opening],
    queryFn: ({ signal }) => request(signal),
    enabled,
    gcTime: 0,
    staleTime: Infinity,
    retry: retryOverloaded,
    retryOnMount: false,
    refetchOnMount: false,
    refetchOnWindowFocus: false,
  });
}

function HostedAttemptDetails({
  number,
  snapshot,
  attempt,
  opening,
}: {
  number: number;
  snapshot: string;
  attempt: Attempt;
  opening: string;
}) {
  const { session, key, fail } = useWorkspace();
  const query = useQuery(
    hostedAttemptReadOptions(
      [
        ...key,
        'reviews',
        snapshot,
        'pull',
        number,
        'selected-hosted-attempt',
        attempt.source_attempt_id,
        attempt.head_sha,
      ],
      opening,
      async (signal) =>
        hostedAttemptDisplayValue(
          await session.api.hostedAttemptDiagnostic(
            number,
            attempt.source_attempt_id,
            attempt.head_sha,
            AbortSignal.any([signalFor(session, signal), session.projectController.signal]),
          ),
        ),
      !session.controller.signal.aborted && !session.projectController.signal.aborted,
    ),
  );
  useEffect(() => {
    if (query.error) fail(query.error);
  }, [fail, query.error]);
  if (session.controller.signal.aborted || session.projectController.signal.aborted) return null;
  if (query.error) return <p role="status">Stored Hosted diagnostics could not be loaded.</p>;
  if (!query.data) return <p role="status">Reading stored Hosted diagnostics…</p>;
  return <HostedAttemptObservation value={query.data} />;
}

export function SelectedHostedAttempt({
  number,
  snapshot,
  attempt,
}: {
  number: number;
  snapshot: string;
  attempt: Attempt;
}) {
  const drawer = useId();
  const [selection, setSelection] = useState({ open: false, generation: 0 });
  const selected = selection.open;
  if (
    attempt.source !== 'native-executor' ||
    attempt.channel !== 'hosted' ||
    !/^review_attempt_[a-f0-9]{32}$/u.test(attempt.source_attempt_id) ||
    !/^[a-f0-9]{40}$/u.test(attempt.head_sha)
  )
    return null;
  return (
    <div>
      <button
        type="button"
        aria-expanded={selected}
        onClick={() =>
          setSelection(({ open, generation }) => ({
            open: !open,
            generation: open ? generation : generation + 1,
          }))
        }
      >
        {selected ? 'Close Hosted diagnostics' : 'Read Hosted diagnostics'}
      </button>
      {selected && (
        <HostedAttemptDetails
          number={number}
          snapshot={snapshot}
          attempt={attempt}
          opening={drawer + ':' + selection.generation}
        />
      )}
    </div>
  );
}
