import { describe, expect, it, vi } from 'vitest';
import { InfiniteQueryObserver, QueryClient, QueryClientProvider, QueryObserver } from '@tanstack/react-query';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter } from 'react-router';
import { JobWorkstreamPanel, MapEntryContent, MapSummaryRows, MapHistoryRows, MapRevisionContent, ProjectMap, projectEditorialQueryOptions, refreshProjectEditorialFirstPage, WorkstreamReferenceContent } from './project-map';
import type { Page, ProjectMapEntry } from './types';
import { refreshProjectMetadata } from './project-metadata';
import { ApiError } from './api';
import { WorkspaceContext, type Session } from './workspace';

const entry: ProjectMapEntry = { id: 'entry_one', project_id: 'project_one', kind: 'workstream', title: '<script>Literal title</script>', state: 'Deferred', description: 'PRIVATE_DESCRIPTION <img src=x>', where: 'PRIVATE_WHERE', next: 'PRIVATE_NEXT', trigger: '', phases: [{ id: 'proof', name: 'Earlier <phase>', state: 'Earlier <state>', archived: true }], links: [{ label: 'Safe <link>', url: 'https://example.com/path?a=1&b=2' }, { label: 'Unsafe link', url: 'javascript:alert(1)' }], archived: true, revision: 4, created_at: '2026-10-16T00:00:00Z', updated_at: '2026-10-16T01:00:00Z' };
const home = '/projects/project_one';

