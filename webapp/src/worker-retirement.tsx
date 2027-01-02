import { ConfirmButton, FormButtons } from './form-actions';
import { records } from './project-reads';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Link } from 'react-router';
import { ApiError } from './api';
import { ActionNotice, useBrowserAction } from './browser-actions';
import { ReadState, signalFor, useWorkspace } from './workspace';
import type { Worker, WorkerRetirement } from './types';

const blockerNames = {
  jobs: ['unfinished job', 'unfinished jobs'],
  notes: ['open note', 'open notes'],
  messages: ['message to forward', 'messages to forward'],
};
export function RetirementBlockers({ value, home }: { value: WorkerRetirement; home: string }) {
  const selected = encodeURIComponent(value.worker_id);
  const groups = [
    {
      kind: 'jobs' as const,
      count: value.blockers.jobs.count,
      href: `${home}/jobs?worker_id=${selected}&status=open`,
    },
    {
      kind: 'notes' as const,
      count: value.blockers.notes.count,
      href: `${home}/notes?worker_id=${selected}&include_assigned_jobs=true`,
    },
    {
      kind: 'messages' as const,
      count: value.messages_to_forward.count,
      href: `${home}/workers/${selected}`,
    },
  ].filter(({ count }) => count > 0);
  return (
    <>
      <p>
        {value.retired
          ? 'Retired. Existing history is retained.'
          : value.can_retire
            ? 'No unfinished jobs or open notes block retirement.'
            : 'Reassign or close unfinished jobs and resolve or reassign open notes before retiring this worker.'}
      </p>
      {groups.length > 0 && (
        <ul>
          {groups.map(({ kind, count, href }) => (
            <li key={kind}>
              <Link to={href}>
                {count} {blockerNames[kind][count === 1 ? 0 : 1]}
              </Link>
            </li>
          ))}
        </ul>
      )}
    </>
  );
}

// Invalidate only the selected connection's current views; history stays retained.
export async function refreshRetirementViews(
  client: ReturnType<typeof useQueryClient>,
  key: readonly string[],
  workerId: string,
) {
  for (const suffix of [
    ['workers'],
    ['delivery'],
    [records.worker.key, workerId],
    ['worker-retirement', workerId],
    ['project-roles'],
    ['inbox'],
    ['thread'],
  ])
    await client.invalidateQueries({ queryKey: [...key, ...suffix] });
}
export function WorkerRetirementPanel({ worker, current = true }: { worker: Worker; current?: boolean }) {
  const { session, key, home } = useWorkspace();
  const client = useQueryClient();
  const preview = useQuery({
    queryKey: [...key, 'worker-retirement', worker.id],
    queryFn: ({ signal }) => session.api.workerRetirement(worker.id, signalFor(session, signal)),
    staleTime: 0,
  });
  const action = useBrowserAction<{ worker: string; actor: string }, unknown>(
    JSON.stringify(['retire', worker.id]),
    async (input, actionKey, signal) => {
      try {
        return await session.api.retireWorker(input.worker, input.actor, actionKey, signal);
      } catch (error) {
        if (error instanceof ApiError && error.status === 409) await preview.refetch();
        throw error;
      }
    },
    async () => {
      await refreshRetirementViews(client, key, worker.id);
    },
  );
  const canWrite = current && session.api.browserCapabilities.allow_writes && !session.worker?.retired;
  return (
    <section className="retirement-panel" aria-label={`Retirement for ${worker.name}`}>
      <ReadState read={preview} error={preview.error} loading={preview.isPending} empty={false}>
        {preview.data && (
          <>
            <RetirementBlockers value={preview.data} home={home} />
            {preview.data.automatic && <p>Automatically retired after its idle period.</p>}
            {!preview.data.retired && preview.data.messages_to_forward.count > 0 && (
              <p>
                {session.worker && session.worker.id !== worker.id
                  ? 'Pending messages will move to your inbox.'
                  : 'Pending messages will move to the project coordinator.'}
              </p>
            )}
            {canWrite && preview.data.retired && <WorkerRestoreButton worker={worker} />}
            <div className="action-buttons">
              {canWrite && (action.locked || !preview.data.retired) && (
                <ConfirmButton
                  label={`Retire ${worker.name}`}
                  confirm="Confirm retire"
                  busyLabel="Retiring…"
                  action={action}
                  disabled={!preview.data.can_retire}
                  run={() => void action.run({ worker: worker.id, actor: session.worker?.id ?? '' })}
                />
              )}
              {!preview.data.retired && !preview.data.can_retire && (
                <button type="button" disabled={preview.isFetching} onClick={() => void preview.refetch()}>
                  Check again
                </button>
              )}
            </div>
          </>
        )}
      </ReadState>
      <ActionNotice
        action={action}
        error={
          !action.locked && action.error instanceof ApiError && action.error.code === 'worker_retirement_blocked'
            ? undefined
            : action.error
        }
        done={action.done}
      >
        Worker retired. History is retained.
      </ActionNotice>
      {!action.locked && action.error instanceof ApiError && action.error.code === 'worker_retirement_blocked' && (
        <p className="notice" role="alert">
          Retirement is blocked. Resolve the work listed in the current checks, then try again.
        </p>
      )}
    </section>
  );
}
function WorkerRestoreButton({ worker }: { worker: Worker }) {
  const { session, key } = useWorkspace();
  const client = useQueryClient();
  const action = useBrowserAction<{ actor: string }, unknown>(
    JSON.stringify(['restore', worker.id]),
    (input, actionKey, signal) => session.api.restoreWorker(worker.id, input.actor, actionKey, signal),
    async () => {
      await refreshRetirementViews(client, key, worker.id);
    },
  );
  return (
    <FormButtons
      notice={
        <ActionNotice action={action} error={action.error} done={action.done}>
          Worker restored.
        </ActionNotice>
      }
    >
      <button
        type="button"
        disabled={action.locked}
        onClick={() => void action.run({ actor: session.worker?.id ?? '' })}
      >
        {action.busy ? 'Restoring…' : `Restore ${worker.name}`}
      </button>
    </FormButtons>
  );
}
