import { InfiniteQueryObserver, QueryClient, QueryObserver } from '@tanstack/react-query';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { Api } from './api';
import { refreshRepositoryName, startMetadataAttempt } from './metadata-recovery';
import {
  isMetadataEditorialStale,
  refreshMetadataEditorial,
  refreshSessionProjectQueries,
  refreshOwnedMetadataView,
  refreshProjectMetadata,
} from './project-metadata';
import type { EventWatchCallbacks } from './events';
import type { LiveStatus, PresentationSnapshot, ProjectMetadataPage } from './types';

const project = { id: 'project_one', name: 'One', github_repository_id: 1, repository: 'owner/repo' };
const initial: PresentationSnapshot = {
  presentation: {
    project_id: project.id,
    revision: 0,
    name: project.name,
    brand_name: 'FireController',
    tagline: 'Project workspace',
    headings: {},
    theme: {},
    updated_at: '',
  },
  event_cursor: 'initial_cursor',
};
const fresh: PresentationSnapshot = {
  presentation: { ...initial.presentation, revision: 1, brand_name: 'Fresh brand', updated_at: '2026-10-18T00:00:00Z' },
  event_cursor: 'fresh_cursor',
};
const json = (value: unknown, status = 200) =>
  new Response(JSON.stringify(value), { status, headers: { 'content-type': 'application/json' } });
