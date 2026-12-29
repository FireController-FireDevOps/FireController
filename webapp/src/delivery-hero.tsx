import type { ReactNode } from 'react';
import { Link, useLocation } from 'react-router';
import { useQuery } from '@tanstack/react-query';
import { ReadState, signalFor, useWorkspace, type Session } from './workspace';
import { useProjectHeading } from './presentation-context';
import type { ReviewQueue } from './types';
import { reviewQueueHeadHash, selectMergeHead } from './review-queue-navigation';
import { ReviewQueueRow, reviewQueueQuery } from './review-workspace';
import { MergeHeadSkeleton } from './loading';
import { useReviewProgress } from './review-progress-view';
import type { ReviewProgressItem } from './review-progress';
import { currentNextReviews, type NextReviews } from './next-reviews';
import { useNextReviews } from './next-reviews-view';
import { useReviewQueueFrame } from './review-frame-view';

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
