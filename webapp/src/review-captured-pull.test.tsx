import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter, Route, Routes } from 'react-router';
import { expect, it } from 'vitest';
import { ReviewPullView, reviewSnapshotKey } from './review-workspace';
import type { ReviewPullSummary } from './types';
import { WorkspaceContext, type Session } from './workspace';

const key = ['fixture'];
const captured = `review_snapshot_${'a'.repeat(32)}`;
const pull: ReviewPullSummary = {
  number: 226,
  title: 'Change 226',
  state: 'open',
  head_sha: 'a'.repeat(40),
  base_ref: 'main',
  base_sha: 'b'.repeat(40),
  ci_state: 'success',
  mergeability: 'mergeable',
  merge_status: { state: 'ready', reason: 'github_ready' },
  complete: true,
  run_count: 0,
  run_counts: { hosted: 0, cli: 0, subagent: 0, manual: 0 },
  attempt_count: 0,
  recent_runs: [],
  latest_attempts: [],
};
function page(snapshot?: string, repository?: string) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(reviewSnapshotKey(key, snapshot, 'pull', 226), {
    snapshot_id: captured,
    pull,
    observed_at: '2026-12-30T00:00:00Z',
    recorded_at: '2026-12-30T00:00:00Z',
  });
  const session = {
    api: { browserCapabilities: { allow_writes: false } },
    controller: new AbortController(),
    project: { id: 'project_one', repository: 'example/old' },
    actions: { get: () => undefined, subscribe: () => () => {}, revision: 0 },
  } as unknown as Session;
  const displayProject = repository ? { ...session.project, repository } : undefined;
  const workspace = {
    session,
    displayProject,
    key,
    home: '/project',
    selectWorker: () => {},
    ready: true,
    fail: () => {},
  };
  try {
    return renderToStaticMarkup(
      <MemoryRouter initialEntries={[`/pulls/226${snapshot ? `?snapshot=${snapshot}` : ''}`]}>
        <QueryClientProvider client={client}>
          <WorkspaceContext.Provider value={workspace}>
            <Routes>
              <Route path="/pulls/:number" element={<ReviewPullView />} />
            </Routes>
          </WorkspaceContext.Provider>
        </QueryClientProvider>
      </MemoryRouter>,
    );
  } finally {
    client.clear();
  }
}

it('waits for round progress only on the live page, which is the only one that reads it', () => {
  expect(page()).toContain('Merge: Loading');
  const html = page(captured);
  expect(html).toContain('#226 Change 226');
  expect(html).toContain('Merge: Ready');
  expect(html).not.toContain('Merge: Loading');
});

it('follows a renamed repository in the PR and base branch links', () => {
  const html = page(undefined, 'example/renamed');
  expect(html).toContain('href="https://github.com/example/renamed/pull/226"');
  expect(html).toContain('href="https://github.com/example/renamed/tree/main"');
  expect(html).not.toContain('example/old');
  expect(page()).toContain('href="https://github.com/example/old/pull/226"');
});
