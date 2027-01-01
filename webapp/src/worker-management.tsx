import { useQuery } from '@tanstack/react-query';
import { Link, useSearchParams } from 'react-router';
import { refreshEvery } from './read-retry';
import { RelativeTime } from './relative-time';
import { roleWords } from './worker-inboxes';
import { workerPath } from './worker-path';
import type { Worker, WorkerManagement } from './types';
import { Pager, ReadState, signalFor, usePaging, useVisitor, useWorkspace } from './workspace';
import './worker-management.css';

const groups = {
  quiet: 'Quiet jobs',
  blocked: 'Finished with blockers',
  finished: 'Finished',
  waiting: 'Waiting',
  working: 'Working',
  stopped: 'Stopped or parked',
  paused: 'Paused',
  assigned: 'Holding a role',
  free: 'Free',
};
const views = { management: 'All work', ...groups };
const WaitNames: Record<string, string> = {
  pr_merged: 'PR merge',
  ci: 'CI',
  command: 'command',
  date: 'date',
  codex_usage: 'Codex usage',
  idea: 'idea',
  job: 'job',
  job_changed: 'job update',
  text: 'reply',
  person: 'person',
};
const count = (n: number, noun: string) => `${n} ${noun}${n === 1 ? '' : 's'}`;

function WorkLinks({ id, work }: { id: string; work: WorkerManagement }) {
  const { home } = useWorkspace();
  const path = workerPath(home, id);
  const jobs = work.active + work.parked + work.blocked;
  const reasons = work.retirement_blockers ?? [];
  const waiting = work.waiting_on?.map((kind) => WaitNames[kind] ?? kind).join(', ');
  return (
    <>
      {jobs > 0 && (
        <Link to={path + '?section=jobs'}>
          {work.group === 'quiet'
            ? count(work.quiet, 'quiet job')
            : work.group === 'waiting' && waiting
              ? waiting
              : count(jobs, 'job')}
        </Link>
      )}
      {work.pending_notes > 0 && (
        <Link to={`${home}/notes?worker_id=${encodeURIComponent(id)}&include_assigned_jobs=true`}>
          {count(work.pending_notes, 'note')}
        </Link>
      )}
      {reasons.includes('last_operator') && <Link to={path + '?section=about'}>Only operator</Link>}
      {reasons.includes('no_forwarding_destination') && <Link to={path}>No forwarder</Link>}
      {work.group === 'finished' && <Link to={path + '?section=about'}>Check retirement</Link>}
    </>
  );
}

function WorkDetails({ work, name }: { work: WorkerManagement; name: string }) {
  const { home } = useWorkspace();
  return (
    <details>
      <summary aria-label={`Details for ${name}`}>Details</summary>
      <div>
        {work.last_job_change && (
          <div>
            Last job change <RelativeTime value={work.last_job_change} />
          </div>
        )}
        <div>Last contact {work.last_contact ? <RelativeTime value={work.last_contact} /> : 'unknown'}</div>
        {work.roles?.length ? <div>{work.roles.map(roleWords).join(', ')}</div> : null}
        {work.messages_to_forward > 0 && <div>{count(work.messages_to_forward, 'message')} to forward</div>}
        {work.chat_archive === 'wake_helper' && (
          <div>The wake helper checks whether it can archive the chat on retirement.</div>
        )}
        {work.chat_archive === 'coordinator_notice' && (
          <div>The coordinator gets a notice to archive the chat on retirement.</div>
        )}
        {work.chat_archive === 'none' && <div>No chat archive action on retirement.</div>}
        <div className="worker-records">
          {work.job_ids?.map((id, index) => (
            <Link key={id} to={`${home}/jobs/${encodeURIComponent(id)}`}>
              Job {index + 1}
            </Link>
          ))}
          {work.note_ids?.map((id, index) => (
            <Link key={id} to={`${home}/notes/${encodeURIComponent(id)}`}>
              Note {index + 1}
            </Link>
          ))}
        </div>
      </div>
    </details>
  );
}

function WorkGroups({ workers }: { workers: Worker[] }) {
  const { home } = useWorkspace();
  return (
    <>
      {Object.entries(groups).map(([group, label]) => {
        const members = workers.filter((worker) => worker.management?.group === group);
        if (!members.length) return null;
        return (
          <section key={group} className="worker-group">
            <h3>{label}</h3>
            <ul>
              {members.map((worker) => (
                <li key={worker.id}>
                  <div className="worker-work">
                    <Link to={workerPath(home, worker.id)}>
                      <strong>{worker.name}</strong>
                    </Link>
                    <WorkLinks id={worker.id} work={worker.management!} />
                  </div>
                  <WorkDetails work={worker.management!} name={worker.name} />
                </li>
              ))}
            </ul>
          </section>
        );
      })}
    </>
  );
}

function ManagedWorkers({ view }: { view: string }) {
  const { session, key } = useWorkspace();
  const paging = usePaging(view);
  const query = useQuery({
    queryKey: [...key, 'workers', 'management', view, paging.cursor],
    queryFn: ({ signal }) =>
      session.api.workers(
        { view, limit: 100, ...(paging.cursor ? { cursor: paging.cursor } : {}) },
        signalFor(session, signal),
      ),
    refetchInterval: refreshEvery(60_000),
  });
  return (
    <div className="worker-chooser worker-chooser-page">
      <ReadState
        read={query}
        loading={query.isPending}
        empty={query.data?.items.length === 0}
        error={query.error}
        emptyText="No workers in this group."
      >
        {query.data && <WorkGroups workers={query.data.items} />}
      </ReadState>
      {(query.data?.has_more || paging.number > 1) && (
        <Pager paging={paging} page={query.data} label="workers" busy={query.isFetching} />
      )}
    </div>
  );
}

export function WorkersList({ children }: { children: React.ReactNode }) {
  const visitor = useVisitor();
  const [search, setSearch] = useSearchParams();
  const selected = search.get('view') ?? '';
  const view = !visitor && Object.hasOwn(views, selected) ? selected : '';
  return (
    <>
      {!visitor && (
        <label className="worker-view">
          Show
          <select
            value={view}
            onChange={(event) => {
              const next = new URLSearchParams(search);
              if (event.target.value) next.set('view', event.target.value);
              else next.delete('view');
              setSearch(next);
            }}
          >
            <option value="">Inboxes</option>
            {Object.entries(views).map(([value, label]) => (
              <option value={value} key={value}>
                {label}
              </option>
            ))}
          </select>
        </label>
      )}
      {view ? <ManagedWorkers view={view} /> : children}
    </>
  );
}