describe('read-only project map components', () => {
  it('renders compact list rows with explicit entry links and no full bodies', () => {
    const html = renderToStaticMarkup(<MemoryRouter><MapSummaryRows rows={[entry]} home={home} /></MemoryRouter>);
    expect(html).toContain('Workstream · Archived');
    expect(html).toContain('Revision 4');
    expect(html).toContain('&lt;script&gt;Literal title&lt;/script&gt;');
    expect(html).toContain('href="/projects/project_one/map/entries/entry_one"');
    expect(html).not.toMatch(/PRIVATE_DESCRIPTION|PRIVATE_WHERE|PRIVATE_NEXT|Earlier|https:|<script>/u);
  });
  it('shows captured editorial content and phases literally and rejects executable links', () => {
    const html = renderToStaticMarkup(<MapEntryContent entry={entry} />);
    expect(html).toContain('&lt;img src=x&gt;');
    expect(html).toContain('Earlier &lt;phase&gt;');
    expect(html).toContain('Earlier &lt;state&gt;');
    expect(html).toContain('<h3>Next</h3>');
    const headed = renderToStaticMarkup(<MapEntryContent entry={{ ...entry, description: "## Entry detail\n\n###### Deep detail", where: "## Status detail" }} />);
    expect(headed).toContain("<h3>Entry detail</h3>");
    expect(headed).toContain("<h4>Status detail</h4>");
    expect(headed).toContain("<h6>Deep detail</h6>");
    expect(html).toContain('target="_blank" rel="noreferrer noopener"');
    expect(html).toContain('Unsafe link (unavailable link)');
    expect(html).not.toMatch(/<script>|<img|href="javascript:|dangerouslySetInnerHTML/u);
  });
  it('renders an unavailable label for retained HTTP URLs that browsers reject', () => {
    for (const url of ['https://example.com:99999/x', 'https://<example.com/x', 'https://>example.com/x']) {
      const html = renderToStaticMarkup(<MapEntryContent entry={{ ...entry, links: [{ label: 'Retained reference', url }] }} />);
      expect(html).toContain('Retained reference (unavailable link)');
      expect(html).toContain('PRIVATE_DESCRIPTION');
      expect(html).not.toContain('href=');
    }
  });
  it('distinguishes return-point triggers from workstream milestones and completion claims', () => {
    const html = renderToStaticMarkup(<MapEntryContent entry={{ ...entry, kind: 'return_point', where: '', next: '', phases: [], trigger: 'When prerequisite <lands>', state: 'HUMAN DECISION', links: [] }} />);
    expect(html).toContain('Return point · Archived');
    expect(html).toContain('Reconsider when');
    expect(html).toContain('When prerequisite &lt;lands&gt;');
    expect(html).not.toMatch(/Next milestone|<h3>Phases|merge.ready|Completed/u);
  });
  it('labels the association title as recorded and does not load references until opened', () => {
    const closed = renderToStaticMarkup(<JobWorkstreamPanel jobId="job_one" />);
    expect(closed).toContain('aria-expanded="false"');
    expect(closed).toContain('Show workstream reference');
    expect(closed).not.toContain('Recorded title');
    const html = renderToStaticMarkup(<MemoryRouter><WorkstreamReferenceContent value={{ job_id: 'job_one', workstream_id: entry.id, workstream_title: 'Old <title>', revision: 2 }} home={home} /></MemoryRouter>);
    expect(html).toContain('Recorded title: Old &lt;title&gt;');
    expect(html).toContain('current workstream title or archive state may have changed');
    expect(html).toContain('Open current workstream');
    expect(html).toContain('Association revision 2');
    const empty = renderToStaticMarkup(<WorkstreamReferenceContent value={{ job_id: 'job_one', workstream_id: '', workstream_title: '', revision: 0 }} home={home} />);
    expect(empty).toContain('No workstream reference');
    expect(empty).not.toContain('href=');
  });
  it('keeps history summaries compact and labels a deliberately selected full snapshot', () => {
    const row = { revision: 4, actor_id: 'principal_one', created_at: entry.updated_at, state: entry };
    const summaries = renderToStaticMarkup(<MemoryRouter><MapHistoryRows rows={[row]} home={home} entryId={entry.id} /></MemoryRouter>);
    expect(summaries).toContain('href="/projects/project_one/map/entries/entry_one/history/4"');
    expect(summaries).toContain('Read revision 4');
    expect(summaries).not.toMatch(/PRIVATE_DESCRIPTION|Earlier|Literal title/u);
    const snapshot = renderToStaticMarkup(<MapRevisionContent value={row} />);
    expect(snapshot).toContain('Captured revision 4');
    expect(snapshot).toContain('does not describe current state');
    expect(snapshot).toContain('PRIVATE_DESCRIPTION');
    expect(snapshot).toContain('Recorded by principal_one');
  });
});

it.each([false, true])('bounds an event refresh to page one (catalogue failed: %s)', async catalogueFails => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const controller = new AbortController();
  const key = ['workspace', 'project_one'];
  const queryKey = [...key, 'map-editorial'];
  const page = (id: string, title: string, cursor?: string): Page<ProjectMapEntry> => ({
    items: [{ ...entry, id, title, kind: 'section', description: '' }], has_more: Boolean(cursor), ...(cursor ? { cursor } : {}),
  });
  const stale = Array.from({ length: 12 }, (_, i) => page(i ? `entry-${i}` : 'first', `Old section ${i}`, `old-${i + 1}`));
  client.setQueryData(queryKey, { pages: stale, pageParams: [undefined, ...stale.slice(0, -1).map(item => item.cursor)] });
  let first!: (value: Page<ProjectMapEntry>) => void;
  const firstPage = new Promise<Page<ProjectMapEntry>>(resolve => { first = resolve; });
  let second!: (value: Page<ProjectMapEntry>) => void;
  const heldSecondPage = new Promise<Page<ProjectMapEntry>>(resolve => { second = resolve; });
  const projectMapEditorial = vi.fn(({ cursor }: { cursor?: string }) => {
    if (!cursor) return firstPage;
    if (cursor === 'new-second') return heldSecondPage;
    if (cursor === 'new-third') return Promise.resolve(page('third', 'Third section'));
    throw new Error('pagination used a stale cursor');
  });
  const session = { api: { projectMapEditorial }, controller } as unknown as Session;
  const render = () => renderToStaticMarkup(<QueryClientProvider client={client}>
    <WorkspaceContext.Provider value={{ session, key, home, ready: true, fail: vi.fn(), selectWorker: vi.fn() }}>
      <MemoryRouter><ProjectMap /></MemoryRouter>
    </WorkspaceContext.Provider>
  </QueryClientProvider>);
  // Use a real infinite-query observer to model the mounted UI's active
  // query while static rendering reads its current states.
  const observer = new InfiniteQueryObserver(client, {
    queryKey, staleTime: Infinity, initialPageParam: undefined as string | undefined,
    queryFn: ({ pageParam }) => projectMapEditorial(pageParam ? { cursor: pageParam } : {}),
    getNextPageParam: result => result.has_more ? result.cursor : undefined,
  });
  const unsubscribe = observer.subscribe(() => {});
  const peer = vi.fn(async () => 'Current workstream');
  const workstreamKey = [...key, 'job-workstream', 'job_one'];
  client.setQueryData(workstreamKey, 'Prior workstream');
  const stopPeer = new QueryObserver(client, { queryKey: workstreamKey, queryFn: peer, staleTime: Infinity }).subscribe(() => {});
  const catalogueKey = [...key, 'map', 'catalogue'];
  const catalogueFailure = new ApiError('connection_failed', 'Catalogue temporarily unavailable', 503);
  client.setQueryData(catalogueKey, 'Prior catalogue');
  let finishCatalogue!: () => void;
  const heldCatalogue = new Promise<void>(resolve => { finishCatalogue = resolve; });
  let catalogueStarted = false;
  const stopCatalogue = new QueryObserver(client, {
    queryKey: catalogueKey, queryFn: async () => {
      catalogueStarted = true;
      await heldCatalogue;
      if (catalogueFails) throw catalogueFailure;
      return 'Current catalogue';
    }, staleTime: Infinity,
  }).subscribe(() => {});
  const disabled = /<button[^>]+disabled=""[^>]*>Refreshing Project content…<\/button>/u;
  try {
    expect(render()).toContain('Load more Project content');
    expect(render()).not.toMatch(disabled);
    const refresh = refreshProjectMetadata(client, key, {
      items: [{ event_type: 'map.entry_updated', resource_id: 'first', revision: 2, event_cursor: 'event-cursor' }],
      event_cursor: 'event-cursor', has_more: false,
    }, controller.signal);
    const checked = catalogueFails ? expect(refresh).rejects.toBe(catalogueFailure) : expect(refresh).resolves.toBeUndefined();
    await vi.waitFor(() => expect(catalogueStarted).toBe(true));
    expect(render()).not.toContain('Load more Project content');
    expect(projectMapEditorial).not.toHaveBeenCalled();
    finishCatalogue();
    await vi.waitFor(() => expect(projectMapEditorial).toHaveBeenCalledTimes(1));
    expect(render()).toMatch(disabled);
    if (!catalogueFails) {
      expect(peer).toHaveBeenCalledTimes(1);
      expect(client.getQueryData(workstreamKey)).toBe('Current workstream');
    }
    first(page('first', 'Fresh first', 'new-second'));
    await checked; // The catalogue error does not prevent the editorial result.
    expect(projectMapEditorial).toHaveBeenCalledTimes(1);
    const current = render();
    expect(current).toContain('Fresh first');
    expect(current).not.toContain('Old section');
    expect(current).not.toMatch(disabled);
    const next = observer.fetchNextPage({ cancelRefetch: false });
    await vi.waitFor(() => expect(projectMapEditorial).toHaveBeenCalledTimes(2));
    second(page('second', 'Fresh second', 'new-third'));
    await next;
    expect(render()).toContain('Fresh second');
    await observer.fetchNextPage({ cancelRefetch: false });
    expect(render()).toContain('Third section');
    expect(projectMapEditorial.mock.calls.map(([options]) => options.cursor)).toEqual([undefined, 'new-second', 'new-third']);
  } finally {
    finishCatalogue();
    stopCatalogue();
    second(page('second', 'Fresh second', 'new-third'));
    stopPeer();
    unsubscribe();
    client.clear();
  }
});