async function flush() {
  for (let i = 0; i < 100; i++) await Promise.resolve();
}
afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe('project metadata recovery owner', () => {
  it('recovers a closed transport only on explicit retry, from a fresh snapshot after refreshing stored queries', async () => {
    vi.stubGlobal('location', { origin: 'https://service.example' });
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Infinity, gcTime: Infinity } },
    });
    const key = ['fc', 'worker_scope', 'instance_one', project.id, 'worker_one'];
    let mapReads = 0,
      presentationReads = 0,
      opens = 0;
    const timeline: string[] = [];
    let streamSignal: AbortSignal | undefined, output: ReadableStreamDefaultController<Uint8Array> | undefined;
    let snapshot = fresh;
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = new URL(String(input));
        if (url.pathname.endsWith('/instance')) return json({ instance_id: 'instance_one' });
        if (url.pathname.endsWith('/project_one')) return json(project);
        if (url.pathname.endsWith('/presentation')) {
          presentationReads++;
          timeline.push('snapshot');
          return json(snapshot);
        }
        expect(url.pathname).toMatch(/\/project-events\/stream$/u);
        expect(new Headers(init?.headers).get('x-fc-worker')).toBeNull();
        opens++;
        timeline.push(`stream:${url.searchParams.get('cursor')}`);
        if (opens === 1) return json({ error: { code: 'invalid_response' } }, 400);
        streamSignal = init!.signal as AbortSignal;
        return new Response(
          new ReadableStream<Uint8Array>({
            start(controller) {
              output = controller;
              streamSignal!.addEventListener(
                'abort',
                () => {
                  try {
                    controller.close();
                  } catch {
                    /* closed */
                  }
                },
                { once: true },
              );
            },
          }),
          { headers: { 'content-type': 'text/event-stream' } },
        );
      }),
    );
    client.setQueryData([...key, 'map'], 'old map');
    client.setQueryData([...key, 'map-history', 'inactive'], 'old history');
    client.setQueryData([...key, 'reviews', 'current'], 'old current summary');
    client.setQueryData([...key, 'reviews', 'snapshot', 'private-history'], 'untouched private history');
    const observer = new QueryObserver(client, {
      queryKey: [...key, 'map'],
      queryFn: async () => {
        timeline.push('query');
        return `map ${++mapReads}`;
      },
    });
    const unsubscribe = observer.subscribe(() => {});
    const api = new Api('synthetic-token', project.id);
    await api.connect();
    const lifetime = new AbortController();
    const states: LiveStatus[] = [],
      failures: unknown[] = [],
      appearances: string[] = [];
    const owner = {
      lifetime: lifetime.signal,
      current: () => true,
      refresh: (page: ProjectMetadataPage | undefined, signal: AbortSignal) =>
        refreshProjectMetadata(client, key, page, signal),
      status: (value: LiveStatus) => states.push(value),
      appearance: (value: typeof fresh.presentation) => appearances.push(value.brand_name),
      failure: (error: unknown) => failures.push(error),
    };
    const first = startMetadataAttempt(api, initial, { ...owner, retry: false });
    let retry: ReturnType<typeof startMetadataAttempt> | undefined;
    try {
      await first.done;
      expect(states.at(-1)).toBe('closed');
      expect(failures).toHaveLength(1);
      expect(presentationReads).toBe(0);
      expect(mapReads).toBe(0);
      expect(opens).toBe(1);
      await flush();
      expect(opens).toBe(1); // No owner-level automatic retry.
      first.cancel();
      timeline.length = 0;
      retry = startMetadataAttempt(api, initial, { ...owner, retry: true });
      await vi.waitFor(() => expect(states.at(-1)).toBe('live'));
      await retry.idle();
      // The post-snapshot refresh runs beside the stream rather than gating it.
      expect(timeline[0]).toBe('snapshot');
      expect([...timeline].sort()).toEqual(['query', 'snapshot', 'stream:fresh_cursor']);
      expect(states.at(-1)).toBe('live');
      expect(appearances.at(-1)).toBe('Fresh brand');
      expect(client.getQueryData([...key, 'map'])).toBe('map 1');
      expect(client.getQueryState([...key, 'map-history', 'inactive'])?.isInvalidated).toBe(true);
      expect(client.getQueryState([...key, 'reviews', 'current'])?.isInvalidated).toBe(true);
      expect(client.getQueryState([...key, 'reviews', 'snapshot', 'private-history'])?.isInvalidated).toBe(false);
      expect(opens).toBe(2);
      expect(streamSignal?.aborted).toBe(false);
      snapshot = {
        presentation: { ...fresh.presentation, revision: 2, brand_name: 'Live brand' },
        event_cursor: 'live_cursor',
      };
      output!.enqueue(
        new TextEncoder().encode(
          `event: project-events\nid: live_cursor\ndata: ${JSON.stringify({
            items: [
              {
                event_type: 'project.presentation_changed',
                resource_id: project.id,
                revision: 2,
                event_cursor: 'brand_cursor',
              },
              { event_type: 'map.entry_updated', resource_id: 'entry_one', revision: 2, event_cursor: 'live_cursor' },
            ],
            event_cursor: 'live_cursor',
            has_more: false,
          })}\n\n`,
        ),
      );
      await vi.waitFor(() => expect(appearances.at(-1)).toBe('Live brand'));
      await retry.idle();
      expect(presentationReads).toBe(2);
      expect(appearances.at(-1)).toBe('Live brand');
      expect(mapReads).toBe(2);
    } finally {
      first.cancel();
      retry?.cancel();
      lifetime.abort();
      await Promise.all([first.done, retry?.done]);
      unsubscribe();
      client.clear();
      api.close();
    }
    expect(streamSignal?.aborted).toBe(true);
  });

  it('keeps a failed fresh read closed and retryable without opening a stale watermark', async () => {
    vi.stubGlobal('location', { origin: 'https://service.example' });
    let reads = 0,
      opens = 0;
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const path = String(input);
        if (path.endsWith('/instance')) return json({ instance_id: 'instance_one' });
        if (path.endsWith('/project_one')) return json(project);
        if (path.endsWith('/presentation')) {
          reads++;
          return json({ error: { code: 'storage_unavailable' } }, 503);
        }
        opens++;
        return json({}, 400);
      }),
    );
    const api = new Api('synthetic-token', project.id);
    await api.connect();
    const lifetime = new AbortController(),
      status: LiveStatus[] = [],
      failures: unknown[] = [];
    try {
      for (let i = 0; i < 2; i++) {
        const attempt = startMetadataAttempt(api, initial, {
          retry: true,
          lifetime: lifetime.signal,
          current: () => true,
          refresh: vi.fn(),
          appearance: vi.fn(),
          status: (value) => status.push(value),
          failure: (value) => failures.push(value),
        });
        await attempt.done;
        attempt.cancel();
        expect(status.at(-1)).toBe('closed');
        expect(reads).toBe(i + 1);
        expect(opens).toBe(0);
      }
      expect(failures).toHaveLength(2);
      await flush();
      expect(reads).toBe(2);
    } finally {
      lifetime.abort();
      api.close();
    }
  });

  it('aborts owned finite reads and ignores an old retry snapshot after a project changes', async () => {
    let release!: (value: PresentationSnapshot) => void;
    let oldSignal: AbortSignal | undefined;
    let currentProject = project.id;
    const oldRefresh = vi.fn(),
      oldAppearance = vi.fn(),
      oldStatus = vi.fn(),
      oldFailure = vi.fn(),
      oldWatch = vi.fn();
    const source = {
      presentation: (signal?: AbortSignal) => {
        oldSignal = signal;
        return new Promise<PresentationSnapshot>((resolve) => {
          release = resolve;
        });
      },
      watchProjectMetadata: oldWatch,
    };
    const lifetime = new AbortController();
    const old = startMetadataAttempt(source, initial, {
      retry: true,
      lifetime: lifetime.signal,
      current: () => currentProject === project.id,
      refresh: oldRefresh,
      appearance: oldAppearance,
      status: oldStatus,
      failure: oldFailure,
    });
    await flush();
    expect(oldSignal?.aborted).toBe(false);
    old.cancel();
    currentProject = 'project_two';
    const newAppearance = vi.fn(),
      newStatus = vi.fn();
    const next = {
      ...fresh,
      presentation: { ...fresh.presentation, project_id: currentProject, brand_name: 'Other project' },
    };
    const sourceTwo = {
      presentation: vi.fn(),
      watchProjectMetadata: async (
        value: PresentationSnapshot,
        callbacks: EventWatchCallbacks<PresentationSnapshot, ProjectMetadataPage>,
        signal: AbortSignal,
      ) => {
        await callbacks.snapshot(value);
        callbacks.status('live');
        await new Promise<void>((resolve) => signal.addEventListener('abort', () => resolve(), { once: true }));
      },
    };
    const latest = startMetadataAttempt(sourceTwo, next, {
      retry: false,
      lifetime: new AbortController().signal,
      current: () => currentProject === 'project_two',
      refresh: vi.fn(),
      appearance: newAppearance,
      status: newStatus,
      failure: vi.fn(),
    });
    await flush();
    release(fresh);
    await old.done;
    expect(oldSignal?.aborted).toBe(true);
    expect(oldWatch).not.toHaveBeenCalled();
    expect(oldRefresh).not.toHaveBeenCalled();
    expect(oldAppearance).not.toHaveBeenCalled();
    expect(oldFailure).not.toHaveBeenCalled();
    expect(oldStatus.mock.calls).toEqual([['connecting']]);
    expect(newAppearance).toHaveBeenCalledWith(next.presentation);
    expect(newStatus).toHaveBeenLastCalledWith('live');
    latest.cancel();
    await latest.done;
  });

  it('cancels a pending event presentation read and suppresses late callbacks from a superseded attempt', async () => {
    let callbacks!: EventWatchCallbacks<PresentationSnapshot, ProjectMetadataPage>;
    let release!: (value: PresentationSnapshot) => void;
    let finiteSignal: AbortSignal | undefined, watchSignal: AbortSignal | undefined;
    const source = {
      presentation: (signal?: AbortSignal) => {
        finiteSignal = signal;
        return new Promise<PresentationSnapshot>((resolve) => {
          release = resolve;
        });
      },
      watchProjectMetadata: async (
        _initial: PresentationSnapshot,
        selected: EventWatchCallbacks<PresentationSnapshot, ProjectMetadataPage>,
        signal: AbortSignal,
      ) => {
        callbacks = selected;
        watchSignal = signal;
        await selected.snapshot(initial);
        selected.status('live');
        await new Promise<void>((resolve) => signal.addEventListener('abort', () => resolve(), { once: true }));
      },
    };
    const refresh = vi.fn(),
      appearance = vi.fn(),
      status = vi.fn(),
      failure = vi.fn();
    const lifetime = new AbortController();
    const attempt = startMetadataAttempt(source, initial, {
      retry: false,
      lifetime: lifetime.signal,
      current: () => true,
      refresh,
      appearance,
      status,
      failure,
    });
    await flush();
    const event = callbacks.events({
      items: [
        {
          event_type: 'project.presentation_changed',
          resource_id: project.id,
          revision: 1,
          event_cursor: 'late_cursor',
        },
      ],
      event_cursor: 'late_cursor',
      has_more: false,
    });
    await flush();
    lifetime.abort();
    expect(finiteSignal?.aborted).toBe(true);
    expect(watchSignal?.aborted).toBe(true);
    release(fresh);
    await event;
    await attempt.done;
    await callbacks.snapshot(fresh);
    callbacks.status('closed');
    expect(refresh).not.toHaveBeenCalled();
    expect(appearance.mock.calls).toEqual([[initial.presentation]]);
    expect(status).toHaveBeenLastCalledWith('live');
    expect(failure).not.toHaveBeenCalled();
  });

  it('keeps the feed live when a view refresh fails and merges a backlog into one refresh', async () => {
    let callbacks!: EventWatchCallbacks<PresentationSnapshot, ProjectMetadataPage>;
    const source = {
      presentation: vi.fn(),
      watchProjectMetadata: async (
        _initial: PresentationSnapshot,
        selected: EventWatchCallbacks<PresentationSnapshot, ProjectMetadataPage>,
        signal: AbortSignal,
      ) => {
        callbacks = selected;
        await selected.snapshot(initial);
        selected.status('live');
        await new Promise<void>((resolve) => signal.addEventListener('abort', () => resolve(), { once: true }));
      },
    };
    const oversized = Object.assign(new Error('too large'), { code: 'response_too_large' });
    const refresh = vi.fn(async (_page: ProjectMetadataPage | undefined) => {
      throw oversized;
    });
    const status = vi.fn(),
      failure = vi.fn(),
      lifetime = new AbortController();
    const attempt = startMetadataAttempt(source, initial, {
      retry: false,
      lifetime: lifetime.signal,
      current: () => true,
      refresh,
      appearance: vi.fn(),
      status,
      failure,
    });
    await flush();
    const item = (id: string, cursor: string) => ({
      event_type: 'job.updated' as const,
      resource_id: id,
      revision: 1,
      event_cursor: cursor,
    });
    // Event delivery returns at once, so the stream can advance its cursor.
    expect(callbacks.events({ items: [item('job_one', 'a')], event_cursor: 'a', has_more: true })).toBeUndefined();
    callbacks.events({ items: [item('job_two', 'b'), item('job_one', 'c')], event_cursor: 'c', has_more: false });
    await attempt.idle();
    expect(refresh).toHaveBeenCalledTimes(1);
    expect(refresh.mock.calls[0][0]?.items.map((value) => value.resource_id)).toEqual(['job_one', 'job_two']);
    expect(failure).toHaveBeenCalledWith(oversized);
    expect(status).toHaveBeenLastCalledWith('live');
    expect(status).not.toHaveBeenCalledWith('closed');
    lifetime.abort();
    await attempt.done;
  });
});

