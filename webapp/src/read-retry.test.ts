import { afterEach, expect, it, vi } from 'vitest';
import { ApiError } from './api';
import { recoverOverloaded, refreshEvery, retryDelay, retryOverloaded } from './read-retry';

const refused = new ApiError('overloaded', 'Busy', 503);
const restarting = new ApiError('service_restarting', 'Restarting', 502);
const failed = (error: unknown) => ({ state: { status: 'error', error } });

afterEach(() => vi.restoreAllMocks());

it('retries only a refused read, a few times', () => {
  expect([0, 3, 4].map((failures) => retryOverloaded(failures, refused))).toEqual([true, true, false]);
  expect(retryOverloaded(0, new ApiError('forbidden', 'No', 403))).toBe(false);
  expect(retryOverloaded(0, new ApiError('unavailable', 'Down', 503))).toBe(false);
});

it('keeps asking while the service restarts', () => {
  expect([0, 3, 4].map((failures) => retryOverloaded(failures, restarting))).toEqual([true, true, false]);
  expect(recoverOverloaded(failed(restarting))).toBe(15_000);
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
