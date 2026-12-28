import { historyPages, records } from './project-reads';
import { isCancelledError } from '@tanstack/react-query';
import type { QueryClient, QueryFunction, QueryKey } from '@tanstack/react-query';
import type { Page, Presentation, ProjectMetadataPage, Worker } from './types';
import { refreshEventQueries, type EventQueryFailure } from './queries';
import { ApiError, type Api } from './api';
import { terminalBrowserSession } from './browser-session';

export function isCurrentProjectView(
  project: string,
  pathname: string,
  lifetime: AbortController,
  current: AbortController | undefined,
  handle?: string,
): boolean {
  const paths = [project, ...(handle ? [handle] : [])].map((value) => `/projects/${encodeURIComponent(value)}`);
  return (
    lifetime === current &&
    !lifetime.signal.aborted &&
    paths.some((path) => pathname === path || pathname.startsWith(`${path}/`))
  );
}

// Only affected stored-data views are invalidated. The shared helper cancels
// pre-event reads, refetches active queries and leaves unopened bodies alone.
export function workerOrderKey(presentation: Presentation | undefined): string {
  return JSON.stringify(presentation?.worker_order ?? []);
}

function isWorkerPresentationConflict(error: unknown): error is ApiError {
  return error instanceof ApiError && error.status === 409 && error.code === 'project_presentation_revision_conflict';
}

export async function verifiedWorkerFirstPage(
  api: Pick<Api, 'workers' | 'presentation'>,
  limit: number,
  presentation: Presentation,
  signal: AbortSignal,
): Promise<Page<Worker>> {
  try {
    return await api.workers({ limit, presentationRevision: presentation.revision }, signal);
  } catch (error) {
    if (!isWorkerPresentationConflict(error) || signal.aborted) throw error;
    const current = (await api.presentation(signal)).presentation;
    // One retry can recover unrelated appearance edits and an ABA restore,
    // but a different order must never be returned into this cache key.
    if (workerOrderKey(current) !== workerOrderKey(presentation)) throw error;
    return api.workers({ limit, presentationRevision: current.revision }, signal);
  }
}

type WorkerPageRefresh = { orderKey: string; firstPage(signal: AbortSignal): Promise<Page<Worker>> };

type MetadataView = { key: QueryKey; signal: AbortSignal; workers: WorkerPageRefresh };

// The server shares validation_failed across cursor and other input errors.
// Only the worker continuation path may suggest an order recovery; the
// metadata owner must still confirm that the order actually changed.
export class WorkerOrderRefreshMismatch extends Error {
  constructor(readonly failure: ApiError) {
    super('The active worker continuation may use an earlier order.', { cause: failure });
  }
}

function isWorkerContinuationError(error: unknown): error is ApiError {
  return error instanceof ApiError && error.status === 400 && error.code === 'validation_failed';
}

function isViewCancellation(error: unknown): boolean {
  return isCancelledError(error) || (error instanceof ApiError && error.code === 'cancelled');
}

// Keep event invalidation separate from TanStack continuation errors.
const editorialInvalidations = new WeakMap<object, number>();
const editorialListeners = new WeakMap<QueryClient, Set<() => void>>();

export function subscribeEditorialInvalidation(client: QueryClient, listener: () => void): () => void {
  let listeners = editorialListeners.get(client);
  if (!listeners) editorialListeners.set(client, (listeners = new Set()));
  listeners.add(listener);
  // A successful read (or cache removal) clears the marker by changing its
  // query version. Observe that as well as explicit editorial invalidations.
  const unsubscribe = client.getQueryCache().subscribe(listener);
  return () => {
    listeners.delete(listener);
    unsubscribe();
  };
}

function markEditorialInvalidated(client: QueryClient, exact: { queryKey: QueryKey; exact: true }): void {
  const query = client.getQueryCache().find(exact);
  if (!query || editorialInvalidations.get(query) === query.state.dataUpdateCount) return;
  editorialInvalidations.set(query, query.state.dataUpdateCount);
  // An idle, already-invalidated query will not emit a cache event.
  editorialListeners.get(client)?.forEach((listener) => listener());
}

function isTerminalMetadataFailure(error: unknown): boolean {
  return error instanceof ApiError && (terminalBrowserSession(error) || error.code === 'invalid_binding');
}

export function isEditorialChainInvalidated(client: QueryClient, queryKey: QueryKey): boolean {
  const query = client.getQueryCache().find({ queryKey, exact: true });
  return !!query && editorialInvalidations.get(query) === query.state.dataUpdateCount;
}

