import { useReloadWindow, validWindowDepth } from './reload-window';
import { usePresentation, useProjectHeading } from './presentation-context';
import { useWorkerPresence, WorkerPresenceView } from './worker-presence-view';
import type { WorkerPresence } from './worker-presence';
import { useEffect, useLayoutEffect, useMemo, useRef, useSyncExternalStore, type ReactNode } from 'react';
import { Link, useLocation, useNavigationType } from 'react-router';
import { useQuery } from '@tanstack/react-query';
import { ReadState, signalFor, useWorkspace, type Session } from './workspace';
import type { DeliverySnapshot, ReviewQueue } from './types';
import { ReviewQueueRow, reviewQueueQuery } from './review-workspace';
import { DeliveryBoardArchive } from './delivery-board';
import { workerPath } from './record-names';
import { RelativeTime } from './relative-time';
import { EditorialMarkdown } from './editorial-markdown';
import { DeliveryJobCard, titleWords, WorkerLaneDisplay } from './delivery-display';
import { MergeHeadSkeleton } from './loading';
import { useReviewProgress } from './review-progress-view';
import type { ReviewProgressItem } from './review-progress';
import { currentNextReviews, type NextReviews } from './next-reviews';
import { useNextReviews } from './next-reviews-view';
import { useReviewQueueFrame } from './review-frame-view';
import { scrollBelowHeader } from './reading-position';
import { deliveryHash, reviewQueueHeadHash, selectMergeHead } from './review-queue-navigation';

export { selectMergeHead } from './review-queue-navigation';

type DeliveryWorker = DeliverySnapshot['workers']['items'][number];
type DeliveryJob = DeliverySnapshot['jobs']['items'][number];
export type DeliveryLane = { id: string; name: string; worker?: DeliveryWorker; jobs: DeliveryJob[] };
const statusOrder = { active: 0, blocked: 1, parked: 2, completed: 3 };

