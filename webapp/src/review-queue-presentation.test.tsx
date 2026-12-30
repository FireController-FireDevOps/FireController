import { describe, expect, it, vi } from 'vitest';
import { renderToStaticMarkup } from './detail-markup.test-support';
import { renderToStaticMarkup as rawMarkup } from 'react-dom/server';
import { MemoryRouter } from 'react-router';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { WorkspaceContext, type Session } from './workspace';
import { PresentationContext } from './presentation-context';
import {
  ReviewFindingView,
  ReviewPullFacts,
  ReviewQueueRow,
  ReviewQueueView,
  ReviewRunsView,
  formatQueueDistance,
  groupReviewQueue,
  laneLabelText,
  missingPullFacts,
  notScheduledReason,
  reviewCIDisplay,
  reviewCITone,
  reviewQueueDistances,
  stackBreaks,
  reviewQueueHashTarget,
  reviewQueueQuery,
} from './review-workspace';
import type { VisitorParts } from './visitor-api';
import * as reloadWindow from './reload-window';
import { healthQueryKey } from './health-banner';
import type { NextReviews } from './next-reviews';
import type { ReviewProgressItem } from './review-progress';
import { reviewProgressQuery } from './review-progress-view';
import type {
  Presentation,
  ReviewAttemptSummary,
  ReviewFinding,
  ReviewPullSummary,
  ReviewQueue,
  ReviewRunSummary,
} from './types';

const key = ['fc', 'connection', 'instance', 'project', 'actor'];
const pull = (number: number, state: ReviewPullSummary['state'] = 'open'): ReviewPullSummary => ({
  number,
  title: `Change ${number}`,
  state,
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
});
function markup(
  node: React.ReactNode,
  queue?: ReviewQueue,
  presentation?: Presentation,
  options: {
    history?: boolean;
    nextReviews?: NextReviews;
    progress?: ReviewProgressItem[];
    health?: unknown;
    visitor?: VisitorParts;
  } = {},
) {
  const api = { reviewQueue: vi.fn(), reviewRuns: vi.fn() };
  const session = {
    api,
    controller: new AbortController(),
    project: { id: 'project_1', repository: 'example/project' },
    visitor: options.visitor,
  } as unknown as Session;
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  if (options.health) client.setQueryData([...healthQueryKey(session), 'banner'], options.health);
  if (queue) client.setQueryData(reviewQueueQuery(session, key, options.history ? 'merged' : 'recent').queryKey, queue);
  if (options.nextReviews) client.setQueryData([...key, 'reviews', 'current', 'next'], options.nextReviews);
  // Live rows wait for round progress; by default every row has loaded progress with no lane controls.
  if (queue)
    client.setQueryData(reviewProgressQuery(session, key, queue.items).queryKey, {
      items: options.progress ?? queue.items.map((item) => ({ pull_number: item.number, channels: [] })),
    });
  try {
    const html = renderToStaticMarkup(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <PresentationContext.Provider value={presentation}>
            <WorkspaceContext.Provider value={{ session, key, home: '/projects/project', fail: () => {} }}>
              {node}
            </WorkspaceContext.Provider>
          </PresentationContext.Provider>
        </QueryClientProvider>
      </MemoryRouter>,
    );
    expect(api.reviewQueue).not.toHaveBeenCalled();
    expect(api.reviewRuns).not.toHaveBeenCalled();
    return html;
  } finally {
    client.clear();
  }
}
const queue = (items: ReviewPullSummary[]): ReviewQueue => ({
  items,
  has_more: false,
  configured: true,
  project_id: 'project',
  snapshot_id: 'snapshot',
  revision: 1,
  source: 'stored',
  observed_at: '2026-10-19T00:00:00Z',
  recorded_at: '2026-10-19T00:00:00Z',
});
const nextReviews = (): NextReviews => ({
  project_id: 'project',
  configured: true,
  repository_id: 1,
  configuration_revision: 1,
  policy_revision: 1,
  snapshot_id: 'snapshot',
  queue: [1, 2, 3],
  channels: [
    {
      channel: 'hosted',
      state: 'ready',
      pull_number: 2,
      head_sha: pull(2).head_sha,
      base_sha: pull(2).base_sha,
      base_ref: 'main',
      queued_priority: { pull_number: 2, head_sha: pull(2).head_sha, base_sha: pull(2).base_sha, base_ref: 'main' },
    },
  ],
});
const stackedReviews = (): NextReviews => {
  const value = nextReviews();
  value.queue = [2, 3];
  value.channels = (['hosted', 'cli'] as const).map((channel) => ({
    channel,
    state: 'ready' as const,
    pull_number: 2,
    head_sha: pull(2).head_sha,
    base_sha: pull(2).base_sha,
    base_ref: 'main',
    queued_priority: { pull_number: 2, head_sha: pull(2).head_sha, base_sha: pull(2).base_sha, base_ref: 'main' },
  }));
  return value;
};

it('guards a cold queue continuation only when its window could not be retained', () => {
  const window = vi.spyOn(reloadWindow, 'useReloadWindow');
  const setWindow = vi.fn();
  const initial = { trail: [''], index: 0, snapshot: 'current' };
  const continued = { trail: ['', 'cursor-two'], index: 1, snapshot: 'snapshot-two' };
  const marker = 'data-browser-window-unsafe="true"';
  try {
    window.mockReturnValue([initial, setWindow, false]);
    expect(markup(<ReviewQueueView history />)).not.toContain(marker);

    window.mockReturnValue([continued, setWindow, false]);
    const pending = markup(<ReviewQueueView history />);
    expect(pending).toContain('data-reading-ready="false"');
    expect(pending).toContain(marker);
    expect(pending).not.toContain('Previous queue history');

    window.mockReturnValue([continued, setWindow, true]);
    expect(markup(<ReviewQueueView history />)).not.toContain(marker);
  } finally {
    window.mockRestore();
  }
});

