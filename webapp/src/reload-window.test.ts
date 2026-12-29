import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  readReloadWindow,
  saveReloadWindow,
  validQueueWindow,
  validWindowDepth,
  useReloadWindow,
} from './reload-window';
const hooks = vi.hoisted(() => ({
  index: 0,
  state: [] as unknown[],
  dependencies: [] as (unknown[] | undefined)[],
  effects: [] as (() => void)[],
}));
vi.mock('react', async (original) => ({
  ...(await original<typeof import('react')>()),
  useState: (initial: unknown) => {
    const index = hooks.index++;
    if (!(index in hooks.state)) hooks.state[index] = typeof initial === 'function' ? initial() : initial;
    return [
      hooks.state[index],
      (update: unknown) => {
        hooks.state[index] = typeof update === 'function' ? update(hooks.state[index]) : update;
      },
    ];
  },
  useLayoutEffect: (effect: () => void, dependencies: unknown[]) => {
    const index = hooks.index++,
      before = hooks.dependencies[index];
    if (!before || dependencies.some((value, at) => !Object.is(value, before[at]))) {
      hooks.dependencies[index] = dependencies;
      hooks.effects.push(effect);
    }
  },
}));
afterEach(() => {
  vi.unstubAllGlobals();
  hooks.index = 0;
  hooks.state = [];
  hooks.dependencies = [];
  hooks.effects = [];
});
describe('history-entry reload windows', () => {
  it('preserves router state and exact queue trail/snapshot with isolated session/worker scopes', () => {
    const stored = {
      state: { key: 'router-key', idx: 3, usr: { selected: 'route' } } as Record<string, unknown>,
      replaceState: vi.fn((next: Record<string, unknown>) => {
        stored.state = next;
      }),
    };
    vi.stubGlobal('history', stored);
    const window = { trail: ['', 'signed-opaque-cursor'], index: 1, snapshot: 'review_snapshot_one' };
    expect(saveReloadWindow('session-one/worker-one/recent', window)).toBe(true);
    expect(
      readReloadWindow(
        'session-one/worker-one/recent',
        { trail: [''], index: 0, snapshot: 'current' },
        validQueueWindow,
      ),
    ).toEqual(window);
    expect(stored.state).toMatchObject({ key: 'router-key', idx: 3, usr: { selected: 'route' } });
    expect(readReloadWindow('session-two/worker-one/recent', 0, validWindowDepth)).toBe(0);
    expect(readReloadWindow('session-one/worker-two/recent', 0, validWindowDepth)).toBe(0);
  });
  it('bounds stored selectors and continuation depth, rejecting malformed and oversized windows', () => {
    vi.stubGlobal('history', { state: {}, replaceState: vi.fn() });
    expect(validWindowDepth(20)).toBe(true);
    expect(validWindowDepth(21)).toBe(false);
    expect(validQueueWindow({ trail: ['', 'cursor'], index: 2, snapshot: 'current' })).toBe(false);
    expect(validQueueWindow({ trail: Array(21).fill(''), index: 0, snapshot: 'current' })).toBe(false);
    expect(validQueueWindow({ trail: ['', 'x'.repeat(4097)], index: 1, snapshot: 'current' })).toBe(false);
    expect(saveReloadWindow('scope', 'x'.repeat(32769))).toBe(false);
    expect(saveReloadWindow('x'.repeat(1025), 1)).toBe(false);
  });
  it('refuses inaccessible history and treats corrupt retained state as the initial window', () => {
    vi.stubGlobal('history', {
      state: { firecontrollerWindows: [{ scope: 'scope', value: { index: -1 } }] },
      replaceState: () => {
        throw new Error('denied');
      },
    });
    expect(readReloadWindow('scope', { trail: [''], index: 0, snapshot: 'current' }, validQueueWindow).index).toBe(0);
    expect(saveReloadWindow('scope', 1)).toBe(false);
  });
});

it('copies the live page on hash PUSH and restores each POP entry without overwriting its own page', () => {
  let entry = 'A';
  const historyEntries = new Map<string, Record<string, unknown>>([
    ['A', { key: 'A', idx: 1 }],
    ['B', { key: 'B', idx: 2 }],
  ]);
  vi.stubGlobal('history', {
    get state() {
      return historyEntries.get(entry);
    },
    replaceState: (next: Record<string, unknown>) => historyEntries.set(entry, structuredClone(next)),
  });
  const first = { trail: [''], index: 0, snapshot: 'current' };
  const render = (key: string, pop: boolean) => {
    entry = key;
    hooks.index = 0;
    const result = useReloadWindow('session/worker/recent', first, validQueueWindow, key, pop);
    const effects = hooks.effects.splice(0);
    effects.forEach((effect) => effect());
    return result;
  };
  let [, change] = render('A', true);
  change({ trail: ['', 'page-two-cursor'], index: 1, snapshot: 'review_snapshot_one' });
  render('A', true);
  [, change] = render('B', false); // Same-path #review-queue PUSH keeps the visible page.
  expect(readReloadWindow('session/worker/recent', first, validQueueWindow).index).toBe(1);
  change(first);
  render('B', false);
  expect(render('A', true)[0].index).toBe(1);
  expect(render('B', true)[0].index).toBe(0);
});

