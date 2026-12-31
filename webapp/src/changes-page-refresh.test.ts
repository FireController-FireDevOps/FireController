import { environmentManager, focusManager, QueryClient, QueryObserver } from '@tanstack/react-query';
import { expect, it, vi } from 'vitest';
import { ApiError } from './api';
import { changesQueryOptions } from './changes-page';
import type { Session } from './workspace';

it('refreshes an expiring change using the server window while the page stays open', async () => {
  vi.useFakeTimers();
  const wasServer = environmentManager.isServer();
  environmentManager.setIsServer(() => false);
  focusManager.setFocused(true);
  // Server's fixture cutoff: the entry is still inside the window at the
  // initial read, and outside it on the next read five minutes later.
  const now = new Date('2026-12-22T12:00:00Z');
  vi.setSystemTime(now);
  const item = { job_id: 'job_one', title: 'Old change', body: 'Still current.', at: '2026-12-08T12:00:30Z' };
  const reading = vi.fn(async (_signal: AbortSignal, _headlines: boolean) => ({
    project_id: 'project_one',
    days: 14,
    items: Date.now() <= +now + 30_000 ? [item] : [],
  }));
  const session = {
    project: { id: 'project_one' },
    controller: new AbortController(),
    projectController: new AbortController(),
    api: { changes: reading },
  } as unknown as Session;
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const observer = new QueryObserver(client, changesQueryOptions(session, ['fc', 'session', 'project_one']));
  const stop = observer.subscribe(() => {});
  try {
    await vi.advanceTimersByTimeAsync(0);
    expect(observer.getCurrentResult().data?.items).toEqual([item]);
    await vi.advanceTimersByTimeAsync(299_999);
    expect(reading).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(1);
    expect(reading).toHaveBeenCalledTimes(2);
    expect(observer.getCurrentResult().data?.items).toEqual([]);
    expect(reading).toHaveBeenLastCalledWith(expect.any(AbortSignal), false);
    focusManager.setFocused(false);
    await vi.advanceTimersByTimeAsync(900_000);
    expect(reading).toHaveBeenCalledTimes(2);
    focusManager.setFocused(true);
    reading.mockRejectedValueOnce(new ApiError('forbidden', 'Access ended', 403));
    await vi.advanceTimersByTimeAsync(300_000);
    expect(reading).toHaveBeenCalledTimes(3);
    expect(observer.getCurrentResult().isError).toBe(true);
    await vi.advanceTimersByTimeAsync(900_000);
    expect(reading).toHaveBeenCalledTimes(3);
  } finally {
    stop();
    client.clear();
    focusManager.setFocused(undefined);
    environmentManager.setIsServer(() => wasServer);
    vi.useRealTimers();
  }
});