it.each([
  ['expired credential', new ApiError('unauthorized', 'Unauthorized', 401), 'Access ended. Connect again'],
  ['revoked read access', new ApiError('forbidden', 'Forbidden', 403), 'Access ended. Connect again'],
  ['changed instance', new ApiError('instance_mismatch', 'Instance mismatch', 409), 'The service identity changed. Connect again'],
  ['temporary failure', new ApiError('connection_failed', 'Temporary read failure', 503), ''],
])('handles a cached Project load-more error: %s', async (_name, failure, terminalNotice) => {
  // Static rendering uses a new observer. Keep it from optimistically
  // refetching on mount so the HTML reflects the settled mounted result.
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, refetchOnMount: false } } });
  const key = ['workspace', 'project_one'];
  const queryKey = [...key, 'map-editorial'];
  let available = false;
  const continuation: Page<ProjectMapEntry> = {
    items: [{ ...entry, id: 'third', title: 'Recovered continuation' }],
    has_more: false,
  };
  const projectMapEditorial = vi.fn(async (_request: { cursor?: string }): Promise<Page<ProjectMapEntry>> => {
    if (!available) throw failure;
    return continuation;
  });
  const session = { api: { projectMapEditorial }, controller: new AbortController() } as unknown as Session;
  const cached: Page<ProjectMapEntry> = {
    items: [{ ...entry, id: 'first', title: 'First cached section' }, { ...entry, id: 'second', title: 'Second cached section' }],
    cursor: 'next-page', has_more: true,
  };
  client.setQueryData(queryKey, { pages: [cached], pageParams: [undefined] });
  const observer = new InfiniteQueryObserver(client, projectEditorialQueryOptions(session, key));
  const unsubscribe = observer.subscribe(() => {});
  try {
    const result = await observer.fetchNextPage({ cancelRefetch: false });
    expect(result.isFetchNextPageError).toBe(true);
    expect(result.data?.pages).toEqual([cached]); // Distinguish cached-data failures from initial load.
    const html = renderToStaticMarkup(<QueryClientProvider client={client}>
      <WorkspaceContext.Provider value={{ session, key, home, ready: true, fail: vi.fn(), selectWorker: vi.fn() }}>
        <MemoryRouter><ProjectMap /></MemoryRouter>
      </WorkspaceContext.Provider>
    </QueryClientProvider>);
    if (terminalNotice) {
      // ReadState's error rendering also schedules its shared fail callback
      // on the mounted client; no separate metadata read is needed.
      expect(html).toContain(terminalNotice);
      expect(html).not.toContain('First cached section');
      expect(html).not.toContain('Second cached section');
      expect(html).not.toContain('class="editorial-more"');
      expect(html).not.toContain('Try again.');
    } else {
      expect(html).toContain('First cached section');
      expect(html).toContain('Second cached section');
      expect(html).toContain('Load more Project content');
      expect(html).not.toContain('Showing previously loaded Project content');
      expect(html).not.toContain('Retry Project refresh');
      expect(html).toContain('More Project content could not be loaded. Try again.');
      available = true;
      const retried = await observer.fetchNextPage({ cancelRefetch: false });
      expect(retried.data?.pages).toEqual([cached, continuation]);
      expect(projectMapEditorial.mock.calls.map(([request]) => request.cursor)).toEqual(['next-page', 'next-page']);
    }
  } finally {
    unsubscribe();
    client.clear();
  }
});

