import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter, Route, Routes } from 'react-router';
import { afterEach, describe, expect, it } from 'vitest';
import { ApiError } from './api';
import { ReviewPullView, reviewSnapshotKey } from './review-workspace';
import { WorkspaceContext, type Session } from './workspace';

const key = ['fixture'];
const rounds = {
  snapshot_id: `review_snapshot_${'a'.repeat(32)}`,
  has_more: false,
  items: [
    {
      source: 'native-executor',
      id: `review_run_${'b'.repeat(32)}`,
      pull_number: 226,
      source_run_id: 'round',
      channel: 'cli',
      head_sha: 'c'.repeat(40),
      reviewer: 'coderabbit',
      scope: 'admitted comparison',
      coverage_limits: [],
      outcome: 'completed',
      attributable: true,
      complete: true,
      started_at: '2026-12-23T11:54:34Z',
      finished_at: '2026-12-23T11:57:24Z',
      found: 2,
      accepted: 2,
      routed: 0,
      finalized: true,
      fixed: 2,
    },
  ],
};
let client: QueryClient;
afterEach(() => client.clear());

async function page(error: ApiError) {
  client = new QueryClient({ defaultOptions: { queries: { retry: false, retryOnMount: false } } });
  await client.prefetchQuery({
    queryKey: reviewSnapshotKey(key, undefined, 'pull', 226),
    queryFn: () => Promise.reject(error),
  });
  client.setQueryData(reviewSnapshotKey(key, undefined, 'rounds-alone', 226), rounds);
  const session = { api: {}, controller: new AbortController(), project: { id: 'project_one' } } as unknown as Session;
  return renderToStaticMarkup(
    <MemoryRouter initialEntries={['/pulls/226']}>
      <QueryClientProvider client={client}>
        <WorkspaceContext.Provider
          value={{ session, key, home: '/project', ready: true, fail: () => {}, selectWorker: () => {} }}
        >
          <Routes>
            <Route path="/pulls/:number" element={<ReviewPullView />} />
          </Routes>
        </WorkspaceContext.Provider>
      </QueryClientProvider>
    </MemoryRouter>,
  );
}

describe('a PR page whose summary cannot be read', () => {
  it('still shows the rounds', async () => {
    const html = await page(new ApiError('invalid_response', 'The service returned an invalid review pull request.'));
    expect(html).toContain('This information could not be loaded.');
    expect(html).toContain('Its rounds are still here.');
    expect(html).toContain(`data-run-id="${rounds.items[0].id}"`);
    expect(html).toContain('CLI #1');
  });
  it('says the service is restarting, not that the page is unreadable', async () => {
    const html = await page(new ApiError('service_restarting', 'The service is not answering.', 502));
    expect(html).toContain('probably because it is restarting');
    expect(html).not.toContain('could not be read');
  });
  it('shows no rounds for a PR that does not exist or access that ended', async () => {
    for (const error of [new ApiError('not_found', 'Missing', 404), new ApiError('forbidden', 'Ended', 403)])
      expect(await page(error)).not.toContain('data-run-id');
  });
});
