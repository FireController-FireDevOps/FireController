import { ApiError, type Api } from './api';
import type {
  Presentation,
  PresentationSnapshot,
  ProjectMetadataEvent,
  ProjectMetadataPage,
  Project,
  LiveStatus,
} from './types';
import { CoalescedRefresh } from './live-refresh';

type MetadataSource = Pick<Api, 'presentation' | 'watchProjectMetadata'>;
export type HoldRefresh = 'only' | (() => void);
type MetadataOwner = {
  lifetime: AbortSignal;
  current(): boolean;
  retry: boolean;
  appearance(value: Presentation): void;
  refreshProject?(signal: AbortSignal, current: () => boolean): Promise<void>;
  refresh(page: ProjectMetadataPage | undefined, signal: AbortSignal, holds?: HoldRefresh): Promise<void>;
  status(value: LiveStatus): void;
  failure(error: unknown): void;
};

// One project-bound effect attempt owns both its finite presentation reads and
// its watch. A manual retry starts from a new atomic snapshot, not the original
// session watermark. Worker/inbox changes do not create metadata attempts.
// The authenticated project ID and provider repository ID stay pinned. Only the
// displayed canonical repository name changes.
export async function refreshRepositoryName(
  source: Pick<Api, 'projectMetadata'>,
  expected: Project,
  signal: AbortSignal,
  current: () => boolean,
  publish: (repository: string) => void,
): Promise<void> {
  if (signal.aborted || !current()) return;
  const value = await source.projectMetadata(signal);
  if (signal.aborted || !current()) return;
  if (value.id !== expected.id || value.github_repository_id !== expected.github_repository_id)
    throw new ApiError('invalid_response', 'The project repository identity changed unexpectedly.');
  publish(value.repository);
}
type PendingRefresh = { all: boolean; items: Map<string, ProjectMetadataEvent> };
// A very large merged backlog is cheaper as one broad refresh of active views.
const maximumMergedItems = 500;
const metadataRefreshDelay = 300;
// A review that starts, posts findings or finishes sends events for many
// seconds. Each refresh reads the whole queue again, so follow-ups share one.
const metadataRefreshGap = 3000;
function mergeRefresh(pending: PendingRefresh | undefined, next: PendingRefresh): PendingRefresh {
  if (!pending) return next;
  if (pending.all || next.all) return { all: true, items: new Map() };
  for (const [key, item] of next.items) pending.items.set(key, item);
  return pending.items.size > maximumMergedItems ? { all: true, items: new Map() } : pending;
}
function pendingFor(page: ProjectMetadataPage | undefined): PendingRefresh {
  const items = new Map<string, ProjectMetadataEvent>();
  for (const item of page?.items ?? []) items.set(JSON.stringify([item.event_type, item.resource_id]), item);
  return { all: page === undefined, items };
}

// One project-bound effect attempt owns both its finite presentation reads and
// its watch. A manual retry starts from a new atomic snapshot, not the original
// session watermark. Worker/inbox changes do not create metadata attempts.
// Stored-view refreshes and presentation rereads run beside the stream: their
// failures belong to the affected view and never close or replay the feed.
export function startMetadataAttempt(
  source: MetadataSource,
  initial: PresentationSnapshot,
  owner: MetadataOwner,
): { cancel(): void; done: Promise<void>; idle(): Promise<void> } {
  const controller = new AbortController();
  const signal = AbortSignal.any([owner.lifetime, controller.signal]);
  const current = () => !signal.aborted && owner.current();
  const report = (error: unknown) => {
    if (current()) owner.failure(error);
  };
  // Hold notices need the final state of a review burst, but the rest of
  // the queue should keep updating while this project-wide read runs.
  const holds = new CoalescedRefresh<true>(
    () => true,
    async (_, selected) => {
      if (current()) await owner.refresh(undefined, selected, 'only');
    },
    report,
    signal,
    0,
    15_000,
  );
  const refreshes = new CoalescedRefresh<PendingRefresh>(
    mergeRefresh,
    async (value, selected) => {
      if (!current()) return;
      await owner.refresh(
        value.all ? undefined : { items: [...value.items.values()], event_cursor: '', has_more: false },
        selected,
        () => holds.request(true),
      );
    },
    report,
    signal,
    // Review writes often land as two or three event pages within a few
    // hundred milliseconds; wait long enough to refresh them as one.
    metadataRefreshDelay,
    metadataRefreshGap,
  );
  // Presentation rereads may overlap; only the newest started read is applied.
  let presentationRead = 0;
  const rereadPresentation = () => {
    const sequence = ++presentationRead;
    source.presentation(signal).then((value) => {
      if (current() && sequence === presentationRead) owner.appearance(value.presentation);
    }, report);
  };
  // Like presentation, repository reads are independent of stream delivery.
  let repositoryRead = 0;
  const rereadRepository = () => {
    const sequence = ++repositoryRead;
    const selected = () => current() && sequence === repositoryRead;
    owner.refreshProject?.(signal, selected).catch((error) => {
      if (selected()) report(error);
    });
  };
  const done = (async () => {
    if (!current()) return;
    owner.status('connecting');
    const snapshot = owner.retry ? await source.presentation(signal) : initial;
    if (!current()) return;
    let firstSnapshot = true;
    await source.watchProjectMetadata(
      snapshot,
      {
        snapshot: (value) => {
          if (!current()) return;
          // The connect snapshot preceded content reads. A retry or retention
          // resnapshot must refresh those reads after its watermark.
          if (owner.retry || !firstSnapshot) refreshes.request(pendingFor(undefined));
          firstSnapshot = false;
          rereadRepository();
          presentationRead++;
          owner.appearance(value.presentation);
        },
        events: (page) => {
          if (!current() || page.items.length === 0) return;
          if (page.items.some((item) => item.event_type === 'project.presentation_changed')) rereadPresentation();
          if (page.items.some((item) => item.event_type === 'projects.repository_followed')) rereadRepository();
          refreshes.request(pendingFor(page));
        },
        status: (value) => {
          if (current()) owner.status(value);
        },
      },
      signal,
    );
  })().catch((error) => {
    if (!current()) return;
    owner.status('closed');
    controller.abort();
    owner.failure(error);
  });
  return { cancel: () => controller.abort(), done, idle: () => refreshes.idle().then(() => holds.idle()) };
}
