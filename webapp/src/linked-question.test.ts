import { afterEach, beforeEach, expect, it, vi } from 'vitest';

const hooks = vi.hoisted(() => ({
  refs: [] as { current: unknown }[],
  index: 0,
  effect: undefined as (() => void | (() => void)) | undefined,
  location: { hash: '#question_example' },
  scroll: vi.fn(),
}));

vi.mock('react', () => ({
  useRef: (value: unknown) => (hooks.refs[hooks.index++] ??= { current: value }),
  useState: () => [undefined, vi.fn()],
  useEffect: (effect: () => void | (() => void)) => {
    hooks.effect = effect;
  },
}));
vi.mock('react-router', () => ({ useLocation: () => hooks.location }));
vi.mock('./reading-position', () => ({ scrollToReadingTarget: hooks.scroll }));

import { useLinkedQuestion } from './linked-question';

let now = 0;
let observing = false;
let resize: (() => void) | undefined;
const listeners = new Map<string, () => void>();

beforeEach(() => {
  hooks.refs.length = 0;
  hooks.scroll.mockClear();
  now = 0;
  observing = false;
  listeners.clear();
  vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
  vi.stubGlobal('performance', { now: () => now });
  vi.stubGlobal('document', {
    body: {},
    querySelector: () => null,
    getElementById: () => ({ style: {} }),
  });
  vi.stubGlobal('window', {
    addEventListener: (name: string, listener: () => void) => listeners.set(name, listener),
    removeEventListener: (name: string, listener: () => void) => {
      if (listeners.get(name) === listener) listeners.delete(name);
    },
  });
  vi.stubGlobal(
    'ResizeObserver',
    class {
      constructor(callback: () => void) {
        resize = callback;
      }
      observe() {
        observing = true;
      }
      disconnect() {
        observing = false;
      }
    },
  );
});
afterEach(() => {
  vi.clearAllTimers();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

function mountEffect() {
  hooks.index = 0;
  useLinkedQuestion({ ids: ['question_example'], updatedAt: 1, refetch: async () => {} });
  return hooks.effect!();
}
function advance(ms: number) {
  now += ms;
  vi.advanceTimersByTime(ms);
}

it('restarts interrupted settling without extending its original deadline', () => {
  const cleanup = mountEffect();
  expect(hooks.scroll).toHaveBeenCalledTimes(1);
  advance(1000);
  cleanup?.();
  expect(observing).toBe(false);
  expect(listeners.size).toBe(0);

  mountEffect();
  expect(hooks.scroll).toHaveBeenCalledTimes(2);
  expect(observing).toBe(true);
  resize?.();
  expect(hooks.scroll).toHaveBeenCalledTimes(3);
  advance(1999);
  expect(observing).toBe(true);
  advance(1);
  expect(observing).toBe(false);
  expect(listeners.size).toBe(0);
  mountEffect();
  expect(hooks.scroll).toHaveBeenCalledTimes(3);
});

it('does not resume settling after the user interacts', () => {
  mountEffect();
  expect(hooks.scroll).toHaveBeenCalledTimes(1);
  listeners.get('wheel')?.();
  expect(observing).toBe(false);
  expect(listeners.size).toBe(0);
  mountEffect();
  expect(hooks.scroll).toHaveBeenCalledTimes(1);
});
