import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter } from 'react-router';
import { expect, it } from 'vitest';
import { latestMoved, ProjectNow } from './project-now';
import { reviewProgressQuery } from './review-progress-view';
import { reviewQueueQuery } from './review-workspace';
import type { JobSummary, ReviewPullSummary } from './types';
import { WorkspaceContext, type Session } from './workspace';

const key = ['fc', 'fixture'];
const session = {
  controller: new AbortController(),
  projectController: new AbortController(),
  project: { id: 'project_1', repository: 'example/project' },
} as unknown as Session;
const job = (id: string, minute: number): JobSummary => ({
  id,
  title: `Job ${id}`,
  worker_id: '',
  status: 'active',
  revision: 1,
  progress_summary: 'PROGRESS',
  blocker: '',
  progress_truncated: false,
  blocker_truncated: false,
  work: {
    state: 'nobody',
    reason: '',
    approved_work: '',
    approved_by: '',
    last_moved_at: `2026-12-24T10:${String(minute).padStart(2, '0')}:00Z`,
  },
});
const pull = (number: number, extra: Partial<ReviewPullSummary> = {}): ReviewPullSummary => ({
  number,
  title: `Change ${number}`,
  state: 'open',
  head_sha: 'a'.repeat(40),
  base_ref: 'main',
  base_sha: 'b'.repeat(40),
  ci_state: 'success',
  mergeability: 'mergeable',
  complete: true,
  run_count: 0,
  run_counts: { hosted: 0, cli: 0, subagent: 0, manual: 0 },
  attempt_count: 0,
  recent_runs: [],
  latest_attempts: [],
  ...extra,
});

function render({
  jobs = [] as JobSummary[],
  total = jobs.length as number | undefined,
  pulls = [] as ReviewPullSummary[],
  configured = true,
  changes = [] as object[],
  lanes = [] as object[],
  visitor = undefined as object | undefined,
} = {}) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData([...key, 'changes'], { project_id: 'project_1', days: 14, items: changes });
  client.setQueryData([...key, 'jobs', 'active', '', 'latest'], { jobs, total });
  client.setQueryData(reviewQueueQuery(session, key, 'recent').queryKey, {
    items: pulls,
    has_more: false,
    configured,
    project_id: 'project_1',
    snapshot_id: 'snapshot',
    revision: 1,
    source: 'stored',
    observed_at: '2026-12-24T00:00:00Z',
    recorded_at: '2026-12-24T00:00:00Z',
  });
  client.setQueryData(reviewProgressQuery(session, key, pulls).queryKey, {
    items: pulls.map(({ number }) => ({ pull_number: number, channels: lanes })),
  });
  try {
    return renderToStaticMarkup(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <WorkspaceContext.Provider
            value={{ session: { ...session, visitor } as Session, key, home: '/projects/example', fail: () => {} }}
          >
            <ProjectNow />
          </WorkspaceContext.Provider>
        </QueryClientProvider>
      </MemoryRouter>,
    );
  } finally {
    client.clear();
  }
}

it('picks the five jobs that moved last, newest first, whatever order they came in', () => {
  const none = { ...job('none', 0), work: undefined };
  const picked = latestMoved([none, ...[3, 1, 6, 2, 5, 4].map((minute) => job(String(minute), minute))]);
  expect(picked.map((item) => item.id)).toEqual(['6', '5', '4', '3', '2']);
});

it('puts finished changes first and leaves the smaller ones to their own page', () => {
  const change = (title: string, size?: string) => ({
    job_id: 'job_1',
    title,
    body: 'BODY',
    at: '2026-12-24T10:00:00Z',
    size,
  });
  const html = render({
    changes: [change('Tiny', 'small'), change('One'), change('Two'), change('Three'), change('Four')],
  });
  expect(html.indexOf('What changed')).toBeLessThan(html.indexOf('Working on now'));
  expect(html).toContain('Three');
  expect(html).not.toMatch(/Tiny|Four|BODY/u);
  expect(html).toContain('href="/projects/example/changes"');
});

it('links to every active job only when some are left out', () => {
  const jobs = [job('a', 2), job('b', 1)];
  expect(render({ jobs, total: 26 })).toMatch(
    /href="\/projects\/example\/jobs\?[^"]*active[^"]*"[^>]*>All 26 active jobs</u,
  );
  expect(render({ jobs })).not.toContain('active jobs');
  expect(render({ jobs })).not.toContain('PROGRESS');
  expect(render()).toContain('No active jobs.');
});

it('lists the first open PRs in queue order and says how each stands', () => {
  const pulls = [
    pull(9, { state: 'merged' }),
    pull(4, { is_draft: true }),
    ...[8, 7, 6, 5, 3].map((number) => pull(number)),
  ];
  const html = render({ pulls });
  expect(html).not.toContain('Change 9');
  expect(html.indexOf('#4 Change 4')).toBeLessThan(html.indexOf('#8 Change 8'));
  expect(html).toContain('Draft');
  expect(html).not.toContain('Change 3');
  expect(html).toContain('Whole review queue');
  expect(render({ pulls: [pull(1)] })).not.toContain('Whole review queue');
});

it('has no pull request part in a project without a review queue', () => {
  expect(render({ configured: false })).not.toContain('Pull requests');
});

it('tells visitors that a PR waits for its reviews, though they are not sent the queue', () => {
  const lane = { channel: 'cli', configured: true, minimum: 1, maximum: 2, taper: 2, used: 1, dry: 0, pending: 0 };
  const unused = { ...lane, channel: 'hosted', configured: false };
  const merge = (used: number, configured = true) => {
    const lanes = [{ ...lane, used, configured }, unused];
    const pulls = [pull(1, { merge_status: { state: 'ready', reason: 'github_clean' } })];
    const html = render({ pulls, lanes, visitor: { changes: true, jobs: true, reviews: true } });
    return />(Merge: [^<]+)</u.exec(html)?.[1];
  };
  expect(merge(1)).toBe('Merge: After reviews');
  expect(merge(2)).toBe('Merge: Ready');
  // A PR without review rounds has nothing to wait for.
  expect(merge(0, false)).toBe('Merge: Ready');
});