export function groupDeliveryLanes(value: DeliverySnapshot, workerOrder: readonly string[] = []): DeliveryLane[] {
  const lanes = new Map<string, DeliveryLane>(
    value.workers.items.map((worker) => [worker.id, { id: worker.id, name: worker.name, worker, jobs: [] }]),
  );
  for (const job of value.jobs.items) {
    if (!lanes.has(job.worker_id))
      lanes.set(job.worker_id, { id: job.worker_id, name: job.worker_id ? job.worker_name : 'Unassigned', jobs: [] });
    lanes.get(job.worker_id)!.jobs.push(job);
  }
  if (!lanes.has('')) lanes.set('', { id: '', name: 'Unassigned', jobs: [] });
  return [...lanes.values()]
    .map((lane) => ({
      ...lane,
      jobs: [...lane.jobs].sort(
        (a, b) =>
          Number(b.id === lane.worker?.primary_job_id) - Number(a.id === lane.worker?.primary_job_id) ||
          statusOrder[a.status] - statusOrder[b.status],
      ),
    }))
    .sort((a, b) => {
      if (!a.id) return 1;
      if (!b.id) return -1;
      const position = (id: string) => {
        const index = workerOrder.indexOf(id);
        return index < 0 ? workerOrder.length : index;
      };
      const byPin = position(a.id) - position(b.id);
      if (byPin) return byPin;
      const left = a.name.toLowerCase(),
        right = b.name.toLowerCase();
      return left < right ? -1 : left > right ? 1 : a.id < b.id ? -1 : a.id > b.id ? 1 : 0;
    });
}
export function deliveryQuery(session: Session, key: readonly string[], workerCursor = '', jobCursor = '') {
  const workers = { worker_limit: 20, ...(workerCursor ? { worker_cursor: workerCursor } : {}) };
  const jobs = { job_limit: 50, ...(jobCursor ? { job_cursor: jobCursor } : {}) };
  const options =
    workerCursor && !jobCursor
      ? { ...workers, collection: 'workers' as const }
      : jobCursor && !workerCursor
        ? { ...jobs, collection: 'jobs' as const }
        : { ...workers, ...jobs };
  return {
    queryKey: [...key, 'delivery', workerCursor, jobCursor],
    queryFn: ({ signal }: { signal: AbortSignal }) =>
      session.api.delivery({ ...options, view: 'cards' }, signalFor(session, signal)),
    staleTime: Infinity,
  };
}
export function deliveryReviewQuery(session: Session, key: readonly string[], preview?: 'head' | 'project') {
  const full = reviewQueueQuery(session, key, 'recent');
  if (!preview || session.visitor) return full;
  return {
    ...full,
    queryKey: [...full.queryKey, preview],
    queryFn: ({ signal }: { signal: AbortSignal }) =>
      session.api.reviewQueue({ view: 'recent', limit: 20, preview }, signalFor(session, signal)),
  };
}
function preview(value: string, truncated: boolean): string {
  return value + (truncated ? '…' : '');
}
function DeliveryProsePreview({
  value,
  truncated,
  className = '',
}: {
  value: string;
  truncated: boolean;
  className?: string;
}) {
  return (
    <div className={`delivery-prose-preview ${className}`.trim()}>
      <EditorialMarkdown compact className="delivery-preview">
        {value}
      </EditorialMarkdown>
      {truncated && (
        <span className="delivery-preview-truncated" aria-label="Preview truncated">
          …
        </span>
      )}
    </div>
  );
}
function ProgressPreview({ job }: { job: DeliveryJob }) {
  const parked = job.status === 'parked';
  const truncated = {
    summary: job.progress.summary_truncated,
    next: job.progress.next_truncated,
    blocker: job.progress.blocker_truncated,
  };
  return (
    <div className="delivery-checkpoint">
      {(['summary', 'next', 'blocker'] as const).map(
        (field) =>
          job.progress[field] && (
            <div
              className={`delivery-checkpoint-field${field === 'blocker' && !parked ? ' delivery-blocker' : ''}`}
              key={field}
            >
              <strong className="delivery-checkpoint-label">
                {field === 'summary' ? 'Progress' : field === 'next' ? 'Next' : parked ? 'Parked reason' : 'Blocker'}:
              </strong>{' '}
              <DeliveryProsePreview value={job.progress[field]} truncated={truncated[field]} />
            </div>
          ),
      )}
    </div>
  );
}
function JobContextPreview({ job }: { job: DeliveryJob }) {
  return (
    <div className="delivery-job-context">
      <ProgressPreview job={job} />
    </div>
  );
}
export function DeliveryLanes({
  value,
  home,
  partialJobs = value.jobs.has_more,
  presence,
}: {
  value: DeliverySnapshot;
  home: string;
  partialJobs?: boolean;
  presence?: WorkerPresence;
}) {
  const workerOrder = usePresentation()?.worker_order ?? [];
  return (
    <div className="delivery-lanes">
      {groupDeliveryLanes(value, workerOrder).map((lane) => (
        <WorkerLaneDisplay
          key={lane.id}
          label={lane.name}
          readingAnchor={`delivery-worker-${lane.id || 'unassigned'}`}
          name={lane.id ? <Link to={`${home}/workers/${encodeURIComponent(lane.id)}`}>{lane.name}</Link> : lane.name}
          presence={
            lane.id && (
              <WorkerPresenceView
                value={presence}
                worker={lane.id}
                name={lane.name}
                paused={lane.worker?.paused}
                reason={lane.worker?.pause_reason}
                reasonTruncated={lane.worker?.pause_reason_truncated}
              />
            )
          }
          links={
            lane.id && (
              <>
                <Link to={workerPath(home, lane.id)}>Worker inbox</Link>
                <Link to={`${home}/jobs?${new URLSearchParams({ worker_id: lane.id, status: 'all' })}`}>
                  Job history
                </Link>
              </>
            )
          }
          details={
            <>
              {lane.id && !lane.worker && <p className="delivery-page-note">This worker’s details are not loaded.</p>}
              {lane.worker?.primary_job_id && !lane.jobs.some((job) => job.id === lane.worker!.primary_job_id) && (
                <Link
                  className="delivery-primary-link"
                  to={`${home}/jobs/${encodeURIComponent(lane.worker.primary_job_id)}`}
                >
                  Primary job
                </Link>
              )}
            </>
          }
        >
          {lane.jobs.length ? (
            <ul className="delivery-job-list">
              {lane.jobs.map((job) => (
                <DeliveryJobCard
                  key={job.id}
                  readingAnchor={`delivery-job-${job.id}`}
                  title={<Link to={`${home}/jobs/${encodeURIComponent(job.id)}`}>{titleWords(job.title)}</Link>}
                  status={
                    <>
                      <span className={`badge status-${job.status}`}>
                        {job.status[0].toUpperCase() + job.status.slice(1)}
                      </span>
                      {lane.worker?.primary_job_id === job.id && (
                        <span className="badge delivery-primary">Primary focus</span>
                      )}
                    </>
                  }
                  footer={
                    <div className="delivery-job-footer">
                      <p className="delivery-context-meta">
                        Edited <RelativeTime value={job.updated_at} />
                      </p>
                      <Link
                        className="delivery-job-link review-details-link"
                        to={`${home}/jobs/${encodeURIComponent(job.id)}`}
                        aria-label={`Read job ${job.title}`}
                      >
                        Read job ↗
                      </Link>
                    </div>
                  }
                >
                  <JobContextPreview job={job} />
                </DeliveryJobCard>
              ))}
            </ul>
          ) : (
            <p className="empty-line delivery-empty">{partialJobs ? 'No jobs in loaded slice.' : 'No open jobs.'}</p>
          )}
        </WorkerLaneDisplay>
      ))}
    </div>
  );
}