it.each(['overlapping entry', 'replayed cursor'])('discards an unsafe continuation before restarting: %s', async fault => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const key = ['workspace', 'project_one'];
  const page = (id: string, title: string, cursor?: string): Page<ProjectMapEntry> => ({
    items: [{ ...entry, id, title, kind: 'section', description: '' }], has_more: Boolean(cursor), ...(cursor ? { cursor } : {}),
  });
  let restartCalls = 0;
  let resolveRestart!: (value: Page<ProjectMapEntry>) => void;
  const freshPage = new Promise<Page<ProjectMapEntry>>(resolve => { resolveRestart = resolve; });
  const projectMapEditorial = vi.fn(async ({ cursor }: { cursor?: string }) => {
    if (cursor === 'stale-next') {
      return fault === 'overlapping entry'
        ? page('second', 'Duplicate moved second entry', 'untrusted-followup')
        : page('third', 'Unique third entry', 'stale-next');
    }
    if (cursor === 'safe-next') return page('final', 'Fresh continuation');
    if (cursor !== undefined) throw new Error('discarded cursor escaped admission');
    if (++restartCalls === 1) throw new ApiError('connection_failed', 'Temporary restart failure', 503);
    return freshPage;
  });
  const session = { api: { projectMapEditorial }, controller: new AbortController() } as unknown as Session;
  const options = projectEditorialQueryOptions(session, key);
  client.setQueryData(options.queryKey, {
    pages: [page('first', 'Cached first', 'cached-second'), page('second', 'Cached second', 'stale-next')],
    pageParams: [undefined, 'cached-second'],
  });
  const observer = new InfiniteQueryObserver(client, options);
  const unsubscribe = observer.subscribe(() => {});
  const render = () => renderToStaticMarkup(<QueryClientProvider client={client}>
    <WorkspaceContext.Provider value={{ session, key, home, ready: true, fail: vi.fn(), selectWorker: vi.fn() }}>
      <MemoryRouter><ProjectMap /></MemoryRouter>
    </WorkspaceContext.Provider>
  </QueryClientProvider>);
  const cursors = () => projectMapEditorial.mock.calls.map(([args]) => args.cursor);
  try {
    const rejected = await observer.fetchNextPage({ cancelRefetch: false });
    expect(rejected.hasNextPage).toBe(false);
    expect(rejected.data?.pages.at(-1)?.restartCursor).toBe('stale-next');
    expect(rejected.data?.pages.flatMap(value => value.items.map(row => row.id))).toEqual(
      fault === 'overlapping entry' ? ['first', 'second'] : ['first', 'second', 'third'],
    );
    const blocked = render();
    expect(blocked.match(/id="second"/gu)).toHaveLength(1);
    expect(blocked.match(/href="#second"/gu)).toHaveLength(1);
    expect(blocked).not.toContain('Duplicate moved second entry');
    expect(blocked).toContain('Refresh Project content');
    expect(blocked).not.toContain('Load more Project content');

    await expect(client.fetchInfiniteQuery({ ...options, pages: 1, staleTime: 0, retry: false })).rejects.toThrow('Temporary restart failure');
    const recoverable = render();
    expect(recoverable).toContain('Cached first');
    expect(recoverable).toContain('Cached second');
    expect(recoverable).toContain('Project content could not be refreshed. Try again.');
    expect(observer.getCurrentResult().hasNextPage).toBe(false);
    expect(cursors()).toEqual(['stale-next', undefined]);

    const retry = client.fetchInfiniteQuery({ ...options, pages: 1, staleTime: 0, retry: false });
    expect(render()).toContain('Cached second');
    resolveRestart(page('first', 'Fresh first', 'safe-next'));
    await retry;
    expect(render()).not.toContain('Cached second');
    expect(render()).toContain('Fresh first');
    expect(render()).toContain('Load more Project content');
    await observer.fetchNextPage({ cancelRefetch: false });
    expect(render()).toContain('Fresh continuation');
    expect(cursors()).toEqual(['stale-next', undefined, undefined, 'safe-next']);
  } finally {
    unsubscribe();
    client.clear();
  }
});

