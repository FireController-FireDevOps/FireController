import { describe, expect, it, vi } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter, Route, Routes } from 'react-router';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import {
  ReviewPullView,
  ReviewQueueView,
  autoMergeSummary,
  reviewQueueQuery,
  reviewSnapshotKey,
} from './review-workspace';
import { WorkspaceContext, type Session } from './workspace';
import type { ReviewAutoMerge, ReviewPull, ReviewQueue } from './types';

vi.mock('./review-routed-findings', () => ({
  ReviewRoutedFindings: ({ number }: { number?: number }) => <p>Routed findings for {number ?? 'queue'}</p>,
}));
vi.mock('./review-obligations', () => ({
  ReviewObligations: ({ number }: { number: number }) => <p>Obligations for {number}</p>,
}));

function queueMarkup(configured = true, history = false) {
  const key = ['queue-technical'],
    api = { reviewQueue: vi.fn(), reviewRuns: vi.fn(), nextReviews: vi.fn() };
  const session = {
    api,
    controller: new AbortController(),
    project: { id: 'project', repository: 'example/project' },
  } as unknown as Session;
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const queue: ReviewQueue = {
    items: [],
    configured,
    has_more: false,
    project_id: 'project',
    snapshot_id: 'snapshot<literal>',
    revision: 7,
    source: 'retained <source>',
    observed_at: '2026-10-21T10:00:00Z',
    recorded_at: '2026-10-21T11:00:00Z',
  };
  client.setQueryData(reviewQueueQuery(session, key, history ? 'merged' : 'recent').queryKey, queue);
  try {
    const html = renderToStaticMarkup(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <WorkspaceContext.Provider value={{ session, key, home: '/projects/project', fail: () => {} }}>
            <ReviewQueueView history={history} />
          </WorkspaceContext.Provider>
        </QueryClientProvider>
      </MemoryRouter>,
    );
    expect(api.reviewQueue).not.toHaveBeenCalled();
    expect(api.reviewRuns).not.toHaveBeenCalled();
    expect(api.nextReviews).not.toHaveBeenCalled();
    return html;
  } finally {
    client.clear();
  }
}

describe('queue-only technical details control', () => {
  it.each([false, true])(
    'keeps diagnostics in a closed heading control rather than a body row (history=%s)',
    (history) => {
      const html = queueMarkup(true, history);
      const control = html.indexOf('<details class="review-technical-details"'),
        body = html.indexOf('panel review-page-body');
      expect(control).toBeGreaterThan(0);
      expect(control).toBeLessThan(body);
      expect(html).toContain(
        '<summary aria-label="Technical details" title="Technical details"><svg aria-hidden="true"',
      );
      expect(html).not.toContain('ⓘ');
      expect(html).not.toContain('review-technical-details" open');
      expect(html).not.toContain('review-freshness');
      expect(html).toContain('Snapshot origin timestamp');
      expect(html).toContain('individual PR facts can have different ages.');
      expect(html).toContain('Saved locally');
      expect(html).toContain('2026-10-21T10:00:00Z');
      expect(html).toContain('2026-10-21T11:00:00Z');
      expect(html).toContain('snapshot&lt;literal&gt;');
      expect(html).toContain('retained &lt;source&gt;');
      expect(html).toContain('revision 7');
      expect(html.slice(body)).not.toContain('Snapshot origin timestamp');
      expect(html.slice(body)).not.toContain('Saved locally');
      expect(html).toContain(history ? 'Back to review queue ↗' : 'Queue history ↗');
    },
  );
  it('does not fabricate diagnostics when there is no configured queue', () => {
    const html = queueMarkup(false);
    expect(html).not.toContain('review-technical-details');
    expect(html).toContain('No review queue yet');
  });
});

