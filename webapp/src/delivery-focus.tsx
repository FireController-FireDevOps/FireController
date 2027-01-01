import type { CSSProperties } from 'react';
import { Link } from 'react-router';
import { EditorialMarkdown } from './editorial-markdown';
import { Chip } from './chip';
import { RelativeTime } from './relative-time';
import { workerPath } from './worker-path';
import type { DeliveryJob, DeliveryQuestions, DeliverySnapshot, DeliveryWait } from './types';
import './delivery-focus.css';

function groupWaits(jobs: DeliveryJob[]) {
  const groups = new Map<string, { label: string; jobs: Set<DeliveryJob> }>();
  for (const job of jobs) {
    const other = { kind: 'text', target: '', label: '' };
    for (const wait of job.waits?.length ? job.waits : [other]) {
      const key = wait.kind + '/' + wait.target;
      let group = groups.get(key);
      if (!group) {
        group = { label: waitLabel(wait), jobs: new Set() };
        groups.set(key, group);
      }
      group.jobs.add(job);
    }
  }
  return [...groups].sort(([a], [b]) => Number(a === 'text/') - Number(b === 'text/'));
}

function waitLabel(wait: DeliveryWait) {
  switch (wait.kind) {
    case 'job_changed':
      return 'Waiting for a change to ' + wait.label;
    case 'job':
    case 'person':
      return wait.label;
    case 'date':
      return 'Waiting for a date';
    case 'codex_usage':
      return 'Waiting for Codex usage for ' + wait.label;
    case 'command':
      return 'Commands running';
    case 'ci':
      return 'Waiting for required CI on PR #' + wait.target;
    case 'pr_merged':
      return 'Waiting for PR #' + wait.target + ' to merge';
    default:
      return 'Other waits';
  }
}

function WorkerLinks({ home, id, name }: { home: string; id: string; name: string }) {
  if (!id) return <span>Unassigned</span>;
  return (
    <details>
      <summary>{name}</summary>
      <Link to={workerPath(home, id)}>Worker inbox</Link>
      <Link to={home + '/jobs?' + new URLSearchParams({ worker_id: id, status: 'all' })}>Job history</Link>
    </details>
  );
}

export function DeliveryFocus({
  value,
  questions,
  home,
}: {
  value: DeliverySnapshot;
  questions?: DeliveryQuestions;
  home: string;
}) {
  const { jobs, workers } = value;
  const blocked = jobs.items.filter((j) => j.status === 'blocked');
  const active = jobs.items.filter((j) => j.status === 'active');
  const parked = jobs.items.filter((j) => j.status === 'parked');
  const busy = new Set([...active, ...blocked].map((j) => j.worker_id));
  // Jobs arrive in status order. Until we reach parked jobs the next page can
  // still contain an active or blocked job for a seemingly idle worker.
  const partial = jobs.has_more && !parked.length;
  const idle = partial ? [] : workers.items.filter((w) => !busy.has(w.id));
  const inbox = home + '/inbox';
  const jobPath = (job: DeliveryJob) => home + '/jobs/' + encodeURIComponent(job.id);
  return (
    <div className="delivery-focus">
      {!active.length && !blocked.length && questions?.project_count === 0 && (
        <section>
          <b>No questions or jobs in progress.</b>
        </section>
      )}
      {!!questions?.items.length && (
        <section className="delivery-mine" data-reading-anchor="delivery-mine">
          <h3>
            <svg
              width="19"
              height="19"
              viewBox="0 0 20 20"
              fill="none"
              stroke="currentColor"
              strokeWidth="1.5"
              aria-hidden="true"
            >
              <path d="M3 2h14q1 0 1 1v11H8l-4 4v-4H2V3q0-1 1-1ZM8 6a2 2 0 1 1 3 1.7Q10 8 10 9.5M10 11v1" />
            </svg>
            For you <Chip tone="due">{questions.project_count}</Chip>
          </h3>
          {questions.items.map((q) => (
            <Link key={q.id} to={inbox + '#' + q.id} data-reading-anchor={'delivery-question-' + q.id}>
              <b>{q.question}</b>
              <span>{q.title}</span>
              {questions.project_count === 1 && <strong>View question ↗</strong>}
            </Link>
          ))}
          {questions.project_count > 3 && <Link to={inbox}>Show all ({questions.project_count})</Link>}
        </section>
      )}
      {!!blocked.length && (
        <section className="delivery-waits" data-reading-anchor="delivery-waits">
          <h3>
            Blocked{' '}
            <Chip tone="due">
              {blocked.length}
              {partial && '+'}
            </Chip>
          </h3>
          {groupWaits(blocked).map(([key, group]) => (
            <details key={key} open data-reading-anchor={'delivery-wait-' + key}>
              <summary>{group.label}</summary>
              {[...group.jobs].map((job) => (
                <Link key={job.id} to={jobPath(job)} data-reading-anchor={'delivery-wait-' + key + '-' + job.id}>
                  {job.title}
                </Link>
              ))}
            </details>
          ))}
        </section>
      )}
      {!!active.length && (
        <section className="delivery-active" data-reading-anchor="delivery-active">
          <h3>
            Active{' '}
            <Chip>
              {active.length}
              {jobs.has_more && active.length === jobs.items.length && '+'}
            </Chip>
          </h3>
          <div style={{ '--jobs': Math.min(4, active.length) } as CSSProperties}>
            {active.slice(0, 4).map((job) => (
              <article key={job.id} data-reading-anchor={'delivery-active-' + job.id}>
                <Link to={jobPath(job)}>{job.title} ↗</Link>
                {job.progress.summary && (
                  <EditorialMarkdown compact>
                    {job.progress.summary + (job.progress.summary_truncated ? '…' : '')}
                  </EditorialMarkdown>
                )}
                <footer>
                  <WorkerLinks home={home} id={job.worker_id} name={job.worker_name} />
                  <RelativeTime value={job.updated_at} />
                </footer>
              </article>
            ))}
          </div>
          {active.length > 4 && (
            <Link to={home + '/jobs?status=active'}>
              All {active.length === jobs.items.length && jobs.has_more ? '' : active.length + ' '}active jobs
            </Link>
          )}
        </section>
      )}
      {(!!idle.length || !!parked.length) && (
        <div className="delivery-folds">
          {!!idle.length && (
            <details className="fold">
              <summary>
                No active or blocked jobs{' '}
                <Chip>
                  {idle.length}
                  {workers.has_more && '+'}
                </Chip>
              </summary>
              {idle.map((w) => (
                <Link key={w.id} to={workerPath(home, w.id)}>
                  {w.name}
                </Link>
              ))}
            </details>
          )}
          {!!parked.length && (
            <details className="fold">
              <summary>
                Parked{' '}
                <Chip>
                  {parked.length}
                  {jobs.has_more && '+'}
                </Chip>
              </summary>
              {parked.map((j) => (
                <Link key={j.id} to={jobPath(j)}>
                  {j.title}
                </Link>
              ))}
            </details>
          )}
        </div>
      )}
    </div>
  );
}