it('labels retained editorial content as stale until an independent retry succeeds', async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const key = ['workspace', 'project_one'];
  let available = false;
  const projectMapEditorial = vi.fn(async (request: { cursor?: string }): Promise<Page<ProjectMapEntry>> => {
    if (!available) throw new ApiError('invalid_response', 'Temporary editorial response error');
    if (request.cursor) return { items: [{ ...entry, id: 'fresh_continuation', title: 'Fresh continuation' }], has_more: false };
    return { items: [{ ...entry, title: 'Current Project section' }], has_more: true, cursor: 'fresh-next' };
  });
  const session = { api: { projectMapEditorial }, controller: new AbortController() } as unknown as Session;
  const options = projectEditorialQueryOptions(session, key);
  client.setQueryData(options.queryKey, {
    pages: [
      { items: [{ ...entry, title: 'Previously loaded section' }], has_more: true, cursor: 'old-second' },
      { items: [{ ...entry, id: 'old_second', title: 'Previously loaded continuation' }], has_more: true, cursor: 'old-more' },
    ],
    pageParams: [undefined, 'old-second'],
  });
  const observer = new InfiniteQueryObserver(client, options);
  const unsubscribe = observer.subscribe(() => {});
  const render = () => renderToStaticMarkup(<QueryClientProvider client={client}>
    <WorkspaceContext.Provider value={{ session, key, home, ready: true, fail: vi.fn(), selectWorker: vi.fn() }}>
      <MemoryRouter><ProjectMap /></MemoryRouter>
    </WorkspaceContext.Provider>
  </QueryClientProvider>);
  try {
    await refreshProjectMetadata(client, key, {
      items: [{ event_type: 'map.entry_updated', resource_id: entry.id, revision: 5, event_cursor: 'event-cursor' }],
      event_cursor: 'event-cursor', has_more: false,
    }, session.controller.signal);
    const stale = render();
    expect(stale).toContain('Previously loaded section');
    expect(stale).toContain('Previously loaded continuation');
    expect(stale).toContain('Showing previously loaded Project content.');
    expect(stale).toMatch(/Retry Project refresh|Refreshing Project content/u);
    expect(stale).not.toContain('Load more Project content');
    expect(projectMapEditorial).toHaveBeenCalledTimes(1);

    available = true;
    await refreshProjectEditorialFirstPage(client, options);
    const fresh = render();
    expect(fresh).toContain('Current Project section');
    expect(fresh).not.toContain('Previously loaded section');
    expect(fresh).not.toContain('Previously loaded continuation');
    expect(fresh).not.toContain('Showing previously loaded Project content.');
    expect(projectMapEditorial).toHaveBeenCalledTimes(2);
    expect(projectMapEditorial.mock.calls.map(([request]) => request.cursor)).toEqual([undefined, undefined]);
    expect(fresh).toContain('Load more Project content');
    await observer.fetchNextPage();
    expect(projectMapEditorial.mock.calls.map(([request]) => request.cursor)).toEqual([undefined, undefined, 'fresh-next']);
    expect(render()).toContain('Fresh continuation');
  } finally { unsubscribe(); client.clear(); }
});

