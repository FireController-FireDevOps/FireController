import { createContext, useLayoutEffect, useMemo, useRef, type RefObject } from 'react';
import { useLocation, useNavigationType } from 'react-router';

export type ReadingLandmark = { id: string; top: number; bottom: number };
export type ReadingPoint = { anchor: string; offset: number; y: number; after: string[]; before: string[] };
const storageKey = 'firecontroller.reading-position.v1';
const saveEvent = 'firecontroller:save-reading-position';
export function saveReadingPosition(): void {
  window.dispatchEvent(new Event(saveEvent));
}
const navigationEvent = 'firecontroller:reading-navigation';
const selector = '[data-reading-anchor]';
const queueRows = '#review-queue-list .review-queue-row[id]';

export const RestoringReadingPosition = createContext(false);

export function captureReadingPoint(
  items: ReadingLandmark[],
  edge: number,
  height: number,
  y: number,
): ReadingPoint | undefined {
  if (y < 2) return undefined;
  const visible = items.filter((item) => item.bottom > edge && item.top < height);
  const covering = visible.filter((item) => item.top <= edge);
  let anchor = covering.sort((a, b) => b.top - a.top)[0] ?? visible.sort((a, b) => a.top - b.top)[0];
  // A clipped tail above a readable row is a poor target for a reorder.
  // Cap the threshold so a tall row still owns the screen partway through it.
  if (anchor && anchor.bottom - edge < Math.min(64, (anchor.bottom - anchor.top) / 3)) {
    anchor =
      visible.find((item) => item.top >= anchor.bottom && Math.min(item.bottom, height) - item.top >= 64) ?? anchor;
  }
  if (!anchor) return undefined;
  const index = items.indexOf(anchor);
  return {
    anchor: anchor.id,
    offset: anchor.top,
    y,
    after: items.slice(index + 1, index + 13).map((item) => item.id),
    before: items
      .slice(Math.max(0, index - 12), index)
      .reverse()
      .map((item) => item.id),
  };
}

export function readingCorrection(point: ReadingPoint, items: ReadingLandmark[], edge: number): number | undefined {
  const anchor = items.find((item) => item.id === point.anchor);
  if (anchor) return anchor.top - point.offset;
  // A deleted item cannot retain a pixel position. Keep the nearest surviving
  // following item readable, then fall back to the preceding item.
  for (const id of [...point.after, ...point.before]) {
    const survivor = items.find((item) => item.id === id);
    if (survivor) return survivor.top - edge;
  }
  return undefined;
}

function validPoint(value: unknown): value is ReadingPoint {
  if (!value || typeof value !== 'object') return false;
  const p = value as ReadingPoint;
  const id = (value: unknown): value is string =>
    typeof value === 'string' && value.length > 0 && value.length <= 256 && !/[\u0000-\u001f]/u.test(value);
  return (
    id(p.anchor) &&
    Number.isFinite(p.offset) &&
    Math.abs(p.offset) < 1e7 &&
    Number.isFinite(p.y) &&
    p.y >= 0 &&
    p.y < 1e8 &&
    Array.isArray(p.after) &&
    p.after.length <= 12 &&
    p.after.every(id) &&
    Array.isArray(p.before) &&
    p.before.length <= 12 &&
    p.before.every(id)
  );
}

function savedPoints(): { scope: string; point: ReadingPoint }[] {
  try {
    const raw = sessionStorage.getItem(storageKey);
    if (!raw || raw.length > 65536) return [];
    const values: unknown = JSON.parse(raw);
    return Array.isArray(values) && values.length <= 12
      ? values.filter(
          (value) => value && typeof value.scope === 'string' && value.scope.length <= 4096 && validPoint(value.point),
        )
      : [];
  } catch {
    return [];
  }
}

function savePoint(scope: string, point: ReadingPoint | undefined): void {
  try {
    const values = savedPoints().filter((value) => value.scope !== scope);
    if (point) values.push({ scope, point });
    sessionStorage.setItem(storageKey, JSON.stringify(values.slice(-12)));
  } catch {
    /* Reading remains usable when tab storage is unavailable. */
  }
}

export function notifyReadingNavigation(): void {
  window.dispatchEvent(new Event(navigationEvent));
}

export function retainReadingTarget(anchor: string, offset: number): void {
  window.dispatchEvent(new CustomEvent(navigationEvent, { detail: { anchor, offset } }));
}

