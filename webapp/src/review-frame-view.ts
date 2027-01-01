import { useEffect, useMemo, useRef } from 'react';
import type { ReviewQueue } from './types';
import type { NextReviews } from './next-reviews';
import { reviewQueueFrame } from './review-frame';
import { useRetainedRead } from './retained-read';

type FrameRead<T> = {
  data: T | undefined;
  error?: unknown;
  isFetching: boolean;
  refetch: (options: { cancelRefetch: boolean }) => Promise<unknown>;
};

export function useReviewQueueFrame(
  scope: string,
  queue: FrameRead<ReviewQueue>,
  nextReviews: FrameRead<NextReviews>,
  enabled = true,
  /** Visitors never get the scheduler's own answer, so their queue shows without it. */
  scheduler = true,
) {
  const candidate = useMemo(
    () => (scheduler || !queue.data ? reviewQueueFrame(queue.data, nextReviews.data) : { queue: queue.data }),
    [scheduler, queue.data, nextReviews.data],
  );
  const frame = useRetainedRead(scope, candidate, enabled && !!queue.data);
  const repair = useRef({ scope: '', snapshot: '', attempts: 0 });
  useEffect(() => {
    if (candidate) {
      repair.current = { scope, snapshot: candidate.queue.snapshot_id, attempts: 0 };
      return;
    }
    if (
      !enabled ||
      queue.error ||
      nextReviews.error ||
      !queue.data?.configured ||
      !nextReviews.data?.configured ||
      queue.isFetching ||
      nextReviews.isFetching
    )
      return;
    if (repair.current.scope !== scope || repair.current.snapshot !== queue.data.snapshot_id)
      repair.current = { scope, snapshot: queue.data.snapshot_id, attempts: 0 };
    if (repair.current.attempts >= 2) return;
    // A write can land between the two reads. Reconcile locally without waiting
    // for another user action/event; deduplicate the hero and list's shared reads.
    const timer = setTimeout(() => {
      repair.current.attempts++;
      void Promise.allSettled([queue.refetch({ cancelRefetch: false }), nextReviews.refetch({ cancelRefetch: false })]);
    }, 100);
    return () => clearTimeout(timer);
  }, [
    scope,
    enabled,
    candidate,
    queue.data,
    nextReviews.data,
    queue.isFetching,
    nextReviews.isFetching,
    queue.error,
    nextReviews.error,
    queue.refetch,
    nextReviews.refetch,
  ]);
  // Before any coherent frame has been observed, ordinary source/closure
  // information may render. The row's existing snapshot/source guards still
  // reject mismatched position claims; this fallback is never retained.
  return frame ?? (queue.data ? { queue: queue.data, nextReviews: nextReviews.data } : undefined);
}
