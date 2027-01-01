import { afterEach, describe, expect, it, vi } from 'vitest';
import { readReloadWindow, saveReloadWindow, validWindowDepth, useReloadWindow } from './reload-window';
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
  it('preserves router state and exact queue depth with isolated session/worker scopes', () => {
    const stored = {
      state: { key: 'router-key', idx: 3, usr: { selected: 'route' } } as Record<string, unknown>,
      replaceState: vi.fn((next: Record<string, unknown>) => {
        stored.state = next;
      }),
    };
    vi.stubGlobal('history', stored);
    const window = 3;
    expect(saveReloadWindow('session-one/worker-one/recent', window)).toBe(true);
    expect(readReloadWindow('session-one/worker-one/recent', 1, validWindowDepth)).toEqual(window);
    expect(stored.state).toMatchObject({ key: 'router-key', idx: 3, usr: { selected: 'route' } });
    expect(readReloadWindow('session-two/worker-one/recent', 0, validWindowDepth)).toBe(0);
    expect(readReloadWindow('session-one/worker-two/recent', 0, validWindowDepth)).toBe(0);
  });
  it('bounds stored selectors and continuation depth, rejecting malformed and oversized windows', () => {
    vi.stubGlobal('history', { state: {}, replaceState: vi.fn() });
    expect(validWindowDepth(20)).toBe(true);
    expect(validWindowDepth(21)).toBe(false);
    // An older tab's saved cursors are no depth.
    expect(validWindowDepth({ trail: ['', 'cursor'], index: 1, snapshot: 'current' })).toBe(false);
    expect(validWindowDepth(1.5)).toBe(false);
    expect(validWindowDepth('2')).toBe(false);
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
    expect(readReloadWindow('scope', 1, validWindowDepth)).toBe(1);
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
  const first = 1;
  const render = (key: string, pop: boolean) => {
    entry = key;
    hooks.index = 0;
    const result = useReloadWindow('session/worker/recent', first, validWindowDepth, key, pop);
    const effects = hooks.effects.splice(0);
    effects.forEach((effect) => effect());
    return result;
  };
  let [, change] = render('A', true);
  change(2);
  render('A', true);
  [, change] = render('B', false); // Same-path #review-queue PUSH keeps the visible page.
  expect(readReloadWindow('session/worker/recent', first, validWindowDepth)).toBe(2);
  change(first);
  render('B', false);
  expect(render('A', true)[0]).toBe(2);
  expect(render('B', true)[0]).toBe(1);
});

it('starts a queue-head navigation at the current page despite retained pagination, but still permits paging afterward', () => {
  const first = 1;
  const older = 2;
  const stored = {
    state: { key: 'head', firecontrollerWindows: [{ scope: 'queue', value: older }] },
    replaceState: vi.fn(),
  };
  vi.stubGlobal('history', stored);
  const render = (key = 'head') => {
    hooks.index = 0;
    const result = useReloadWindow('queue', first, validWindowDepth, key, true, false);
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
  const first = 1;
  const second = 2;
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
    const result = useReloadWindow(scope, first, validWindowDepth, key, pop);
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
  expect(readReloadWindow(scope, second, validWindowDepth)).toEqual(first);
  expect(historyEntries.get('A')).toMatchObject({ key: 'A', idx: 1 });
  expect(render('B', true)[0]).toEqual(second);
});

it('enforces the serialized UTF-8 byte limit for individual windows and the complete entry list', () => {
  const scope = 'queue';
  const fallback = '';
  const oversized = '界'.repeat(16000);
  const bytes = (value: unknown) => new TextEncoder().encode(JSON.stringify(value)).byteLength;
  const text = (value: unknown): value is string => typeof value === 'string';
  const limit = 32 << 10;
  const stored = {
    state: { key: 'router-key', firecontrollerWindows: [{ scope, value: oversized }] } as Record<string, unknown>,
    replaceState: vi.fn((next: Record<string, unknown>) => {
      stored.state = structuredClone(next);
    }),
  };
  vi.stubGlobal('history', stored);
  expect(text(oversized)).toBe(true);
  expect(JSON.stringify(oversized).length).toBeLessThan(limit);
  expect(bytes(oversized)).toBeGreaterThan(limit);
  expect(readReloadWindow(scope, fallback, text)).toEqual(fallback);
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