function pullMarkup(path: string, loaded = false, auto_merge?: ReviewAutoMerge) {
  const key = ['pull-panels'];
  const session = {
    api: { reviewPull: vi.fn(), nextReviews: vi.fn() },
    controller: new AbortController(),
    project: { id: 'project', repository: 'example/project' },
  } as unknown as Session;
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  if (loaded)
    client.setQueryData<ReviewPull>(reviewSnapshotKey(key, 'old', 'pull', 7), {
      snapshot_id: 'old',
      project_id: 'project',
      revision: 1,
      source: 'github',
      observed_at: '2026-10-21T10:00:00Z',
      recorded_at: '2026-10-21T11:00:00Z',
      pull: {
        number: 7,
        title: 'Change 7',
        state: 'open',
        head_sha: 'a'.repeat(40),
        base_ref: 'main',
        base_sha: 'b'.repeat(40),
        ci_state: 'success',
        mergeability: 'mergeable',
        ...(auto_merge && { merge_status: { state: 'ready' as const, reason: 'github_clean', auto_merge } }),
        complete: true,
        run_count: 0,
        run_counts: { hosted: 0, cli: 0, subagent: 0, manual: 0 },
        attempt_count: 0,
        recent_runs: [],
        latest_attempts: [],
      },
    });
  try {
    return renderToStaticMarkup(
      <MemoryRouter initialEntries={[path]}>
        <QueryClientProvider client={client}>
          <WorkspaceContext.Provider value={{ session, key, home: '/projects/project', fail: () => {} }}>
            <Routes>
              <Route path="/reviews/pulls/:number" element={<ReviewPullView />} />
            </Routes>
          </WorkspaceContext.Provider>
        </QueryClientProvider>
      </MemoryRouter>,
    );
  } finally {
    client.clear();
  }
}

describe('review workspace actionable panels', () => {
  it('keeps queue panels available before a review queue is configured, not in history', () => {
    const active = queueMarkup(false);
    expect(active).toContain('No review queue yet');
    expect(active).toContain('Routed findings for queue');
    const history = queueMarkup(true, true);
    expect(history).not.toContain('Routed findings for queue');
  });

  it('shows live panels for current PRs without an optional PR detail response', () => {
    const html = pullMarkup('/reviews/pulls/7');
    expect(html).toContain('Routed findings for 7');
    expect(html).toContain('Obligations for 7');
  });

  it('keeps auto-merge details when GitHub omits the actor', () => {
    const request = { method: 'squash' as const, enabled_by: '' };
    expect(autoMergeSummary(request)).toBe('Auto-Merge on: squash');
    const html = pullMarkup('/reviews/pulls/7?snapshot=old', true, request);
    expect(html).toContain('<dt>Auto-Merge</dt><dd>Squash</dd>');
    expect(html).not.toContain('enabled by');
    const timed = { ...request, enabled_at: '2026-12-11T08:00:00Z' };
    const now = Date.parse('2026-12-11T08:45:00Z');
    expect(autoMergeSummary(timed, now)).toBe('Auto-Merge on: squash, enabled 45m ago');
    expect(autoMergeSummary({ ...timed, enabled_by: 'fixture' }, now)).toBe(
      'Auto-Merge on: squash, enabled by fixture 45m ago',
    );
  });

  it('places both snapshot links above a single PR card without a queue group or scheduling column', () => {
    const html = pullMarkup('/reviews/pulls/7?snapshot=old', true);
    const [links, body] = html.split('</nav>');
    expect(links).toContain('href="/projects/project/reviews#review-queue-head"');
    expect(links).toContain('See current finding follow-through');
    expect(body).toContain('PR #7 overview');
    expect(body).toContain('Scheduling for PR #7');
    expect(body).not.toContain('review-queue-group');
    expect(body).not.toContain('review-queue-schedule');
    expect(body).not.toContain('Review queue ↗');
  });

  it.each(['?snapshot=old', '?snapshot=', '?snapshot=old&snapshot=new'])(
    'keeps explicitly snapshot-bound routes separate from current findings (%s)',
    (search) => {
      const html = pullMarkup(`/reviews/pulls/7${search}`);
      expect(html).toContain('href="/projects/project/reviews/pulls/7"');
      expect(html).toContain('See current finding follow-through');
      expect(html).not.toContain('Routed findings for 7');
      expect(html).not.toContain('Obligations for 7');
    },
  );

  it.each(['0', '01', '1e3', '9007199254740993', '7%0A'])('rejects invalid PR identifiers (%s)', (number) => {
    const html = pullMarkup(`/reviews/pulls/${number}`);
    expect(html).toContain('Invalid pull request number.');
    expect(html).not.toContain('Routed findings for');
    expect(html).not.toContain('Obligations for');
  });
});
