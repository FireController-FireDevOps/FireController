import { readingEdge, scrollPaddingTop } from './header-edge';
import { createContext, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import { useLocation, useNavigationType, type Location, type NavigationType } from 'react-router';
import {
  notifyReadingNavigation,
  retainReadingTarget,
  scrollBelowHeader,
  scrollToReadingTarget,
} from './reading-position';
import type { ReviewPullSummary, ReviewQueue } from './types';

export function firstReviewProgressByPull<T extends { pull_number: number }>(
  items: readonly T[] | undefined,
): Map<number, T> {
  const byPull = new Map<number, T>();
  for (const item of items ?? []) {
    if (!byPull.has(item.pull_number)) byPull.set(item.pull_number, item);
  }
  return byPull;
}

export const reviewQueueHeadHash = '#review-queue-head';
export const deliveryHash = '#delivery-title';
export const ReviewFragmentNavigation = createContext({ follow: false, canFollow: (): boolean => false });

/** Carried by a tap on the phone's Review queue tab. The address stays plain, so nothing later repeats the jump. */
export const queueHeadTap = { openAt: 'review-queue-head' };

/** Where this visit opens in the queue: the address's own fragment, or the head on a tap, but not on a reload or Back. */
export function reviewQueueEntryHash(
  location: Pick<Location, 'hash' | 'state'>,
  navigation: `${NavigationType}`,
  follow: boolean,
): string {
  if (location.hash) return follow ? location.hash : '';
  const state = location.state as Partial<typeof queueHeadTap> | null;
  return navigation !== 'POP' && state?.openAt === queueHeadTap.openAt ? reviewQueueHeadHash : '';
}

export function isReviewQueueFragment(hash: string): boolean {
  return hash === '#review-queue' || hash === reviewQueueHeadHash || /^#review-pr-[1-9][0-9]*$/u.test(hash);
}

export function useReviewFragmentNavigation() {
  const location = useLocation();
  const navigation = useNavigationType();
  const [initialLocation] = useState(location);
  const restoredLocation = useRef<Location>(undefined);
  useLayoutEffect(() => {
    const onPageShow = (event: PageTransitionEvent) => {
      if (event.persisted) restoredLocation.current = location;
    };
    window.addEventListener('pageshow', onPageShow);
    return () => window.removeEventListener('pageshow', onPageShow);
  }, [location]);

  // The router reports POP on entry and on Back/Forward. Compare the visit,
  // not its key, because a traversal returns to the original entry key.
  const load = performance.getEntriesByType('navigation')[0] as PerformanceNavigationTiming | undefined;
  const follow =
    navigation !== 'POP' || (location === initialLocation && (load?.type === 'navigate' || load?.type === 'reload'));
  return useMemo(
    // A cached document keeps its rendered window and scroll. Veto pending
    // fragment work without remounting it or starting another restore.
    () => ({ follow, canFollow: () => follow && restoredLocation.current !== location }),
    [follow, location],
  );
}

export function scrollToReviewQueueTarget(element: HTMLElement): void {
  const queue = element.closest('#review-queue');
  const rows = queue ? [...queue.querySelectorAll<HTMLElement>('.review-queue-row')] : [];
  const previous = rows[rows.indexOf(element) - 1];
  if (!window.matchMedia('(min-width: 651px)').matches || !previous?.classList.contains('review-row-merged')) {
    scrollToReadingTarget(element);
    const anchor = element.dataset?.readingAnchor;
    if (anchor) {
      const margin = parseFloat(getComputedStyle(element).scrollMarginTop) || 0;
      retainReadingTarget(anchor, margin + scrollPaddingTop());
    }
    return;
  }
  // Keep as much merged context as fits without putting the target title
  // below the viewport. When clipped, retain the target at that exact offset.
  const edge = readingEdge();
  const previousTop = previous.getBoundingClientRect().top;
  const targetTop = element.getBoundingClientRect().top;
  const headingBottom = element.querySelector('.review-pull-heading h3')?.getBoundingClientRect().bottom ?? targetTop;
  const contextScroll = previousTop - edge;
  const titleScroll = Math.min(targetTop - edge, headingBottom - (window.innerHeight - 12));
  const top = Math.max(contextScroll, titleScroll);
  notifyReadingNavigation();
  window.scrollBy({ top, left: 0, behavior: 'instant' });
  const target = top === contextScroll ? previous : element;
  const anchor = target.dataset?.readingAnchor;
  if (anchor) retainReadingTarget(anchor, (target === previous ? previousTop : targetTop) - top);
}

type MergeHead =
  | { state: 'head'; pull: ReviewPullSummary }
  | { state: 'unknown'; reason: 'unconfigured' | 'preceding' | 'next-page' }
  | { state: 'none' };
export function selectMergeHead(queue: ReviewQueue): MergeHead {
  if (!queue.configured) return { state: 'unknown', reason: 'unconfigured' };
  if (queue.head_position !== undefined || queue.items.some((pull) => pull.queue_position !== undefined)) {
    if (queue.head_position !== undefined) {
      const pull = queue.items.find((item) => item.queue_position === queue.head_position);
      return pull?.state === 'open' ? { state: 'head', pull } : { state: 'unknown', reason: 'next-page' };
    }
    if (queue.items.some((pull) => pull.state !== 'merged' && pull.state !== 'closed'))
      return { state: 'unknown', reason: 'preceding' };
    return queue.has_more ? { state: 'unknown', reason: 'next-page' } : { state: 'none' };
  }
  for (const pull of queue.items) {
    if (pull.state === 'merged' || pull.state === 'closed') continue;
    if (pull.state === 'open') return { state: 'head', pull };
    return { state: 'unknown', reason: 'preceding' };
  }
  return queue.has_more ? { state: 'unknown', reason: 'next-page' } : { state: 'none' };
}

export function reviewQueueHeadTarget(queue: ReviewQueue | undefined): string | undefined {
  if (!queue) return undefined;
  const head = selectMergeHead(queue);
  if (head.state === 'head') return `review-pr-${head.pull.number}`;
  // A busy repository can fill whole pages with recent merges; the head jump
  // pages forward (reviewQueueHeadCursor) instead of stopping at the list.
  return reviewQueueHeadCursor(queue) ? undefined : 'review-queue';
}

// The continuation a head jump follows when the head lies on a later page.
export function reviewQueueHeadCursor(queue: ReviewQueue | undefined): string | undefined {
  if (!queue?.cursor || !queue.has_more) return undefined;
  const head = selectMergeHead(queue);
  return head.state === 'unknown' && head.reason === 'next-page' ? queue.cursor : undefined;
}

export function reviewQueueHashTarget(items: ReviewPullSummary[] | undefined, hash: string): string | undefined {
  const pull = items?.find((item) => hash === `#review-pr-${item.number}`);
  return pull ? `review-pr-${pull.number}` : undefined;
}

export function useReviewQueueJump(
  queue: ReviewQueue | undefined,
  hash: string,
  entryKey: string,
  restoringPosition: boolean,
  current = true,
  unavailable = false,
  canFollow?: () => boolean,
): void {
  const lastJump = useRef('');
  const jumpToHead = current && hash === reviewQueueHeadHash;
  const jumpToHeading = hash === '#review-queue';
  useEffect(() => {
    if (jumpToHeading && !queue && !unavailable) return;
    const target = jumpToHeading
      ? 'review-queue'
      : jumpToHead
        ? unavailable
          ? 'review-queue'
          : reviewQueueHeadTarget(queue)
        : reviewQueueHashTarget(queue?.configured ? queue.items : undefined, hash);
    if (!target || restoringPosition) return;
    // Resolve once per navigation; background observations must not move a reader.
    const jump = `${entryKey}:${jumpToHead ? reviewQueueHeadHash : target}`;
    if (lastJump.current === jump) return;
    const frame = requestAnimationFrame(() => {
      if (canFollow?.() === false) return;
      const row = document.getElementById(target);
      if (row) {
        scrollToReviewQueueTarget(row);
        lastJump.current = jump;
      }
    });
    return () => cancelAnimationFrame(frame);
  }, [queue, hash, entryKey, restoringPosition, jumpToHeading, jumpToHead, unavailable, canFollow]);
}

// Pagination is deliberate navigation, unlike background queue observations.
// Wait for the replacement page instead of anchoring its temporary loading shell.
export function useReviewQueuePaginationScroll(
  pageKey: string,
  ready: boolean,
  failed: boolean,
  headTarget?: string,
): () => void {
  const requested = useRef(false);
  useEffect(() => {
    if (failed) {
      requested.current = false;
      return;
    }
    if (!requested.current || !ready) return;
    const frame = requestAnimationFrame(() => {
      const head = headTarget && document.getElementById(headTarget);
      if (head) {
        requested.current = false;
        scrollToReviewQueueTarget(head);
        return;
      }
      const list = document.getElementById('review-queue-list');
      if (!list) return;
      requested.current = false;
      scrollBelowHeader(list, 'review-queue-list');
    });
    return () => cancelAnimationFrame(frame);
  }, [pageKey, ready, failed, headTarget]);
  return () => {
    requested.current = true;
    notifyReadingNavigation();
  };
}
