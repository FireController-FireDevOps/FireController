import type { ReactNode } from 'react';
import { DetailJoin } from './detail-separator';
import { WorkerName } from './record-names';
import { RelativeTime } from './relative-time';
import type { Job } from './types';

type Working = Pick<Job, 'status' | 'work' | 'worker_id'>;

/** Work that stops makes no event, so an open page asks again now and then. */
export const workRefresh = 5 * 60_000;

function who({ status, work, worker_id }: Working, name: ReactNode): ReactNode {
  if (status === 'completed') return worker_id ? <>{name} had it</> : 'Nobody had it';
  if (!worker_id) return 'Nobody has it';
  if (work?.state === 'working') return <>{name} is working on it</>;
  switch (work?.reason) {
    case 'parked':
    case 'stopped':
      return 'Nobody is working on it';
    case 'quiet':
      return <>{name} has it, but has gone quiet</>;
    case 'unreachable':
      return <>FireController couldn’t reach {name}</>;
    case 'no_answer':
      return <>No answer from {name}</>;
    case 'worker_paused':
      return <>{name} has it, but is paused</>;
    case 'worker_retired':
      return <>{name} had it, but is retired</>;
    default:
      return <>{name} has it</>;
  }
}

/** Who is on the job and when it last moved, from FireController's own records. */
export function JobWorkLine({ job, name }: { job: Working; name: ReactNode }) {
  return (
    <DetailJoin
      parts={[
        <span key="who">{who(job, name)}</span>,
        job.work && (
          <span key="moved">
            last moved <RelativeTime value={job.work.last_moved_at} />
          </span>
        ),
      ]}
    />
  );
}

/** What the user said yes to that isn't finished, louder when nobody is on it. */
export function ApprovedWork({ job }: { job: Working }) {
  if (!job.work?.approved_work) return null;
  const nobody = job.work.state === 'nobody';
  return (
    <p className={`job-reason status-${nobody ? 'blocked' : 'parked'}`}>
      <strong>{nobody ? 'Approved, but nobody is working on it' : 'Approved'}</strong> {job.work.approved_work}
      {job.work.approved_by && (
        <span className="question-meta">
          {' '}
          Recorded by <WorkerName id={job.work.approved_by} />
        </span>
      )}
    </p>
  );
}