describe('owned metadata refresh boundaries', () => {
  const page: ProjectMetadataPage = {
    items: [{ event_type: 'map.entry_updated', resource_id: 'entry_one', revision: 1, event_cursor: 'new_cursor' }],
    event_cursor: 'new_cursor',
    has_more: false,
  };

  it('reopens only the editorial first page rather than replay a retained continuation', async () => {
    const client = new QueryClient();
    const key = ['fc', 'owner', 'instance_one', project.id, 'worker_one'];
    const queryKey = [...key, 'map-editorial'];
    client.setQueryData(queryKey, {
      pages: [{ cursor: 'old' }, { cursor: 'old_later' }],
      pageParams: [undefined, 'old'],
    });
    const reads = vi.fn(async (_page: string | undefined) => ({ cursor: 'new' }));
    const observer = new InfiniteQueryObserver(client, {
      queryKey,
      queryFn: ({ pageParam }) => reads(pageParam),
      initialPageParam: undefined as string | undefined,
      getNextPageParam: (current) => current.cursor,
      staleTime: Infinity,
    });
    const stop = observer.subscribe(() => {});
    try {
      await refreshProjectMetadata(client, key, page, new AbortController().signal);
      expect(reads.mock.calls).toEqual([[undefined]]);
      expect(client.getQueryData(queryKey)).toEqual({ pages: [{ cursor: 'new' }], pageParams: [undefined] });
    } finally {
      stop();
      client.clear();
    }
  });

  it.each(['feed', 'session'] as const)(
    'preserves the entire prefix until an exact first page succeeds: %s',
    async (owner) => {
      const client = new QueryClient();
      const key = ['fc', 'owner', 'instance_one', project.id, 'worker_one'];
      const queryKey = [...key, 'map-editorial'];
      const retained = { pages: [{ cursor: 'old' }, { cursor: 'old_later' }], pageParams: [undefined, 'old'] };
      client.setQueryData(queryKey, retained);
      const readError = new Error('Synthetic editorial read failed');
      let available = false;
      const reads = vi.fn(async (_page: string | undefined) => {
        if (!available) throw readError;
        return { cursor: 'fresh' };
      });
      const observer = new InfiniteQueryObserver(client, {
        queryKey,
        queryFn: ({ pageParam }) => reads(pageParam),
        initialPageParam: undefined as string | undefined,
        getNextPageParam: (current) => current.cursor,
        staleTime: Infinity,
      });
      const stop = observer.subscribe(() => {});
      const signal = new AbortController().signal;
      try {
        const result =
          owner === 'feed'
            ? refreshProjectMetadata(client, key, page, signal)
            : refreshSessionProjectQueries(client, key, signal);
        await expect(result).rejects.toBe(readError);
        expect(reads.mock.calls).toEqual([[undefined]]);
        expect(client.getQueryData(queryKey)).toEqual(retained);
        expect(isMetadataEditorialStale(client, key)).toBe(true);

        available = true;
        await refreshMetadataEditorial(client, key, signal);
        expect(reads.mock.calls).toEqual([[undefined], [undefined]]);
        expect(client.getQueryData(queryKey)).toEqual({ pages: [{ cursor: 'fresh' }], pageParams: [undefined] });
        expect(isMetadataEditorialStale(client, key)).toBe(false);
      } finally {
        stop();
        client.clear();
      }
    },
  );

  it('applies a coalesced event to the new worker view when the old owner is cancelled', async () => {
    const client = new QueryClient();
    const before = new AbortController();
    const after = new AbortController();
    const oldKey = ['fc', 'old', 'instance_one', project.id, 'worker_one'];
    const newKey = ['fc', 'new', 'instance_one', project.id, 'worker_two'];
    let view = { key: oldKey, signal: before.signal };
    const filter = vi.spyOn(client, 'cancelQueries').mockImplementationOnce(async () => {
      before.abort();
      view = { key: newKey, signal: after.signal };
    });
    try {
      await refreshOwnedMetadataView(client, () => view, page, new AbortController().signal);
      expect(filter.mock.calls.map(([value]) => value?.queryKey)).toEqual([
        [...oldKey, 'map-editorial'],
        [...newKey, 'map-editorial'],
        [...newKey, 'map-overview'],
        [...newKey, 'map'],
        [...newKey, 'map-entry', 'entry_one'],
        [...newKey, 'map-history', 'entry_one'],
        [...newKey, 'job-workstream'],
      ]);
    } finally {
      client.clear();
    }
  });
});

