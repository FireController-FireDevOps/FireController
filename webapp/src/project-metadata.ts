import type { QueryClient, QueryFunction, QueryKey } from '@tanstack/react-query';
import { historyPages, records } from './project-reads';
import type { ProjectMetadataPage } from './types';
import { refreshEventQueries, throwEventQueryFailures } from './queries';
import type { HoldRefresh } from './metadata-recovery';
import { retryOverloaded } from './read-retry';

export function isCurrentProjectView(
  project: string,
  pathname: string,
  lifetime: AbortController,
  current: AbortController | undefined,
  handle?: string,
): boolean {
  const path = `/projects/${encodeURIComponent(project)}`;
  const alias = handle === undefined ? undefined : `/projects/${encodeURIComponent(handle)}`;
  return (
    lifetime === current &&
    !lifetime.signal.aborted &&
    (pathname === path ||
      pathname.startsWith(`${path}/`) ||
      (alias !== undefined && (pathname === alias || pathname.startsWith(`${alias}/`))))
  );
}

// A cursor belongs to its first page. Keep the old chain visible until the
// exact current view has received a new first page.
const staleEditorial = new WeakMap<object, number>();
const editorialListeners = new WeakMap<QueryClient, Set<() => void>>();

export function subscribeMetadataEditorial(client: QueryClient, listener: () => void) {
  let listeners = editorialListeners.get(client);
  if (!listeners) editorialListeners.set(client, (listeners = new Set()));
  listeners.add(listener);
  const stop = client.getQueryCache().subscribe(listener);
  return () => {
    listeners.delete(listener);
    stop();
  };
}

export function isMetadataEditorialStale(client: QueryClient, key: QueryKey): boolean {
  const query = client.getQueryCache().find({ queryKey: [...key, 'map-editorial'], exact: true });
  return !!query && staleEditorial.get(query) === query.state.dataUpdateCount;
}

export async function refreshMetadataEditorial(client: QueryClient, key: QueryKey, signal: AbortSignal) {
  if (signal.aborted) return;
  const queryKey = [...key, 'map-editorial'];
  const exact = { queryKey, exact: true } as const;
  const query = client.getQueryCache().find(exact);
  if (query && staleEditorial.get(query) !== query.state.dataUpdateCount) {
    staleEditorial.set(query, query.state.dataUpdateCount);
    editorialListeners.get(client)?.forEach((listener) => listener());
  }
  // Cancel a pre-event read but do not trim its cached prefix.
  await client.cancelQueries({ ...exact, type: 'active' });
  if (!query || signal.aborted) return;
  query.invalidate();
  if (!query.isActive() || typeof query.options.queryFn !== 'function') return;
  const abort = () => {
    void query.cancel({ revert: true });
  };
  signal.addEventListener('abort', abort, { once: true });
  try {
    await client.fetchInfiniteQuery({
      queryKey,
      queryFn: query.options.queryFn as QueryFunction<unknown, QueryKey, undefined>,
      initialPageParam: undefined,
      getNextPageParam: () => undefined,
      pages: 1,
      retry: retryOverloaded,
      staleTime: 0,
      structuralSharing: query.options.structuralSharing,
    });
  } finally {
    signal.removeEventListener('abort', abort);
  }
}

// Explicit session refresh has the same editorial owner as feed refresh and
// must not replay its active cursor chain via the generic prefix refresh.
export async function refreshSessionProjectQueries(client: QueryClient, key: QueryKey, signal: AbortSignal) {
  const failures: unknown[] = [];
  try {
    await refreshMetadataEditorial(client, key, signal);
  } catch (error) {
    failures.push(error);
  }
  try {
    await refreshEventQueries(
      client,
      key,
      signal,
      false,
      false,
      (candidate) => candidate.length !== key.length + 1 || candidate.at(-1) !== 'map-editorial',
    );
  } catch (error) {
    failures.push(error);
  }
  if (!signal.aborted) throwEventQueryFailures(failures);
}

type MetadataView = { key: QueryKey; signal: AbortSignal };

// A worker switch replaces the view owner, not the project feed. If a
// refresh outlives that view, carry the same event into its current owner.
export async function refreshOwnedMetadataView(
  client: QueryClient,
  owner: () => MetadataView | undefined,
  page: ProjectMetadataPage | undefined,
  lifetime: AbortSignal,
  holds?: HoldRefresh,
) {
  while (!lifetime.aborted) {
    const view = owner();
    if (!view || view.signal.aborted) return;
    const signal = AbortSignal.any([lifetime, view.signal]);
    try {
      if (holds === 'only')
        await refreshEventQueries(client, [...view.key, 'reviews', 'current', 'record-holds'], signal);
      else await refreshProjectMetadata(client, view.key, page, signal, holds);
    } catch (error) {
      if (!signal.aborted) throw error;
    }
    if (!view.signal.aborted || owner()?.signal === view.signal) return;
  }
}

