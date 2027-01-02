import { useSyncExternalStore } from 'react';

const phoneQuery = '(max-width: 650px)';
const hasMedia = () => typeof window !== 'undefined' && typeof window.matchMedia === 'function';
function subscribePhone(change: () => void) {
  if (!hasMedia()) return () => {};
  const media = window.matchMedia(phoneQuery);
  media.addEventListener('change', change);
  return () => media.removeEventListener('change', change);
}
export function usePhone(): boolean {
  const phone = () => hasMedia() && window.matchMedia(phoneQuery).matches;
  return useSyncExternalStore(subscribePhone, phone, phone);
}

/**
 * An iPhone lets the page stretch past its top and fills the gap with the
 * document's background, which leaves a pale strip between the header and the
 * clock. Near the top the document takes the header's colour instead.
 *
 * The same colour fills a stretch past the bottom, so it only applies while the
 * end of the page is well out of reach. A short page keeps its own colour.
 */
export function headerFillsTop(scrollY: number, screenHeight: number, pageHeight: number): boolean {
  return pageHeight >= screenHeight * 2 && scrollY < screenHeight / 2;
}

export function watchHeaderEdge(root: HTMLElement, content: Element): void {
  const update = () =>
    root.classList.toggle('header-edge', headerFillsTop(window.scrollY, window.innerHeight, root.scrollHeight));
  window.addEventListener('scroll', update, { passive: true });
  window.addEventListener('resize', update);
  new ResizeObserver(update).observe(content);
  update();
}

export function scrollPaddingTop(): number {
  return parseFloat(getComputedStyle(document.documentElement).scrollPaddingTop) || 0;
}

// On desktop the tabs start below the banner. Reserve their eventual height
// even when jumping from above the banner, before they have stuck to the mast.
export function readingEdge(): number {
  const mast = document.querySelector('.mast')?.getBoundingClientRect();
  const tabs = document.querySelector('.navigation:not(.phone-tabs)')?.getBoundingClientRect();
  return (tabs?.height ? (mast?.height ?? 0) + tabs.height : Math.max(0, mast?.bottom ?? 0)) + 12;
}

/** Desktop tab ref. Both bars can resize independently when labels wrap or fonts load. */
export function watchProjectTabs(tabs: HTMLElement | null) {
  const mast = document.querySelector('.workspace-mast');
  if (!tabs || !mast) return;
  const root = document.documentElement.style;
  const measure = () => {
    const height = mast.getBoundingClientRect().height;
    tabs.style.setProperty('--mast-height', `${height}px`);
    root.setProperty('--project-header', `${height + tabs.getBoundingClientRect().height}px`);
  };
  const sizes = new ResizeObserver(measure);
  sizes.observe(mast, { box: 'border-box' });
  sizes.observe(tabs, { box: 'border-box' });
  measure();
  return () => {
    sizes.disconnect();
    root.removeProperty('--project-header');
    tabs.style.removeProperty('--mast-height');
  };
}
