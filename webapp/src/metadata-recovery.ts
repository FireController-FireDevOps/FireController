import { ApiError, type Api } from "./api";
import { WorkerOrderRefreshMismatch } from "./project-metadata";
import type {
  Presentation,
  PresentationSnapshot,
  ProjectMetadataPage,
  LiveStatus,
  Project,
} from "./types";

type MetadataSource = Pick<Api, "presentation" | "watchProjectMetadata">;
type MetadataOwner = {
  lifetime: AbortSignal;
  current(): boolean;
  retry: boolean;
  appearance(value: Presentation): void;
  refreshProject?(signal: AbortSignal): Promise<void>;
  refresh(
    page: ProjectMetadataPage | undefined,
    signal: AbortSignal,
    presentation: Presentation,
    editorialTerminal: (error: unknown) => void,
  ): Promise<void>;
  status(value: LiveStatus): void;
  failure(error: unknown): void;
};

// Read the current canonical name without changing the connected project or
// provider identity. Delayed reads from a departed project cannot publish.
export async function refreshRepositoryName(
  source: Pick<Api, "projectMetadata">,
  expected: Project,
  signal: AbortSignal,
  current: () => boolean,
  publish: (repository: string) => void,
): Promise<void> {
  if (signal.aborted || !current()) return;
  const value = await source.projectMetadata(signal);
  if (signal.aborted || !current()) return;
  if (
    value.id !== expected.id ||
    value.github_repository_id !== expected.github_repository_id
  )
    throw new ApiError(
      "invalid_response",
      "The project repository identity changed unexpectedly.",
    );
  publish(value.repository);
}

// One project-bound effect attempt owns both its finite presentation reads and
// its watch. A manual retry starts from a new atomic snapshot, not the original
// session watermark. Worker/inbox changes do not create metadata attempts.
export function startMetadataAttempt(
  source: MetadataSource,
  initial: PresentationSnapshot,
  owner: MetadataOwner,
): { cancel(): void; done: Promise<void> } {
  const controller = new AbortController();
  const signal = AbortSignal.any([owner.lifetime, controller.signal]);
  const current = () => !signal.aborted && owner.current();
  const fail = (error: unknown) => {
    if (!current()) return;
    controller.abort();
    owner.status("closed");
    owner.failure(error);
  };
  const done = (async () => {
    if (!current()) return;
    owner.status("connecting");
    const snapshot = owner.retry ? await source.presentation(signal) : initial;
    if (!current()) return;
    let firstSnapshot = true;
    let presentation = snapshot.presentation;
    const refresh = async (
      page: ProjectMetadataPage | undefined,
      visible: Presentation,
    ): Promise<Presentation> => {
      let candidate = visible;
      for (let retries = 0; current(); retries++) {
        try {
          await owner.refresh(page, signal, candidate, fail);
          return candidate;
        } catch (error) {
          if (!(error instanceof WorkerOrderRefreshMismatch) || !current())
            throw error;
          if (retries >= 2) {
            // The stream can reconnect from its last acknowledged cursor. A
            // snapshot cannot acknowledge a page it has not delivered.
            if (page)
              throw new ApiError(
                "stream_disconnected",
                "Worker order kept changing while applying the event page.",
              );
            throw error.failure;
          }
          const { presentation: replacement } =
            await source.presentation(signal);
          if (!current()) return candidate;
          if (replacement.revision <= candidate.revision) throw error.failure;
          // Refresh the original page under the new revision, not the cursor
          // of the recovery snapshot, even if the old order is current again.
          candidate = replacement;
        }
      }
      return candidate;
    };

    await source.watchProjectMetadata(
      snapshot,
      {
        snapshot: async (value) => {
          if (!current()) return;
          // The connect snapshot preceded content reads. A retry or retention
          // resnapshot must refresh those reads before its watermark is consumed.
          // A repository follow can commit between the initial project read and
          // this presentation watermark, or while retained replay is unavailable.
          await owner.refreshProject?.(signal);
          if (!current()) return;
          const visible =
            owner.retry || !firstSnapshot
              ? await refresh(undefined, value.presentation)
              : value.presentation;
          firstSnapshot = false;
          if (current()) {
            presentation = visible;
            owner.appearance(presentation);
          }
        },
        events: async (page) => {
          if (!current() || page.items.length === 0) return;
          if (
            page.items.some(
              (item) => item.event_type === "projects.repository_followed",
            )
          )
            await owner.refreshProject?.(signal);
          if (!current()) return;
          const updated = page.items.some(
            (item) => item.event_type === "project.presentation_changed",
          )
            ? await source.presentation(signal)
            : undefined;
          if (!current()) return;
          const visible = await refresh(
            page,
            updated?.presentation ?? presentation,
          );
          if (current() && visible !== presentation) {
            presentation = visible;
            owner.appearance(presentation);
          }
        },
        status: (value) => {
          if (current()) owner.status(value);
        },
      },
      signal,
    );
  })().catch(fail);
  return { cancel: () => controller.abort(), done };
}
