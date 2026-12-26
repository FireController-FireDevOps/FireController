import { isCancelledError } from '@tanstack/react-query';
import type { QueryClient, QueryKey } from '@tanstack/react-query';
import { ApiError } from './api';

// Force a post-event read. Invalidation alone can reuse a pending first read
// with a pre-event snapshot. Live feeds call this through CoalescedRefresh so a
// failure stays with its view rather than the feed.
export async function refreshEventQueries(
  client: QueryClient,
  queryKey: QueryKey,
  signal: AbortSignal,
  skipFirstPage = false,
  ignoreInactiveCancellation = false,
  include: (queryKey: QueryKey) => boolean = () => true,
): Promise<void> {
  if (signal.aborted) return;
  const predicate = (query: { queryKey: QueryKey }) =>
    include(query.queryKey) && (!skipFirstPage || query.queryKey.at(-1) !== '');
  await client.cancelQueries({ queryKey, predicate, type: 'active' });
  if (signal.aborted) return;
  // Inactive pages must also become stale for their next explicit visit.
  await client.invalidateQueries({ queryKey, predicate, refetchType: 'none' });
  if (signal.aborted) return;
  // Observe every result: an unavailable view must not hide another query's
  // authorization failure or prevent healthy views from completing their read.
  const active = client.getQueryCache().findAll({ queryKey, predicate, type: 'active' });
  const results = await Promise.allSettled(
    active.map((query) =>
      client.refetchQueries({ queryKey: query.queryKey, exact: true, type: 'active' }, { throwOnError: true }),
    ),
  );
  const failures = results.flatMap((result, index) => {
    if (result.status !== 'rejected') return [];
    const error: unknown = result.reason;
    if (error instanceof ApiError && error.code === 'not_found' && error.status === 404) return [];
    // Only a cancelled observer fetch that no current view needs can be ignored.
    // Its active peers still owe a read; real authorization failures still propagate.
    if (
      ignoreInactiveCancellation &&
      isCancelledError(error) &&
      !client.getQueryCache().find({ queryKey: active[index].queryKey, exact: true })?.isActive()
    )
      return [];
    return [error];
  });
  throwEventQueryFailures(failures);
}

// Prefer an authorization failure, then an invalid response, so one broken
// view cannot hide that the session lost access.
export function throwEventQueryFailures(failures: readonly unknown[]): void {
  const failure =
    failures.find(
      (error) =>
        error instanceof ApiError &&
        (error.status === 401 ||
          error.status === 403 ||
          ['unauthorized', 'forbidden', 'instance_mismatch', 'invalid_binding'].includes(error.code)),
    ) ??
    failures.find((error) => error instanceof ApiError && error.code === 'invalid_response') ??
    failures[0];
  if (failures.length > 0) throw failure;
}