it('starts a queue-head navigation at the current page despite retained pagination, but still permits paging afterward', () => {
  const first = { trail: [''], index: 0, snapshot: 'current' };
  const older = { trail: ['', 'older-cursor'], index: 1, snapshot: 'older-snapshot' };
  const stored = {
    state: { key: 'head', firecontrollerWindows: [{ scope: 'queue', value: older }] },
    replaceState: vi.fn(),
  };
  vi.stubGlobal('history', stored);
  const render = (key = 'head') => {
    hooks.index = 0;
    const result = useReloadWindow('queue', first, validQueueWindow, key, true, false);
    hooks.effects.splice(0).forEach((effect) => effect());
    return result;
  };
  const [value, change] = render();
  expect(value).toEqual(first);
  expect(stored.replaceState).toHaveBeenCalledWith(
    expect.objectContaining({ firecontrollerWindows: [{ scope: 'queue', value: first }] }),
    '',
  );
  change(older);
  expect(render()[0]).toEqual(older);
  expect(render('back-to-head')[0]).toEqual(first);
});

it.each(['missing', 'corrupt'])('uses the initial window when a POP destination is %s', (kind) => {
  let entry = 'A';
  const scope = 'session/worker/recent';
  const first = { trail: [''], index: 0, snapshot: 'current' };
  const second = { trail: ['', 'page-two'], index: 1, snapshot: 'older' };
  const historyEntries = new Map<string, Record<string, unknown>>([
    ['A', { key: 'A', idx: 1 }],
    ['B', { key: 'B', idx: 2 }],
  ]);
  vi.stubGlobal('history', {
    get state() {
      return historyEntries.get(entry);
    },
    replaceState: (next: Record<string, unknown>) => historyEntries.set(entry, structuredClone(next)),
  });
  const render = (key: string, pop: boolean) => {
    entry = key;
    hooks.index = 0;
    const result = useReloadWindow(scope, first, validQueueWindow, key, pop);
    hooks.effects.splice(0).forEach((effect) => effect());
    return result;
  };
  const [, change] = render('A', true);
  change(second);
  render('A', true);
  expect(render('B', false)[0]).toEqual(second); // PUSH keeps the live page.
  historyEntries.set(
    'A',
    kind === 'missing'
      ? { key: 'A', idx: 1 }
      : { key: 'A', idx: 1, firecontrollerWindows: [{ scope, value: { index: -1 } }] },
  );
  expect(render('A', true)[0]).toEqual(first);
  expect(readReloadWindow(scope, second, validQueueWindow)).toEqual(first);
  expect(historyEntries.get('A')).toMatchObject({ key: 'A', idx: 1 });
  expect(render('B', true)[0]).toEqual(second);
});

it('enforces the serialized UTF-8 byte limit for individual windows and the complete entry list', () => {
  const scope = 'queue';
  const fallback = { trail: [''], index: 0, snapshot: 'current' };
  const oversized = { trail: ['', ...Array(4).fill('界'.repeat(4000))], index: 4, snapshot: 'current' };
  const bytes = (value: unknown) => new TextEncoder().encode(JSON.stringify(value)).byteLength;
  const limit = 32 << 10;
  const stored = {
    state: { key: 'router-key', firecontrollerWindows: [{ scope, value: oversized }] } as Record<string, unknown>,
    replaceState: vi.fn((next: Record<string, unknown>) => {
      stored.state = structuredClone(next);
    }),
  };
  vi.stubGlobal('history', stored);
  expect(validQueueWindow(oversized)).toBe(true);
  expect(JSON.stringify(oversized).length).toBeLessThan(limit);
  expect(bytes(oversized)).toBeGreaterThan(limit);
  expect(readReloadWindow(scope, fallback, validQueueWindow)).toEqual(fallback);
  expect(saveReloadWindow(scope, oversized)).toBe(false);
  expect(stored.replaceState).not.toHaveBeenCalled();

  const prefix = '界'.repeat(10000);
  const exact = prefix + 'a'.repeat(limit - bytes([{ scope, value: prefix }]));
  expect(bytes([{ scope, value: exact }])).toBe(limit);
  expect(saveReloadWindow(scope, exact)).toBe(true);
  expect(saveReloadWindow(scope, exact + 'a')).toBe(false);
  expect(stored.state).toMatchObject({ key: 'router-key', firecontrollerWindows: [{ scope, value: exact }] });
  expect(saveReloadWindow('other', 'a')).toBe(false); // Aggregate limit, individually small.
  expect(stored.replaceState).toHaveBeenCalledTimes(1);
});

it('rejects sparse cursor trails even when the selected index is a hole', () => {
  const trail = [''];
  trail.length = 2;
  const sparse = { trail, index: 1, snapshot: 'current' };
  const fallback = { trail: [''], index: 0, snapshot: 'current' };
  vi.stubGlobal('history', { state: { firecontrollerWindows: [{ scope: 'queue', value: sparse }] } });
  expect(validQueueWindow(sparse)).toBe(false);
  expect(readReloadWindow('queue', fallback, validQueueWindow)).toEqual(fallback);
  expect(validQueueWindow({ ...sparse, trail: ['', 'cursor'] })).toBe(true);
});