export function scrollToReadingTarget(element: HTMLElement): void {
  notifyReadingNavigation();
  element.scrollIntoView();
}

/** Puts a landmark just under the header, and holds it there while the page around it loads. */
export function scrollBelowHeader(element: HTMLElement, anchor: string): void {
  const edge = Math.max(0, document.querySelector('.mast')?.getBoundingClientRect().bottom ?? 0) + 12;
  notifyReadingNavigation();
  window.scrollBy({ top: element.getBoundingClientRect().top - edge, left: 0, behavior: 'instant' });
  retainReadingTarget(anchor, edge);
}

// On a new link the old page may have been scrolled thousands of pixels.
// A short loading shell can clamp the first scroll. Retry as it fills, yielding
// immediately to reader input or a more specific jump.
export function usePageStart() {
  const { pathname, hash, state } = useLocation();
  const navigation = useNavigationType();
  const previous = useRef(pathname);
  const content = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const changed = previous.current !== pathname;
    previous.current = pathname;
    const page = content.current;
    if (!changed || !page || navigation !== 'PUSH' || hash || state?.openAt) return;
    const header = document.querySelector('.mast');
    const align = () => {
      const edge = Math.max(0, header?.getBoundingClientRect().bottom ?? 0) + 12;
      const top = page.getBoundingClientRect().top - edge;
      if (Math.abs(top) > 0.5) window.scrollBy({ top, behavior: 'instant' });
    };
    const sizes = new ResizeObserver(align);
    sizes.observe(page);
    if (page.parentElement) sizes.observe(page.closest('main') ?? page.parentElement);
    const events = [navigationEvent, 'wheel', 'touchstart', 'pointerdown', 'keydown'];
    const stop = () => {
      sizes.disconnect();
      for (const event of events) window.removeEventListener(event, stop);
    };
    for (const event of events) window.addEventListener(event, stop, { passive: true });
    align();
    return stop;
  }, [pathname, hash, state, navigation]);
  return content;
}

