import { describe, expect, it, vi } from 'vitest';
import { ApiError } from './api';
import { retryDelay, retryOverloaded } from './read-retry';

describe('bounded overloaded-read retry', () => {
  it('retries only exact temporary admission refusal, at most four times', () => {
    const overloaded = new ApiError('overloaded', 'temporary', 503);
    expect([0,1,2,3,4,5].map(n => retryOverloaded(n, overloaded))).toEqual([true,true,true,true,false,false]);
    for (const failure of [new ApiError('forbidden', 'no', 403), new ApiError('unavailable', 'no', 503), new ApiError('overloaded', 'no', 500), new Error('other')])
      expect(retryOverloaded(0, failure)).toBe(false);
  });
  it('jitter scales the short backoff without adding an unbounded delay', () => {
    const spy = vi.spyOn(Math, 'random').mockReturnValue(0);
    expect([0,1,2,3].map(retryDelay)).toEqual([375,750,1500,3000]);
    spy.mockReturnValue(0.999);
    expect(retryDelay(3)).toBeLessThan(9000);
    spy.mockRestore();
  });
});