async function invalidateEditorialChain(client: QueryClient, queryKey: QueryKey, signal: AbortSignal): Promise<void> {
  const exact = { queryKey, exact: true } as const;
  markEditorialInvalidated(client, exact);
  await client.cancelQueries({ ...exact, type: 'active' });
  if (signal.aborted) return;
  markEditorialInvalidated(client, exact);
  await client.invalidateQueries({ ...exact, refetchType: 'none' });
}

export async function refreshEditorialFirstPage(
  client: QueryClient,
  queryKey: QueryKey,
  signal: AbortSignal,
): Promise<void> {
  const query = client.getQueryCache().find({ queryKey, exact: true });
  if (!query?.isActive() || signal.aborted) return;
  const abort = () => {
    void query.cancel({ revert: true });
  };
  signal.addEventListener('abort', abort, { once: true });
  try {
    // Use the active observer's validated query function, page handling and
    // identity. An editorial cursor is live: after a map event the first
    // verified page starts a new chain rather than replaying loaded pages.
    const read = query.options.queryFn;
    // Focus, reconnect or a mounted observer can start an ordinary chain
    // since invalidation. Cancel that retryer and begin the one-page fetch
    // in the same turn; awaiting cancellation here reopens the gap.
    void query.cancel({ revert: true });
    query.invalidate();
    const before = query.state.dataUpdateCount;
    if (typeof read !== 'function') throw new ApiError('invalid_response', 'The Project read is unavailable.');
    await client.fetchInfiniteQuery({
      queryKey,
      initialPageParam: undefined,
      queryFn: read as QueryFunction<unknown, QueryKey, undefined>,
      structuralSharing: query.options.structuralSharing,
      pages: 1,
      getNextPageParam: () => undefined,
      staleTime: 0,
      retry: false,
      networkMode: 'always',
    });
    // With cached data, TanStack can resolve a cancellation by reverting it.
    if (signal.aborted || (query.isActive() && (query.state.dataUpdateCount === before || query.state.isInvalidated))) {
      throw new ApiError('cancelled', 'The Project refresh was cancelled.');
    }
  } catch (error) {
    if (isViewCancellation(error)) {
      // Route unmount is independent of the owning metadata lifetime.
      if (signal.aborted || query.isActive()) throw error;
    } else if (isTerminalMetadataFailure(error)) {
      throw error;
    }
    // A failed read leaves prior pages invalidated and the error available
    // for the Project view's stale indicator and independent retry.
  } finally {
    signal.removeEventListener('abort', abort);
  }
}

// An inbox selection can cancel the old query scope without cancelling project
// metadata. Require the same batch to reach the new scope before advancing.
export async function refreshMetadataView(
  client: QueryClient,
  current: () => MetadataView,
  page: ProjectMetadataPage | undefined,
  signal: AbortSignal,
  editorialTerminal?: (error: unknown) => void,
): Promise<void> {
  while (!signal.aborted) {
    const view = current();
    try {
      await refreshProjectMetadata(client, view.key, page, signal, view.workers, view.signal, editorialTerminal);
    } catch (error) {
      if (signal.aborted) return;
      if (
        !view.signal.aborted ||
        current().signal === view.signal ||
        !(isViewCancellation(error) || error instanceof WorkerOrderRefreshMismatch)
      )
        throw error;
    }
    if (!view.signal.aborted || current().signal === view.signal) return;
  }
}

