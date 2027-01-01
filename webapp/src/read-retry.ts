import { ApiError } from './api';

// The service refuses a read that cannot finish in time (503 overloaded), and
// the gateway answers for it while it restarts. Neither says anything about the
// data, so a view asks again by itself instead of leaving a gap until the next
// refresh. The query policy never runs browser actions.
export const isOverloaded = (error: unknown) =>
  error instanceof ApiError &&
  ((error.status === 503 && error.code === 'overloaded') || error.code === 'service_restarting');

const transportFailure = (error: unknown) =>
  error instanceof ApiError &&
  !error.outcomeUnknown &&
  error.status === 0 &&
  (error.code === 'connection_failed' || error.code === 'deadline_exceeded');

export const isRecoverableRead = (error: unknown) => isOverloaded(error) || transportFailure(error);

// A lost GET gets one retry. Keep the longer backoff for explicit service refusals.
export const retryOverloaded = (failures: number, error: Error) =>
  isOverloaded(error) ? failures < 4 : failures === 0 && transportFailure(error);

// About 0.8, 1.5, 3 and 6 seconds, each spread by half either way: one page's
// reads are refused together and must not come back together.
export const retryDelay = (failures: number) => 750 * 2 ** failures * (0.5 + Math.random());

// Opening runs before query observers mount. Retry just the GET step, so a
// cookie exchange or session change beside it can never be replayed.
export async function openingRead<T>(signal: AbortSignal, read: () => Promise<T>): Promise<T> {
  signal.throwIfAborted();
  try {
    return await read();
  } catch (error) {
    if (signal.aborted || !isRecoverableRead(error)) throw error;
    await new Promise<void>((resolve) => {
      const done = () => {
        clearTimeout(timer);
        signal.removeEventListener('abort', done);
        resolve();
      };
      const timer = setTimeout(done, retryDelay(0));
      signal.addEventListener('abort', done);
    });
    signal.throwIfAborted();
    return read();
  }
}

type ReadState = { state: { status: string; error?: unknown; data?: unknown } };

// 'always' also covers a failed background refresh with staleTime: Infinity.
// Only mounted observers can refetch. A successful or refused login stays put.
export const retryOnReconnect = ({ state }: ReadState) =>
  state.status === 'error' && transportFailure(state.error) ? 'always' : false;

// Keep trying quietly when the page still has a previous result.
export const recoverOverloaded = (query: ReadState) =>
  query.state.status === 'error' &&
  (isOverloaded(query.state.error) || (query.state.data !== undefined && transportFailure(query.state.error)))
    ? 15_000
    : false;

/** A periodic refresh that also recovers a refused read sooner than its period. */
export const refreshEvery = (period: number) => (query: ReadState) =>
  Math.min(period, recoverOverloaded(query) || period);
