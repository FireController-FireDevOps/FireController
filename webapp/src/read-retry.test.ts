import { QueryClient, QueryObserver } from '@tanstack/react-query';
import { afterEach, expect, it, vi } from 'vitest';
import { Api, ApiError } from './api';
import {
  isRecoverableRead,
  openingRead,
  retryOnReconnect,
  recoverOverloaded,
  refreshEvery,
  retryDelay,
  retryOverloaded,
} from './read-retry';

const refused = new ApiError('overloaded', 'Busy', 503);
const restarting = new ApiError('service_restarting', 'Restarting', 502);
const failed = (error: unknown) => ({ state: { status: 'error', error } });

afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

it('retries only a refused read, a few times', () => {
  expect([0, 3, 4].map((failures) => retryOverloaded(failures, refused))).toEqual([true, true, false]);
  expect(retryOverloaded(0, new ApiError('forbidden', 'No', 403))).toBe(false);
  expect(retryOverloaded(0, new ApiError('unavailable', 'Down', 503))).toBe(false);
});

it('keeps asking while the service restarts', () => {
  expect([0, 3, 4].map((failures) => retryOverloaded(failures, restarting))).toEqual([true, true, false]);
  expect(recoverOverloaded(failed(restarting))).toBe(15_000);
});

it('asks again after a gateway page, but not after an unknown service error', async () => {
  vi.stubGlobal('location', { origin: 'https://service.example' });
  const failure = async (status: number, body: string, type: string) => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => new Response(body, { status, headers: { 'content-type': type } })),
    );
    return (await new Api('token', 'project_one').connect().catch((error: unknown) => error)) as ApiError;
  };
  for (const status of [502, 503, 504]) {
    const error = await failure(status, '<html>Bad Gateway</html>', 'text/html');
    expect(error).toMatchObject({ code: 'service_restarting', status });
    expect(retryOverloaded(0, error)).toBe(true);
  }
  const busy = JSON.stringify({ error: { code: 'overloaded', message: 'Busy' } });
  expect(await failure(503, busy, 'application/json')).toMatchObject({ code: 'overloaded', status: 503 });
  expect(retryOverloaded(0, await failure(502, '{"error":{"code":"other"}}', 'application/json'))).toBe(false);
});

it('spreads retries that were refused together', () => {
  const random = vi.spyOn(Math, 'random').mockReturnValue(0);
  expect(retryDelay(0)).toBe(375);
  random.mockReturnValue(1);
  expect(retryDelay(0)).toBe(1125);
  expect(retryDelay(3)).toBe(9000);
});

it('keeps trying after the last retry, and never sooner than a shorter refresh', () => {
  expect(recoverOverloaded(failed(refused))).toBe(15_000);
  expect(recoverOverloaded(failed(new ApiError('forbidden', 'No', 403)))).toBe(false);
  expect(recoverOverloaded({ state: { status: 'success', error: null } })).toBe(false);
  expect(refreshEvery(300_000)(failed(refused))).toBe(15_000);
  expect(refreshEvery(300_000)({ state: { status: 'success', error: null } })).toBe(300_000);
  expect(refreshEvery(10_000)(failed(refused))).toBe(10_000);
});

it.each(['deadline_exceeded', 'connection_failed'])('recovers a %s read once and on reconnect', async (code) => {
  const failure = new ApiError(code, 'Lost');
  const client = new QueryClient({
    defaultOptions: {
      queries: { retry: retryOverloaded, retryDelay: 0, refetchOnReconnect: retryOnReconnect, staleTime: Infinity },
    },
  });
  const key = ['session-a', 'job'];
  client.setQueryData(key, 'previous');
  const read = vi.fn().mockRejectedValueOnce(failure).mockRejectedValueOnce(failure).mockResolvedValue('updated');
  const observer = new QueryObserver(client, { queryKey: key, queryFn: read });
  const stop = observer.subscribe(() => {});
  try {
    await observer.refetch();
    expect(read).toHaveBeenCalledTimes(2);
    expect(observer.getCurrentResult()).toMatchObject({ data: 'previous', error: failure });
    expect(isRecoverableRead(failure)).toBe(true);
    expect(recoverOverloaded(failed(failure))).toBe(false);
    expect(refreshEvery(300000)(observer.getCurrentQuery())).toBe(15000);
    expect(client.getQueryData(['session-b', 'job'])).toBeUndefined();
    client.getQueryCache().onOnline();
    await vi.waitFor(() => expect(observer.getCurrentResult().data).toBe('updated'));
    client.getQueryCache().onOnline();
    expect(read).toHaveBeenCalledTimes(3);
  } finally {
    stop();
    client.clear();
  }
});

it('leaves cancellation, denied access, uncertain actions and malformed responses alone', () => {
  for (const error of [
    new ApiError('cancelled', ''),
    new ApiError('forbidden', '', 403),
    new ApiError('connection_failed', '', 0, true),
    new ApiError('deadline_exceeded', '', 503),
    new ApiError('invalid_response', ''),
  ]) {
    expect(retryOverloaded(0, error)).toBe(false);
    expect(retryOnReconnect(failed(error))).toBe(false);
    expect(isRecoverableRead(error)).toBe(false);
  }
});

it.each([refused, restarting, new ApiError('deadline_exceeded', ''), new ApiError('connection_failed', '')])(
  'opens after a temporary $code failure with a fresh read',
  async (error) => {
    vi.useFakeTimers();
    try {
      const read = vi.fn().mockRejectedValueOnce(error).mockResolvedValue('open');
      const result = openingRead(new AbortController().signal, read);
      await vi.advanceTimersByTimeAsync(374);
      expect(read).toHaveBeenCalledTimes(1);
      await vi.advanceTimersByTimeAsync(751);
      await expect(result).resolves.toBe('open');
      expect(read).toHaveBeenCalledTimes(2);
    } finally {
      vi.useRealTimers();
    }
  },
);

it('cancels a pending opening retry and never retries refused access', async () => {
  const controller = new AbortController();
  const read = vi.fn().mockRejectedValue(refused);
  const result = openingRead(controller.signal, read);
  await Promise.resolve();
  controller.abort();
  await expect(result).rejects.toMatchObject({ name: 'AbortError' });
  expect(read).toHaveBeenCalledTimes(1);
  const denied = new ApiError('forbidden', '', 403);
  const access = vi.fn().mockRejectedValue(denied);
  await expect(openingRead(new AbortController().signal, access)).rejects.toBe(denied);
  expect(access).toHaveBeenCalledTimes(1);
});
