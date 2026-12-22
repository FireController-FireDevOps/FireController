import { afterEach, describe, expect, it, vi } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import type { ReactNode } from 'react';
import { MemoryRouter } from 'react-router';
import { QueryClient, QueryClientProvider, QueryObserver } from '@tanstack/react-query';
import { Api, ApiError } from './api';
import { ReviewAcceptedCounts, ReviewHistoryGroups, ReviewRoundHistory, ReviewRunsView } from './review-workspace';
import { ReviewArchive } from './review-archive';
import { WorkspaceContext, type Session } from './workspace';
import type { ReviewChannel, ReviewRunOptions, ReviewRunSummary, ReviewRuns } from './types';

const retained = vi.hoisted(() => ({ archives: [] as unknown[], serverPage: undefined as ReviewRuns | undefined }));
vi.mock('./review-archive', async (importOriginal) => {
  const actual = await importOriginal<typeof import('./review-archive')>();
  return {
    ...actual,
    ReviewArchive: class extends actual.ReviewArchive<unknown> {
      constructor(
        read: ConstructorParameters<typeof actual.ReviewArchive>[0],
        identity: ConstructorParameters<typeof actual.ReviewArchive>[1],
      ) {
        super(read, identity);
        if (retained.serverPage) this.reset(retained.serverPage);
        retained.archives.push(this);
      }
    },
  };
});
const key = ['fixture', 'connection', 'instance_one', 'project_one'];
const snapshot = 'review_snapshot_' + 'a'.repeat(32);
const stamp = '2026-10-23T01:00:00Z';
const metadata = {
  project_id: 'project_one',
  revision: 1,
  snapshot_id: snapshot,
  source: 'sealed-source',
  observed_at: stamp,
  recorded_at: stamp,
};
const totals = { hosted: 2, cli: 40, subagent: 5, manual: 0 };
const clients: Api[] = [];
const caches: QueryClient[] = [];
const run = (channel: ReviewChannel, index: number): ReviewRunSummary => ({
  id:
    'review_run_' +
    (index + { hosted: 1000, cli: 2000, subagent: 3000, manual: 4000 }[channel]).toString(16).padStart(32, '0'),
  source: 'sealed-source',
  source_run_id: channel + '-' + index,
  pull_number: 2967,
  channel,
  head_sha: 'b'.repeat(40),
  reviewer: 'Reviewer',
  scope: 'Full comparison',
  outcome: 'completed',
  complete: true,
  attributable: true,
  finalized: true,
  found: 1,
  accepted: 1,
  routed: 0,
  fixed: 0,
  started_at: stamp,
  finished_at: stamp,
  coverage_limits: [],
});
const json = (value: unknown) =>
  new Response(JSON.stringify(value), { headers: { 'content-type': 'application/json' } });
async function fixture() {
  vi.stubGlobal('location', { origin: 'https://service.example' });
  const api = new Api('private-fixture-token', 'project_one');
  clients.push(api);
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL) =>
      String(input).endsWith('/instance')
        ? json({ instance_id: 'instance_one' })
        : json({ id: 'project_one', name: 'Project', github_repository_id: 17, repository: 'owner/project' }),
    ),
  );
  await api.connect();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  caches.push(client);
  const session = { api, controller: new AbortController() } as Session;
  const render = (content: ReactNode) =>
    renderToStaticMarkup(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <WorkspaceContext.Provider
            value={{ session, key, home: '/projects/project_one', selectWorker: () => {}, fail: () => {}, ready: true }}
          >
            {content}
          </WorkspaceContext.Provider>
        </QueryClientProvider>
      </MemoryRouter>,
    );
  return { api, client, render };
}
function channelResponse(url: URL): ReviewRuns {
  const channel = url.searchParams.get('channel') as ReviewChannel;
  if (!channel || !Object.hasOwn(totals, channel))
    throw new Error('A channel view attempted an unfiltered global history read.');
  const limit = Number(url.searchParams.get('limit'));
  const offset = url.searchParams.has('cursor') ? limit : 0;
  const amount = Math.min(limit, totals[channel] - offset);
  return {
    ...metadata,
    items: Array.from({ length: amount }, (_, index) => run(channel, totals[channel] - offset - index)),
    has_more: offset + amount < totals[channel],
    ...(offset + amount < totals[channel] ? { cursor: 'only_' + channel + '_continuation' } : {}),
  };
}
function fetchChannels() {
  const fetch = vi.fn(async (input: RequestInfo | URL) => json(channelResponse(new URL(String(input)))));
  vi.stubGlobal('fetch', fetch);
  return fetch;
}
afterEach(() => {
  clients.splice(0).forEach((client) => client.close());
  caches.splice(0).forEach((cache) => cache.clear());
  retained.archives = [];
  vi.unstubAllGlobals();
});