export async function refreshProjectMetadata(
  client: QueryClient,
  key: QueryKey,
  page: ProjectMetadataPage | undefined,
  signal: AbortSignal,
  workers?: WorkerPageRefresh,
  viewSignal?: AbortSignal,
  editorialTerminal?: (error: unknown) => void,
): Promise<void> {
  const viewLifetime = viewSignal ? AbortSignal.any([signal, viewSignal]) : signal;
  const interrupted = () => viewLifetime.aborted;
  if (interrupted()) return;
  const workerPrefix = [...key, 'workers'];
  const otherWorkerPages = workers && {
    queryKey: workerPrefix,
    predicate: (query: { queryKey: QueryKey }) => query.queryKey[workerPrefix.length] !== workers.orderKey,
  };
  const oldWorkerPages = otherWorkerPages && { ...otherWorkerPages, type: 'active' as const };
  const replaceWorkers = oldWorkerPages && client.getQueryCache().findAll(oldWorkerPages).length > 0;
  // Old-order cursors cannot be read with the new server order. Prepare the
  // first page for the keyed pager remount before consuming the watermark.
  if (replaceWorkers) await client.cancelQueries(oldWorkerPages);

  const all = page === undefined;
  const items = page?.items ?? [];
  const refreshWorkerContinuations =
    all ||
    items.some(
      ({ event_type }) =>
        event_type === 'workers.created' || event_type === 'workers.retired' || event_type === 'workers.renamed',
    );
  if (otherWorkerPages && refreshWorkerContinuations) {
    // An inactive order can become active again without a remount on Next.
    // Stale its cached pages, but never request superseded order cursors.
    await client.cancelQueries(otherWorkerPages);
    if (interrupted()) return;
    await client.invalidateQueries({ ...otherWorkerPages, refetchType: 'none' });
  }
  const prefixes = new Map<string, QueryKey>();
  const add = (...parts: string[]) => {
    if (parts[0] === 'workers' && workers) parts = ['workers', workers.orderKey];
    const prefix = [...key, ...parts];
    prefixes.set(JSON.stringify(prefix), prefix);
  };
  if (all) {
    for (const domain of [
      'map-editorial',
      'map',
      records.mapEntry.key,
      historyPages.map.key,
      records.workstream.key,
      'job-workstream-history',
      'jobs',
      records.job.key,
      'job-waits',
      'job-authored-summary',
      'changes',
      'workers',
      records.worker.key,
      records.brief.key,
      records.pause.key,
      historyPages.pause.key,
      records.primary.key,
      historyPages.primary.key,
      'worker-delivery-console',
      'notes',
      records.note.key,
      historyPages.note.key,
      records.checklist.key,
      historyPages.checklist.key,
      'checkpoint-latest',
      'checkpoints',
      'job-updates',
    ])
      add(domain);
    add('thread');
    add('reviews', 'current');
    add('reviews', 'policy-assessment');
    add('settings', 'review-enrollment-defaults');
    add('project-roles');
    add(historyPages.role.key);
  }
  for (const { event_type: type, resource_id: id } of items) {
    if (type === 'project.presentation_changed') {
      add('workers');
    } else if (type === 'coordination.imported') {
      // Import emits a single project notification, not one event per retained record.
      for (const domain of [
        'jobs',
        records.job.key,
        'job-waits',
        'job-authored-summary',
        records.checklist.key,
        historyPages.checklist.key,
        'checkpoint-latest',
        'checkpoints',
        'job-updates',
        'thread',
        'worker-delivery-console',
      ])
        add(domain);
    } else if (type.startsWith('map.')) {
      add('map-editorial');
      add('map');
      add(records.mapEntry.key, id);
      add(historyPages.map.key, id);
      // An entry rename/archive affects recorded references in current views.
      add(records.workstream.key);
    } else if (type === 'job.created' || type === 'job.updated' || type === 'job.summary_replaced') {
      add('jobs');
      add(records.job.key, id);
      // A dependency can release or reopen another job's wait without changing
      // that job's revision. Events name the changed dependency, not its waiters.
      if (type === 'job.updated') add('job-waits');
      if (type === 'job.summary_replaced') {
        add('job-authored-summary', id);
        add('changes');
      }
      // Captured revision labels must be compared with the new job revision.
      add(records.checklist.key, id);
      add('checkpoint-latest', id);
      // Job events identify the job, not its previous and current workers.
      add('worker-delivery-console');
      // Assigned-job note lists depend on the job's current worker.
      add('notes');
    } else if (type === 'job.workstream_changed') {
      add(records.workstream.key, id);
      add('job-workstream-history', id);
    } else if (type === 'job.checkpointed') {
      // Append events identify the new record, not its owning job. Refresh only
      // this domain's active views; do not expand every job's private context.
      add('checkpoint-latest');
      add('checkpoints');
    } else if (type === 'job.update_appended') {
      add('job-updates');
    } else if (type === 'job.checklist_replaced') {
      add(records.checklist.key, id);
      add(historyPages.checklist.key, id);
    } else if (type === 'workers.created' || type === 'workers.retired' || type === 'workers.renamed') {
      add('workers');
      add(records.worker.key, id);
      if (type === 'workers.retired') {
        add('worker-delivery-console', id);
        // The current role projection derives vacancy from worker retirement.
        add('project-roles');
      }
    } else if (type === 'worker.role_brief_changed') {
      add(records.brief.key, id);
    } else if (type === 'project.role_changed') {
      add('project-roles');
      add(historyPages.role.key, id);
    } else if (type === 'worker.pause_changed') {
      add(records.pause.key, id);
      add(historyPages.pause.key, id);
      add('worker-delivery-console', id);
    } else if (type === 'worker.primary_job_changed') {
      add(records.primary.key, id);
      add(historyPages.primary.key, id);
      add('worker-delivery-console', id);
    } else if (type === 'note.created' || type === 'note.updated') {
      add('notes');
      add(records.note.key, id);
      add(historyPages.note.key, id);
    } else if (type.startsWith('review.') || type.startsWith('reviews.')) {
      add('reviews', 'current');
      add('reviews', 'policy-assessment');
      if (type === 'reviews.policy_configured') add('settings', 'review-enrollment-defaults');
    }
  }
  // Prefixes within a page can overlap (for example a map rename and job
  // reference change); visit each active query only once for the batch.
  const selected = [...prefixes.values()].filter(
    (prefix) =>
      ![...prefixes.values()].some(
        (other) => other.length < prefix.length && other.every((part, index) => part === prefix[index]),
      ),
  );
  const firstWorkerKey = workers && [...workerPrefix, workers.orderKey, ''];
  let refreshFirstWorkerPage = false;
  const editorial = selected.find((prefix) => prefix[key.length] === 'map-editorial');
  if (editorial && !interrupted()) await invalidateEditorialChain(client, editorial, viewLifetime);
  // An ordinary catalogue or sibling failure must not prevent the independent
  // editorial refresh. A known terminal session failure ends all reads.
  let otherFailure: { error: unknown } | undefined;
  try {
    for (const prefix of selected) {
      if (interrupted()) return;
      if (prefix === editorial) continue;
      let failures: EventQueryFailure[] = [];
      try {
        const workerFirst = firstWorkerKey && prefix[key.length] === 'workers' ? firstWorkerKey : undefined;
        if (workerFirst) {
          // The mounted observer may still capture the visible old revision
          // until this refresh completes. Use the fetched snapshot instead.
          const exact = { queryKey: workerFirst, exact: true };
          refreshFirstWorkerPage = client.getQueryCache().findAll({ ...exact, type: 'active' }).length > 0;
          await client.cancelQueries(exact);
          if (interrupted()) return;
          await client.invalidateQueries({ ...exact, refetchType: 'none' });
        }
        // A presentation-only refresh replaces the revision-fenced first page.
        // Its same-order continuation cursors remain pinned and valid.
        if (!workerFirst || refreshWorkerContinuations) {
          await refreshEventQueries(client, prefix, viewLifetime, workerFirst !== undefined, (found) => {
            failures = found;
          });
        }
      } catch (error) {
        // Cache entries can disappear when the selected worker changes; only
        // classify reads that actually failed in this batch, not cached errors.
        const workerContinuation = (queryKey: QueryKey) =>
          !!workers &&
          prefix[key.length] === 'workers' &&
          queryKey.length === prefix.length + 1 &&
          typeof queryKey.at(-1) === 'string' &&
          queryKey.at(-1) !== '';
        // Leaving the Workers route can abandon only its continuation while
        // the sidebar and project watch stay active. An inactive cancellation
        // does not owe a read; still verify any sidebar page before advancing.
        const deliveryView = (queryKey: QueryKey) =>
          prefix[key.length] === 'worker-delivery-console' && queryKey.length === key.length + 2;
        const optionalJobPanel = (queryKey: QueryKey) =>
          (prefix[key.length] === 'job-waits' || prefix[key.length] === 'job-authored-summary') &&
          queryKey.length === key.length + 3;
        const optionalChangesPage = (queryKey: QueryKey) =>
          prefix[key.length] === 'changes' && queryKey.length === key.length + 1;
        // Optional panels can vanish while the project watch stays active.
        // Leave their abandoned reads stale for a later visit.
        const remaining = failures.filter(
          ({ queryKey, error }) =>
            !(
              (workerContinuation(queryKey) ||
                deliveryView(queryKey) ||
                optionalJobPanel(queryKey) ||
                optionalChangesPage(queryKey)) &&
              isViewCancellation(error) &&
              !isTerminalMetadataFailure(error) &&
              !client.getQueryCache().find({ queryKey, exact: true })?.isActive()
            ),
        );
        if (failures.length > 0 && remaining.length === 0) continue;
        const continuation = ({ queryKey, error }: EventQueryFailure) =>
          workerContinuation(queryKey) && isWorkerContinuationError(error);
        const stale = remaining.find(continuation);
        const unrelated = remaining.find(
          (failure) => !continuation(failure) && !(viewSignal?.aborted && isViewCancellation(failure.error)),
        );
        if (unrelated) {
          const selectedFailure = failures.find((failure) => failure.error === error);
          if (
            selectedFailure &&
            (!remaining.includes(selectedFailure) ||
              continuation(selectedFailure) ||
              (viewSignal?.aborted && isViewCancellation(error)))
          )
            throw unrelated.error;
          throw error;
        }
        if (stale && isWorkerContinuationError(stale.error)) throw new WorkerOrderRefreshMismatch(stale.error);
        throw error;
      }
    }
    const firstState = firstWorkerKey && client.getQueryState(firstWorkerKey);
    const presentationFrame = items.some(({ event_type }) => event_type === 'project.presentation_changed');
    const retryFirst =
      firstWorkerKey &&
      presentationFrame &&
      (isWorkerPresentationConflict(firstState?.error) ||
        firstState?.isInvalidated ||
        firstState?.fetchStatus === 'fetching');
    if ((replaceWorkers || retryFirst || refreshFirstWorkerPage) && workers && firstWorkerKey && !interrupted()) {
      const exact = { queryKey: firstWorkerKey, exact: true };
      const needed = () =>
        !!client.getQueryCache().find(exact)?.isActive() ||
        !!(replaceWorkers && oldWorkerPages && client.getQueryCache().findAll(oldWorkerPages).length);
      let workerRefreshed = false;
      for (let attempt = 0; attempt < 2; attempt++) {
        await client.cancelQueries(exact);
        if (interrupted()) return;
        if (!needed()) break;
        const verified: { signal?: AbortSignal } = {};
        try {
          await client.fetchQuery({
            queryKey: firstWorkerKey,
            queryFn: async ({ signal: querySignal }) => {
              const firstPageSignal = AbortSignal.any([viewLifetime, querySignal]);
              const result = await workers.firstPage(firstPageSignal);
              verified.signal = firstPageSignal;
              return result;
            },
            // Start the bounded read even if the browser reports offline.
            networkMode: 'always',
            staleTime: 0,
            retry: false,
          });
          // A cancelled query can resolve with reverted cached data.
          if (verified.signal && !verified.signal.aborted) {
            workerRefreshed = true;
            break;
          }
        } catch (error) {
          if (isWorkerPresentationConflict(error)) throw new WorkerOrderRefreshMismatch(error);
          if (!isCancelledError(error) || interrupted()) throw error;
        }
      }
      if (!workerRefreshed) {
        await client.invalidateQueries({ ...exact, refetchType: 'none' });
        if (!interrupted() && needed()) {
          if (page !== undefined) throw new ApiError('stream_disconnected', 'The worker page refresh was interrupted.');
          throw new ApiError('cancelled', 'The worker page refresh was interrupted.');
        }
      }
    } else if (firstWorkerKey && presentationFrame && !interrupted()) {
      // An order without a prefetched first page must not reuse an old cache entry.
      await client.invalidateQueries({ queryKey: firstWorkerKey, exact: true, refetchType: 'none' });
    }
  } catch (error) {
    // Let the metadata owner tear down the binding and private cache now;
    // do not start another authenticated read after learning it is terminal.
    if (isTerminalMetadataFailure(error)) throw error;
    otherFailure = { error };
  }
  // A live page or a recovery snapshot already invalidated this chain.
  // Editorial is optional: do not delay terminal watch frames or reopening
  // the watch. Its terminal refusal still ends the current owning attempt.
  if (editorialTerminal) {
    if (editorial && !interrupted()) {
      void refreshEditorialFirstPage(client, editorial, viewLifetime).catch((error) => {
        if (!interrupted() && isTerminalMetadataFailure(error)) editorialTerminal(error);
      });
    }
    if (otherFailure) throw otherFailure.error;
    return;
  }
  const editorialFailure =
    editorial && !interrupted()
      ? await refreshEditorialFirstPage(client, editorial, viewLifetime).then(
          () => undefined,
          (error: unknown) => ({ error }),
        )
      : undefined;
  if (editorialFailure && isTerminalMetadataFailure(editorialFailure.error)) throw editorialFailure.error;
  if (otherFailure) throw otherFailure.error;
  if (editorialFailure) throw editorialFailure.error;
}
