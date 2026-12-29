import { ApiError } from './api';

export const isOverloaded = (error: unknown): boolean =>
  error instanceof ApiError && error.status === 503 && error.code === 'overloaded';

// Retry only an exact transient read-admission refusal. Each query owns a finite
// budget and cancellation; mutations never use this query default.
export const retryOverloaded = (failures: number, error: Error): boolean => failures < 4 && isOverloaded(error);
export const retryDelay = (failures: number): number => 750 * 2 ** failures * (0.5 + Math.random());

type ReadState = { state: { status: string; error?: unknown } };

// After the last retry the view says the read failed, and still tries again.
export const recoverOverloaded = (query: ReadState) =>
  query.state.status === 'error' && isOverloaded(query.state.error) ? 15_000 : false;

/** A periodic refresh that also recovers a refused read sooner than its period. */
export const refreshEvery = (period: number) => (query: ReadState) =>
  Math.min(period, recoverOverloaded(query) || period);