describe('bounded channel review history', () => {
  it('labels accepted counts captured when a timeline row has no current total', () => {
    const captured = run('cli', 1);
    const count = (value: ReviewRunSummary) => renderToStaticMarkup(<ReviewAcceptedCounts run={value} />);
    expect(count(captured)).toContain(
      'Accepted: <strong>1</strong><small class="review-count-was"> (captured)</small>',
    );
    const withSplit = {
      ...captured,
      accepted_severity: { critical: 0, major: 1, minor: 0, trivial: 0, unknown: 0, complete: true },
    };
    expect(count(withSplit)).toContain('Accepted: <strong>1/0/0</strong>');
    expect(count(withSplit)).toContain('(captured)');
    const current = count({ ...captured, current_accepted: 0 });
    expect(current).toContain('Accepted: <strong>0</strong>');
    expect(current).toContain('(was 1)');
    expect(current).not.toContain('(captured)');
  });

  it('validates channel selectors before network', async () => {
    const { api } = await fixture();
    const fetch = vi.fn(async () => json({ ...metadata, items: [run('cli', 1)], has_more: false }));
    vi.stubGlobal('fetch', fetch);
    for (const channel of ['', 'all', 'HOSTED', null, 1, ['hosted']])
      await expect(api.reviewRuns(2967, { channel } as ReviewRunOptions)).rejects.toMatchObject({
        code: 'invalid_request',
      });
    expect(fetch).not.toHaveBeenCalled();
    await expect(api.reviewRuns(2967, { channel: 'hosted', snapshot, limit: 6 })).resolves.toBeDefined();
    expect(fetch).toHaveBeenCalledTimes(1);
  });

  it('shares bounded hero/queue channel reads and retrieves old Hosted despite forty newer CLI rounds', async () => {
    const { client, render } = await fixture();
    const fetch = fetchChannels();
    const props = { number: 2967, snapshot, head: 'b'.repeat(40), attempts: [], expected: 47, channelTotals: totals };
    render(
      <>
        <ReviewRunsView {...props} compact />
        <ReviewRunsView {...props} />
      </>,
    );
    const queries = client.getQueryCache().getAll();
    expect(queries).toHaveLength(3);
    expect(queries.map((query) => query.queryKey.at(-4)).sort()).toEqual(['cli', 'hosted', 'subagent']);
    expect(queries.every((query) => query.queryKey.at(-3) === 'timeline')).toBe(true);
    expect(queries.every((query) => query.queryKey.at(-1) === 6)).toBe(true);
    const pages = await Promise.all(
      queries.map((query) => client.fetchQuery({ ...query.options, queryKey: query.queryKey }) as Promise<ReviewRuns>),
    );
    expect(fetch).toHaveBeenCalledTimes(3);
    for (const call of fetch.mock.calls) {
      const url = new URL(String(call[0]));
      expect(url.pathname).toBe('/api/v1/projects/project_one/reviews/pulls/2967/runs');
      expect(url.searchParams.get('snapshot')).toBe(snapshot);
      expect(url.searchParams.get('limit')).toBe('6');
      expect(url.searchParams.get('view')).toBe('timeline');
      expect(url.searchParams.has('cursor')).toBe(false);
    }
    const hosted = pages.find((page) => page.items[0].channel === 'hosted')!;
    expect(hosted.items.map((item) => item.source_run_id)).toEqual(['hosted-2', 'hosted-1']);
    const html = render(
      <ReviewHistoryGroups
        number={2967}
        snapshot={snapshot}
        head={'b'.repeat(40)}
        runs={pages.flatMap((page) => page.items)}
        partial
        loading={false}
        failed={false}
        channelTotals={totals}
      />,
    );
    expect(html).toContain('data-run-id="' + run('hosted', 1).id + '"');
    expect(html).toContain('CLI #40');
    expect(html).not.toContain('PRIVATE_FINDING_BODY');
  });

  it.each([
    ['connection_failed', false, 'The service could not be reached in time.'],
    ['unauthorized', true, 'Access ended. Connect again'],
  ] as const)('announces initial timeline %s on the appropriate surface', async (code, terminal, detail) => {
    const { client, render } = await fixture();
    const history = (
      <ReviewRoundHistory
        number={2967}
        snapshot={snapshot}
        head={'b'.repeat(40)}
        expected={47}
        channelTotals={totals}
      />
    );
    const pending = render(history);
    expect(pending).toContain('<p role="status" class="visually-hidden">Loading retained rounds</p>');
    expect(pending).toContain('<div aria-hidden="true"><div class="page-skeleton" role="status">');
    const [query] = client.getQueryCache().getAll();
    const error = new ApiError(code, 'Fixture timeline failure');
    await expect(
      client.fetchQuery({
        queryKey: query.queryKey,
        queryFn: async () => {
          throw error;
        },
      }),
    ).rejects.toBe(error);
    // A fresh server render represents this same failed request, not a new attempt.
    client.setDefaultOptions({ queries: { retry: false, retryOnMount: false } });
    const html = render(history);
    expect(html).toContain(detail);
    expect(html).not.toContain('Loading retained rounds');
    if (terminal) {
      expect(html.match(/role="alert"/gu)).toHaveLength(1);
      expect(html).not.toContain('review-timeline');
      expect(html).not.toContain('Retry round history');
    } else {
      expect(html.match(/role="status"/gu)).toHaveLength(1);
      expect(html).toContain('<p role="status" class="review-empty">Round history could not be loaded.');
      expect(html).not.toContain('role="alert"');
      expect(html).toContain('<button type="button">Retry round history</button>');
    }
  });

  it('retries the first timeline page on the same pinned snapshot', async () => {
    const { client, render } = await fixture();
    client.setDefaultOptions({ queries: { retry: false, retryOnMount: false } });
    const row = run('cli', 1);
    const fetch = vi
      .fn(async (_input: RequestInfo | URL) => json({ ...metadata, items: [row], has_more: false }))
      .mockImplementationOnce(async () => new Response(null, { status: 503 }));
    vi.stubGlobal('fetch', fetch);
    const history = (
      <ReviewRoundHistory
        number={2967}
        snapshot={snapshot}
        head={'b'.repeat(40)}
        expected={1}
        channelTotals={{ hosted: 0, cli: 1, subagent: 0, manual: 0 }}
      />
    );
    expect(render(history)).not.toContain('Retry round history');
    expect(fetch).not.toHaveBeenCalled();
    const [query] = client.getQueryCache().getAll();
    const options = { ...query.options, queryKey: query.queryKey };
    await expect(client.fetchQuery(options)).rejects.toThrow();
    expect(render(history)).toContain('<button type="button">Retry round history</button>');
    const retried = await new QueryObserver(client, options).refetch({ cancelRefetch: false });
    expect(retried.isSuccess).toBe(true);
    expect((retried.data as ReviewRuns | undefined)?.items).toEqual([row]);
    expect(render(history)).not.toContain('Retry round history');
    expect(client.getQueryCache().getAll()).toHaveLength(1);
    expect(fetch).toHaveBeenCalledTimes(2);
    for (const [input] of fetch.mock.calls) {
      const url = new URL(String(input));
      expect(url.searchParams.get('snapshot')).toBe(snapshot);
      expect(url.searchParams.get('view')).toBe('timeline');
      expect(url.searchParams.get('limit')).toBe('25');
      expect(url.searchParams.has('cursor')).toBe(false);
      expect(url.searchParams.has('channel')).toBe(false);
    }
  });

  it('loads one mixed chronological page and prepends only one earlier page on demand', async () => {
    const { client, render } = await fixture();
    const newest = [run('cli', 40), run('hosted', 2), ...Array.from({ length: 23 }, (_, i) => run('cli', 39 - i))];
    const earlier = [
      run('hosted', 1),
      ...Array.from({ length: 16 }, (_, i) => run('cli', 16 - i)),
      ...Array.from({ length: 5 }, (_, i) => run('subagent', 5 - i)),
    ];
    const fetch = vi.fn(async (input: RequestInfo | URL) => {
      const url = new URL(String(input));
      return json({
        ...metadata,
        items: url.searchParams.has('cursor') ? earlier : newest,
        has_more: !url.searchParams.has('cursor'),
        ...(!url.searchParams.has('cursor') ? { cursor: 'mixed_continuation' } : {}),
      });
    });
    vi.stubGlobal('fetch', fetch);
    const history = (
      <ReviewRoundHistory
        number={2967}
        snapshot={snapshot}
        head={'b'.repeat(40)}
        expected={47}
        channelTotals={totals}
      />
    );
    expect(render(history)).not.toContain('review-score-graphs');
    const queries = client.getQueryCache().getAll();
    expect(queries).toHaveLength(1);
    expect(queries[0].queryKey).toContain('timeline');
    const page = (await client.fetchQuery({ ...queries[0].options, queryKey: queries[0].queryKey })) as ReviewRuns;
    expect(fetch).toHaveBeenCalledTimes(1);
    // SSR skips the layout effect that installs the fetched page into the archive.
    // Seed the new render's real archive with exactly that page, as a mounted view would.
    const html = (() => {
      retained.serverPage = page;
      try {
        return render(history);
      } finally {
        retained.serverPage = undefined;
      }
    })();
    const graph = html.indexOf('review-score-graphs');
    const list = html.indexOf('review-history-run-list');
    expect(graph).toBeGreaterThanOrEqual(0);
    expect(list).toBeGreaterThan(graph);
    expect(html).toContain('Hosted CodeRabbit accepted-finding score by round:');
    expect(html).toContain('CLI CodeRabbit accepted-finding score by round:');
    expect(fetch).toHaveBeenCalledTimes(1);
    expect(client.getQueryCache().getAll()).toHaveLength(1);
    const archive = retained.archives[0] as ReviewArchive<ReviewRunSummary>;
    archive.reset(page);
    await archive.more();
    expect(archive.snapshot().items).toHaveLength(47);
    expect(archive.snapshot().items.slice(0, 25)).toEqual(newest);
    expect(archive.snapshot().hasMore).toBe(false);
    expect(fetch).toHaveBeenCalledTimes(2);
    for (const call of fetch.mock.calls) {
      const url = new URL(String(call[0]));
      expect(url.searchParams.get('view')).toBe('timeline');
      expect(url.searchParams.get('limit')).toBe('25');
      expect(url.searchParams.has('channel')).toBe(false);
      expect(url.searchParams.get('snapshot')).toBe(snapshot);
    }
    expect(new URL(String(fetch.mock.calls[1][0])).searchParams.get('cursor')).toBe('mixed_continuation');
  });

  it('marks a missing expected channel page unavailable instead of treating it as empty or outside a global preview', async () => {
    const { client, render } = await fixture();
    client.setQueryData([...key, 'reviews', snapshot, 'pull', 2967, 'runs', 'hosted', 'timeline', 'archive-first', 6], {
      ...metadata,
      items: [],
      has_more: false,
    });
    const html = render(
      <ReviewRunsView
        number={2967}
        snapshot={snapshot}
        head={'b'.repeat(40)}
        attempts={[]}
        expected={2}
        channelTotals={{ hosted: 2, cli: 0, manual: 0, subagent: 0 }}
      />,
    );
    expect(html).toContain('2 runs');
    expect(html).toContain('Round history could not be loaded.');
    expect(html).not.toContain('No rounds in this preview.');
  });
});