// Follow stable document landmarks, not total page height. A tab-local position
// contains only opaque UI identities and offsets, never copied project content.
export function useReadingPosition(
  root: RefObject<HTMLElement | null>,
  scope: string,
  restore: boolean,
  anchorQueue = false,
): boolean {
  const initial = useMemo(
    () => (restore ? savedPoints().find((value) => value.scope === scope)?.point : undefined),
    [scope, restore],
  );
  useLayoutEffect(() => {
    const element = root.current;
    if (!element) return;
    let point = initial,
      pendingRestore = !!initial,
      followingTarget = anchorQueue && !!initial,
      touching = false,
      scrollbarPointer: number | undefined,
      frame = 0,
      readerUntil = 0;
    let queuePoint: ReadingPoint | undefined;
    let ownScrollY: number | undefined;
    let followedLayout: { top: number; height: number; scroll: number; remaining: number } | undefined;
    const documentRoot = document.documentElement;
    const previousAnchoring = documentRoot.style.overflowAnchor;
    if (initial || element.querySelector(selector)) {
      if (initial || !anchorQueue) documentRoot.style.overflowAnchor = 'none';
      history.scrollRestoration = 'manual';
    }
    const header = document.querySelector('.mast');
    const edge = () => Math.max(0, header?.getBoundingClientRect().bottom ?? 0) + 12;
    const landmarks = (query = selector): ReadingLandmark[] =>
      [...element.querySelectorAll<HTMLElement>(query)].flatMap((node) => {
        const box = node.getBoundingClientRect();
        return box.height > 0 ? [{ id: node.dataset.readingAnchor!, top: box.top, bottom: box.bottom }] : [];
      });
    const capture = (items = landmarks()) => captureReadingPoint(items, edge(), window.innerHeight, window.scrollY);
    const moveBy = (delta: number) => {
      if (Math.abs(delta) <= 0.5) return;
      const before = window.scrollY;
      window.scrollBy({ top: delta, left: 0, behavior: 'instant' });
      if (window.scrollY !== before) ownScrollY = window.scrollY;
    };
    const reconcile = () => {
      frame = 0;
      const items = landmarks();
      documentRoot.style.overflowAnchor =
        pendingRestore || followingTarget || (!anchorQueue && items.length) ? 'none' : previousAnchoring;
      history.scrollRestoration = items.length || pendingRestore ? 'manual' : 'auto';
      const reading = touching || scrollbarPointer !== undefined || performance.now() < readerUntil;
      if (anchorQueue && !pendingRestore && !followingTarget) {
        const scrollBefore = window.scrollY;
        const rows = landmarks(queueRows);
        const current = rows.find((row) => row.id === queuePoint?.anchor);
        if (queuePoint && !reading) {
          if (current) {
            const offset = current.top - queuePoint.offset;
            const documentDelta = offset + window.scrollY - queuePoint.y;
            // Correct only layout above this row. If native anchoring already
            // kept it in place, its remaining viewport offset is zero.
            if (Math.abs(documentDelta) > 0.5) moveBy(offset);
          } else {
            const offset = readingCorrection(queuePoint, rows, edge());
            if (offset !== undefined) moveBy(offset);
          }
        }
        // The rectangles are still current unless the correction moved the viewport.
        const moved = window.scrollY !== scrollBefore;
        queuePoint = capture(moved ? landmarks(queueRows) : rows);
        point = capture(moved ? landmarks() : items);
        return;
      }
      if (reading) {
        point = capture(items);
        return;
      }
      if (point) {
        const region = point.anchor.startsWith('review-') ? 'reviews' : 'delivery';
        if (pendingRestore) {
          const renderedRegion =
            element.querySelector(`[data-reading-region="${region}"]`) ??
            (region === 'reviews' ? element.querySelector('[data-reading-region="delivery"]') : null);
          // The queue and delivery advertise readiness even while loading. A route
          // with neither marker does not own an asynchronous region restore.
          if (renderedRegion && renderedRegion.getAttribute('data-reading-ready') !== 'true') return;
        }
        const delta = readingCorrection(point, items, edge());
        if (delta === undefined && (pendingRestore || followingTarget)) {
          // A completed window can legitimately lose every retained landmark
          // (expired cursor, removed jobs, changed membership). Release the
          // restore rather than suppressing reader scroll forever.
          pendingRestore = false;
          followingTarget = false;
          point = undefined;
        } else if (delta !== undefined) {
          const scrollBefore = window.scrollY;
          moveBy(delta);
          if (followingTarget) {
            const target = items.find((item) => item.id === point!.anchor);
            const scroll = window.scrollY;
            followedLayout = target && {
              top: target.top + scrollBefore,
              height: documentRoot.scrollHeight,
              scroll,
              remaining: delta - (scroll - scrollBefore),
            };
          }
          pendingRestore = false;
        }
        if (anchorQueue && !pendingRestore && !followingTarget) {
          documentRoot.style.overflowAnchor = previousAnchoring;
        }
      }
      const retainedIndex = point ? items.findIndex((item) => item.id === point!.anchor) : -1;
      if (point && retainedIndex >= 0) {
        // Compensation must not select a neighbour or accumulate fractional
        // scroll rounding. Only reader input chooses a new surviving anchor.
        point = {
          ...point,
          y: window.scrollY,
          after: items.slice(retainedIndex + 1, retainedIndex + 13).map((item) => item.id),
          before: items
            .slice(Math.max(0, retainedIndex - 12), retainedIndex)
            .reverse()
            .map((item) => item.id),
        };
      } else point = capture();
    };
    const schedule = () => {
      if (!frame) frame = requestAnimationFrame(reconcile);
    };
    const scroll = () => {
      if (ownScrollY !== undefined) {
        const expected = ownScrollY;
        ownScrollY = undefined;
        if (window.scrollY === expected) return;
      }
      // A target moving in document space is still settling. A scroll with
      // stable geometry can choose a new reading point, including via script.
      if (pendingRestore || (frame && !anchorQueue)) return;
      if (followingTarget) {
        const target = landmarks().find((item) => item.id === point?.anchor);
        if (
          !target ||
          !followedLayout ||
          documentRoot.scrollHeight !== followedLayout.height ||
          Math.abs(target.top + window.scrollY - followedLayout.top) > 0.5 ||
          // A browser scroll towards a clamped target can finish part of the jump.
          (Math.abs(followedLayout.remaining) > 0.5 &&
            (window.scrollY - followedLayout.scroll) * followedLayout.remaining > 0)
        )
          return;
        followingTarget = false;
        schedule();
      }
      pendingRestore = false;
      point = capture();
      if (anchorQueue) queuePoint = capture(landmarks(queueRows));
      readerUntil = performance.now() + 100;
    };
    const reader = () => {
      ownScrollY = undefined;
      followedLayout = undefined;
      pendingRestore = false;
      followingTarget = false;
      readerUntil = performance.now() + 150;
      point = capture();
      if (anchorQueue) queuePoint = capture(landmarks(queueRows));
      if (anchorQueue) schedule();
    };
    const touch = (event: TouchEvent) => {
      touching = event.touches.length > 0;
      reader();
    };
    const key = (event: KeyboardEvent) => {
      if (['ArrowUp', 'ArrowDown', 'PageUp', 'PageDown', 'Home', 'End', ' ', 'Tab'].includes(event.key)) reader();
    };
    const scrollbar = (event: PointerEvent) => {
      if (event.target !== documentRoot || event.button !== 0) return;
      scrollbarPointer = event.pointerId;
      reader();
    };
    const finishScrollbar = (event: PointerEvent) => {
      if (event.pointerId !== scrollbarPointer) return;
      scrollbarPointer = undefined;
      reader();
    };
    const blurScrollbar = () => {
      scrollbarPointer = undefined;
    };
    const navigate = (event: Event) => {
      reader();
      const target = (event as CustomEvent<{ anchor: string; offset: number }>).detail;
      point = target && { ...target, y: window.scrollY, before: [], after: [] };
      if (point) {
        // Reaching the offset once does not mean the queue above it has
        // settled. Keep following the target until reader input takes over.
        readerUntil = 0;
        ownScrollY = window.scrollY;
        followingTarget = anchorQueue;
      }
      schedule();
    };
    const save = () => savePoint(scope, point);
    const reconcileBeforePaint = () => {
      cancelAnimationFrame(frame);
      reconcile();
    };
    const changes = new MutationObserver(() => {
      if (anchorQueue && !pendingRestore && !followingTarget) reconcileBeforePaint();
      else schedule();
    });
    changes.observe(element, { childList: true, subtree: true, characterData: true, attributes: true });
    // ResizeObserver delivers after animation-frame callbacks but before paint.
    // Reuse any queued reconciliation rather than showing an uncompensated frame.
    const sizes = new ResizeObserver(reconcileBeforePaint);
    sizes.observe(element);
    // The reachable offset also changes when content below the workspace grows.
    if (anchorQueue && document.body) sizes.observe(document.body);
    if (header) sizes.observe(header);
    window.addEventListener('scroll', scroll, { passive: true });
    window.addEventListener('wheel', reader, { passive: true });
    window.addEventListener('touchmove', reader, { passive: true });
    if (anchorQueue) {
      window.addEventListener('touchstart', touch, { passive: true });
      window.addEventListener('touchend', touch, { passive: true });
      window.addEventListener('touchcancel', touch, { passive: true });
    }
    window.addEventListener('pointerdown', scrollbar, { passive: true });
    window.addEventListener('pointerup', finishScrollbar, { passive: true });
    window.addEventListener('pointercancel', finishScrollbar, { passive: true });
    window.addEventListener('blur', blurScrollbar);
    window.addEventListener('keydown', key);
    window.addEventListener('pagehide', save);
    window.addEventListener(saveEvent, save);
    window.addEventListener(navigationEvent, navigate);
    schedule();
    return () => {
      save();
      cancelAnimationFrame(frame);
      changes.disconnect();
      sizes.disconnect();
      documentRoot.style.overflowAnchor = previousAnchoring;
      history.scrollRestoration = 'auto';
      window.removeEventListener('scroll', scroll);
      window.removeEventListener('wheel', reader);
      window.removeEventListener('touchmove', reader);
      if (anchorQueue) {
        window.removeEventListener('touchstart', touch);
        window.removeEventListener('touchend', touch);
        window.removeEventListener('touchcancel', touch);
      }
      window.removeEventListener('pointerdown', scrollbar);
      window.removeEventListener('pointerup', finishScrollbar);
      window.removeEventListener('pointercancel', finishScrollbar);
      window.removeEventListener('blur', blurScrollbar);
      window.removeEventListener('keydown', key);
      window.removeEventListener('pagehide', save);
      window.removeEventListener(saveEvent, save);
      window.removeEventListener(navigationEvent, navigate);
    };
  }, [root, scope, initial, anchorQueue]);
  return !!initial;
}