describe('truthful stored review presentation', () => {
  it('shows visitors the queue in the signed-in order, with the same places', () => {
    const merged = (number: number, at: string) => ({ ...pull(number, 'merged'), merged_at: at });
    const stored = {
      ...queue([
        merged(9, '2026-10-18T09:00:00Z'),
        merged(8, '2026-10-18T08:00:00Z'),
        { ...pull(7, 'closed'), closed_at: '2026-10-18T07:00:00Z' },
        pull(3),
        pull(1),
        pull(2),
      ]),
      head_position: 4,
    };
    stored.items = stored.items.map((item, index) => ({ ...item, queue_position: index + 1 }));
    const visitor = { slug: 'lantern', reviews: true } as VisitorParts;
    const cards = (html: string) =>
      [...html.matchAll(/id="review-pr-(\d+)"[\s\S]*?(?=id="review-pr-|$)/gu)].map(([card, number]) => [
        number,
        /[+−-]\d+(?=<)/u.exec(card)?.[0],
      ]);
    const signedIn = cards(markup(<ReviewQueueView />, stored));
    expect(signedIn.map(([number]) => number)).toEqual(['7', '8', '9', '3', '1', '2']);
    expect(signedIn.every(([, place]) => place)).toBe(true);
    expect(cards(markup(<ReviewQueueView />, stored, undefined, { visitor }))).toEqual(signedIn);
  });
  it('shows actual branch targets for stack heads and preserves explicit parent PR links', () => {
    for (const branch of ['develop', 'main', 'release/next']) {
      const html = markup(<ReviewPullFacts pull={{ ...pull(2), base_ref: branch }} />);
      expect(html).toContain(`Based on ${branch}`);
      expect(html).toContain(`href="https://github.com/example/project/tree/${encodeURIComponent(branch)}"`);
    }
    const stacked = markup(
      <ReviewPullFacts pull={{ ...pull(2), base_ref: 'feature/parent', parent_pull_number: 1 }} />,
    );
    expect(stacked).toContain('Based on PR #1');
    expect(stacked).toMatch(/href="[^"]*\/reviews\/pulls\/1"[^>]*>Based on PR #1<\/a>/u);
    expect(stacked).not.toContain('github.com');
    expect(stacked).not.toContain('Based on feature/parent');
    const unknownBase = markup(<ReviewPullFacts pull={{ ...pull(2), base_ref: '' }} />);
    expect(unknownBase).toContain('Base unknown');
    expect(unknownBase).not.toContain('github.com/example/project/tree/');
  });

  it('finds open PRs that are not based on the PR just before them in their own stack', () => {
    const on = (number: number, parent?: number, state: 'open' | 'merged' = 'open') => ({
      ...pull(number, state),
      ...(parent ? { parent_pull_number: parent } : {}),
    });
    const breaks = (...items: ReturnType<typeof on>[]) => [...stackBreaks(items)];
    expect(breaks(on(226), on(228, 226), on(229, 228), on(230, 229), on(45, 230))).toEqual([]);
    expect(breaks(on(226), on(228, 226), on(229, 228), on(230, 229), on(45, 226))).toEqual([[45, 230]]);
    // Separate stacks and PRs based on a branch, even in between, are fine.
    expect(breaks(on(1), on(2, 1), on(10), on(3), on(4, 3), on(5, 2))).toEqual([]);
    // Merged PRs are not part of the open stack, and a parent on another page is not judged.
    expect(breaks(on(1, undefined, 'merged'), on(2), on(3, 2))).toEqual([]);
    expect(breaks(on(5, 4), on(6, 5))).toEqual([]);
    // The base sits below the PR that needs it.
    expect(breaks(on(3, 2), on(2))).toEqual([[3, undefined]]);
    // A cycle in the stored bases still ends, with neither PR lined up.
    expect(breaks(on(1, 2), on(2, 1))).toEqual([
      [1, undefined],
      [2, undefined],
    ]);
  });

  it('never counts PRs into a long-lived branch as a stack on that branch’s own PR', () => {
    const on = (number: number, parent?: number, longLived?: true) => ({
      ...pull(number),
      ...(parent ? { parent_pull_number: parent } : {}),
      ...(longLived ? { long_lived_base: longLived } : {}),
    });
    // #45 merges develop into main; the others are separate PRs into develop.
    expect([...stackBreaks([on(45), on(233, 45, true), on(232, 45, true), on(231, 45, true)])]).toEqual([]);
    // A real stack that starts from one of them is still judged.
    expect([...stackBreaks([on(45), on(232, 45, true), on(300, 232), on(231, 45, true), on(301, 232)])]).toEqual([
      [301, 300],
    ]);
  });

  it('turns only the base text red when the stack breaks, and says why on hover', () => {
    const value = { ...pull(45), parent_pull_number: 226, diff: { files: 1, additions: 2, deletions: 3 } };
    const html = markup(<ReviewPullFacts pull={value} stackBreak={{ before: 230 }} />);
    expect(html).toMatch(/<a class="review-base-target review-base-broken"[^>]*>Based on PR #226<\/a>/);
    expect(html).toContain('title="The PR before this one in the stack is #230. Based on PR #226');
    expect(markup(<ReviewPullFacts pull={value} />)).not.toContain('review-base-broken');
  });

  it('keeps the base inside the always-visible size pill before counts, including history and missing size', () => {
    for (const state of ['open', 'merged', 'closed'] as const) {
      const html = markup(
        <ReviewPullFacts
          pull={{ ...pull(2, state), parent_pull_number: 1, diff: { files: 12, additions: 34, deletions: 5 } }}
        />,
      );
      expect(html).toMatch(
        /class="badge review-fact-pill review-diff"[^>]*><a class="review-base-target"[^>]*>Based on PR #1<\/a> · 12 files/,
      );
      expect(html.match(/>Based on/g)).toHaveLength(1);
      expect(html).toContain('+34');
    }
    const unknownSize = markup(<ReviewPullFacts pull={pull(2)} />);
    expect(unknownSize).toMatch(
      /class="badge review-fact-pill review-diff"[^>]*><a class="review-base-target"[^>]*>Based on main<\/a><\/span>/,
    );
    expect(unknownSize).not.toContain('0 files');
  });

  it('shows newest merged card immediately above the review head, leaving history order unchanged', () => {
    const items = [
      { ...pull(88, 'merged'), merged_at: '2026-11-14T05:36:48Z' },
      { ...pull(77, 'merged'), merged_at: '2026-11-13T05:00:00Z' },
      { ...pull(89, 'merged'), merged_at: '2026-11-12T05:00:00Z' },
      pull(78),
    ];
    const html = markup(<ReviewQueueView />, queue(items));
    for (const number of [89, 77, 88, 78]) expect(html).toContain(`>#${number} Change ${number}</a>`);
    expect(html.indexOf('Change 89')).toBeLessThan(html.indexOf('Change 77'));
    expect(html.indexOf('Change 77')).toBeLessThan(html.indexOf('Change 88'));
    expect(html.indexOf('Change 88')).toBeLessThan(html.indexOf('Change 78'));
    const history = markup(<ReviewQueueView history />, queue(items), undefined, { history: true });
    for (const number of [88, 77, 89]) expect(history).toContain(`>#${number} Change ${number}</a>`);
    expect(history.indexOf('Change 88')).toBeLessThan(history.indexOf('Change 77'));
  });

  it('keeps chronological merged rails increasing toward the head with stored positions', () => {
    const items = [
      { ...pull(88, 'merged'), queue_position: 1, merged_at: '2026-11-14T05:36:48Z' },
      { ...pull(77, 'merged'), queue_position: 2, merged_at: '2026-11-13T05:00:00Z' },
      { ...pull(89, 'merged'), queue_position: 3, merged_at: '2026-11-12T05:00:00Z' },
      { ...pull(78), queue_position: 4 },
    ];
    const html = markup(<ReviewQueueView />, { ...queue(items), head_position: 4 });
    const rows = html
      .split('class="review-queue-position"')
      .slice(1)
      .map((row) => row.match(/aria-label="([^"]+)"/u)?.[1]);
    expect(rows).toEqual([
      'Queue distance −03',
      'Queue distance −02',
      'Queue distance −01',
      'Queue distance +01: first open PR',
    ]);
    for (const number of [89, 88]) expect(html).toContain(`>#${number} Change ${number}</a>`);
    expect(html.indexOf('Change 89')).toBeLessThan(html.indexOf('Change 88'));
  });

  it('uses the standard channel badge for process attention with a tap detail', () => {
    const attempt = {
      channel: 'cli',
      state: 'failed',
      reason: 'allowance_exhausted',
      finished_at: '2026-10-22T00:00:20Z',
    } as ReviewAttemptSummary;
    const html = markup(
      <ReviewRunsView
        number={2}
        snapshot="snapshot"
        head={pull(2).head_sha}
        attempts={[attempt]}
        expected={0}
        channelTotals={pull(2).run_counts}
      />,
    );
    expect(html).toContain('class="badge review-channel-position review-attempt-state review-attempt-history');
    // Hover, focus and tap all open the same detail.
    expect(html).toMatch(/role="tooltip"[^>]*><span>Included CLI quota was exhausted/u);
    expect(html).toContain('tabindex="0"');
    expect(html).not.toMatch(/<details|<summary|<button/u);
  });

  it('shows current recovery instead of a failed PR verdict while retaining six completed rounds', () => {
    const attempt = {
      channel: 'cli',
      head_sha: 'b'.repeat(40),
      state: 'failed',
      reason: 'admission_changed',
      finished_at: '2026-10-22T00:00:20Z',
      started_at: '2026-10-22T00:00:00Z',
      source_attempt_id: 'stopped',
    } as ReviewAttemptSummary;
    const row = {
      ...pull(2),
      run_count: 6,
      run_counts: { ...pull(2).run_counts, cli: 6 },
      attempt_count: 7,
      latest_attempts: [attempt],
    };
    const rounds: ReviewProgressItem = {
      pull_number: 2,
      channels: [
        {
          channel: 'cli',
          configured: true,
          revision: 1,
          epoch: 1,
          closed: false,
          minimum: 0,
          maximum: 7,
          taper: 2,
          used: 6,
          dry: 0,
          tapered: false,
          pending: 0,
          pending_execution: 0,
          pending_adjudication: 0,
        },
      ],
    };
    const heldRow = (
      <ReviewQueueRow pull={row} snapshot="snapshot" progress={{ pull_number: 2, channels: [], unreadable: true }} />
    );
    const unreadable = markup(heldRow);
    expect(unreadable).toContain('A saved review of this PR can’t be read, so its reviews are on hold.');
    expect(unreadable).not.toContain('Health');
    expect(unreadable.match(/>On hold</g)).toHaveLength(2);
    const issue = { id: 'health_issue_1', state: 'open', subject: 'review_record_unreadable/project_1/2' };
    const linked = (visible: boolean, subject = issue.subject) =>
      markup(heldRow, undefined, undefined, { health: { visible, issues: [{ ...issue, subject }] } });
    expect(linked(true)).toContain('href="/projects/project/health/health_issue_1"');
    expect(linked(false)).not.toContain('Health');
    expect(linked(true, 'review_record_unreadable/project_1/22')).not.toContain('Health');
    const stopped = markup(<ReviewQueueRow pull={row} snapshot="snapshot" progress={rounds} />);
    expect(stopped).not.toContain('A saved review of this PR');
    // The lane shows its current state; the stale stop moves into the detail.
    expect(stopped).toContain('>1 more review</span>');
    expect(stopped).not.toContain('>Last stop ·');
    expect(stopped).toContain('Last stop: Admission changed. Review eligibility changed before start.');
    expect(stopped).toContain('failed (admission_changed)');
    expect(stopped).not.toContain('>Failed</span>');
    expect(stopped).toContain('6 runs');
    const retry = markup(
      <ReviewQueueRow
        pull={row}
        snapshot="snapshot"
        progress={{ ...rounds, channels: [{ ...rounds.channels[0], pending: 1, pending_execution: 1 }] }}
      />,
    );
    expect(retry).toContain('>Queued</span>');
    expect(retry).not.toContain('>Check attempt</span>');
    expect(retry).toContain('6 runs');
    const historical = markup(
      <ReviewQueueRow pull={{ ...row, state: 'merged' }} snapshot="snapshot" progress={rounds} />,
    );
    expect(historical).toContain('>Past attempt</span>');
    expect(historical).not.toContain('>Check attempt</span>');
    expect(historical).not.toContain('>Queued</span>');
    const held = markup(
      <ReviewQueueRow
        pull={{ ...row, latest_attempts: [{ ...attempt, state: 'held', reason: 'predecessor_unfinished' }] }}
        snapshot="snapshot"
        progress={rounds}
      />,
    );
    expect(held).toContain('Last stop: Dependency hold.');
    expect(held).toContain('Last stop: Dependency hold. Waiting for earlier PR work.');
    expect(held).toContain('No retry is confirmed');
    expect(held).not.toContain('>Failed</span>');
  });

  it('shows unresolved incoming routes only on their open receiving queue row', () => {
    const rounds: ReviewProgressItem = {
      pull_number: 2,
      channels: [
        {
          channel: 'hosted',
          configured: true,
          revision: 1,
          epoch: 1,
          closed: false,
          minimum: 0,
          maximum: 1,
          taper: 2,
          used: 1,
          dry: 0,
          tapered: false,
          pending: 0,
        },
        {
          channel: 'cli',
          configured: true,
          revision: 1,
          epoch: 1,
          closed: false,
          minimum: 0,
          maximum: 1,
          taper: 2,
          used: 1,
          dry: 0,
          tapered: false,
          pending: 0,
        },
      ],
    };
    const html = (count?: number, number = 2, state: 'open' | 'merged' = 'open') =>
      markup(
        <ReviewQueueRow
          pull={pull(number, state)}
          snapshot="snapshot"
          progress={{ ...rounds, incoming_routes_pending: count }}
        />,
      );
    expect(html(1)).toContain('>1 incoming routed finding</a>');
    expect(html(2)).toContain('>2 incoming routed findings</a>');
    expect(html(2)).toMatch(/Closed manually|Rounds used up|Clean streak met/u);
    for (const out of [html(0), html(), html(2, 3), html(2, 2, 'merged')])
      expect(out).not.toContain('incoming routed finding');
  });

  it('promotes returned reviews that need decisions without losing scheduler holds', () => {
    const v = nextReviews();
    v.channels = [{ ...v.channels[0], state: 'held', reason: 'review_fixes_pending' }];
    const row = pull(2);
    const fixedStage = markup(<ReviewQueueRow pull={row} snapshot="snapshot" nextReviews={v} />);
    expect(fixedStage).not.toContain('>Fixes pending</span>');
    expect(fixedStage).not.toContain('>Routed findings</span>');
    expect(fixedStage).not.toContain('>Review active</span>');
    const progress: ReviewProgressItem = {
      pull_number: 2,
      channels: [
        {
          channel: 'hosted',
          configured: true,
          revision: 1,
          epoch: 1,
          closed: false,
          minimum: 0,
          maximum: 5,
          taper: 2,
          used: 1,
          dry: 0,
          tapered: false,
          pending: 1,
          pending_execution: 0,
          pending_adjudication: 1,
        },
      ],
    };
    const adjudicating = markup(<ReviewQueueRow pull={row} snapshot="snapshot" nextReviews={v} progress={progress} />);
    expect(adjudicating).not.toContain('>Needs adjudication</span>');
    expect(adjudicating).toContain('1 review to adjudicate');
    expect(adjudicating).not.toContain('>Fixes pending</span>');
    const unclassified = markup(
      <ReviewQueueRow
        pull={row}
        snapshot="snapshot"
        nextReviews={{ ...v, channels: [{ ...v.channels[0], reason: 'review_evidence_pending' }] }}
      />,
    );
    expect(unclassified).toContain('>Routed findings</span>');
    expect(unclassified).not.toContain('>Fixes pending</span>');
  });

  it('links incoming findings separately from one row-level queue position', () => {
    const v = nextReviews();
    v.channels = [
      { ...v.channels[0], state: 'held', reason: 'review_evidence_pending' },
      { ...v.channels[0], channel: 'cli', state: 'held', reason: 'review_evidence_pending' },
    ];
    const progress: ReviewProgressItem = {
      pull_number: 3,
      incoming_routes_pending: 1,
      channels: ['hosted', 'cli'].map((channel) => ({
        channel: channel as 'hosted' | 'cli',
        configured: true,
        revision: 1,
        epoch: 1,
        closed: false,
        minimum: 0,
        maximum: 5,
        taper: 2,
        used: 1,
        dry: 0,
        tapered: false,
        pending: 1,
        pending_execution: 0,
        pending_adjudication: 1,
      })),
    };
    const html = markup(<ReviewQueueRow pull={pull(3)} snapshot="snapshot" nextReviews={v} progress={progress} />);
    expect(html).not.toContain('>Findings pending</span>');
    expect(html).toContain('>1 incoming routed finding</a>');
    expect(html).toContain('1 review to adjudicate');
    expect(html).not.toContain('>Needs adjudication</span>');
    expect(html).not.toContain('>Queued</span>');
    expect(html).not.toContain('class="badge review-position-');
    const [hosted, cli] = progress.channels;
    const requested = markup(
      <ReviewQueueRow
        pull={pull(3)}
        snapshot="snapshot"
        nextReviews={v}
        progress={{
          ...progress,
          channels: [{ ...hosted, pending_execution: 1, pending_adjudication: 0 }, cli],
        }}
      />,
    );
    expect(requested.match(/>Queued<\/span>/gu)).toHaveLength(1);
    expect(requested).toContain('aria-label="hosted current review state"');
    // #2 is held, so this PR is not waiting on it: the CLI lane shows its own
    // results awaiting adjudication, not "Waiting #2".
    expect(requested).not.toContain('Waiting for #2 Hosted');
    expect(requested).toContain('1 review to adjudicate');
    for (const incoming of [0, undefined]) {
      expect(
        markup(
          <ReviewQueueRow
            pull={pull(3)}
            snapshot="snapshot"
            nextReviews={v}
            progress={{ ...progress, incoming_routes_pending: incoming }}
          />,
        ),
      ).not.toContain('class="badge review-position-');
    }
  });

  it('shows no current badge or explanation for an intentionally cancelled preflight wait', () => {
    const attempt: ReviewAttemptSummary = {
      source_attempt_id: `review_attempt_${'a'.repeat(32)}`,
      channel: 'hosted',
      head_sha: 'c'.repeat(40),
      state: 'held',
      reason: 'hosted_allowance_cooldown',
      started_at: '2026-11-01T00:00:00Z',
      finished_at: '2026-11-01T00:00:20Z',
      duration_seconds: 20,
      source_run_id: '',
      trigger_id: '',
      provider_review_id: '',
    };
    const row = { ...pull(2), attempt_count: 1, latest_attempts: [attempt] };
    const progress: ReviewProgressItem = {
      pull_number: 2,
      channels: [
        {
          channel: 'hosted',
          configured: true,
          revision: 1,
          epoch: 1,
          closed: false,
          minimum: 2,
          maximum: 8,
          taper: 2,
          used: 0,
          dry: 0,
          tapered: false,
          pending: 0,
          pending_execution: 0,
          pending_adjudication: 0,
          cancelled_wait: {
            baseline_attempt_id: attempt.source_attempt_id,
            head_sha: attempt.head_sha,
            cancelled_at: '2026-11-01T00:01:00Z',
          },
        },
      ],
    };
    const html = markup(<ReviewQueueRow pull={row} snapshot="snapshot" progress={progress} />);
    expect(html).not.toContain('>Request cancelled</span>');
    expect(html).not.toContain('review-attempt-history');
    expect(html).not.toContain('review-attempt-explanation');
    expect(html).not.toContain('held (hosted_allowance_cooldown)');
    expect(html).not.toContain('>Check attempt</span>');
    expect(html).not.toContain('>Review active</span>');
    expect(html).not.toContain('>Queued</span>');
    const historical = markup(
      <ReviewQueueRow pull={{ ...row, state: 'merged' }} snapshot="snapshot" progress={progress} />,
    );
    expect(historical).toContain('>Past attempt</span>');
    expect(historical).toContain('held (hosted_allowance_cooldown)');
    const unrelated = markup(
      <ReviewQueueRow
        pull={{ ...row, latest_attempts: [{ ...attempt, source_attempt_id: `review_attempt_${'b'.repeat(32)}` }] }}
        snapshot="snapshot"
        progress={progress}
      />,
    );
    expect(unrelated).toContain('Last stop: Hosted allowance cooldown.');
    expect(unrelated).not.toContain('>Request cancelled</span>');
  });

  it('keeps Hosted priority visible alongside a waiting operation and unknown source', () => {
    const v = nextReviews();
    v.channels = [
      {
        channel: 'hosted',
        state: 'unknown',
        reason: 'source_budget_exhausted',
        queued_priority: { pull_number: 2, head_sha: pull(2).head_sha, base_sha: pull(2).base_sha, base_ref: 'main' },
      },
    ];
    const progress: ReviewProgressItem = {
      pull_number: 2,
      channels: [
        {
          channel: 'hosted',
          configured: true,
          revision: 1,
          epoch: 1,
          closed: false,
          minimum: 0,
          maximum: 5,
          taper: 2,
          used: 0,
          dry: 0,
          tapered: false,
          pending: 1,
          pending_execution: 1,
          pending_adjudication: 0,
          wait: {
            baseline_attempt_id: `review_attempt_${'a'.repeat(32)}`,
            retry_not_before: '2026-10-30T12:30:00Z',
            paused: false,
          },
        },
      ],
    };
    const html = markup(<ReviewQueueView />, queue([pull(1, 'merged'), pull(2), pull(3)]), undefined, {
      nextReviews: v,
      progress: [progress],
    });
    expect(html).not.toContain('review priority');
    expect(html).toContain(' · Rate limit · retry due · Clean streak');
    expect(html).not.toContain('>Up next</span>');
  });

  it('starts a queue row with a blank while its rounds load, and says so when they do not', () => {
    const row = (failed: boolean) =>
      markup(
        <ReviewQueueRow
          pull={pull(3)}
          snapshot="snapshot"
          order={{ index: 0 }}
          awaitProgress
          progressFailed={failed}
        />,
      );
    expect(row(false)).toContain('review-pull-facts"><span class="badge review-position-empty" aria-hidden="true">');
    expect(row(true)).toMatch(
      /review-pull-facts"><span class="badge review-position-unknown"[^>]*>Review status unknown</u,
    );
  });
  it('starts every open row with the same status when channel priorities differ', () => {
    const v = nextReviews();
    v.channels = [2, 3].map((number, index) => ({
      channel: index === 0 ? 'hosted' : 'cli',
      state: 'unknown',
      reason: 'source_budget_exhausted',
      queued_priority: {
        pull_number: number,
        head_sha: pull(number).head_sha,
        base_sha: pull(number).base_sha,
        base_ref: 'main',
      },
    }));
    const html = markup(<ReviewQueueView />, queue([pull(1, 'merged'), pull(2), pull(3)]), undefined, {
      nextReviews: v,
    });
    for (const number of [2, 3]) {
      const row = html.match(new RegExp(`<li id="review-pr-${number}"[\\s\\S]*?<\\/li>`, 'u'))![0];
      expect(row).toMatch(/review-pull-facts"><span class="badge review-position-queued"[^>]*>Review queue<\/span>/u);
      expect(row).not.toContain('review-status-');
      expect(row).toContain('>Checking PR</span>');
      expect(row).not.toMatch(/Hosted review priority|CLI review priority|>Queue priority</u);
    }
    expect(html).not.toContain('>Up next</span>');
  });
  it('shows Draft instead of a review status', () => {
    const html = markup(
      <ReviewPullFacts
        pull={{ ...pull(2), is_draft: true }}
        status={{ kind: 'closed', text: 'Review closed', description: 'No further rounds' }}
      />,
    );
    expect(html).toContain('Draft');
    expect(html).not.toContain('>Review closed<');
  });

  it('distinguishes no required CI from an unknown observation without claiming workflow success', () => {
    const html = markup(<ReviewPullFacts pull={{ ...pull(2), ci_state: 'not_required' }} />);
    expect(html).toContain('Required CI: None');
    expect(html).toContain('Optional checks are separate.');
    expect(html).not.toContain('Required CI: Success');
    expect(html).not.toContain('CI status is unknown.');
    expect(markup(<ReviewPullFacts pull={{ ...pull(2), ci_state: 'unknown' }} />)).toContain('>Checking CI</span>');
  });
  it('hides incomplete Hosted history without calling healthy PR checks a GitHub retry', () => {
    const observation = {
      state: 'retrying' as const,
      checked_at: '2026-10-23T13:24:02Z',
      last_success_at: '2026-10-23T13:24:02Z',
      error: 'external_hosted_identity_unproven',
      hosted_error: 'external_hosted_identity_unproven',
    };
    const html = markup(<ReviewPullFacts pull={{ ...pull(2), observation }} />);
    expect(html).not.toContain('review-observation-badge');
    expect(html).not.toContain('GitHub: Retrying');
    for (const error of ['provider_unavailable', 'provider_rate_limited', 'ci_refresh_unavailable']) {
      const failed = markup(<ReviewPullFacts pull={{ ...pull(2), observation: { ...observation, error } }} />);
      expect(failed).toContain('GitHub: Retrying');
      if (error === 'ci_refresh_unavailable') {
        expect(failed).toContain('Couldn’t refresh CI.');
      }
    }
    expect(
      markup(
        <ReviewPullFacts
          pull={{
            ...pull(2),
            observation: { ...observation, state: 'current', error: undefined, hosted_error: undefined },
          }}
        />,
      ),
    ).not.toContain('GitHub:');
  });

  it.each([
    ['controller_timeout', 'Controller: Timed out'],
    ['controller_canceled', 'Controller: Check canceled'],
    ['controller_overloaded', 'Controller: Busy'],
    ['controller_unavailable', 'Controller: Check unavailable'],
  ])('reports %s without suggesting a GitHub outage', (error, label) => {
    const observation = { state: 'retrying' as const, error };
    const html = markup(<ReviewPullFacts pull={{ ...pull(2), observation }} />);
    expect(html).toContain(label);
    expect(html).not.toContain('GitHub: Retrying');
  });

  it('places each lane next review beside its channel heading', () => {
    const both = nextReviews();
    both.channels.push({ ...both.channels[0], channel: 'cli' });
    const html = markup(<ReviewQueueView />, queue([pull(1, 'merged'), pull(2), pull(3)]), undefined, {
      nextReviews: both,
    });
    const row = html.match(/<li id="review-pr-2"[\s\S]*?<\/li>/u)![0];
    expect(row).toContain(
      'aria-label="hosted current review state"><span data-lane-label-tone="active"><span class="visually-hidden" role="status">hosted execution: Up next</span><span class="badge review-channel-position">Up next</span></span></span>',
    );
    expect(row).toContain(
      'aria-label="cli current review state"><span data-lane-label-tone="active"><span class="visually-hidden" role="status">cli execution: Up next</span><span class="badge review-channel-position">Up next</span></span></span>',
    );
    const independent = markup(<ReviewQueueView />, queue([pull(1, 'merged'), pull(2), pull(3)]), undefined, {
      nextReviews: nextReviews(),
    });
    const selected = independent.match(/<li id="review-pr-2"[\s\S]*?<\/li>/u)![0];
    expect(selected).toContain(
      'aria-label="hosted current review state"><span data-lane-label-tone="active"><span class="visually-hidden" role="status">hosted execution: Up next</span><span class="badge review-channel-position">Up next</span></span></span>',
    );
    expect(selected).not.toContain(
      'aria-label="cli current review state"><span data-lane-label-tone="active"><span class="visually-hidden" role="status">cli execution: Up next</span><span class="badge review-channel-position">Up next</span></span></span>',
    );
  });
  it('keeps an already-started review visible after head movement', () => {
    const attempt = {
      channel: 'hosted',
      head_sha: pull(2).head_sha,
      state: 'active',
      finished_at: '',
      started_at: '2026-10-22T00:00:00Z',
      source_attempt_id: 'active',
    } as ReviewAttemptSummary;
    const html = markup(
      <ReviewQueueView />,
      queue([pull(1, 'merged'), { ...pull(2), latest_attempts: [attempt] }]),
      undefined,
      { nextReviews: nextReviews() },
    );
    expect(html).toMatch(/review-pill-status">(Confirming|Requested)<\/span>/u);
    expect(html).not.toContain('>Up next</span>');
    const stale = markup(
      <ReviewQueueView />,
      queue([pull(1, 'merged'), { ...pull(2), latest_attempts: [{ ...attempt, head_sha: 'c'.repeat(40) }] }]),
      undefined,
      { nextReviews: nextReviews() },
    );
    expect(stale).toMatch(/review-pill-status">(Confirming|Requested)<\/span>/u);
    expect(stale).not.toContain('>Up next</span>');
  });
  it('shows carried admission work without claiming Up next, and keeps independent channel readiness', () => {
    const held = nextReviews();
    held.channels[0] = { ...held.channels[0], state: 'held', reason: 'source_obligations_pending' };
    held.channels.push({ ...held.channels[0], channel: 'cli', state: 'ready', reason: undefined });
    const html = markup(<ReviewQueueView />, queue([pull(2)]), undefined, { nextReviews: held });
    expect(html).toMatch(
      /aria-label="hosted current review state"[\s\S]*?>Carried work<\/span>[\s\S]*?holds new reviews/u,
    );
    expect(html).toContain(
      'aria-label="cli current review state"><span data-lane-label-tone="active"><span class="visually-hidden" role="status">cli execution: Up next</span><span class="badge review-channel-position">Up next</span></span></span>',
    );
    expect(html).not.toContain(
      'aria-label="hosted current review state"><span data-lane-label-tone="active"><span class="visually-hidden" role="status">hosted execution: Up next</span><span class="badge review-channel-position">Up next</span></span></span>',
    );
    const attempt = {
      channel: 'hosted',
      head_sha: pull(2).head_sha,
      state: 'active',
      finished_at: '',
      started_at: '2026-10-22T00:00:00Z',
      source_attempt_id: 'active',
    } as ReviewAttemptSummary;
    const running = markup(<ReviewQueueView />, queue([{ ...pull(2), latest_attempts: [attempt] }]), undefined, {
      nextReviews: held,
    });
    expect(running).toMatch(/review-pill-status">(Confirming|Requested)<\/span>/u);
    expect(running).not.toContain('>Carried work</span>');
  });
  it('uses current channel closure as the primary status without a second heading badge', () => {
    const progress: ReviewProgressItem = {
      pull_number: 2,
      channels: [
        {
          channel: 'hosted',
          configured: true,
          revision: 1,
          epoch: 1,
          closed: true,
          minimum: 0,
          maximum: 3,
          taper: 2,
          used: 1,
          dry: 0,
          tapered: false,
          pending: 0,
        },
      ],
    };
    const html = markup(<ReviewQueueView />, queue([pull(2)]), undefined, {
      nextReviews: nextReviews(),
      progress: [progress],
    });
    expect(html).toContain('review-pull-facts"><span class="badge review-position-closed"');
    expect(html.match(/class="badge review-position-closed"/gu)).toHaveLength(1);
  });
  it('holds a moved child without relying on a loaded parent row and keeps aligned queue labels unchanged', () => {
    const child = { ...pull(3), parent_pull_number: 2, parent_base_moved: true as const };
    const held = markup(<ReviewQueueView />, queue([child]), undefined, { nextReviews: stackedReviews() });
    const row = held.match(/<li id="review-pr-3"[\s\S]*?<\/li>/u)![0];
    expect(row).not.toContain('review-position-held');
    expect(row).toContain('Parent PR #2 changed; this child still targets its earlier base.');
    expect(row).toMatch(
      /aria-label="hosted current review state"><span data-lane-label-tone="alert">[\s\S]*?>Parent changed<\/span>/u,
    );
    expect(row).toMatch(
      /aria-label="cli current review state"><span data-lane-label-tone="alert">[\s\S]*?>Parent changed<\/span>/u,
    );

    const alignedChild = { ...pull(3), parent_pull_number: 2, base_sha: pull(2).head_sha };
    const aligned = markup(<ReviewQueueView />, queue([alignedChild]), undefined, { nextReviews: stackedReviews() });
    const alignedRow = aligned.match(/<li id="review-pr-3"[\s\S]*?<\/li>/u)![0];
    expect(alignedRow).not.toContain('Parent changed');
  });
  it('names the earlier PR a lane waits on when the scheduler holds it behind a stale ancestor', () => {
    // #167 waited on #140 and #142 on #163 with only "2 more reviews" showing (12 Dec 2026).
    const child = {
      ...pull(3),
      parent_pull_number: 2,
      base_sha: pull(2).head_sha,
      stack_waits: [{ channel: 'hosted' as const, pull_number: 1, reason: 'parent_moved' }],
    };
    const html = markup(<ReviewQueueView />, queue([child]), undefined, { nextReviews: stackedReviews() });
    const row = html.match(/<li id="review-pr-3"[\s\S]*?<\/li>/u)![0];
    expect(row).toMatch(
      /aria-label="hosted current review state"><span data-lane-label-tone="alert">[\s\S]*?>Stale parent · #1<\/span>/u,
    );
    expect(row).toContain('#1’s base changed. It needs a restack before this PR can be reviewed.');
    expect(row).not.toContain('Parent changed');
    // Holds that have never happened keep the plain wait wording.
    const draft = { ...child, stack_waits: [{ channel: 'hosted' as const, pull_number: 1, reason: 'pull_draft' }] };
    const other = markup(<ReviewQueueView />, queue([draft]), undefined, { nextReviews: stackedReviews() });
    expect(other).toContain('>Waiting · #1</span>');
    expect(other).not.toContain('Stale parent');
  });
  it('keeps old CI and merge-ready facts from reading as current proof after the parent moves', () => {
    const observation = {
      state: 'current' as const,
      ci_checked_at: '2026-10-28T12:12:35Z',
      ci_gate_ref: 'main',
      ci_gate_state: 'success' as const,
    };
    const moved = {
      ...pull(3),
      parent_pull_number: 2,
      parent_base_moved: true as const,
      observation,
      merge_status: { state: 'ready' as const, reason: 'github_clean' },
    };
    const html = markup(<ReviewPullFacts pull={moved} />);
    expect(html).toContain('>Required CI: Success · previous base</span>');
    expect(html).toContain('review-ci review-fact-success');
    expect(html).toContain('Checks for the base this PR still targets. Last checked');
    expect(html).toContain('>Merge: Waiting</span>');
    expect(html).not.toContain('>Merge: Ready</span>');
    expect(html).not.toContain('Parent changed');
    const conflict = markup(
      <ReviewPullFacts pull={{ ...moved, merge_status: { state: 'blocked', reason: 'github_dirty' } }} />,
    );
    expect(conflict).toContain('>Merge: Conflicts</span>');

    const aligned = markup(<ReviewPullFacts pull={{ ...moved, parent_base_moved: undefined }} />);
    expect(aligned).toContain('>Required CI: Success · main</span>');
    expect(aligned).toContain('>Merge: Ready</span>');
    expect(aligned).not.toContain('previous base');

    // The merge control is off until reviews close, so the pill must not say Ready.
    const open = markup(<ReviewPullFacts pull={{ ...moved, parent_base_moved: undefined }} reviewClosed={false} />);
    expect(open).toContain('>Merge: After reviews</span>');
    expect(open).not.toContain('>Merge: Ready</span>');
    const optional = {
      ...moved,
      parent_base_moved: undefined,
      merge_status: { state: 'pending' as const, reason: 'github_unstable' },
    };
    expect(markup(<ReviewPullFacts pull={optional} reviewClosed={false} />)).toContain('>Merge: After reviews</span>');
    // Unknown because the progress read is pending or was refused, not a fact about the PR.
    expect(markup(<ReviewPullFacts pull={optional} reviewsMissing="loading" />)).toContain('>Merge: Loading</span>');
    expect(markup(<ReviewPullFacts pull={optional} reviewsMissing="failed" />)).toContain('>Merge: Didn’t load</span>');
    // Only FireController's review check holds a PR that GitHub calls blocked.
    const held = {
      ...moved,
      parent_base_moved: undefined,
      observation: { ...observation, ci_review_check: 'holding' as const },
      merge_status: { state: 'blocked' as const, reason: 'github_blocked' },
    };
    const label = (selected: ReviewPullSummary, reviewClosed = false) =>
      />((?:Auto-M|M)erge: [^<]+)<\/span>/u.exec(
        markup(<ReviewPullFacts pull={selected} reviewClosed={reviewClosed} />),
      )?.[1];
    expect(label(held)).toBe('Merge: After reviews');
    const auto_merge = { method: 'merge' as const, enabled_by: 'fixture' };
    expect(label({ ...held, merge_status: { ...held.merge_status, auto_merge } })).toBe('Auto-Merge: After Reviews');
    // While the merge gate is redone the PR isn't Ready, and a Merge press waits.
    const rechecking = { ...optional, merge_status: { state: 'pending' as const, reason: 'gate_rechecking' } };
    expect(label(rechecking, true)).toBe('Merge: Rechecking');
    const merge_request = {
      state: 'waiting' as const,
      requested_at: '2026-12-26T00:00:00Z',
      expires_at: '2026-12-26T00:30:00Z',
    };
    expect(label({ ...rechecking, merge_status: { ...rechecking.merge_status, merge_request } }, true)).toBe(
      'Merge: Waiting',
    );
    // Anything else holding it keeps its own label.
    expect(label({ ...held, observation: { ...observation, ci_review_check: 'required' } })).toBe('Merge: Blocked');
    expect(label({ ...held, observation })).toBe('Merge: Blocked');
    expect(label({ ...held, merge_status: { state: 'blocked', reason: 'github_dirty' } })).toBe('Merge: Conflicts');
    expect(label(held, true)).toBe('Merge: Blocked');
    const closedLanes = { kind: 'closed' as const, text: 'Review closed', description: '' };
    expect(
      markup(<ReviewPullFacts pull={{ ...moved, parent_base_moved: undefined }} status={closedLanes} />),
    ).toContain('>Merge: Ready</span>');
  });
  it('preserves a retained verdict during an inconclusive refresh on a moved parent', () => {
    const observation = {
      state: 'current' as const,
      ci_gate_state: 'unknown' as const,
      ci_error: 'ci_merge_base_mismatch',
    };
    const moved = { ...pull(3), parent_pull_number: 2, parent_base_moved: true as const, observation };
    const failed = markup(<ReviewPullFacts pull={{ ...moved, ci_state: 'failure' }} />);
    expect(failed).toContain('review-ci review-fact-failure">Required CI: Failure · previous base');
    const unverified = markup(<ReviewPullFacts pull={{ ...moved, ci_state: 'unknown' }} />);
    expect(unverified).toContain('review-ci review-fact-unknown">Checking CI · previous base');
  });
  it('preserves active work, closed channels, completed rounds and incoming routed-finding data', () => {
    const completed: ReviewRunSummary = {
      source: 'native-executor',
      id: 'completed-run',
      pull_number: 3,
      source_run_id: 'completed-source-run',
      channel: 'hosted',
      head_sha: pull(3).head_sha,
      reviewer: 'reviewer',
      scope: 'full',
      coverage_limits: [],
      outcome: 'completed',
      attributable: true,
      complete: true,
      started_at: '2026-10-20T00:00:00Z',
      finished_at: '2026-10-20T00:01:00Z',
      found: 1,
      accepted: 1,
      routed: 0,
      finalized: true,
      fixed: 1,
      current_accepted: 1,
      current_pending_fixes: 0,
    };
    const active: ReviewAttemptSummary = {
      source_attempt_id: 'active-attempt',
      channel: 'hosted',
      head_sha: pull(3).head_sha,
      state: 'active',
      started_at: '2026-10-21T00:00:00Z',
      finished_at: '',
      duration_seconds: null,
      source_run_id: '',
      trigger_id: 'trigger',
      provider_review_id: '',
    };
    const child = {
      ...pull(3),
      parent_pull_number: 2,
      parent_base_moved: true as const,
      run_count: 1,
      run_counts: { ...pull(3).run_counts, hosted: 1 },
      recent_runs: [completed],
      attempt_count: 1,
      latest_attempts: [active],
    };
    const progress: ReviewProgressItem = {
      pull_number: 3,
      incoming_routes_pending: 1,
      channels: (['hosted', 'cli'] as const).map((channel) => ({
        channel,
        configured: true,
        revision: 1,
        epoch: 1,
        closed: false,
        minimum: 0,
        maximum: 5,
        taper: 2,
        used: 1,
        dry: 0,
        tapered: false,
        pending: channel === 'hosted' ? 1 : 0,
        pending_execution: channel === 'hosted' ? 1 : 0,
        pending_adjudication: 0,
      })),
    };
    const live = markup(<ReviewQueueView />, queue([child]), undefined, {
      nextReviews: stackedReviews(),
      progress: [progress],
    });
    expect(live).toMatch(/review-pill-status">(Confirming|Requested)<\/span>/u);
    expect(live).toContain('>1/1/0</strong>');
    expect(live).toContain('1 incoming routed finding');
    expect(live).toMatch(
      /aria-label="cli current review state"><span data-lane-label-tone="alert">[\s\S]*?>Parent changed<\/span>/u,
    );

    const closedProgress: ReviewProgressItem = {
      pull_number: 3,
      channels: (['hosted', 'cli'] as const).map((channel) => ({
        channel,
        configured: true,
        revision: 1,
        epoch: 1,
        closed: true,
        minimum: 0,
        maximum: 5,
        taper: 2,
        used: 1,
        dry: 0,
        tapered: false,
        pending: 0,
        pending_execution: 0,
        pending_adjudication: 0,
      })),
    };
    const closed = markup(
      <ReviewQueueView />,
      queue([{ ...pull(3), parent_pull_number: 2, parent_base_moved: true }]),
      undefined,
      { nextReviews: stackedReviews(), progress: [closedProgress] },
    );
    expect(closed).toContain('>Required CI: Success · previous base</span>');
    expect(closed).not.toContain('>Parent changed</span>');
    expect(closed).toContain('>Review closed</span>');
    expect(closed).not.toContain('current review state');
  });
  it('keeps a finished row closed without the next-reviews read, and under incoming findings', () => {
    // #3547 and #3436 lost "Review closed" while that read failed (12 Dec 2026).
    const row = (closed: boolean, incoming_routes_pending?: number) =>
      markup(<ReviewQueueView />, queue([pull(3)]), undefined, {
        progress: [
          {
            pull_number: 3,
            incoming_routes_pending,
            channels: (['hosted', 'cli'] as const).map((channel) => ({
              channel,
              configured: true,
              revision: 1,
              epoch: 1,
              closed,
              minimum: 0,
              maximum: 5,
              taper: 2,
              used: 1,
              dry: 0,
              tapered: false,
              pending: 0,
              pending_execution: 0,
              pending_adjudication: 0,
            })),
          },
        ],
      });
    expect(row(true)).toContain('>Review closed</span>');
    expect(row(true)).not.toContain('review-status-incoming');
    expect(row(true, 2)).toContain('review-status-incoming');
    expect(row(true, 2)).toContain('review-rail-incoming-closed');
    expect(row(true, 2)).toContain('2 incoming findings');
    for (const incoming of [undefined, 2]) {
      expect(row(false, incoming)).not.toContain('>Review closed</span>');
      expect(row(false, incoming)).not.toContain('review-rail-incoming-closed');
    }
  });
  it('resolves only exact row anchors already present in the loaded queue', () => {
    const items = [pull(1, 'merged'), pull(2)];
    expect(reviewQueueHashTarget(undefined, '#review-pr-2')).toBeUndefined();
    expect(reviewQueueHashTarget([], '#review-pr-2')).toBeUndefined();
    expect(reviewQueueHashTarget(items, '#review-pr-2')).toBe('review-pr-2');
    expect(reviewQueueHashTarget(items, '#review-pr-1')).toBe('review-pr-1');
    for (const hash of [
      '#review-pr-3',
      '#review-pr-02',
      '#review-pr-2%20',
      '#review-pr-2 div',
      '#review-queue',
      '#other',
    ]) {
      expect(reviewQueueHashTarget(items, hash)).toBeUndefined();
    }
  });
  it('preserves order and repeats explicit noncontiguous headings without inventing unlabelled groups', () => {
    const items = [pull(4), pull(1), pull(3), pull(2)];
    const groups = [{ title: 'Foundation', pull_numbers: [1, 4, 2] }];
    const sections = groupReviewQueue(items, groups);
    expect(sections.map((section) => section.title)).toEqual(['Foundation', undefined, 'Foundation']);
    expect(sections.flatMap((section) => section.rows.map((row) => row.pull.number))).toEqual([4, 1, 3, 2]);
    expect(groupReviewQueue(items, []).map((section) => section.title)).toEqual([undefined]);
  });
  it('keeps existing group identities when another group appears above them', () => {
    const groups = [
      { title: 'Foundation', pull_numbers: [1] },
      { title: 'Delivery', pull_numbers: [2] },
    ];
    const original = groupReviewQueue([pull(1), pull(2)], groups);
    const inserted = groupReviewQueue([pull(3), pull(1), pull(2)], groups);
    expect(inserted.slice(1).map((section) => section.key)).toEqual(original.map((section) => section.key));
    expect(new Set(inserted.map((section) => section.key)).size).toBe(inserted.length);
  });
  it('names only actually missing metadata and does not fabricate a missing head', () => {
    const incomplete = { ...pull(1), complete: false, base_sha: '', ci_state: 'unknown' as const };
    expect(missingPullFacts(incomplete)).toEqual(['Base commit was not captured.']);
    const html = markup(<ReviewPullFacts pull={incomplete} />);
    expect(html).toContain('<summary>Missing PR details</summary>');
    expect(html).toContain('Base commit was not captured.');
    expect(html).not.toContain('Head commit was not captured.');
    expect(html).toContain('>Checking CI</span>');
    expect(html).toContain('Merge: Unknown');
    expect(html).toContain('class="badge review-fact-pill review-ci review-fact-unknown"');
    expect(html).toContain('class="badge review-fact-pill review-mergeability review-fact-unknown"');
    expect(markup(<ReviewPullFacts pull={pull(1, 'merged')} />)).toContain('review-state-merged');
    expect(markup(<ReviewPullFacts pull={pull(1, 'merged')} />)).not.toContain('retained history');
  });
  it.each(['unknown', 'mergeable'] as const)(
    'omits %s mergeability for merged PRs while retaining other facts',
    (mergeability) => {
      const merged = { ...pull(1, 'merged'), mergeability };
      const html = markup(<ReviewPullFacts pull={merged} />);
      expect(html).toContain('review-state-merged');
      expect(html).toContain('Merged');
      expect(html).not.toContain('Required CI:');
      expect(html).not.toContain('Merge:');
      expect(html).not.toContain('Mergeability is unknown.');
      expect(missingPullFacts(merged)).toEqual([]);
      const incomplete = { ...merged, complete: false, base_sha: '', ci_state: 'unknown' as const };
      expect(missingPullFacts(incomplete)).toEqual(['Base commit was not captured.']);
      const incompleteHTML = markup(<ReviewPullFacts pull={incomplete} />);
      expect(incompleteHTML).toContain('Missing PR details');
      expect(incompleteHTML).toContain('Base commit was not captured.');
      expect(incompleteHTML).not.toContain('Required CI:');
      expect(incompleteHTML).not.toContain('CI status is unknown.');
      expect(incompleteHTML).not.toContain('Mergeability');
    },
  );
  it.each(['open', 'unknown'] as const)('retains unknown mergeability for %s PRs', (state) => {
    const value = { ...pull(1, state), mergeability: 'unknown' as const };
    expect(missingPullFacts(value)).toEqual(state === 'unknown' ? ['Open or closed state is unknown.'] : []);
    const html = markup(<ReviewPullFacts pull={value} />);
    expect(html).toContain('Merge: Unknown');
    expect(html).not.toContain('Mergeability is unknown.');
  });
  it('does not repeat inline unknown facts as a generic incomplete dropdown', () => {
    const value = { ...pull(1), complete: false, ci_state: 'unknown' as const, mergeability: 'unknown' as const };
    expect(missingPullFacts(value)).toEqual([]);
    const html = markup(<ReviewPullFacts pull={value} />);
    expect(html).toContain('>Checking CI</span>');
    expect(html).toContain('Merge: Unknown');
    expect(html).not.toContain('Missing PR details');
    for (const state of ['open', 'merged', 'closed'] as const) {
      const retained = {
        ...pull(1, state),
        complete: false,
        ci_state: 'pending' as const,
        mergeability: 'unknown' as const,
      };
      expect(missingPullFacts(retained)).toEqual([]);
      expect(markup(<ReviewPullFacts pull={retained} />)).not.toContain('Missing PR details');
      expect(retained.complete).toBe(false);
    }
  });
  it('renders retained merged rails, explicit groups and history arrows without automatic requests', () => {
    const presentation: Presentation = {
      project_id: 'project',
      revision: 1,
      name: 'Project',
      brand_name: 'FireController',
      tagline: '',
      headings: {},
      theme: {},
      updated_at: '',
      review_groups: [{ title: 'Foundation <literal>', pull_numbers: [1, 3] }],
    };
    const html = markup(<ReviewQueueView />, queue([pull(1, 'merged'), pull(2), pull(3)]), presentation);
    expect(html).toContain('id="review-pr-1"');
    expect(html).toContain('id="review-pr-2"');
    expect(html).toContain('id="review-pr-3"');
    expect(html.indexOf('id="review-pr-1"')).toBeLessThan(html.indexOf('id="review-pr-2"'));
    expect(html.indexOf('id="review-pr-2"')).toBeLessThan(html.indexOf('id="review-pr-3"'));
    expect(html).toContain('review-row-merged');
    expect(html).toContain('Queue distance −01');
    expect(html).toContain('Queue distance +01: first open PR');
    // The group title also heads the first Scheduling cell (hidden from assistive tech).
    expect(html.match(/Foundation &lt;literal&gt;/gu)).toHaveLength(4);
    expect(html).toContain('review-schedule-group-title" aria-hidden="true">Foundation &lt;literal&gt;');
    expect(html).toContain('href="https://github.com/example/project/pull/2"');
    expect(html).toMatch(/<h3><a href="[^"]*\/reviews\/pulls\/2\?snapshot=[^"]*"[^>]*>#2 Change 2<\/a><\/h3>/u);
    expect(html).not.toContain('review-link-arrow');
    expect(html).toContain('Merged and closed PRs from the last 48 hours and the latest two stay here.');
    expect(html).toContain('Full retained history is in');
    expect(html).toContain('href="/projects/project/reviews/history"');
    expect(html).not.toContain('Signed positions');
    expect(html).not.toContain('As of ');
    expect(html).not.toContain('Latest attempt:');
    expect(html).not.toContain('Incomplete PR observation');
  });
  it('renders merged history in supplied merge-time order with a back link and no current controls', () => {
    const items = [
      { ...pull(9, 'merged'), queue_position: 9 },
      { ...pull(2, 'merged'), queue_position: 2 },
    ];
    const html = markup(
      <ReviewQueueView history />,
      { ...queue(items), head_position: 10, has_more: true, cursor: 'older' },
      undefined,
      { history: true, nextReviews: nextReviews() },
    );
    expect(html).toContain('<h2 id="review-queue-title">Queue history</h2>');
    expect(html).toMatch(/href="\/projects\/project\/reviews"[^>]*>Back to review queue/u);
    expect(html).toContain('id="review-pr-9"');
    expect(html).toContain('id="review-pr-2"');
    expect(html.indexOf('id="review-pr-9"')).toBeLessThan(html.indexOf('id="review-pr-2"'));
    expect(html).toContain('Queue distance −01');
    expect(html).toContain('Queue distance −08');
    expect(html).toContain('Merged and closed PRs are shown newest first.');
    expect(html).toContain('Next queue history');
    expect(html).not.toContain(
      'Attempt states describe retained history. Limits show current settings; neither grants permission to request another review.',
    );
    expect(html).not.toContain('last 48 hours');
  });
  it('isolates bounded recent and merged cursor reads by view and source snapshot', async () => {
    const read = vi.fn().mockResolvedValue(queue([]));
    const session = { controller: new AbortController(), api: { reviewQueue: read } } as unknown as Session;
    const recent = reviewQueueQuery(session, key, 'recent');
    const history = reviewQueueQuery(session, key, 'merged', 'older', 'snapshot');
    expect(recent.queryKey).toEqual([...key, 'reviews', 'current', 'queue', 'recent', '']);
    expect(history.queryKey).toEqual([...key, 'reviews', 'snapshot', 'queue', 'merged', 'older']);
    await recent.queryFn({ signal: new AbortController().signal });
    await history.queryFn({ signal: new AbortController().signal });
    expect(read.mock.calls.map((call) => call[0])).toEqual([
      { limit: 20, view: 'recent' },
      { limit: 20, view: 'merged', cursor: 'older' },
    ]);
    session.controller.abort();
    expect(read.mock.calls.every((call) => call[1].aborted)).toBe(true);
  });
  it('omits completed attempt prose and does not imply a current cooldown from an old stopped attempt', () => {
    const attempt: ReviewAttemptSummary = {
      source_attempt_id: 'attempt',
      channel: 'cli',
      head_sha: 'a'.repeat(40),
      state: 'completed',
      started_at: '',
      finished_at: '',
      duration_seconds: 1,
      source_run_id: '',
      trigger_id: '',
      provider_review_id: '',
    };
    const props = {
      number: 1,
      snapshot: 'snapshot',
      head: 'a'.repeat(40),
      attempts: [attempt],
      expected: 0,
      channelTotals: { hosted: 0, cli: 0, manual: 0, subagent: 0 },
    };
    const completed = markup(<ReviewRunsView {...props} />);
    expect(completed).not.toContain('Latest attempt:');
    expect(completed).not.toContain('review-attempt-state');
    expect(markup(<ReviewRunsView {...props} attempts={[{ ...attempt, state: 'rate_limited' }]} />)).toContain(
      'Retained attempt: rate_limited.',
    );
    expect(markup(<ReviewRunsView {...props} attempts={[]} />)).not.toContain('review-attempt-state');
    const held = markup(
      <ReviewRunsView
        {...props}
        attempts={[{ ...attempt, channel: 'hosted', state: 'held', reason: 'hosted_allowance_cooldown' }]}
      />,
    );
    // With no current round state to show, the stop stays the lane label.
    expect(held).toContain('>Last stop · Hosted allowance cooldown<');
    expect(held).toContain('held (hosted_allowance_cooldown)');
    expect(held).not.toContain('>Rate limit · retry in ');
  });
  it('renders full finding Markdown safely while leaving titles and commit IDs literal', () => {
    const finding: ReviewFinding = {
      source_finding_id: 'id',
      title: '**Literal title**',
      detail:
        'Useful **detail**\n\n- A step\n\n[unsafe](javascript:alert(1)) ![image](https://outside.invalid/image.png)',
      severity: 'low',
      disposition: 'accepted',
      decision_reason: 'Keep *context*.',
      actor: '',
      decided_at: '',
      fix_sha: '',
      proof_note: '`tested` with **evidence**',
      resolved_at: '',
    };
    const html = markup(<ReviewFindingView finding={finding} />);
    expect(html).toContain('>**Literal title**</h4>');
    expect(html).toContain('<strong>detail</strong>');
    expect(html).toContain('<li>A step</li>');
    expect(html).toContain('<em>context</em>');
    expect(html).toContain('<code>tested</code>');
    expect(html).not.toContain('<img');
    expect(html).not.toContain('href="javascript:');
  });
});

describe('compact PR sizing display', () => {
  it('keeps limits and headroom on the file count without repeating review totals or adding a row', () => {
    const value: ReviewPullSummary = {
      ...pull(7),
      diff: { files: 99, additions: 20, deletions: 4 },
      review_size: {
        pull_number: 7,
        files: 99,
        max_review_files: 100,
        remaining_files: 1,
        completed_reviews: 13,
        retained_reviews: 13,
        message: '99 files; maximum review size 100; 1 files remaining. 13 completed reviews (historical).',
      },
    };
    const html = markup(<ReviewPullFacts pull={value} />);
    expect(html).toContain('title="Maximum review size: 100 files. 1 file remaining.">99</span> files');
    expect(html).not.toMatch(/review-size-note|review-size-warning|review-size-exceeded|completed reviews|historical/u);
    value.review_size = {
      pull_number: 7,
      files: 101,
      max_review_files: 100,
      excess_files: 1,
      message: 'Maximum exceeded.',
    };
    value.diff!.files = 101;
    const exceeded = markup(<ReviewPullFacts pull={value} />);
    expect(exceeded).toContain('review-file-count review-size-exceeded');
    expect(exceeded).toContain('Maximum exceeded by 1 file.');
    value.review_size = {
      pull_number: 7,
      files: 96,
      suggested_max_pr_files: 80,
      above_suggested: true,
      message: 'Suggestion exceeded.',
    };
    value.diff!.files = 96;
    const suggested = markup(<ReviewPullFacts pull={value} />);
    expect(suggested).toContain('Suggested maximum PR size: 80 files.');
    expect(suggested).not.toContain('remaining');
  });
});

describe('queue card strip and lane labels', () => {
  it('colours the CI pill by its real state, never a stuck grey after a verdict', () => {
    const tone = (value: ReviewPullSummary) => reviewCITone(reviewCIDisplay(value));
    const observed = (gate: 'pending' | 'success' | 'unknown', error?: string): ReviewPullSummary => ({
      ...pull(7),
      ci_state: gate === 'pending' ? 'pending' : 'unknown',
      observation: {
        state: 'current',
        ci_gate_ref: 'main',
        ci_gate_state: gate,
        ...(error ? { ci_error: error } : {}),
      },
    });
    expect(tone({ ...pull(7), ci_state: 'success' })).toBe('ok');
    expect(tone({ ...pull(7), ci_state: 'failure' })).toBe('bad');
    expect(tone({ ...pull(7), ci_state: 'not_required' })).toBe('none');
    expect(tone({ ...pull(7), ci_state: 'pending' })).toBe('working');
    expect(tone(observed('pending', 'ci_required_check_awaiting_workflow'))).toBe('working');
    expect(tone(observed('success'))).toBe('ok');
    expect(tone(observed('unknown', 'ci_provider_timeout'))).toBe('waiting');
    const html = markup(<ReviewPullFacts pull={observed('success')} />);
    expect(html).toContain('data-tone="ok" class="badge review-fact-pill review-ci review-fact-success"');
    expect(html).toMatch(/data-tone="none" class="badge review-fact-pill review-mergeability/u);
  });
  it('joins the PR facts into one strip with spaced gaps, softer last parts and full text in titles', () => {
    const value: ReviewPullSummary = {
      ...pull(7),
      ci_state: 'success',
      diff: { files: 12, additions: 34, deletions: 5 },
      observation: { state: 'current', ci_gate_ref: 'main', ci_gate_state: 'success' },
    };
    const html = rawMarkup(
      <MemoryRouter>
        <WorkspaceContext.Provider
          value={{
            session: { project: { id: 'project', repository: 'example/project' } } as unknown as Session,
            key: ['test'],
            home: '/projects/project',
            fail: () => {},
          }}
        >
          <ReviewPullFacts pull={value} status={{ kind: 'closed', text: 'Review closed', description: 'Done.' }} />
        </WorkspaceContext.Provider>
      </MemoryRouter>,
    );
    expect(html).toContain(
      '<span class="badge review-position-closed" title="Review closed. Done.">Review closed</span>',
    );
    expect(html).toContain('title="Based on main · 12 files · +34 / −5 lines"');
    expect(html).toContain(
      '<span class="review-detail-gap">, </span>12 files<span class="review-detail-gap">, </span><span class="review-detail-soft">',
    );
    expect(html).toContain(
      '<span class="review-ci-required">Required </span>CI: Success<span class="review-detail-gap">, </span><span class="review-detail-soft">main</span>',
    );
    // No visible text node carries a raw separator; titles keep the full text.
    expect([...html.matchAll(/>([^<]*)</gu)].some(([, text]) => /\S · \S/u.test(text))).toBe(false);
  });
  it('shows Ben’s lane wording with a place, count or time only when the server provides it', () => {
    expect(laneLabelText('Checking quota')).toBe('Checking limits');
    expect(laneLabelText('Checking rate limit')).toBe('Checking limits');
    expect(laneLabelText('Queue position')).toBe('Queued · 1st');
    expect(laneLabelText('Import incomplete')).toBe('Import failed');
    expect(laneLabelText('Allowance reply missing')).toBe('Quota check failed');
    expect(laneLabelText('Held')).toBe('Check attempt');
    expect(laneLabelText('Source unverified')).toBe('Checking PR');
    expect(laneLabelText('Pending')).toBe('Status unknown');
    expect(laneLabelText('Waiting for CodeRabbit · recheck in 10m')).toBe('Awaiting CodeRabbit · recheck in 10m');
    expect(laneLabelText('Queued', { waitingOn: 3445 })).toBe('Waiting · #3445');
    expect(laneLabelText('Dependency hold', { parent: 12 })).toBe('Waiting · #12');
    expect(laneLabelText('Dependency hold')).toBe('Waiting');
    // A place only from a complete ahead list.
    expect(laneLabelText('Queued', { queue: { ahead: [1, 2] } })).toBe('Queued · 3rd');
    expect(laneLabelText('Queued', { queue: { ahead: [], holding: [5] } })).toBe('Queued · 1st');
    expect(laneLabelText('Queued', { queue: { ahead: [1, 2], more: true } })).toBe('Queued');
    expect(laneLabelText('Queued')).toBe('Queued');
    // A full server count gives the place even past the five listed PRs.
    expect(laneLabelText('Queued', { queue: { ahead: [1, 2, 3, 4, 5], more: true, ahead_count: 11 } })).toBe(
      'Queued · 12th',
    );
    // A GitHub source-retry wait names the limit and when it lifts.
    const now = Date.parse('2026-12-05T06:00:00Z');
    expect(laneLabelText('Queued', { githubRetryAt: '2026-12-05T06:04:00Z', now })).toBe('GitHub limit · in 4m');
    expect(laneLabelText('Queued', { githubRetryAt: '2026-12-05T05:59:00Z', now })).toBe('Queued');
    expect(laneLabelText('Findings pending', { routed: 2 })).toBe('Routed findings · 2');
    expect(laneLabelText('Findings pending')).toBe('Routed findings');
    expect(laneLabelText('Results pending', { routed: 2 })).toBe('Routed findings');
    expect(laneLabelText('Paused')).toBe('Paused');
  });
  it('names the real reason instead of "Not scheduled"', () => {
    const head = 'a'.repeat(40);
    const held = {
      channel: 'cli',
      state: 'held',
      reason: 'allowance_exhausted',
      head_sha: head,
    } as ReviewAttemptSummary;
    expect(notScheduledReason('cli', held, [], head).text).toBe('Quota wait');
    expect(
      notScheduledReason('hosted', { ...held, channel: 'hosted', reason: 'hosted_allowance_cooldown' }, [], head).text,
    ).toBe('Rate limit');
    const reviewed = [{ channel: 'cli', head_sha: head, outcome: 'completed' }] as ReviewRunSummary[];
    expect(notScheduledReason('cli', undefined, reviewed, head)).toMatchObject({
      text: 'Reviewed this commit',
      description: expect.stringContaining('already reviewed this commit'),
    });
    expect(notScheduledReason('cli', undefined, [], head).text).toBe('Tried this commit');
    // Any other stop on this commit is named, and the file ceiling gets its own label.
    expect(
      notScheduledReason('hosted', { ...held, channel: 'hosted', reason: 'project_file_limit' }, [], head).text,
    ).toBe('Too many files');
    expect(
      notScheduledReason('hosted', { ...held, channel: 'hosted', reason: 'source_stale' }, [], head).description,
    ).toContain('stopped (Source stale) without a finished review');
    // An older commit's quota stop is not a reason for this commit.
    expect(notScheduledReason('cli', { ...held, head_sha: 'b'.repeat(40) }, reviewed, head).text).toBe(
      'Reviewed this commit',
    );
  });
});

describe('retained CI explanation', () => {
  it('reserves CI pending for an observed required-check verdict, including a comparison-bound final gate', () => {
    const value: ReviewPullSummary = { ...pull(7), ci_state: 'pending' };
    expect(markup(<ReviewPullFacts pull={value} />)).toContain('>Checking CI</span>');
    value.observation = {
      state: 'current',
      ci_checked_at: '2026-10-28T12:12:35Z',
      ci_gate_ref: 'main',
      ci_gate_state: 'pending',
      ci_error: 'ci_required_checks_pending',
    };
    const html = markup(<ReviewPullFacts pull={value} />);
    expect(html).toContain('>CI pending · main</span>');
    expect(html).toContain('Open the PR’s Checks tab on GitHub for workflow progress.');
    expect(html).toContain('review-ci review-fact-pending');
  });

  it('shows current queued and running durations and omits an exhausted or unavailable estimate', () => {
    const value: ReviewPullSummary = {
      ...pull(7),
      ci_state: 'pending',
      observation: {
        state: 'current',
        ci_gate_ref: 'main',
        ci_gate_state: 'pending',
        ci_error: 'ci_required_checks_pending',
        ci_timing: { queued_at: '2026-10-28T12:09:00Z' },
      },
    };
    vi.useFakeTimers({ toFake: ['Date'] });
    try {
      vi.setSystemTime(new Date('2026-10-28T12:12:00Z'));
      expect(markup(<ReviewPullFacts pull={value} />)).toContain('review-ci-timing-label">CI queued 3m · main');
      if (!value.observation) throw new Error('missing test fixture observation');
      value.observation.ci_timing = { started_at: '2026-10-28T12:00:00Z', typical_seconds: 1200 };
      expect(markup(<ReviewPullFacts pull={value} />)).toContain('review-ci-timing-label">CI 12m · ~8m left · main');
      vi.setSystemTime(new Date('2026-10-28T12:20:00Z'));
      expect(markup(<ReviewPullFacts pull={value} />)).toContain('review-ci-timing-label">CI 20m · main');
      delete value.observation.ci_timing.typical_seconds;
      vi.setSystemTime(new Date('2026-10-28T12:12:00Z'));
      expect(markup(<ReviewPullFacts pull={value} />)).toContain('review-ci-timing-label">CI 12m · main');
      expect(markup(<ReviewPullFacts pull={{ ...value, parent_base_moved: true }} />)).not.toContain(
        'review-ci-timing-label',
      );
      value.observation.ci_gate_ref = 'develop';
      value.observation.ci_timing.typical_seconds = 248 * 60;
      vi.setSystemTime(new Date('2026-10-28T12:33:00Z'));
      expect(markup(<ReviewPullFacts pull={value} />)).toContain(
        'review-ci-timing-label">CI 33m · ~3h 35m left · develop',
      );
      vi.setSystemTime(new Date('2026-10-28T15:35:00Z'));
      expect(markup(<ReviewPullFacts pull={value} />)).toContain(
        'review-ci-timing-label">CI 3h 35m · ~33m left · develop',
      );
      value.observation.ci_timing = { queued_at: '2026-10-28T12:00:00Z' };
      expect(markup(<ReviewPullFacts pull={value} />)).toContain('review-ci-timing-label">CI queued 3h 35m · develop');
    } finally {
      vi.useRealTimers();
    }
  });

  it.each([
    'ci_provider_unavailable',
    'ci_provider_rate_limited',
    'ci_authority_unproven',
    'ci_required_checks_unproven',
    'ci_inventory_unproven',
    'ci_reader_unavailable',
  ])(
    'shows unavailable rather than pending for attempted authoritative lookup failure or ambiguous evidence (%s)',
    (ci_error) => {
      for (const ci_state of ['unknown', 'pending'] as const) {
        const value: ReviewPullSummary = {
          ...pull(7),
          ci_state,
          observation: { state: 'current', ci_checked_at: '2026-10-28T12:12:35Z', ci_error },
        };
        const html = markup(<ReviewPullFacts pull={value} />);
        expect(html).toContain('>CI unverified</span>');
        expect(html).toContain('review-ci review-fact-unknown');
        expect(html).not.toContain('>CI pending');
        expect(html).not.toContain('>Checking CI');
        expect(html).toContain('Last checked');
      }
    },
  );

  it.each([
    ['ci_required_checks_unproven', 'CI unverified', 'Open the PR’s Checks tab on GitHub for workflow progress.'],
    [
      'ci_required_check_missing',
      'Checks not reported',
      'A workflow can be running before its required check appears. Open the PR’s Checks tab on GitHub for workflow progress.',
    ],
    [
      'ci_collection_deadline_head_results',
      'CI check timed out',
      'Open the PR’s Checks tab on GitHub for workflow progress.',
    ],
    ['ci_provider_timeout', 'CI check timed out', 'Open the PR’s Checks tab on GitHub for workflow progress.'],
    ['ci_provider_rate_limited_head_results', 'CI unverified', 'GitHub’s request limit was reached.'],
  ])('explains unverified CI without repeating the branch or guessing a cause (%s)', (ci_error, label, explanation) => {
    const value: ReviewPullSummary = {
      ...pull(7),
      base_ref: 'main',
      ci_state: 'unknown',
      observation: { state: 'current', ci_gate_ref: 'main', ci_gate_state: 'unknown', ci_error },
    };
    const html = markup(<ReviewPullFacts pull={value} />);
    expect(html).toContain(`title="${label}, main. ${explanation}"`);
    expect(html).toContain(`>${label} · main</span>`);
  });

  it('counts failed required checks only on a failure from the same read', () => {
    const counted = (ci_state: ReviewPullSummary['ci_state'], gate: 'failure' | 'pending') =>
      markup(
        <ReviewPullFacts
          pull={{
            ...pull(7),
            ci_state,
            observation: {
              state: 'current',
              ci_gate_ref: 'main',
              ci_gate_state: gate,
              ci_error: gate === 'pending' ? 'ci_required_checks_pending' : undefined,
              ci_required_checks: 12,
              ci_failed_checks: 2,
            },
          }}
        />,
      );
    const failed = counted('failure', 'failure');
    expect(failed).toContain('title="Required CI: Failure, main. 2 of 12 required checks failed"');
    expect(failed).toContain('>Required CI: Failure · 2 failed · main</span>');
    // A running count would sit still between reads, so pending CI shows none.
    expect(counted('pending', 'pending')).not.toContain('failed');
  });

  it('distinguishes an unverified active comparison from attempted unknown evidence without guessing from PR success times', () => {
    const value: ReviewPullSummary = {
      ...pull(7),
      ci_state: 'unknown',
      observation: { state: 'current', last_success_at: '2026-10-28T12:12:35Z' },
    };
    expect(markup(<ReviewPullFacts pull={value} />)).toContain('>Checking CI</span>');
    value.observation!.ci_checked_at = '2026-10-28T12:12:35Z';
    expect(markup(<ReviewPullFacts pull={value} />)).toContain('>CI unverified</span>');
    value.observation = { state: 'current', ci_gate_ref: 'main', ci_gate_state: 'unknown' };
    expect(markup(<ReviewPullFacts pull={value} />)).toContain('>CI unverified · main</span>');
  });

  it.each(['ci_merge_pending', 'ci_merge_identity_unproven', 'ci_candidate_changed', 'ci_target_changed'])(
    'shows Checking CI for a known moving or pending comparison (%s)',
    (ci_error) => {
      for (const ci_state of ['unknown', 'pending', 'success'] as const) {
        const value: ReviewPullSummary = {
          ...pull(7),
          ci_state,
          merge_status: { state: 'ready', reason: 'github_clean' },
          observation: { state: 'current', ci_checked_at: '2026-10-28T12:12:35Z', ci_error },
        };
        const html = markup(<ReviewPullFacts pull={value} />);
        expect(html).toContain('>Checking CI</span>');
        expect(html).not.toContain('>CI pending');
        expect(html).not.toContain('>CI unverified');
        expect(html).toContain('Merge: Ready');
        expect(value.ci_state).toBe(ci_state);
      }
    },
  );

  it('does not show a previous success as proof of a later unresolved CI rerun', () => {
    const value: ReviewPullSummary = {
      ...pull(7),
      ci_state: 'success',
      merge_status: { state: 'ready', reason: 'github_clean' },
      observation: {
        state: 'current',
        ci_checked_at: '2026-10-28T12:12:35Z',
        ci_error: 'ci_later_rerun_unproven',
      },
    };
    const html = markup(<ReviewPullFacts pull={value} />);
    expect(html).toContain('>CI rerun not verified</span>');
    expect(html).toContain('If the rerun is stuck, cancel it, then start a new run.');
    expect(html).toContain('Merge: Ready');
    expect(html).not.toContain('>Success</span>');
  });

  it.each([
    ['success', 'ci_collection_deadline_attempt', 'Success'],
    ['failure', 'ci_provider_timeout', 'Failure'],
    ['not_required', 'ci_provider_server_error_actions', 'None'],
  ] as const)(
    'keeps the last %s with a stale mark when the latest CI read did not finish (%s)',
    (ci_state, ci_error, label) => {
      const value: ReviewPullSummary = {
        ...pull(7),
        ci_state,
        observation: { state: 'current', ci_checked_at: '2026-10-28T12:12:35Z', ci_error },
      };
      const html = markup(<ReviewPullFacts pull={value} />);
      expect(html).toContain(`>Required CI: ${label}<span class="review-ci-stale"`);
      expect(html).toContain('The latest CI check didn’t finish; showing the last result for this revision.');
      expect(html).not.toContain('timed out');
      // A fresh gate verdict is current, never stale.
      value.observation = {
        state: 'current',
        ci_checked_at: '2026-10-28T12:12:35Z',
        ci_gate_ref: 'main',
        ci_gate_state: ci_state,
      };
      expect(markup(<ReviewPullFacts pull={value} />)).not.toContain('review-ci-stale');
    },
  );

  it.each([
    ['ci_validate_passed_gate_missing', 'validate passed'],
    ['ci_validate_passed_base_moved', 'Base moved'],
    ['ci_head_passed_gate_missing', 'Run passed'],
    ['ci_head_passed_base_moved', 'Base moved'],
  ])('separates a successful head run from missing checks on the final branch (%s)', (ci_error, label) => {
    const value: ReviewPullSummary = {
      ...pull(254),
      base_ref: 'develop',
      ci_state: 'unknown',
      merge_status: { state: 'ready', reason: 'github_clean' },
      observation: { state: 'current', ci_gate_ref: 'main', ci_gate_state: 'unknown', ci_error },
    };
    const html = markup(<ReviewPullFacts pull={value} reviewClosed />);
    expect(html).toContain(label);
    expect(html).toContain('main unverified');
    expect(html).toContain('Merge: Ready');
    expect(html).toContain('A check required for main is missing');
    expect(html.includes('The develop branch has moved')).toBe(ci_error.endsWith('_base_moved'));
    expect(html.includes('the check required for develop')).toBe(ci_error.startsWith('ci_validate_'));
    expect(reviewCITone(reviewCIDisplay(value))).toBe('waiting');
    expect(reviewCIDisplay({ ...value, base_ref: 'main' }).label).toBe('CI unverified');
  });

  it('shows pending while a workflow has not reported its required check, and conflicts rather than missing checks', () => {
    const running: ReviewPullSummary = {
      ...pull(7),
      ci_state: 'pending',
      observation: {
        state: 'current',
        ci_gate_ref: 'main',
        ci_gate_state: 'pending',
        ci_error: 'ci_required_check_awaiting_workflow',
      },
    };
    expect(markup(<ReviewPullFacts pull={running} />)).toContain('review-fact-pending">CI pending · main</span>');
    const conflicting: ReviewPullSummary = {
      ...pull(7),
      ci_state: 'unknown',
      mergeability: 'conflicting',
      observation: {
        state: 'current',
        ci_gate_ref: 'main',
        ci_gate_state: 'unknown',
        ci_error: 'ci_required_check_missing',
      },
    };
    const html = markup(<ReviewPullFacts pull={conflicting} />);
    expect(html).toContain('review-fact-pending">CI blocked by conflicts · main</span>');
    expect(html).not.toContain('Checks not reported');
  });

  it.each(['head_sha', 'base_sha', 'base_ref'] as const)(
    'keeps the stored comparison-bound verdict after exact %s movement by another writer',
    (field) => {
      const value: ReviewPullSummary = {
        ...pull(7),
        [field]: field === 'base_ref' ? 'develop' : 'c'.repeat(40),
        ci_state: 'success',
        observation: { state: 'comparison_changed' },
      };
      const html = markup(<ReviewPullFacts pull={value} />);
      expect(html).toContain('>Required CI: Success</span>');
      expect(html).not.toContain('>Checking CI');
      // A CI attempt can match even when the broader observer still reports movement.
      // A failed read keeps the stored verdict and marks it stale.
      value.observation = { state: 'comparison_changed', ci_error: 'ci_provider_unavailable' };
      expect(markup(<ReviewPullFacts pull={value} />)).toContain('Required CI: Success<span class="review-ci-stale"');
      value.observation = {
        state: 'comparison_changed',
        ci_error: 'ci_required_checks_pending',
        ci_gate_ref: 'main',
        ci_gate_state: 'pending',
      };
      expect(markup(<ReviewPullFacts pull={value} />)).toContain('>CI pending · main</span>');
    },
  );

  it.each(['success', 'failure', 'not_required'] as const)(
    'preserves retained and comparison-bound %s without requiring observer freshness fields',
    (ci_state) => {
      const label = ci_state === 'not_required' ? 'None' : ci_state === 'success' ? 'Success' : 'Failure';
      const value: ReviewPullSummary = { ...pull(7), ci_state };
      expect(markup(<ReviewPullFacts pull={value} />)).toContain(`>Required CI: ${label}</span>`);
      value.observation = {
        state: 'retrying',
        ci_gate_ref: 'main',
        ci_gate_state: ci_state,
        hosted_error: 'external_hosted_identity_unproven',
      };
      const html = markup(<ReviewPullFacts pull={value} />);
      expect(html).toContain(`>Required CI: ${label} · main</span>`);
      expect(html).not.toContain('>Checking CI');
      expect(html).not.toContain('>CI unverified');
    },
  );

  it('does not infer a CI lookup failure from errors confined to Hosted history', () => {
    const observation: ReviewPullSummary['observation'] = {
      state: 'retrying',
      error: 'external_hosted_identity_unproven',
      hosted_error: 'external_hosted_identity_unproven',
      hosted_checked_at: '2026-10-28T12:12:35Z',
    };
    for (const ci_state of ['success', 'pending', 'unknown'] as const) {
      const html = markup(<ReviewPullFacts pull={{ ...pull(7), ci_state, observation }} />);
      expect(html).not.toContain('review-observation-badge');
      expect(html).not.toContain('CI unverified');
      expect(html).toContain(ci_state === 'success' ? '>Required CI: Success</span>' : '>Checking CI</span>');
    }
  });

  it('shows no current CI after a PR closes or merges', () => {
    for (const ci_error of [undefined, 'ci_merge_pending']) {
      const closed = markup(
        <ReviewPullFacts
          pull={{ ...pull(7, 'closed'), ci_state: 'unknown', observation: { state: 'current', ci_error } }}
        />,
      );
      expect(closed).not.toContain('CI unverified');
      expect(closed).not.toContain('Checking CI');
    }
    const merged = markup(
      <ReviewPullFacts
        pull={{
          ...pull(7, 'merged'),
          ci_state: 'unknown',
          observation: { state: 'current', ci_error: 'ci_merge_pending' },
        }}
      />,
    );
    expect(merged).not.toContain('Checking CI');
    expect(merged).not.toContain('CI unverified');
    expect(merged).not.toContain('review-ci');
  });

  it('explains stale GitHub test-merge bases without inventing current CI success', () => {
    const value: ReviewPullSummary = {
      ...pull(7),
      ci_state: 'unknown',
      merge_status: { state: 'ready', reason: 'github_clean' },
      observation: { state: 'current', ci_checked_at: '2026-10-28T12:12:35Z', ci_error: 'ci_merge_base_mismatch' },
    };
    const html = markup(<ReviewPullFacts pull={value} />);
    expect(html).toContain('>CI for previous base</span>');
    expect(html).toContain('Merge: Ready');
    expect(html).toContain('The visible run does not cover this PR on its current base.');
    expect(html).not.toContain('Ci merge base mismatch');
    expect(value.ci_state).toBe('unknown');
  });
});

describe('compact queue footer navigation', () => {
  it('opens our page from the title and GitHub only from the rail, with draft styling separate from row lifecycle', () => {
    const value = { ...pull(7), is_draft: true };
    const html = markup(<ReviewQueueRow pull={value} snapshot="retained" order={{ index: 0 }} />);
    expect(html).toContain('review-row-draft');
    expect(html).toContain('review-state-draft');
    expect(html).toMatch(/<h3><a href="[^"]*\/reviews\/pulls\/7\?snapshot=retained"[^>]*>#7 Change 7<\/a><\/h3>/u);
    expect(html).not.toContain('Review history ↗');
    expect(html.match(/href="https:\/\/github\.com\/example\/project\/pull\/7"/gu)).toHaveLength(1);
    expect(html).toMatch(/<a class="review-github-link"[^>]*pull\/7"[^>]*aria-label="Open #7 on GitHub"/u);
    const own = markup(<ReviewQueueRow pull={value} snapshot="retained" rail ownPage />);
    expect(own).toContain('<h3>#7 Change 7</h3>');
    expect(own).toContain('class="review-github-link"');
    expect(html).not.toContain('>Review details');
  });
});

it.each(['unknown', 'pending', 'success', 'failure', 'not_required'] as const)(
  'labels the final gate separately from the actual stacked comparison (%s)',
  (ci_state) => {
    const value: ReviewPullSummary = {
      ...pull(7),
      base_ref: 'feature/parent',
      ci_state,
      observation: {
        state: 'current',
        last_success_at: '2026-10-28T12:12:35Z',
        ci_checked_at: '2026-10-28T12:12:35Z',
        ci_gate_ref: 'main',
        ci_gate_state: ci_state,
      },
    };
    const html = markup(<ReviewPullFacts pull={value} />);
    expect(html).toContain('· main');
    expect(html).toContain('Checks for main on the PR against feature/parent.');
    expect(html).toContain('Last checked');
  },
);

it('does not relabel selected-base empty CI as final-gate proof', () => {
  const value: ReviewPullSummary = {
    ...pull(7),
    base_ref: 'feature/parent',
    ci_state: 'not_required',
    observation: {
      state: 'current',
      last_success_at: '2026-10-28T12:12:35Z',
      ci_checked_at: '2026-10-28T12:12:35Z',
      ci_gate_ref: 'main',
      ci_gate_state: 'pending',
      ci_error: 'ci_required_checks_pending',
    },
  };
  const html = markup(<ReviewPullFacts pull={value} />);
  expect(html).toContain('>CI pending · main</span>');
  expect(html).not.toContain('Required CI: None');
  expect(html).not.toContain('Optional checks are separate.');
});
