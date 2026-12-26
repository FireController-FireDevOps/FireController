import { ApiError } from './api';

// The service refuses a read that cannot finish in time (503 overloaded), and
// the gateway answers for it while it restarts. Neither says anything about the
// data, so a view asks again by itself instead of leaving a gap until the next
// refresh. Any other failure is final at once.
export const isOverloaded = (error: unknown) =>
  error instanceof ApiError &&
  ((error.status === 503 && error.code === 'overloaded') || error.code === 'service_restarting');

export const retryOverloaded = (failures: number, error: Error) => failures < 4 && isOverloaded(error);

// About 0.8, 1.5, 3 and 6 seconds, each spread by half either way: one page's
// reads are refused together and must not come back together.
export const retryDelay = (failures: number) => 750 * 2 ** failures * (0.5 + Math.random());

type ReadState = { state: { status: string; error?: unknown } };

// After the last retry the view says the read failed, and still tries again.
export const recoverOverloaded = (query: ReadState) =>
  query.state.status === 'error' && isOverloaded(query.state.error) ? 15_000 : false;

/** A periodic refresh that also recovers a refused read sooner than its period. */
export const refreshEvery = (period: number) => (query: ReadState) =>
  Math.min(period, recoverOverloaded(query) || period);