it('refreshes the exact repository on snapshots and follow events without accepting late or foreign reads', async () => {
  const renamed = { ...project, repository: 'new-owner/new-name' };
  let late!: (value: typeof project) => void;
  const currentRepository = vi
    .fn<Api['projectMetadata']>()
    .mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          late = resolve;
        }),
    )
    .mockResolvedValueOnce(renamed)
    .mockResolvedValueOnce({ ...renamed, github_repository_id: 9 })
    .mockResolvedValueOnce(renamed);
  const apply = vi.fn(),
    failure = vi.fn();
  let callbacks!: EventWatchCallbacks<PresentationSnapshot, ProjectMetadataPage>;
  const source = {
    presentation: vi.fn<Api['presentation']>(),
    watchProjectMetadata: vi.fn<Api['watchProjectMetadata']>().mockImplementation(async (_snapshot, owner) => {
      callbacks = owner;
    }),
    projectMetadata: currentRepository,
  };
  const lifetime = new AbortController();
  const attempt = startMetadataAttempt(source, initial, {
    retry: false,
    lifetime: lifetime.signal,
    current: () => true,
    appearance: vi.fn(),
    refresh: vi.fn(),
    refreshProject: (signal, current) => refreshRepositoryName(source, project, signal, current, apply),
    status: vi.fn(),
    failure,
  });
  await attempt.done;
  callbacks.snapshot(initial);
  const followPage: ProjectMetadataPage = {
    items: [
      { event_type: 'projects.repository_followed', resource_id: project.id, revision: 1, event_cursor: 'follow' },
    ],
    event_cursor: 'follow',
    has_more: false,
  };
  callbacks.events(followPage);
  await flush();
  expect(apply.mock.calls).toEqual([[renamed.repository]]);
  late(project);
  await flush();
  expect(apply).toHaveBeenCalledTimes(1);
  callbacks.snapshot(fresh);
  await flush();
  expect(failure).toHaveBeenCalledWith(expect.objectContaining({ code: 'invalid_response' }));
  expect(apply).toHaveBeenCalledTimes(1);
  callbacks.snapshot(fresh);
  await flush();
  expect(apply).toHaveBeenCalledTimes(2);
  expect(currentRepository).toHaveBeenCalledTimes(4);
  attempt.cancel();
  callbacks.events(followPage);
  expect(currentRepository).toHaveBeenCalledTimes(4);
});