// Only affected stored-data views are invalidated. The shared helper cancels
// pre-event reads, refetches active queries and leaves unopened bodies alone.
export async function refreshProjectMetadata(
  client: QueryClient,
  key: QueryKey,
  page: ProjectMetadataPage | undefined,
  signal: AbortSignal,
  scheduleHolds?: () => void,
): Promise<void> {
  const all = page === undefined;
  // On a replay, apply every event rule once at domain scope. A normal
  // event narrows record reads to its own resource.
  const items = page?.items ?? [{ event_type: '', resource_id: '' }];
  const prefixes = new Map<string, QueryKey>();
  const add = (...parts: string[]) => {
    const prefix = [...key, ...parts];
    prefixes.set(JSON.stringify(prefix), prefix);
  };
  const addPolicySettings = () => {
    // These operator settings share the policy record and its revision.
    for (const setting of [
      'settings.review.required_channels',
      'settings.review.max_files',
      'settings.review.block_on_incoming_findings',
      'settings.review.round_defaults',
      'settings.review.round_size_tiers',
    ])
      add('operator-settings', setting);
  };
  if (all) {
    // These views have no individual event in this feed.
    add(historyPages.role.key);
    add(records.brief.key);
    add('inbox');
    add('thread');
  }
  for (const { event_type: type, resource_id: id } of items) {
    const record = (domain: string) => (all ? add(domain) : add(domain, id));
    if (all || type === 'project.presentation_changed') {
      add('workers');
      add('delivery');
      add('reviews', 'current');
    }
    if (all || type.startsWith('map.')) {
      add('map-editorial');
      add('map-overview');
      add('map');
      record(records.mapEntry.key);
      record(historyPages.map.key);
      // An entry rename/archive affects recorded references in current views.
      add(records.workstream.key);
    }
    if (all || type === 'job.created' || type === 'job.updated') {
      add('delivery');
      add('map-overview');
      add('jobs');
      record(records.job.key);
      record('job-summary');
      // Captured revision labels must be compared with the new job revision.
      record(records.checklist.key);
      record('checkpoint-latest');
      record('job-log');
      // Who a message from the job page goes to is its current worker.
      add('page-questions');
      // Assigned-job note lists depend on the job's current worker.
      add('notes');
    }
    if (all || type === 'job.summary_replaced') {
      add('delivery');
      record('job-summary');
      add('changes');
    }
    if (all || type === 'job.workstream_changed') {
      record(records.workstream.key);
      record('job-workstream-history');
    }
    if (all || type === 'job.checkpointed') {
      // Append events identify the new record, not its owning job. Refresh only
      // this domain's active views; do not expand every job's private context.
      add('delivery');
      add('checkpoint-latest');
      add('checkpoints');
    }
    if (all || type === 'job.update_appended') {
      add('delivery');
      add('job-updates');
    }
    if (all || type === 'job.checklist_replaced') {
      add('delivery');
      record(records.job.key);
      record(records.checklist.key);
      record(historyPages.checklist.key);
    }
    if (
      all ||
      type === 'workers.renamed' ||
      type === 'workers.type_changed' ||
      type === 'workers.created' ||
      type === 'workers.retired'
    ) {
      add('delivery');
      add('workers');
      add('worker-inboxes');
      record(records.worker.key);
      if (type !== 'workers.renamed') record('worker-retirement');
      if (all || type === 'workers.retired') add('project-roles');
    }
    if (all || type === 'worker.pause_changed') {
      add('delivery');
      record(records.pause.key);
      record(historyPages.pause.key);
    }
    if (all || type === 'worker.wake_location_changed') {
      record('worker-wake');
    }
    if (all || type === 'worker.primary_job_changed') {
      add('delivery');
      record(records.primary.key);
      record(historyPages.primary.key);
    }
    if (all || type === 'note.created' || type === 'note.updated') {
      add('notes');
      add(records.job.key);
      record(records.note.key);
      record(historyPages.note.key);
    }
    if (all || type === 'page_question.changed') {
      add('page-questions');
      add('my-questions');
    }
    if (all || type === 'job.question_changed') {
      add('job-log');
      record(records.job.key);
      add('my-questions');
    }
    if (all || type === 'job.file_changed') {
      record(records.job.key);
      add('my-questions');
    }
    if (all || type === 'project.question_user_changed') {
      add(records.job.key);
      add('my-questions');
    }
    if (all || type === 'review.queue_priority_changed') add('review-queue-priority');
    if (all || type === 'reviews.policy_configured') addPolicySettings();
    // Decisions, fixes and routes can change an older run's counts without
    // changing the key of its queue lane pill.
    if (all || type.startsWith('review.route.') || type.startsWith('review.evidence.')) add('review-lane-runs');
    const scheduling = type === 'review.scheduling_updated' || type === 'review.pull_scheduling_updated';
    if (all || scheduling) add('review-scheduling');

    if (type === 'review.activity_observed') {
      add('reviews', 'current', 'round-progress');
    } else if (scheduling) {
      add('reviews', 'current', 'next');
    } else if (type === 'review.queue_priority_changed' || type === 'review.merge_updated') {
      add('reviews', 'current');
    } else if (type === 'review.requested' || type === 'review.operation_updated') {
      add('reviews', 'current', 'round-progress');
      add('reviews', 'current', 'next');
      add('reviews', 'policy-assessment');
    } else if (all || type.startsWith('review.') || type.startsWith('reviews.')) {
      add('reviews', 'current');
      add('reviews', 'policy-assessment');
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
  // One failed view must not stop later views from receiving this event.
  const failures: unknown[] = [];
  for (const prefix of selected) {
    if (signal.aborted) return;
    try {
      if (prefix.at(-1) === 'map-editorial') {
        await refreshMetadataEditorial(client, key, signal);
        continue;
      }
      const domain = prefix[key.length];
      if (scheduleHolds && domain === 'reviews' && prefix.at(-1) === 'current') {
        scheduleHolds();
        await refreshEventQueries(
          client,
          prefix,
          signal,
          false,
          false,
          (candidate) => candidate[prefix.length] !== 'record-holds',
        );
      } else {
        await refreshEventQueries(client, prefix, signal, false, domain === 'delivery' || domain === 'job-summary');
      }
    } catch (error) {
      failures.push(error);
    }
  }
  if (!signal.aborted) throwEventQueryFailures(failures);
}
