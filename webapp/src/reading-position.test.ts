import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  captureReadingPoint,
  notifyReadingNavigation,
  readingCorrection,
  retainReadingTarget,
  saveReadingPosition,
  usePageStart,
  useReadingPosition,
} from './reading-position';

const hooks = vi.hoisted(() => ({
  effect: undefined as (() => void | (() => void)) | undefined,
  previous: { current: '' },
  route: { pathname: '', hash: '', state: null as null | { openAt: string } },
  navigation: 'PUSH',
}));
vi.mock('react-router', () => ({
  useLocation: () => hooks.route,
  useNavigationType: () => hooks.navigation,
}));
vi.mock('react', async (importOriginal) => ({
  ...(await importOriginal<typeof import('react')>()),
  useRef: (initial: unknown) => (typeof initial === 'string' ? hooks.previous : { current: initial }),
  useMemo: (factory: () => unknown) => factory(),
  useLayoutEffect: (effect: () => void | (() => void)) => {
    hooks.effect = effect;
  },
}));

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  hooks.effect = undefined;
});

describe('opening a page from the queue', () => {
  it.each([
    { navigation: 'PUSH', hash: '', state: null, align: true },
    { navigation: 'POP', hash: '', state: null, align: false },
    { navigation: 'PUSH', hash: '#delivery-title', state: null, align: false },
    { navigation: 'PUSH', hash: '', state: { openAt: 'review-queue-head' }, align: false },
    { navigation: 'PUSH', hash: '', state: { openAt: 'tabs' }, align: false },
  ])('respects the destination on $navigation $hash $state', ({ navigation, hash, state, align }) => {
    hooks.previous.current = '/reviews';
    hooks.route = { pathname: '/jobs', hash, state };
    hooks.navigation = navigation;
    let resize: (() => void) | undefined;
    vi.stubGlobal(
      'ResizeObserver',
      class {
        constructor(fn: () => void) {
          resize = fn;
        }
        observe() {}
        disconnect() {
          resize = undefined;
        }
      },
    );
    const scrollBy = vi.fn();
    vi.stubGlobal('window', Object.assign(new EventTarget(), { scrollBy }));
    vi.stubGlobal('document', { querySelector: () => ({ getBoundingClientRect: () => ({ bottom: 68 }) }) });
    const page = usePageStart();
    let top = -1220;
    page.current = { getBoundingClientRect: () => ({ top }) } as HTMLDivElement;
    const cleanup = hooks.effect?.();
    if (align) {
      expect(scrollBy).toHaveBeenCalledWith({ top: -1300, behavior: 'instant' });
      // The opening shell was too short. A resize makes the heading reachable.
      top = 230;
      resize?.();
      expect(scrollBy).toHaveBeenLastCalledWith({ top: 150, behavior: 'instant' });
      window.dispatchEvent(new Event('wheel'));
      resize?.();
      expect(scrollBy).toHaveBeenCalledTimes(2);
    } else expect(scrollBy).not.toHaveBeenCalled();
    cleanup?.();
  });
});