it('reads current canonical repository metadata without rebinding the authenticated project', async () => {
  vi.stubGlobal('location', { origin: 'https://service.example' });
  let reply: unknown = project;
  const fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const path = new URL(String(input)).pathname;
    if (path === '/api/v1/instance') return json({ instance_id: 'instance_one' });
    expect(path).toBe('/api/v1/projects/project_one');
    expect(new Headers(init?.headers).get('X-FC-Instance')).toBe('instance_one');
    return json(reply);
  });
  vi.stubGlobal('fetch', fetch);
  const api = new Api('private-test-token', project.id);
  try {
    await api.connect();
    reply = { ...project, repository: 'new-owner/new-name' };
    await expect(api.projectMetadata()).resolves.toEqual(reply);
    const archived = { ...project, archived_at: '2026-12-27T00:00:00.123456789Z' };
    reply = archived;
    await expect(api.projectMetadata()).resolves.toEqual(archived);
    for (const archived_at of [null, 123, '', '2026-02-30T00:00:00Z']) {
      reply = { ...archived, archived_at };
      await expect(api.projectMetadata()).rejects.toMatchObject({ code: 'invalid_response' });
    }
    reply = { ...archived, id: 'foreign' };
    await expect(api.projectMetadata()).rejects.toMatchObject({ code: 'invalid_response' });
    expect(api.projectId).toBe(project.id);
    reply = archived;
    const archivedClient = new Api('private-test-token', project.id);
    try {
      await expect(archivedClient.connect()).resolves.toEqual(archived);
    } finally {
      archivedClient.close();
    }
  } finally {
    api.close();
  }
});

