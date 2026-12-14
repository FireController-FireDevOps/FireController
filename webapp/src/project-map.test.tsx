import { describe, expect, it, vi } from 'vitest';
import { InfiniteQueryObserver, QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter } from 'react-router';
import { JobWorkstreamPanel, MapEntryContent, MapSummaryRows, MapHistoryRows, MapRevisionContent, ProjectMap, WorkstreamReferenceContent } from './project-map';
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
    expect(html).toContain('Next');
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

it('waits for the Project map event refresh before loading more from the refreshed cursor', async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const controller = new AbortController();
  const key = ['workspace', 'project_one'];
  const queryKey = [...key, 'map-editorial'];
  const page = (id: string, title: string, cursor?: string): Page<ProjectMapEntry> => ({
    items: [{ ...entry, id, title, kind: 'section', description: '' }], has_more: Boolean(cursor), ...(cursor ? { cursor } : {}),
  });
  const stale = [page('first', 'Old first', 'old-second'), page('second', 'Old second', 'old-third')];
  client.setQueryData(queryKey, { pages: stale, pageParams: [undefined, 'old-second'] });
  let first!: (value: Page<ProjectMapEntry>) => void;
  const firstPage = new Promise<Page<ProjectMapEntry>>(resolve => { first = resolve; });
  const projectMapEditorial = vi.fn(({ cursor }: { cursor?: string }) => {
    if (!cursor) return firstPage;
    if (cursor === 'new-second') return Promise.resolve(page('second', 'Fresh second', 'new-third'));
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
  const disabled = /<button[^>]+disabled=""[^>]*>Load more Project content<\/button>/u;
  try {
    expect(render()).toContain('Load more Project content');
    expect(render()).not.toMatch(disabled);
    const refresh = refreshProjectMetadata(client, key, {
      items: [{ event_type: 'map.entry_updated', resource_id: 'first', revision: 2, event_cursor: 'event-cursor' }],
      event_cursor: 'event-cursor', has_more: false,
    }, controller.signal);
    await vi.waitFor(() => expect(projectMapEditorial).toHaveBeenCalledTimes(1));
    expect(render()).toMatch(disabled);
    first(page('first', 'Fresh first', 'new-second'));
    await refresh;
    const current = render();
    expect(current).toContain('Fresh first');
    expect(current).toContain('Fresh second');
    expect(current).not.toContain('Old first');
    expect(current).not.toMatch(disabled);
    await observer.fetchNextPage({ cancelRefetch: false });
    expect(render()).toContain('Third section');
    expect(projectMapEditorial.mock.calls.map(([options]) => options.cursor)).toEqual([undefined, 'new-second', 'new-third']);
  } finally {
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
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const key = ['workspace', 'project_one'];
  const queryKey = [...key, 'map-editorial'];
  const projectMapEditorial = vi.fn(async () => { throw failure; });
  const session = { api: { projectMapEditorial }, controller: new AbortController() } as unknown as Session;
  const cached: Page<ProjectMapEntry> = {
    items: [{ ...entry, id: 'first', title: 'First cached section' }, { ...entry, id: 'second', title: 'Second cached section' }],
    cursor: 'next-page', has_more: true,
  };
  client.setQueryData(queryKey, { pages: [cached], pageParams: [undefined] });
  const observer = new InfiniteQueryObserver(client, {
    queryKey, staleTime: Infinity, initialPageParam: undefined as string | undefined,
    queryFn: projectMapEditorial,
    getNextPageParam: (result: Page<ProjectMapEntry>) => result.cursor,
  });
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
      expect(html).toContain('class="editorial-more"');
      expect(html).toContain('More Project content could not be loaded. Try again.');
    }
  } finally {
    unsubscribe();
    client.clear();
  }
});
