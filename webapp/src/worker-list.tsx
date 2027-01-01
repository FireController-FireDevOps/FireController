import { lazy, Suspense, useMemo, useState } from 'react';
import type { FormEvent } from 'react';
import { Link, useNavigate } from 'react-router';
import { workerPath } from './record-names';
import type { WorkerInbox } from './types';
import { findWorkers, inOrder, rememberWorkers, rolesLine, useWorkerInboxes } from './worker-inboxes';
import { ReadState, useVisitor, useWorkspace } from './workspace';
import './worker-page.css';

const WorkerUsage = lazy(() => import('./worker-usage'));

const counted = (count: number, one: string) => `${count} ${one}${count === 1 ? '' : 's'}`;

/** What waits for a worker. FireController's own notices stay quiet. */
export function WaitingCounts({ worker }: { worker: WorkerInbox }) {
  return (
    <span className="worker-counts">
      {worker.questions > 0 && <span className="worker-count-question">{counted(worker.questions, 'question')}</span>}
      {worker.messages > 0 && <span className="worker-count-message">{counted(worker.messages, 'message')}</span>}
      {worker.notices > 0 && <span className="worker-count-notice">{counted(worker.notices, 'notice')}</span>}
    </span>
  );
}

function Rows({
  workers,
  to,
  selected,
  onPick,
}: {
  workers: WorkerInbox[];
  to: (id: string) => string;
  selected?: string;
  onPick?: () => void;
}) {
  const visitor = useVisitor();
  return (
    <ul>
      {workers.map((worker) => (
        <li key={worker.worker_id}>
          <Link
            to={to(worker.worker_id)}
            aria-current={worker.worker_id === selected ? 'page' : undefined}
            onClick={onPick}
          >
            <span className="worker-chooser-name">
              <strong>{worker.name}</strong>
              {rolesLine(worker) && <small>{rolesLine(worker)}</small>}
            </span>
            {visitor ? (
              worker.active_jobs > 0 && (
                <span className="worker-counts">{counted(worker.active_jobs, 'active job')}</span>
              )
            ) : (
              <WaitingCounts worker={worker} />
            )}
          </Link>
        </li>
      ))}
    </ul>
  );
}

function Choices({
  workers,
  search,
  selected,
  onPick,
}: {
  workers: WorkerInbox[];
  /** The part of the page to open, as in ?section=jobs. */
  search: string;
  selected?: string;
  onPick?: () => void;
}) {
  const { home } = useWorkspace();
  const visitor = useVisitor();
  const [showUsage, setShowUsage] = useState(false);
  const navigate = useNavigate();
  const [typed, setTyped] = useState('');
  const [order, setOrder] = useState(() => rememberWorkers([], workers));
  const next = useMemo(() => rememberWorkers(order, workers), [order, workers]);
  if (next !== order) setOrder(next);
  const ordered = useMemo(() => inOrder(workers, order), [workers, order]);
  const found = findWorkers(ordered, typed);
  const active = found.filter((worker) => !worker.retired);
  const retired = found.filter((worker) => worker.retired);
  const to = (id: string) => workerPath(home, id) + search;
  const open = (event: FormEvent) => {
    event.preventDefault();
    const [first] = [...active, ...retired];
    if (!typed.trim() || !first) return;
    navigate(to(first.worker_id));
    setTyped('');
    onPick?.();
  };
  return (
    <>
      {!visitor && !selected && !onPick && (
        <details onToggle={(event) => setShowUsage(event.currentTarget.open)}>
          <summary>Usage</summary>
          {showUsage && (
            <Suspense fallback={null}>
              <WorkerUsage />
            </Suspense>
          )}
        </details>
      )}
      <form role="search" onSubmit={open}>
        <input
          type="search"
          aria-label="Find a worker"
          placeholder="Find a worker"
          value={typed}
          onChange={(event) => setTyped(event.target.value)}
          autoComplete="off"
          autoCapitalize="none"
          spellCheck={false}
          enterKeyHint="go"
        />
      </form>
      <div className="worker-chooser-rows">
        <Rows workers={active} to={to} selected={selected} onPick={onPick} />
        {!found.length && <p className="empty">No worker matches</p>}
        {retired.length > 0 && (
          <details open={Boolean(typed.trim()) || retired.some((worker) => worker.worker_id === selected) || undefined}>
            <summary>Retired workers</summary>
            <Rows workers={retired} to={to} selected={selected} onPick={onPick} />
          </details>
        )}
      </div>
    </>
  );
}

/** The project's workers, whoever needs a look first at the top. */
export function WorkerChooser({
  className = '',
  search = '',
  selected,
  onPick,
}: {
  className?: string;
  search?: string;
  selected?: string;
  onPick?: () => void;
}) {
  const query = useWorkerInboxes();
  return (
    <section className={`worker-chooser ${className}`.trim()} aria-label="Workers">
      <ReadState
        read={query}
        error={query.error}
        loading={query.isPending}
        empty={!query.data?.items.length && 'This project has no workers yet.'}
      >
        {query.data && <Choices workers={query.data.items} search={search} selected={selected} onPick={onPick} />}
      </ReadState>
    </section>
  );
}
