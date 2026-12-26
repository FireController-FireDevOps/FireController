import { afterEach, expect, it, vi } from 'vitest';
import { CoalescedRefresh } from './live-refresh';

afterEach(() => vi.useRealTimers());

it('answers the first change at once and merges the rest of a burst into one read per gap', async () => {
  vi.useFakeTimers();
  const runs: number[][] = [];
  const lifetime = new AbortController();
  const refresh = new CoalescedRefresh<number[]>(
    (pending, next) => [...(pending ?? []), ...next],
    async (value) => void runs.push(value),
    vi.fn(),
    lifetime.signal,
    300,
    3000,
  );
  // One change a second for nine seconds, as a finishing review sends them.
  for (let second = 0; second < 9; second++) {
    refresh.request([second]);
    await vi.advanceTimersByTimeAsync(300);
    if (second === 0) expect(runs).toEqual([[0]]);
    await vi.advanceTimersByTimeAsync(700);
  }
  await vi.advanceTimersByTimeAsync(1000);
  expect(runs).toEqual([[0], [1, 2, 3], [4, 5, 6], [7, 8]]);
  // After a quiet spell the next change is quick again.
  await vi.advanceTimersByTimeAsync(3000);
  refresh.request([9]);
  await vi.advanceTimersByTimeAsync(300);
  expect(runs.at(-1)).toEqual([9]);
  lifetime.abort();
});
