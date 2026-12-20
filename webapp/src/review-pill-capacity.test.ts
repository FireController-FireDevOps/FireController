import { afterEach, describe, expect, it, vi } from 'vitest';
import { reviewPillCapacity, useReviewPillCapacity } from './review-pill-capacity';

describe('review preview capacity', () => {
  it('fills a single desktop row with however many whole pills fit', () => {
    for (const [width, count] of [
      [75, 1],
      [76, 1],
      [156, 1],
      [157, 2],
      [480, 5],
      [481, 6],
      [561, 6],
      [562, 7],
      [643, 8],
      [1000, 12],
      [2000, 24],
    ]) {
      expect(reviewPillCapacity(width, false)).toBe(count);
      if (width >= 76) expect(count * 76 + (count - 1) * 5).toBeLessThanOrEqual(width);
    }
  });
  it('preserves the six-item mobile grid regardless of lane width', () => {
    for (const width of [240, 320, 390, 600]) expect(reviewPillCapacity(width, true)).toBe(6);
  });
});

const hooks = vi.hoisted(() => ({
  element: { clientWidth: 507 },
  effect: undefined as (() => void | (() => void)) | undefined,
  setCapacity: vi.fn(),
}));
vi.mock('react', async (original) => ({
  ...(await original<typeof import('react')>()),
  useRef: () => ({ current: hooks.element }),
  useState: () => [undefined, hooks.setCapacity],
  useLayoutEffect: (effect: () => void | (() => void)) => {
    hooks.effect = effect;
  },
}));

afterEach(() => vi.unstubAllGlobals());

it('measures fractional content before and after resize without counting borders or transforms', () => {
  const style = {
    width: '508.5px',
    boxSizing: 'border-box',
    paddingLeft: '13px',
    paddingRight: '13px',
    borderLeftWidth: '1px',
    borderRightWidth: '1px',
  };
  const media = {
    matches: false,
    addEventListener: vi.fn(),
    removeEventListener: vi.fn(),
  };
  let resize!: ResizeObserverCallback;
  vi.stubGlobal('matchMedia', () => media);
  vi.stubGlobal('getComputedStyle', () => style);
  vi.stubGlobal(
    'ResizeObserver',
    class {
      constructor(callback: ResizeObserverCallback) {
        resize = callback;
      }
      observe() {}
      disconnect() {}
    },
  );

  useReviewPillCapacity();
  const cleanup = hooks.effect?.();
  const notifyWidth = (width: number) =>
    resize([{ contentRect: { width } } as ResizeObserverEntry], {} as ResizeObserver);
  const changeMedia = () => media.addEventListener.mock.calls[0][1]();
  try {
    expect(hooks.setCapacity).toHaveBeenLastCalledWith(5);
    notifyWidth(481);
    expect(hooks.setCapacity).toHaveBeenLastCalledWith(6);
    notifyWidth(480.5);
    expect(hooks.setCapacity).toHaveBeenLastCalledWith(5);

    media.matches = true;
    changeMedia();
    notifyWidth(240);
    expect(hooks.setCapacity).toHaveBeenLastCalledWith(6);

    media.matches = false;
    style.boxSizing = 'content-box';
    style.width = '481px';
    changeMedia();
    expect(hooks.setCapacity).toHaveBeenLastCalledWith(6);

    style.width = 'auto';
    changeMedia();
    expect(hooks.setCapacity).toHaveBeenLastCalledWith(5);
  } finally {
    cleanup?.();
  }
});
