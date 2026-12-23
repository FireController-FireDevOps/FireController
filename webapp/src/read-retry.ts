import { ApiError } from './api';

export const isOverloaded = (error: unknown): boolean =>
  error instanceof ApiError && error.status === 503 && error.code === 'overloaded';

// Retry only an exact transient read-admission refusal. Each query owns a finite
// budget and cancellation; mutations never use this query default.
export const retryOverloaded = (failures: number, error: Error): boolean => failures < 4 && isOverloaded(error);
export const retryDelay = (failures: number): number => 750 * 2 ** failures * (0.5 + Math.random());
