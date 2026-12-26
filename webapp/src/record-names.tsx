import { records, useRecord } from './project-reads';
import { Link } from 'react-router';
import { useWorkerInboxes } from './worker-inboxes';
import type { ReactNode } from 'react';
import { useVisitor, useWorkspace } from './workspace';

/** A worker's name; the ID shows until the name is read. */
export function WorkerName({ id }: { id: string }) {
  const query = useRecord(records.worker, id);
  return <>{query.data?.name ?? id}</>;
}

export const workerPath = (home: string, id: string) => `${home}/workers/${encodeURIComponent(id)}`;

/** A worker's name, which opens its page. The ID shows until the names are read. */
export function WorkerLink({
  id,
  name,
  project,
}: {
  id: string;
  name?: string;
  /** The worker's project when it isn't the open one. */
  project?: string;
}) {
  const { home, session } = useWorkspace();
  const known = useWorkerInboxes().data?.items.find((worker) => worker.worker_id === id)?.name;
  // Without their pages, a visitor sees only who has a job.
  if (session.visitor && !session.visitor.workers) return <>{known ?? name ?? 'An agent'}</>;
  return (
    <Link to={workerPath(project ? `/projects/${encodeURIComponent(project)}` : home, id)}>{known ?? name ?? id}</Link>
  );
}

/** A job's title, which opens the job for anyone signed in. Visitors only read it. */
export function JobLink({
  id,
  search = '',
  className,
  children,
}: {
  id: string;
  search?: string;
  className?: string;
  children: ReactNode;
}) {
  const { home } = useWorkspace();
  if (useVisitor()) return <span className={`${className ?? ''} job-name`.trim()}>{children}</span>;
  return (
    <Link className={className} to={`${home}/jobs/${encodeURIComponent(id)}${search}`}>
      {children}
    </Link>
  );
}

/** A job's title; the ID shows until the title is read. */
export function JobTitle({ id }: { id: string }) {
  const query = useRecord(records.job, id);
  return <>{query.data?.title ?? id}</>;
}
