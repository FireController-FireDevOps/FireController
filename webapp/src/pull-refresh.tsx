import { useEffect, useLayoutEffect, useRef } from 'react';
import './pull-refresh.css';

/** Further than an ordinary flick to the top. */
export const pullDistance = 90;

export type PullPoint = { x: number; y: number };

/** A clear downward pull that is still held out when the finger lifts. */
export function pulledDown(from: PullPoint, to: PullPoint): boolean {
  const down = to.y - from.y;
  return down >= pullDistance && Math.abs(to.x - from.x) < down / 2;
}

// Only an iPhone or iPad Home Screen app has no pull to refresh of its own:
// Safari, and apps installed on Android, already reload the page.
const needsPull = () => (navigator as { standalone?: boolean }).standalone === true;

const typing = 'input:not([type="checkbox"], [type="radio"]), textarea, select, [contenteditable]';
const popup = 'dialog[open], [popover]:popover-open, details[name="header-popover"][open]';

/** The page itself must be what moves: not a popup, a field or a scrolled box. */
function pullsPage(target: EventTarget | null): boolean {
  if (window.scrollY > 0 || !(target instanceof Element)) return false;
  if (document.activeElement?.matches(typing) || target.closest(typing)) return false;
  if (window.getSelection()?.isCollapsed === false) return false;
  for (let box: Element | null = target; box && box !== document.body; box = box.parentElement)
    if (box.scrollTop > 0) return false;
  return true;
}

/**
 * Pulling the page down in the Home Screen app does what the header's refresh
 * button does. The page keeps its own bounce; while the refresh runs, a strip
 * in the header's colour holds the gap open with a spinner in it.
 */
export function PullRefresh({ refreshing, refresh }: { refreshing: boolean; refresh(): void }) {
  const strip = useRef<HTMLDivElement>(null);
  const latest = useRef(refresh);
  const running = useRef(refreshing);
  const pulled = useRef(false);
  useEffect(() => {
    latest.current = refresh;
    running.current = refreshing;
  });
  useEffect(() => {
    if (!needsPull()) return;
    let from: PullPoint | undefined;
    // Read before the press itself closes an open menu.
    let busy = false;
    const press = () => {
      busy = document.querySelector(popup) !== null;
    };
    const start = (event: TouchEvent) => {
      const touch = event.touches[0];
      pulled.current &&= running.current;
      from =
        event.touches.length === 1 && !busy && pullsPage(event.target)
          ? { x: touch.clientX, y: touch.clientY }
          : undefined;
    };
    const end = (event: TouchEvent) => {
      const touch = event.changedTouches[0];
      const began = from;
      from = undefined;
      if (
        began &&
        !running.current &&
        window.scrollY <= 0 &&
        pulledDown(began, { x: touch.clientX, y: touch.clientY })
      ) {
        pulled.current = true;
        latest.current();
      }
    };
    const cancel = () => {
      from = undefined;
    };
    document.addEventListener('pointerdown', press, true);
    document.addEventListener('touchstart', start, { passive: true });
    document.addEventListener('touchend', end, { passive: true });
    document.addEventListener('touchcancel', cancel, { passive: true });
    return () => {
      document.removeEventListener('pointerdown', press, true);
      document.removeEventListener('touchstart', start);
      document.removeEventListener('touchend', end);
      document.removeEventListener('touchcancel', cancel);
    };
  }, []);
  useLayoutEffect(() => {
    const element = strip.current;
    if (!element) return;
    if (refreshing && pulled.current) {
      element.classList.add('pull-refresh-open');
      return;
    }
    if (refreshing) return;
    pulled.current = false;
    if (!element.classList.contains('pull-refresh-open')) return;
    // Someone who has scrolled on keeps their place as the strip above goes.
    const scrolled = window.scrollY;
    const height = element.offsetHeight;
    if (scrolled > 0) element.style.transition = 'none';
    element.classList.remove('pull-refresh-open');
    if (scrolled > 0) {
      window.scrollTo(0, Math.max(0, scrolled - height));
      element.style.transition = '';
    }
  }, [refreshing]);
  return (
    <div ref={strip} className="pull-refresh" aria-hidden="true">
      <span className="loading-spinner" />
    </div>
  );
}
