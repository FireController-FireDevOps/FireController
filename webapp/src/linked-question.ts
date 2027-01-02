import { useEffect, useRef, useState } from 'react';
import { useLocation } from 'react-router';
import { scrollToReadingTarget } from './reading-position';

const settleMs = 3000;

/** Puts an element just below the page's header, and keeps it there while the page above it loads. */
function bringToTop(element: HTMLElement, remainingMs: number, complete: () => void): () => void {
  let active = true;
  const show = () => {
    if (!active) return;
    const header = document.querySelector('.mast')?.getBoundingClientRect();
    element.style.scrollMarginTop = `var(--project-anchor-gap, ${Math.max(0, header?.bottom ?? 0) + 12}px)`;
    scrollToReadingTarget(element);
  };
  const sizes = new ResizeObserver(show);
  const stop = () => {
    if (!active) return;
    active = false;
    clearTimeout(timer);
    sizes.disconnect();
    for (const event of ['wheel', 'touchstart', 'keydown', 'pointerdown']) window.removeEventListener(event, finish);
  };
  const finish = () => {
    if (!active) return;
    stop();
    complete();
  };
  const timer = setTimeout(finish, remainingMs);
  for (const event of ['wheel', 'touchstart', 'keydown', 'pointerdown'])
    window.addEventListener(event, finish, { passive: true });
  show();
  sizes.observe(document.body);
  return stop;
}

/** The question or conversation a tapped notification opened, from the address: /inbox#question_… or #conv_… */
export function useLinkedQuestion({
  ids,
  updatedAt,
  refetch,
}: {
  /** Every question and conversation the inbox holds now. */
  ids: string[];
  updatedAt: number;
  refetch: () => Promise<unknown>;
}): { id: string; missing: boolean } {
  const location = useLocation();
  const id = /^#(?:question|conv)_[A-Za-z0-9_-]{1,120}$/.test(location.hash) ? location.hash.slice(1) : '';
  const found = ids.includes(id);
  const loaded = updatedAt > 0;
  const shown = useRef<unknown>(undefined);
  const settling = useRef<{ location: unknown; until: number } | undefined>(undefined);
  const [missing, setMissing] = useState<unknown>();
  useEffect(() => {
    if (!id || !loaded || shown.current === location) return;
    const element = found ? document.getElementById(id) : null;
    if (element) {
      // Cleanup can interrupt settling without completing it (for example in StrictMode).
      // A restart for the same location keeps the original bounded settling window.
      let attempt = settling.current;
      if (!attempt || attempt.location !== location) {
        attempt = { location, until: performance.now() + settleMs };
        settling.current = attempt;
      }
      const remaining = attempt.until - performance.now();
      if (remaining <= 0) {
        shown.current = location;
        return;
      }
      return bringToTop(element, remaining, () => {
        shown.current = location;
      });
    }
    // What is on screen can be older than the notification.
    let current = true;
    void refetch().then(() => current && setMissing(location));
    return () => {
      current = false;
    };
  }, [id, loaded, found, location, refetch]);
  return { id, missing: Boolean(id) && !found && missing === location };
}