it('does not treat an active reverted editorial read as a completed refresh', async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const key = ['workspace', 'project_one'];
  const controller = new AbortController();
  const queryKey = [...key, 'map-editorial'];
  const cached = { pages: [{ items: [entry], has_more: true, cursor: 'old-cursor' }], pageParams: [undefined] };
  client.setQueryData(queryKey, cached);
  let finish!: (value: Page<ProjectMapEntry>) => void;
  const reply = new Promise<Page<ProjectMapEntry>>(resolve => { finish = resolve; });
  const projectMapEditorial = vi.fn(() => reply);
  const session = { api: { projectMapEditorial }, controller } as unknown as Session;
  const observer = new InfiniteQueryObserver(client, projectEditorialQueryOptions(session, key));
  const unsubscribe = observer.subscribe(() => {});
  try {
    const refresh = refreshProjectMetadata(client, key, {
      items: [{ event_type: 'map.entry_updated', resource_id: entry.id, revision: 5, event_cursor: 'event-cursor' }],
      event_cursor: 'event-cursor', has_more: false,
    }, controller.signal);
    const rejected = expect(refresh).rejects.toMatchObject({ code: 'cancelled' });
    await vi.waitFor(() => expect(projectMapEditorial).toHaveBeenCalledTimes(1));
    await client.cancelQueries({ queryKey, exact: true });
    await rejected;
    expect(client.getQueryData(queryKey)).toEqual(cached);
    expect(client.getQueryState(queryKey)?.isInvalidated).toBe(true);
    expect(projectMapEditorial).toHaveBeenCalledTimes(1);
    const html = renderToStaticMarkup(<QueryClientProvider client={client}>
      <WorkspaceContext.Provider value={{ session, key, home, ready: true, fail: vi.fn(), selectWorker: vi.fn() }}>
        <MemoryRouter><ProjectMap /></MemoryRouter>
      </WorkspaceContext.Provider>
    </QueryClientProvider>);
    expect(html).toContain("Literal title");
    expect(html).toContain('Retry Project refresh');
    expect(html).not.toContain('Load more Project content');
  } finally {
    finish({ items: [], has_more: false });
    unsubscribe();
    client.clear();
  }
});
