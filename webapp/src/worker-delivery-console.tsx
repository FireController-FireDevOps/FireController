import { useQuery } from '@tanstack/react-query';
import { Link } from 'react-router';
import { ReadState, useWorkspace } from './workspace';
import type { WorkerDeliverySnapshot } from './worker-delivery-wire';
import './worker-delivery-console.css';

const activityLabels = {
  focus_selected: 'Primary job selected', focus_cleared: 'Primary job cleared',
  focus_reassigned: 'Primary job reassigned', paused: 'Paused', resumed: 'Resumed',
} as const;

export function WorkerDeliveryContent({ value, home }: { value: WorkerDeliverySnapshot; home: string }) {
  const jobs = [...value.jobs].sort((left, right) => Number(right.id === value.primary_job_id) - Number(left.id === value.primary_job_id));
  return <div className="worker-delivery">
    <section aria-label="Current work">
      <h3>Current work</h3>
      {value.paused && <p>Worker is paused.</p>}
      {value.primary_job_id && !jobs.some(job => job.id === value.primary_job_id) &&
        <Link to={home + '/jobs/' + encodeURIComponent(value.primary_job_id)}>Primary job</Link>}
      {jobs.length ? <ul>{jobs.map(job => <li key={job.id}>
        <Link to={home + '/jobs/' + encodeURIComponent(job.id)}>{job.title}</Link>{' '}
        <span>{job.status === 'blocked' ? 'Blocked' : job.status === 'parked' ? 'Parked' : 'Active'}</span>
        {job.id === value.primary_job_id && <span> · Primary focus</span>}
        {(job.blocker || job.status === 'blocked') && <p>{job.blocker ? 'Waiting: ' + job.blocker + (job.blocker_truncated ? '…' : '') : 'No wait reason recorded.'}</p>}
      </li>)}</ul> : <p>No open jobs assigned.</p>}
      {value.jobs_have_more && <p>More assigned jobs are not shown.</p>}
    </section>
    <section aria-label="Recent worker changes">
      <h3>Recent worker changes</h3>
      {value.activity.length ? <ol>{value.activity.map(item => <li key={item.kind + ':' + item.revision}>
        {activityLabels[item.kind]} · <time dateTime={item.recorded_at}>{new Date(item.recorded_at).toLocaleString()}</time>
      </li>)}</ol> : <p>No recorded focus or pause changes.</p>}
      {value.activity_has_more && <p>Older changes are not shown.</p>}
      <p className="worker-delivery-local-note">Recorded focus and pause changes, not wake delivery or online status.</p>
    </section>
  </div>;
}

export function WorkerDeliveryConsole({ workerId }: { workerId: string }) {
  const { session, key, home, ready } = useWorkspace();
  const available = ready && !!workerId && !session.controller.signal.aborted && !session.projectController.signal.aborted;
  const result = useQuery({
    queryKey: [...key, 'worker-delivery-console', workerId],
    queryFn: ({ signal }) => {
      const current = AbortSignal.any([signal, session.controller.signal, session.projectController.signal]);
      current.throwIfAborted();
      return session.api.workerDeliveryConsole(workerId, current);
    },
    enabled: available,
    retry: false,
  });
  if (!available) return null;
  return <section aria-label="Worker delivery console">
    <h2>Delivery console</h2>
    <button type="button" disabled={result.isFetching} onClick={() => { void result.refetch(); }}>Refresh delivery</button>
    <ReadState error={result.error} loading={result.isPending} empty={false}>
      {!result.error && result.data && <WorkerDeliveryContent value={result.data} home={home} />}
    </ReadState>
  </section>;
}
