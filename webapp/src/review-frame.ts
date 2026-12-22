import type { ReviewQueue } from './types';
import type { NextReviews } from './next-reviews';

export interface ReviewQueueFrame {
  queue: ReviewQueue;
  nextReviews?: NextReviews;
}

// A snapshot change alone does not mean the next PR became Queued. Publish the
// queue and its position assessment together; never apply an older assessment
// to newer PR facts merely to retain a color.
export function reviewQueueFrame(queue?: ReviewQueue, nextReviews?: NextReviews): ReviewQueueFrame | undefined {
  if (!queue) return undefined;
  if (!queue.configured || (nextReviews && !nextReviews.configured)) return { queue, nextReviews };
  return nextReviews?.snapshot_id === queue.snapshot_id ? { queue, nextReviews } : undefined;
}