export function MergeHeadContent({
  queue,
  home,
  progress,
  progressFailed,
  progressPending,
  nextReviews,
  channels,
}: {
  queue: ReviewQueue;
  home: string;
  progress?: ReviewProgressItem;
  progressFailed?: boolean;
  progressPending?: boolean;
  nextReviews?: NextReviews;
  channels?: ('hosted' | 'cli')[];
}) {
  const label = useProjectHeading('reviews');
  const head = selectMergeHead(queue);
  if (head.state === 'none' || (head.state === 'unknown' && head.reason === 'unconfigured')) return null;
  const currentNext = currentNextReviews(queue.snapshot_id, queue.items, nextReviews);
  const jump = (
    <Link
      className="review-details-link"
      to={`${home}/reviews${reviewQueueHeadHash}`}
      aria-label="Jump to review queue"
    >
      Review queue ↗
    </Link>
  );
  return (
    <>
      <p className="eyebrow">{label}</p>
      {head.state === 'head' ? (
        <ul className="review-queue">
          <ReviewQueueRow
            pull={head.pull}
            snapshot={queue.snapshot_id}
            progress={progress}
            progressFailed={progressFailed}
            progressPending={progressPending}
            awaitProgress
            nextReviews={currentNext}
            channels={
              channels ?? (nextReviews?.configured ? nextReviews.channels.map((channel) => channel.channel) : undefined)
            }
            footer={jump}
            anchor={false}
            // The standalone queue holds the scheduling controls.
            scheduling={false}
          />
        </ul>
      ) : (
        <>
          <h2>Queue head not determined</h2>
          <p>
            {head.reason === 'preceding'
              ? 'An earlier queue entry has unknown state.'
              : 'No open PR is loaded yet; more queue entries remain.'}
          </p>
          {jump}
        </>
      )}
    </>
  );
}
export function DeliveryHero({ children }: { children: ReactNode }) {
  const { session, key, home } = useWorkspace();
  const { pathname } = useLocation();
  // On first load the URL can still contain the project ID while home uses its handle.
  const route = pathname.match(/^\/projects\/[^/]+(.*)$/u)?.[1];
  const preview = route === undefined || route === '/reviews' ? undefined : route === '/project' ? 'project' : 'head';
  const query = useQuery({
    ...deliveryReviewQuery(session, key, preview),
    // Keep the populated banner while switching between projections. Never
    // carry it across a project, session or worker switch, or seed the list.
    placeholderData: (previous, source) =>
      source && key.every((part, i) => source.queryKey[i] === part) ? previous : undefined,
  });
  const nextReviews = useNextReviews(!session.visitor && !!query.data?.configured);
  const frame = useReviewQueueFrame(
    JSON.stringify([...key, 'delivery-head']),
    query,
    nextReviews,
    true,
    !session.visitor,
  );
  const queue = frame?.queue;
  const progress = useReviewProgress(queue?.items ?? []);
  const head = queue && selectMergeHead(queue);
  const showHead = Boolean(
    query.isPending ||
    query.error ||
    head?.state === 'head' ||
    (head?.state === 'unknown' && head.reason !== 'unconfigured'),
  );
  return (
    <div className={`delivery-hero${showHead ? '' : ' delivery-hero-identity-only'}`}>
      {children}
      {showHead && (
        <section className="hero delivery-merge-head" aria-label="Review queue head">
          {query.isPending && !queue && !query.error ? (
            <MergeHeadSkeleton />
          ) : (
            <ReadState read={query} error={query.error} loading={false} empty={false} retained={!!queue}>
              {queue && (
                <MergeHeadContent
                  queue={queue}
                  home={home}
                  nextReviews={frame?.nextReviews}
                  channels={
                    frame?.nextReviews?.configured
                      ? frame.nextReviews.channels.map((channel) => channel.channel)
                      : undefined
                  }
                  progress={
                    head?.state !== 'head'
                      ? undefined
                      : progress.data?.items.find((item) => item.pull_number === head.pull.number)
                  }
                  progressFailed={!!progress.error}
                  progressPending={progress.isLoading}
                />
              )}
            </ReadState>
          )}
        </section>
      )}
    </div>
  );
}
export function Delivery() {
  const { session, key, home } = useWorkspace();
  const location = useLocation();
  const query = useQuery(deliveryQuery(session, key));
  const scope = JSON.stringify([
    session.instanceId,
    session.project.id,
    session.binding?.sessionID ?? session.nonce,
    session.worker?.id ?? '',
    'delivery',
  ]);
  const navigationType = useNavigationType();
  const heading = useRef<HTMLDivElement>(null);
  // Each tap on the tab jumps. A reload or Back keeps the reader's own place.
  useEffect(() => {
    if (location.hash === deliveryHash && navigationType !== 'POP' && heading.current)
      scrollBelowHeader(heading.current, 'delivery-title');
  }, [location.key, location.hash, navigationType]);
  const [retainedDepth, setRetainedDepth, windowSaved] = useReloadWindow(
    scope,
    0,
    validWindowDepth,
    location.key,
    navigationType === 'POP',
  );
  const restoredEntry = useRef({ key: location.key, generation: 0 });
  if (restoredEntry.current.key !== location.key)
    restoredEntry.current = {
      key: location.key,
      generation: restoredEntry.current.generation + (navigationType === 'POP' ? 1 : 0),
    };
  const archive = useMemo(
    () =>
      new DeliveryBoardArchive(
        (workers, jobs, signal) => deliveryQuery(session, key, workers, jobs).queryFn({ signal }),
        retainedDepth,
      ),
    [session, key, restoredEntry.current.generation],
  );
  const board = useSyncExternalStore(archive.subscribe, archive.snapshot, archive.snapshot);
  useLayoutEffect(() => {
    archive.reset(query.data);
  }, [archive, query.data]);
  useLayoutEffect(() => {
    if (query.data && !board.restoring) setRetainedDepth(board.depth);
  }, [board.depth, board.restoring, query.data]);
  useEffect(() => {
    const cancel = () => archive.cancel();
    session.controller.signal.addEventListener('abort', cancel, { once: true });
    return () => {
      session.controller.signal.removeEventListener('abort', cancel);
      cancel();
    };
  }, [archive, session.controller]);
  const value = board.value ?? query.data;
  const contact = useWorkerPresence(value?.workers.items.map((worker) => worker.id) ?? []);
  const more = Boolean(value && (value.workers.has_more || value.jobs.has_more));
  return (
    <section
      aria-labelledby="delivery-title"
      data-reading-region="delivery"
      data-reading-ready={!!value && !board.restoring}
      data-browser-busy={board.busy}
      data-browser-window-unsafe={board.depth > 0 && (!windowSaved || !validWindowDepth(board.depth))}
    >
      <div ref={heading} className="delivery-section-heading tab-heading" data-reading-anchor="delivery-title">
        <h2 id="delivery-title">Delivery</h2>
        <Link className="review-details-link" to={`${home}/jobs`}>
          Manage jobs ↗
        </Link>
      </div>
      <ReadState read={query} error={query.error} loading={query.isPending} empty={false} retained={!!value}>
        {value && (
          <>
            <DeliveryLanes value={value} home={home} presence={contact.error ? undefined : contact.data} />
            {board.error && (
              <ReadState error={board.error} loading={false} empty={false}>
                {null}
              </ReadState>
            )}
            {more && (
              <div className="delivery-more">
                <p className="delivery-page-note">More open work is available. Lanes show the work loaded so far.</p>
                <button
                  type="button"
                  onClick={() => {
                    if (!query.isFetching) void archive.more();
                  }}
                  disabled={query.isFetching || board.busy}
                >
                  {board.busy ? 'Loading more work…' : 'Load more work'}
                </button>
              </div>
            )}
          </>
        )}
      </ReadState>
    </section>
  );
}
