import { useLayoutEffect, useRef, useState } from 'react';

// Matches the shared desktop pill's 76px width and 5px gap. Phones, up to the
// same width as the three-column tiles in queue-card.css, retain
// two rows of three; hidden older rounds remain in full history.
export const reviewPillMobileQuery = '(max-width:650px)';

export function reviewPillCapacity(width: number, mobile: boolean): number {
  return mobile ? 6 : Math.max(1, Math.floor((width + 5) / 81));
}
export function useReviewPillCapacity() {
  const ref = useRef<HTMLElement>(null);
  const [capacity, setCapacity] = useState<number>();
  useLayoutEffect(() => {
    const element = ref.current;
    if (!element) return;
    const mobile = matchMedia(reviewPillMobileQuery);
    const update = () => {
      if (mobile.matches) {
        setCapacity(reviewPillCapacity(0, true));
        return;
      }
      const style = getComputedStyle(element);
      const width = style.width.endsWith('px') ? parseFloat(style.width) : NaN;
      const padding = parseFloat(style.paddingLeft) + parseFloat(style.paddingRight);
      const border = parseFloat(style.borderLeftWidth) + parseFloat(style.borderRightWidth);
      // Resolved CSS width is unaffected by visual transforms. If the box is
      // not laid out yet, don't round an integer clientWidth up to a whole pill.
      const content = !Number.isFinite(width)
        ? element.clientWidth - padding - 0.5
        : style.boxSizing === 'border-box'
          ? width - padding - border
          : width;
      setCapacity(reviewPillCapacity(content, false));
    };
    const observer = new ResizeObserver(([entry]) => {
      if (entry) setCapacity(reviewPillCapacity(entry.contentRect.width, mobile.matches));
    });
    observer.observe(element);
    mobile.addEventListener('change', update);
    update();
    return () => {
      observer.disconnect();
      mobile.removeEventListener('change', update);
    };
  }, []);
  return { ref, capacity: capacity ?? 6, measured: capacity !== undefined };
}
