import { afterEach, describe, expect, it, vi } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import type { ReactNode } from 'react';
import { MemoryRouter } from 'react-router';
import { QueryClient, QueryClientProvider, QueryObserver } from '@tanstack/react-query';
import { Api } from './api';
import { ReviewAcceptedCounts, ReviewHistoryGroups, ReviewRoundHistory } from './review-workspace';
import { ReviewArchive } from './review-archive';
import { WorkspaceContext, type Session } from './workspace';
import type { ReviewChannel, ReviewRunOptions, ReviewRunSummary, ReviewRuns } from './types';

const retained = vi.hoisted(() => ({ archives: [] as unknown[], identities: [] as unknown[] }));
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
        retained.archives.push(this);
        retained.identities.push(identity);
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
  retained.identities = [];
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
  it('keeps the round identity callback stable across renders', async () => {
    const { render } = await fixture();
    const history = (
      <ReviewRoundHistory
        number={2967}
        snapshot={snapshot}
        head={'b'.repeat(40)}
        expected={47}
        channelTotals={totals}
      />
    );
    render(history);
    render(history);
    expect(retained.identities).toHaveLength(2);
    expect(retained.identities[0]).toBe(retained.identities[1]);
  });

  it('uses one persistent status region for loading and initial timeline failure', async () => {
    const { render } = await fixture();
    const props = {
      number: 2967,
      runs: [],
      snapshot,
      head: 'b'.repeat(40),
      partial: false,
      channelTotals: { hosted: 0, cli: 0, subagent: 0, manual: 0 },
    };
    const pending = render(<ReviewHistoryGroups {...props} loading failed={false} />);
    const failure = render(<ReviewHistoryGroups {...props} loading={false} failed />);
    const empty = render(<ReviewHistoryGroups {...props} loading={false} failed={false} />);
    expect(pending).toContain('<p role="status">Loading retained rounds…</p>');
    expect(failure).toContain('<p role="status" class="review-empty">Round history could not be loaded.</p>');
    expect(empty).toContain('<p role="status" class="visually-hidden"></p>');
    for (const html of [pending, failure, empty]) {
      expect(html.match(/role="status"/gu)).toHaveLength(1);
      expect(html).not.toContain('review-score-graphs');
    }
  });

  it('recovers the first timeline page in place on the same snapshot', async () => {
    const { client, render } = await fixture();
    // An SSR render attaches a new observer; inspect the failed state without a mount retry.
    client.setDefaultOptions({ queries: { retry: false, retryOnMount: false } });
    const fetch = vi
      .fn(async (_input: RequestInfo | URL) => json({ ...metadata, items: [run('cli', 1)], has_more: false }))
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
    const failed = render(history);
    expect(failed).toContain('<p role="status" class="review-empty">Round history could not be loaded.</p>');
    expect(failed).toContain('<button type="button">Retry round history</button>');
    expect(fetch).toHaveBeenCalledTimes(1);

    const retried = await new QueryObserver(client, options).refetch();
    expect(retried.isSuccess).toBe(true);
    const recovered = render(history);
    expect(recovered).toContain('review-history-run-list');
    expect(recovered).not.toContain('Retry round history');
    expect(fetch).toHaveBeenCalledTimes(2);
    expect(client.getQueryCache().getAll()).toHaveLength(1);
    for (const [input] of fetch.mock.calls) {
      const url = new URL(String(input));
      expect(url.searchParams.get('snapshot')).toBe(snapshot);
      expect(url.searchParams.get('view')).toBe('timeline');
      expect(url.searchParams.get('limit')).toBe('8');
      expect(url.searchParams.has('cursor')).toBe(false);
    }
  });

  it('scores the loaded timeline above its list without an extra history read', async () => {
    const { client, render } = await fixture();
    const newest = [run('cli', 40), run('hosted', 2), ...Array.from({ length: 6 }, (_, i) => run('cli', 39 - i))];
    const earlier = [run('hosted', 1), ...Array.from({ length: 7 }, (_, i) => run('cli', 33 - i))];
    const fetch = vi.fn(async (input: RequestInfo | URL) => {
      const url = new URL(String(input));
      const continued = url.searchParams.has('cursor');
      return json({
        ...metadata,
        items: continued ? earlier : newest,
        has_more: true,
        cursor: continued ? 'next_mixed_continuation' : 'mixed_continuation',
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
    expect(page.items).toEqual(newest);
    expect(page.has_more).toBe(true);
    const html = render(history);
    const graph = html.indexOf('review-score-graphs');
    expect(graph).toBeGreaterThan(-1);
    expect(graph).toBeLessThan(html.indexOf('review-history-run-list'));
    expect(html).toContain('Hosted CodeRabbit accepted-finding score by round: round 2 unknown');
    expect(html).toContain('CLI CodeRabbit accepted-finding score by round:');
    expect(fetch).toHaveBeenCalledTimes(1);
    const archive = retained.archives[0] as ReviewArchive<ReviewRunSummary>;
    archive.reset(page);
    await archive.more();
    expect(archive.snapshot().items).toEqual([...newest, ...earlier]);
    expect(archive.snapshot().hasMore).toBe(true);
    expect(fetch).toHaveBeenCalledTimes(2);
    for (const call of fetch.mock.calls) {
      const url = new URL(String(call[0]));
      expect(url.searchParams.get('view')).toBe('timeline');
      expect(url.searchParams.get('limit')).toBe('8');
      expect(url.searchParams.has('channel')).toBe(false);
      expect(url.searchParams.get('snapshot')).toBe(snapshot);
    }
    expect(new URL(String(fetch.mock.calls[1][0])).searchParams.get('cursor')).toBe('mixed_continuation');
  });
});