const rows = [
  { id: 'previous', top: -300, bottom: -50 },
  { id: 'reading', top: -50, bottom: 450 },
  { id: 'next', top: 450, bottom: 900 },
];
describe('reading position across layout changes', () => {
  it('keeps the same visible item and offset after insertion, removal or resizing above it', () => {
    const point = captureReadingPoint(rows, 80, 800, 1000)!;
    expect(point.anchor).toBe('reading');
    for (const change of [0, 300, -250]) {
      expect(
        readingCorrection(
          point,
          rows.map((row) => ({ ...row, top: row.top + change, bottom: row.bottom + change })),
          80,
        ),
      ).toBe(change);
    }
  });
  it('prefers a readable next row to a clipped edge, but keeps a tall row and a short last row', () => {
    const clipped = { id: 'edge', top: -440, bottom: 94 };
    const next = { id: 'reading', top: 100, bottom: 540 };
    const point = captureReadingPoint([clipped, next], 80, 844, 1200)!;
    expect(point.anchor).toBe('reading');
    expect(readingCorrection(point, [{ ...next, top: 600 }, clipped], 80)).toBe(500);
    expect(captureReadingPoint([clipped], 80, 844, 1200)?.anchor).toBe('edge');
    const tall = { id: 'tall', top: -2400, bottom: 310 };
    expect(captureReadingPoint([tall, { ...next, top: 320 }], 80, 844, 1200)?.anchor).toBe('tall');
  });
  it('uses the nearest surviving next item if the item being read is removed', () => {
    const point = captureReadingPoint(rows, 80, 800, 1000)!;
    expect(readingCorrection(point, [rows[0], { ...rows[2], top: -50 }], 80)).toBe(-130);
    expect(readingCorrection(point, [rows[0]], 80)).toBe(-380);
    expect(readingCorrection(point, [], 80)).toBeUndefined();
  });
  it('does not anchor the top of the page or an unpopulated loading shell', () => {
    expect(captureReadingPoint(rows, 80, 800, 0)).toBeUndefined();
    expect(captureReadingPoint([], 80, 800, 1000)).toBeUndefined();
    const nested = [...rows, { id: 'visible-channel', top: 50, bottom: 450 }];
    expect(captureReadingPoint(nested, 80, 800, 1000)?.anchor).toBe('visible-channel');
  });

  it.each([
    { view: 'other landmarks', queue: false, native: false, corrects: true },
    { view: 'the queue with native anchoring', queue: true, native: true, corrects: false },
    { view: 'the queue without native anchoring', queue: true, native: false, corrects: true },
    {
      view: 'a non-queue page during a long scrollbar drag',
      queue: false,
      native: false,
      corrects: false,
      drags: true,
    },
    {
      view: 'the queue after removal of its anchor',
      queue: true,
      native: false,
      corrects: true,
      removesAnchor: true,
    },
  ])('preserves continuity through a layout change on $view', ({ queue, native, corrects, removesAnchor, drags }) => {
    const events = new EventTarget(),
      frames = new Map<number, FrameRequestCallback>();
    let nextFrame = 0,
      top = -50,
      removed = false,
      nextTop = 450,
      mutate = () => {},
      resize = () => {};
    const scrollBy = vi.fn();
    const browser = Object.assign(events, { innerHeight: 800, scrollY: 1000, scrollBy });
    vi.stubGlobal('window', browser);
    vi.stubGlobal('history', { scrollRestoration: 'auto' });
    vi.stubGlobal('sessionStorage', { getItem: () => null, setItem: vi.fn() });
    vi.stubGlobal('document', {
      documentElement: { style: { overflowAnchor: '' } },
      querySelector: () => ({ getBoundingClientRect: () => ({ bottom: 80 }) }),
    });
    vi.stubGlobal('requestAnimationFrame', (callback: FrameRequestCallback) => {
      frames.set(++nextFrame, callback);
      return nextFrame;
    });
    vi.stubGlobal('cancelAnimationFrame', (id: number) => frames.delete(id));
    vi.stubGlobal(
      'MutationObserver',
      class {
        constructor(callback: () => void) {
          mutate = callback;
        }
        observe() {}
        disconnect() {}
      },
    );
    vi.stubGlobal(
      'ResizeObserver',
      class {
        constructor(callback: () => void) {
          resize = callback;
        }
        observe() {}
        disconnect() {}
      },
    );
    vi.spyOn(performance, 'now').mockReturnValue(1000);
    const row = {
      dataset: { readingAnchor: 'review-reading' },
      getBoundingClientRect: vi.fn(() => ({ top, bottom: top + 500, height: 500 })),
    };
    const following = {
      dataset: { readingAnchor: 'review-following' },
      getBoundingClientRect: () => ({ top: nextTop, bottom: nextTop + 500, height: 500 }),
    };
    const root = {
      querySelector: () => (removed ? following : row),
      querySelectorAll: () => (removed ? [following] : removesAnchor ? [row, following] : [row]),
    } as unknown as HTMLElement;
    const flush = () => {
      const pending = [...frames.values()];
      frames.clear();
      pending.forEach((callback) => callback(1000));
    };
    useReadingPosition({ current: root }, 'project-section-regression', false, queue);
    const cleanup = hooks.effect!();
    try {
      flush(); // Capture the ordinary review reading point.
      saveReadingPosition(); // Deployment saves synchronously, before navigating.
      expect(sessionStorage.setItem).toHaveBeenCalledWith(
        'firecontroller.reading-position.v1',
        expect.stringContaining('review-reading'),
      );
      const saved = JSON.parse(vi.mocked(sessionStorage.setItem).mock.calls.at(-1)![1]);
      expect(saved[0].point).toMatchObject({ anchor: 'review-reading', offset: -50, y: 1000 });
      if (drags) {
        const down = Object.assign(new Event('pointerdown'), { button: 0, pointerId: 7 });
        Object.defineProperty(down, 'target', { value: document.documentElement });
        events.dispatchEvent(down);
        vi.spyOn(performance, 'now').mockReturnValue(2000);
        mutate();
        expect(frames.size).toBe(1);
        browser.scrollY += 300;
        top -= 300;
        events.dispatchEvent(new Event('scroll'));
        flush();
        expect(scrollBy).not.toHaveBeenCalled();
        events.dispatchEvent(Object.assign(new Event('pointerup'), { pointerId: 7 }));
        vi.spyOn(performance, 'now').mockReturnValue(3000);
        top += 100;
        resize();
        expect(scrollBy).toHaveBeenCalledWith({ top: 100, left: 0, behavior: 'instant' });
        return;
      }
      if (removesAnchor) {
        removed = true;
        nextTop = -50;
        resize();
        flush();
        expect(scrollBy).toHaveBeenCalledWith({ top: -142, left: 0, behavior: 'instant' });
        return;
      }
      if (native)
        browser.scrollY += 300; // Native anchoring already kept the row in place.
      else top += 300;
      if (!queue) {
        mutate();
        mutate();
        expect(frames.size).toBe(1);
      }
      row.getBoundingClientRect.mockClear();
      resize();
      if (queue && native) expect(row.getBoundingClientRect).toHaveBeenCalledTimes(2);
      expect(frames.size).toBe(0);
      expect(document.documentElement.style.overflowAnchor).toBe(queue ? '' : 'none');
      if (corrects) expect(scrollBy).toHaveBeenCalledWith({ top: 300, left: 0, behavior: 'instant' });
      else {
        expect(scrollBy).not.toHaveBeenCalled();
        top += 100; // Native anchoring kept a different row this time.
        resize();
        expect(scrollBy).toHaveBeenCalledWith({ top: 100, left: 0, behavior: 'instant' });
      }
      scrollBy.mockClear();
      top += 200;
      if (!queue) {
        mutate();
        expect(frames.size).toBe(1);
      }
      notifyReadingNavigation(); // The Project section click precedes its native fragment jump.
      top = 1200; // Native navigation has moved away from the old review landmark.
      if (queue) resize();
      flush();
      expect(scrollBy).not.toHaveBeenCalled();
      if (queue && !native) {
        top = -50;
        events.dispatchEvent(Object.assign(new Event('touchstart'), { touches: [{}] }));
        vi.spyOn(performance, 'now').mockReturnValue(2000);
        top += 300;
        resize();
        flush();
        expect(scrollBy).not.toHaveBeenCalled();
      }
    } finally {
      if (typeof cleanup === 'function') cleanup();
    }
  });

  it.each(['delivery', 'reviews', 'no region', 'no landmarks'])(
    'uses the available layout for a legacy review anchor (%s)',
    (layout) => {
      const reviewsPresent = layout === 'reviews';
      const deliveryPresent = reviewsPresent || layout === 'delivery';
      const hasLandmark = layout !== 'no landmarks';
      let deliveryReady = false;
      let reviewsReady = false;
      let resize = () => {};
      let frame: FrameRequestCallback | undefined;
      const scrollBy = vi.fn();
      vi.stubGlobal('window', Object.assign(new EventTarget(), { innerHeight: 800, scrollY: 0, scrollBy }));
      vi.stubGlobal('history', { scrollRestoration: 'auto' });
      vi.stubGlobal('document', { documentElement: { style: { overflowAnchor: '' } }, querySelector: () => null });
      vi.stubGlobal('sessionStorage', {
        getItem: () =>
          JSON.stringify([
            {
              scope: 'legacy',
              point: { anchor: 'review-missing', offset: 30, y: 750, before: [], after: ['inbox-neighbor'] },
            },
          ]),
        setItem: vi.fn(),
      });
      vi.stubGlobal('requestAnimationFrame', (callback: FrameRequestCallback) => {
        frame = callback;
        return 1;
      });
      vi.stubGlobal('cancelAnimationFrame', () => {
        frame = undefined;
      });
      vi.stubGlobal(
        'MutationObserver',
        class {
          observe() {}
          disconnect() {}
        },
      );
      vi.stubGlobal(
        'ResizeObserver',
        class {
          constructor(callback: () => void) {
            resize = callback;
          }
          observe() {}
          disconnect() {}
        },
      );
      const row = {
        dataset: { readingAnchor: 'inbox-neighbor' },
        getBoundingClientRect: () => ({ top: 1100, bottom: 1700, height: 600 }),
      };
      const readiness = (ready: boolean) => ({
        getAttribute: (name: string) => (name === 'data-reading-ready' ? String(ready) : null),
      });
      const root = {
        querySelector: (selector: string) => {
          if (selector === '[data-reading-region="reviews"]') return reviewsPresent ? readiness(reviewsReady) : null;
          if (selector === '[data-reading-region="delivery"]') return deliveryPresent ? readiness(deliveryReady) : null;
          return selector === '[data-reading-anchor]' ? row : null;
        },
        querySelectorAll: (selector: string) => (selector === '[data-reading-anchor]' && hasLandmark ? [row] : []),
      } as unknown as HTMLElement;
      useReadingPosition({ current: root }, 'legacy', true);
      const cleanup = hooks.effect!();
      try {
        frame?.(1000);
        if (!deliveryPresent) {
          resize();
          if (hasLandmark) {
            expect(scrollBy).toHaveBeenCalledExactlyOnceWith({ top: 1088, left: 0, behavior: 'instant' });
          } else {
            expect(scrollBy).not.toHaveBeenCalled();
            expect(history.scrollRestoration).toBe('auto');
            expect(document.documentElement.style.overflowAnchor).toBe('');
          }
          expect(sessionStorage.setItem).not.toHaveBeenCalled();
          return;
        }
        expect(scrollBy).not.toHaveBeenCalled();
        deliveryReady = true;
        resize();
        if (reviewsPresent) {
          expect(scrollBy).not.toHaveBeenCalled();
          reviewsReady = true;
          resize();
        }
        expect(scrollBy).toHaveBeenCalledTimes(1);
        expect(scrollBy).toHaveBeenCalledWith({ top: 1088, left: 0, behavior: 'instant' });
      } finally {
        if (typeof cleanup === 'function') cleanup();
      }
    },
  );

  it.each([false, true])('holds a clamped queue offset as content loads (restore: %s)', (restore) => {
    const events = new EventTarget();
    let nextFrame = 0,
      top = 438,
      maxScrollY = 1000,
      ready = !restore,
      resize = () => {};
    const frames = new Map<number, FrameRequestCallback>();
    const browser = Object.assign(events, {
      innerHeight: 800,
      scrollY: 1000,
      scrollBy: ({ top: delta }: ScrollToOptions) => {
        const before = browser.scrollY;
        browser.scrollY = Math.min(maxScrollY, before + (delta ?? 0));
        top -= browser.scrollY - before;
      },
    });
    vi.stubGlobal('window', browser);
    vi.stubGlobal('history', { scrollRestoration: 'auto' });
    vi.stubGlobal('document', { documentElement: { style: { overflowAnchor: '' } }, querySelector: () => null });
    vi.stubGlobal('sessionStorage', {
      getItem: () =>
        JSON.stringify([
          {
            scope: 'clamped-queue-jump',
            point: { anchor: 'review-pr-32', offset: 160, y: 1000, before: [], after: [] },
          },
        ]),
      setItem: vi.fn(),
    });
    vi.stubGlobal('requestAnimationFrame', (callback: FrameRequestCallback) => {
      frames.set(++nextFrame, callback);
      return nextFrame;
    });
    vi.stubGlobal('cancelAnimationFrame', (id: number) => frames.delete(id));
    vi.stubGlobal(
      'MutationObserver',
      class {
        observe() {}
        disconnect() {}
      },
    );
    vi.stubGlobal(
      'ResizeObserver',
      class {
        constructor(callback: () => void) {
          resize = callback;
        }
        observe() {}
        disconnect() {}
      },
    );
    const row = {
      dataset: { readingAnchor: 'review-pr-32' },
      getBoundingClientRect: () => ({ top, bottom: top + 400, height: 400 }),
      getAttribute: () => (ready ? 'true' : 'false'),
    };
    const root = { querySelector: () => row, querySelectorAll: () => [row] } as unknown as HTMLElement;
    const flush = () => {
      const pending = [...frames.values()];
      frames.clear();
      pending.forEach((callback) => callback(1000));
    };

    useReadingPosition({ current: root }, 'clamped-queue-jump', restore, true);
    const cleanup = hooks.effect!();
    try {
      if (!restore) retainReadingTarget('review-pr-32', 160);
      flush();
      expect(top).toBe(438);

      // The browser can continue a clamped jump as content below it grows.
      maxScrollY += 20;
      browser.scrollY += 20;
      top -= 20;
      events.dispatchEvent(new Event('scroll'));

      // Delivery arrives above the queue and expands the scrollable page.
      maxScrollY += 580;
      top += 200;
      ready = true;
      resize();
      expect(top).toBe(160);
      expect(frames.size).toBe(0);
      resize(); // A repeated notification with unchanged geometry is a no-op.
      expect(top).toBe(160);
      expect(frames.size).toBe(0);

      // Browser reload restoration emits scroll and more queue data arrives
      // after the explicit target has already reached its offset once.
      browser.scrollY -= 20;
      top += 60;
      events.dispatchEvent(new Event('scroll'));
      resize();
      flush();
      expect(top).toBe(160);
      expect(document.documentElement.style.overflowAnchor).toBe('none');

      events.dispatchEvent(new Event('wheel'));
      flush();
      expect(document.documentElement.style.overflowAnchor).toBe('');
    } finally {
      if (typeof cleanup === 'function') cleanup();
    }
  });
});