it('groups review hold reads across event pages while other review views keep updating', async () => {
  vi.useFakeTimers();
  const lifetime = new AbortController();
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity, retry: false } } });
  const view = { key: ['fc', 'session'], signal: lifetime.signal };
  const watch = (name: string) => {
    const read = vi.fn(async () => 1);
    const observer = new QueryObserver(client, {
      queryKey: [...view.key, 'reviews', 'current', name],
      initialData: 0,
      queryFn: read,
    });
    return { read, stop: observer.subscribe(() => {}) };
  };
  const holds = watch('record-holds'),
    progress = watch('round-progress');
  let feed!: EventWatchCallbacks<PresentationSnapshot, ProjectMetadataPage>;
  const failed = vi.fn();
  const attempt = startMetadataAttempt(
    {
      presentation: vi.fn(),
      watchProjectMetadata: async (_, callbacks) => {
        feed = callbacks;
      },
    },
    initial,
    {
      lifetime: lifetime.signal,
      current: () => true,
      retry: false,
      refresh: (page, signal, mode) => refreshOwnedMetadataView(client, () => view, page, signal, mode),
      appearance: vi.fn(),
      status: vi.fn(),
      failure: failed,
    },
  );
  try {
    const send = () =>
      feed.events({
        items: [{ event_type: 'review.merge_updated', resource_id: 'one', revision: 1, event_cursor: 'one' }],
        has_more: false,
        event_cursor: 'one',
      });
    for (let i = 0; i < 3; i++) {
      send();
      await vi.advanceTimersByTimeAsync(3500);
    }
    expect(progress.read).toHaveBeenCalledTimes(3);
    expect(holds.read).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(5000);
    expect(holds.read).toHaveBeenCalledTimes(2);
    send();
    await vi.advanceTimersByTimeAsync(500);
    lifetime.abort();
    await vi.advanceTimersByTimeAsync(20000);
    expect(holds.read).toHaveBeenCalledTimes(2);
    expect(failed).not.toHaveBeenCalled();
  } finally {
    attempt.cancel();
    holds.stop();
    progress.stop();
    client.clear();
    vi.useRealTimers();
  }
});
