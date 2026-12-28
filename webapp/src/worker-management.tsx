import { useQuery } from '@tanstack/react-query';
import { Link, useSearchParams } from 'react-router';
import { workerPath } from './record-names';
import type { Worker, WorkerManagement } from './types';
import { WorkerChooser } from './worker-list';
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
  job: 'job',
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
                  <Link to={workerPath(home, worker.id)}>
                    <strong>{worker.name}</strong>
                  </Link>
                  <WorkLinks id={worker.id} work={worker.management!} />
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
    refetchInterval: 60000,
  });
  return (
    <div className="worker-chooser worker-chooser-page">
      <ReadState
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

export function WorkersList() {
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
      {view ? <ManagedWorkers view={view} /> : <WorkerChooser className="worker-chooser-page" />}
    </>
  );
}
