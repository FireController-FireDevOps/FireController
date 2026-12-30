import { afterEach, describe, expect, it, vi } from 'vitest';
import { Api } from './api';
import { currentNextReviews, reviewQueueBadge, reviewChannelPosition, type NextReviews } from './next-reviews';
import type { ReviewPullSummary } from './types';
import type { ReviewProgressItem, ReviewRoundProgress } from './review-progress';

const snapshot = 'review_snapshot_a';
const sha = 'a'.repeat(40),
  base = 'b'.repeat(40),
  time = '2026-10-19T13:00:00Z';
const next = (channel: 'cli' | 'hosted', number: number) => ({
  channel,
  state: 'ready' as const,
  pull_number: number,
  head_sha: sha,
  base_sha: base,
  base_ref: 'main',
  source_observed_at: time,
  checked_at: time,
});
const priority = (number: number) => ({ pull_number: number, head_sha: sha, base_sha: base, base_ref: 'main' });
const value = (): NextReviews => ({
  project_id: 'project_one',
  configured: true,
  repository_id: 123,
  configuration_revision: 2,
  policy_revision: 1,
  snapshot_id: snapshot,
  queue: [1, 2, 3, 4],
  channels: [
    { ...next('hosted', 2), queued_priority: priority(2) },
    { ...next('cli', 3), queued_priority: priority(3) },
  ],
});
const pull = (number: number): ReviewPullSummary => ({
  number,
  title: 'Work',
  state: 'open',
  head_sha: sha,
  base_sha: base,
  base_ref: 'main',
  ci_state: 'unknown',
  mergeability: 'unknown',
  complete: false,
  run_count: 0,
  run_counts: { hosted: 0, cli: 0, subagent: 0, manual: 0 },
  attempt_count: 0,
  recent_runs: [],
  latest_attempts: [],
});
const control = (channel: 'cli' | 'hosted', closed = false): ReviewRoundProgress => ({
  channel,
  configured: true,
  revision: 1,
  epoch: 1,
  closed,
  minimum: 0,
  maximum: 5,
  taper: 2,
  used: 0,
  dry: 0,
  tapered: false,
  pending: 0,
});
function expectOpenReview(pr: ReviewPullSummary) {
  const progress = { pull_number: pr.number, channels: [control('hosted'), control('cli', true)] };
  expect(reviewQueueBadge(pr)).toBeUndefined();
  expect(reviewQueueBadge(pr, progress)).toBeUndefined();
  progress.channels[0] = control('hosted', true);
  expect(reviewQueueBadge(pr, progress)?.text).toBe('Review closed');
}

afterEach(() => vi.unstubAllGlobals());

describe('current review position badges', () => {
  it.each(['cli', 'hosted'] as const)('shows the %s file cap hold while a later PR is up next', (channel) => {
    const v = value();
    v.channels = [{ ...next(channel, 3), queued_priority: priority(2), file_limit_holds: [priority(2)] }];
    expect(reviewChannelPosition(pull(2), snapshot, channel, v)?.text).toBe('Too many files');
    expect(reviewChannelPosition(pull(3), snapshot, channel, v)?.text).toBe('Up next');
    const pushed = { ...pull(2), head_sha: 'c'.repeat(40) };
    expect(reviewChannelPosition(pushed, snapshot, channel, v)?.text).not.toBe('Too many files');
    const movedFront = { ...pull(3), head_sha: 'd'.repeat(40) };
    const current = currentNextReviews(snapshot, [pull(2), movedFront], v);
    expect(current?.channels[0]?.state).toBe('unknown');
    expect(reviewChannelPosition(pull(2), snapshot, channel, current)?.text).toBe('Too many files');
    expect(reviewChannelPosition(pushed, snapshot, channel, current)?.text).not.toBe('Too many files');
  });

  it('holds the PR for open subagent findings even with both lanes closed', () => {
    const progress = { pull_number: 4, channels: [control('hosted', true), control('cli', true)], subagent_pending: 2 };
    expect(reviewQueueBadge(pull(4), progress)?.text).toBe('2 subagent findings');
    expect(reviewQueueBadge(pull(4), { ...progress, subagent_pending: 0 })?.kind).toBe('closed');
  });

  it('keeps the PR queue label independent of lane work; incoming findings replace only Review closed', () => {
    const v = value();
    v.channels = v.channels.map((channel) => ({ ...channel, state: 'held', reason: 'review_evidence_pending' }));
    const progress: ReviewProgressItem = {
      pull_number: 4,
      incoming_routes_pending: 1,
      channels: [control('hosted'), control('cli')].map((channel) => ({
        ...channel,
        pending: 1,
        pending_execution: 0,
        pending_adjudication: 1,
      })),
    };
    expect(reviewChannelPosition(pull(2), snapshot, 'hosted', v)?.text).toBe('Results pending');
    expect(reviewChannelPosition(pull(3), snapshot, 'cli', v)?.text).toBe('Results pending');
    for (const absent of [
      undefined,
      { ...progress, incoming_routes_pending: 0 },
      { ...progress, incoming_routes_pending: undefined },
      { ...progress, pull_number: 3 },
    ]) {
      expect(reviewQueueBadge(pull(4), absent)).toBeUndefined();
    }
    expect(reviewQueueBadge(pull(4), progress)).toBeUndefined();
    expect(reviewQueueBadge({ ...pull(4), state: 'merged' }, progress)).toBeUndefined();
    expect(
      reviewQueueBadge(pull(4), {
        ...progress,
        channels: [control('hosted', true), control('cli', true)],
      })?.text,
    ).toBe('1 incoming finding');
    expect(
      reviewQueueBadge(pull(4), {
        ...progress,
        channels: [{ ...control('cli'), pending: 1, pending_execution: 1, pending_adjudication: 0 }],
      }),
    ).toBeUndefined();
    const active = {
      ...pull(4),
      latest_attempts: [{ channel: 'cli', state: 'active' } as ReviewPullSummary['latest_attempts'][number]],
    };
    expect(reviewQueueBadge(active, progress)).toBeUndefined();
    const stale = currentNextReviews(
      snapshot,
      [{ ...pull(2), head_sha: 'c'.repeat(40) }, { ...pull(3), head_sha: 'c'.repeat(40) }, pull(4)],
      v,
    );
    expect(stale?.channels).toMatchObject([
      { channel: 'hosted', state: 'unknown', reason: 'visible_source_changed' },
      { channel: 'cli', state: 'unknown', reason: 'visible_source_changed' },
    ]);
    expect(reviewChannelPosition(pull(2), snapshot, 'hosted', stale)).toBeUndefined();
    expect(reviewChannelPosition(pull(3), snapshot, 'cli', stale)).toBeUndefined();
    expect(reviewQueueBadge(pull(2), { ...progress, pull_number: 2 })).toBeUndefined();
    const ready = value();
    expect(reviewChannelPosition(pull(3), snapshot, 'cli', ready, { ...progress, pull_number: 3 })?.text).toBe(
      'Up next',
    );
    expect(reviewChannelPosition(pull(4), snapshot, 'cli', ready, progress)).toMatchObject({
      text: 'Queued',
      waitingOn: 3,
    });
  });
  it('waits on an earlier PR only when it is ready to take the slot first', () => {
    const v = value();
    v.channels = [
      { ...next('cli', 2), queued_priority: priority(2), state: 'held', reason: 'review_evidence_pending' },
    ];
    // A held front means no later PR is ready either: the lane shows its own state.
    expect(reviewChannelPosition(pull(4), snapshot, 'cli', v)).toBeUndefined();
    v.channels = [{ ...next('cli', 2), queued_priority: priority(2), state: 'held', reason: 'local_queue_position' }];
    expect(reviewChannelPosition(pull(4), snapshot, 'cli', v)).toMatchObject({ text: 'Queued', waitingOn: 2 });
    v.channels = [
      { ...next('cli', 2), queued_priority: priority(2), state: 'held', reason: 'review_evidence_pending' },
    ];
    // A closed lane owes no reviews, so it waits on nobody.
    const closedCLI = { pull_number: 4, channels: [{ ...control('cli', true), fixes_pending: true }] };
    expect(reviewChannelPosition(pull(4), snapshot, 'cli', v, closedCLI)).toBeUndefined();
    v.channels = [{ channel: 'cli', state: 'unknown', queued_priority: priority(2) }];
    expect(reviewChannelPosition(pull(4), snapshot, 'cli', v)).toEqual({
      text: 'Queued',
      description: 'An earlier PR goes first in queue order.',
    });
  });
  it.each(['manual', 'retained'] as const)('does not name a %s front as the next automatic review', (selection) => {
    const v = value();
    v.channels = [{ ...next('cli', 3), queued_priority: priority(2), selection }];
    expect(reviewChannelPosition(pull(4), snapshot, 'cli', v)).toBeUndefined();
    v.channels[0].selection = 'automatic';
    expect(reviewChannelPosition(pull(4), snapshot, 'cli', v)).toMatchObject({ text: 'Queued', waitingOn: 3 });
  });
  it.each(['hosted', 'cli'] as const)('keeps %s row and lane unknown for every stop cause', (channel) => {
    for (const stop of [{ closed: true }, { tapered: true }, { used: 5 }]) {
      const lane = { ...control(channel), ...stop, pending: 1 };
      const progress = { pull_number: 4, channels: [lane] };
      const nextReviews = value();
      nextReviews.channels = [{ ...next(channel, 2) }];
      expect(reviewChannelPosition(pull(4), snapshot, channel, nextReviews, progress)).toBeUndefined();
      expect(reviewQueueBadge(pull(4), progress, [channel])).toMatchObject({
        kind: 'unknown',
        text: 'Review status unknown',
      });
    }
  });
  it.each(['hosted', 'cli'] as const)('keeps %s row closure unknown for unclassified pending work', (channel) => {
    const closed = { ...control(channel, true), pending: 1 };
    const badges = (patch: Partial<ReviewRoundProgress> = {}, incoming_routes_pending?: number) =>
      reviewQueueBadge(pull(4), { pull_number: 4, channels: [{ ...closed, ...patch }], incoming_routes_pending }, [
        channel,
      ]);
    expect(badges()).toMatchObject({ kind: 'unknown', text: 'Review status unknown' });
    expect(badges({ pending: 0 })).toMatchObject({ kind: 'closed', text: 'Review closed' });
    expect(badges({ pending_execution: 1, pending_adjudication: 0 })).toMatchObject({
      kind: 'running',
      text: 'Review running',
    });
    expect(badges({ pending_execution: 0, pending_adjudication: 1 })).toBeUndefined();
    expect(badges({ fixes_pending: true })).toBeUndefined();
    expect(badges({}, 1)).toMatchObject({ kind: 'incoming' });
  });
  it('gives no queue place when pending work already takes the last round', () => {
    // #144 Hosted (12 Dec 2026): 4 of 5 used, the 5th awaiting adjudication,
    // showed "Queued" beside "No more after this".
    const v = value();
    const lane = (extra: Partial<ReviewRoundProgress>) => ({
      pull_number: 4,
      channels: [{ ...control('hosted'), used: 4, pending: 1, ...extra }],
    });
    const adjudicating = lane({ pending_execution: 0, pending_adjudication: 1 });
    expect(reviewChannelPosition(pull(4), snapshot, 'hosted', v, adjudicating)).toBeUndefined();
    // The same last round still waiting to run keeps its place in queue order.
    const requested = lane({ pending_execution: 1, pending_adjudication: 0 });
    expect(reviewChannelPosition(pull(4), snapshot, 'hosted', v, requested)).toMatchObject({
      text: 'Queued',
      waitingOn: 2,
    });
    // A round still free beyond the pending one keeps the place too.
    const more = lane({ used: 3, pending_execution: 0, pending_adjudication: 1 });
    expect(reviewChannelPosition(pull(4), snapshot, 'hosted', v, more)).toMatchObject({ waitingOn: 2 });
  });
  it('reports position only for an otherwise open lane with an unclassified pending last round', () => {
    const v = value();
    const channel = 'hosted';
    const missingSplit = { ...control(channel), used: 4, pending: 1 };
    const progress = { pull_number: 4, channels: [missingSplit] };
    expect(reviewChannelPosition(pull(4), snapshot, channel, v, progress)).toEqual({
      text: 'Queue order only',
      description: 'Position 4 in stored review order. That does not establish whether a review is queued to run.',
    });
    expect(
      reviewChannelPosition(pull(4), snapshot, channel, v, {
        ...progress,
        channels: [{ ...missingSplit, closed: true }],
      }),
    ).toBeUndefined();
    expect(reviewChannelPosition(pull(4), 'old', channel, v, progress)).toBeUndefined();
    expect(
      reviewChannelPosition(
        pull(4),
        snapshot,
        'cli',
        {
          ...v,
          channels: [{ ...next('cli', 2), account_wait: 'quota' }],
        },
        { ...progress, channels: [{ ...missingSplit, channel: 'cli' }] },
      ),
    ).toBeUndefined();
  });
  it('shows an unlisted reason from an exact current source check', () => {
    const v = value();
    v.channels = [{ ...next('cli', 3), state: 'held', reason: 'future_scheduler_stop' }];
    expect(reviewChannelPosition(pull(3), snapshot, 'cli', v)).toMatchObject({
      text: 'Future scheduler stop',
      checkedAt: time,
    });
    expect(reviewChannelPosition(pull(3), 'stale', 'cli', v)).toBeUndefined();
  });
  it('keeps Up next for nextReviews automatic planning will select', () => {
    const v = value();
    v.channels = [{ ...next('cli', 3), selection: 'automatic' }];
    expect(reviewChannelPosition(pull(3), snapshot, 'cli', v)?.text).toBe('Up next');
    v.channels = [{ ...next('cli', 3), selection: 'retained' }];
    expect(reviewChannelPosition(pull(3), snapshot, 'cli', v)).toMatchObject({
      text: 'Not scheduled',
      checkedAt: time,
      description: expect.stringContaining('may have stopped before a review started'),
    });
    v.channels = [{ ...next('cli', 3), selection: 'manual' }];
    expect(reviewChannelPosition(pull(3), snapshot, 'cli', v)?.text).toBe('Ready to request');
  });
  it('distinguishes a verified front, local queue position and carried admission hold', () => {
    const v = value();
    v.channels = [next('hosted', 2)];
    expect(reviewChannelPosition(pull(2), snapshot, 'hosted', v)?.text).toBe('Up next');
    v.channels = [{ ...next('hosted', 2), state: 'held', reason: 'source_obligations_pending' }];
    expect(reviewChannelPosition(pull(2), snapshot, 'hosted', v)).toMatchObject({
      text: 'Carried work',
      description: expect.stringContaining('holds new reviews'),
    });
    expectOpenReview(pull(2));
    const stopped = {
      ...v,
      channels: [
        {
          ...next('hosted', 2),
          state: 'held' as const,
          reason: 'local_queue_position',
          source_observed_at: undefined,
        },
      ],
    };
    const local = currentNextReviews(snapshot, [pull(2)], stopped);
    expect(reviewChannelPosition(pull(2), snapshot, 'hosted', local)).toMatchObject({
      text: 'Queue position',
      description: expect.stringContaining('current branch and parent PR on GitHub'),
    });
    for (const changed of [
      { ...pull(2), head_sha: 'c'.repeat(40) },
      { ...pull(2), base_sha: 'c'.repeat(40) },
      { ...pull(2), base_ref: 'other' },
      { ...pull(2), state: 'merged' as const },
    ])
      expect(reviewChannelPosition(changed, snapshot, 'hosted', v)).toBeUndefined();
    expect(reviewChannelPosition(pull(2), 'other-snapshot', 'hosted', v)).toBeUndefined();
    expect(reviewChannelPosition(pull(2), snapshot, 'cli', v)).toBeUndefined();
  });
  it.each(['hosted', 'cli'] as const)(
    'distinguishes finalized fixes from results pending for %s without inferring from the recent preview',
    (channel) => {
      const v = value();
      v.channels = [{ ...next(channel, 2), state: 'held', reason: 'review_fixes_pending' }];
      expect(reviewChannelPosition(pull(2), snapshot, channel, v)).toMatchObject({
        text: 'Fixes pending',
        description: 'See the accepted findings in Review history.',
      });
      v.channels[0].reason = 'review_evidence_pending';
      expect(reviewChannelPosition(pull(2), snapshot, channel, v)).toMatchObject({
        text: 'Results pending',
        description: expect.stringContaining('captured results or decisions'),
      });
      v.channels[0].reason = 'external_hosted_pending';
      expect(reviewChannelPosition(pull(2), snapshot, channel, v)?.text).toBe('Manual results pending');
    },
  );
  it('shows the eligible PR as up next and links later work only behind an earlier priority', () => {
    const v = value();
    v.channels = [
      { ...next('hosted', 3), queued_priority: priority(2) },
      { ...next('cli', 4), queued_priority: priority(3) },
    ];
    expectOpenReview(pull(1));
    expectOpenReview(pull(2));
    expectOpenReview(pull(3));
    expect(reviewChannelPosition(pull(3), snapshot, 'hosted', v)?.text).toBe('Up next');
    expect(reviewChannelPosition(pull(4), snapshot, 'hosted', v)).toMatchObject({ text: 'Queued', waitingOn: 3 });
    v.channels[0].queued_priority = priority(4);
    expect(reviewChannelPosition(pull(4), snapshot, 'hosted', v)).toBeUndefined();
    expect(reviewChannelPosition(pull(3), snapshot, 'hosted', v)?.text).toBe('Up next');
  });
  it('rejects a contradictory loaded priority and never promotes the eligible target as a fallback', () => {
    const v = value();
    v.channels = [{ ...next('hosted', 3), queued_priority: priority(2) }];
    const current = currentNextReviews(snapshot, [{ ...pull(2), head_sha: 'c'.repeat(40) }, pull(3), pull(4)], v);
    expect(current?.channels[0]).toMatchObject({ state: 'unknown', reason: 'visible_source_changed' });
    expect(current?.channels[0]?.pull_number).toBeUndefined();
    expect(current?.channels[0]?.queued_priority).toBeUndefined();
    expect(reviewChannelPosition(pull(3), snapshot, 'hosted', current)).toBeUndefined();
    expect(reviewChannelPosition(pull(4), snapshot, 'hosted', current)).toBeUndefined();
    expectOpenReview(pull(3));
    expectOpenReview(pull(4));
    expect(currentNextReviews('review_snapshot_old', [pull(2)], v)).toBeUndefined();
    expect(reviewChannelPosition(pull(4), 'review_snapshot_old', 'hosted', v)).toBeUndefined();
  });
  it('uses current controls for closure without converting missing controls into completion', () => {
    const progress: ReviewProgressItem = { pull_number: 2, channels: [control('hosted', true), control('cli', true)] };
    expect(reviewQueueBadge(pull(2), progress)?.text).toBe('Review closed');
    // Open incoming routes keep a closed PR from looking finished.
    expect(reviewQueueBadge(pull(2), { ...progress, incoming_routes_pending: 3 })).toMatchObject({
      kind: 'incoming',
      text: '3 incoming findings',
    });
    // Closed lanes stop rounds; unsettled findings keep the PR in the review queue.
    const fixes = {
      ...progress,
      channels: [control('hosted', true), { ...control('cli', true), fixes_pending: true }],
    };
    expect(reviewQueueBadge(pull(2), fixes)).toBeUndefined();
    const undecided = {
      ...progress,
      channels: [{ ...control('hosted', true), pending_adjudication: 1 }, control('cli', true)],
    };
    expect(reviewQueueBadge(pull(2), undecided)).toBeUndefined();
    // A review already running on a closed lane keeps the PR out of Review closed.
    const running = {
      ...progress,
      channels: [{ ...control('hosted', true), pending: 1, pending_execution: 1 }, control('cli', true)],
    };
    expect(reviewQueueBadge(pull(2), running)).toMatchObject({
      kind: 'running',
      text: 'Review running',
    });
    progress.channels[1] = { ...control('cli'), configured: false, revision: 0, epoch: 0, maximum: 0, taper: 0 };
    expect(reviewQueueBadge(pull(2), progress)).toBeUndefined();
  });
  it('keeps confirmed closure independent of a replacement source snapshot', () => {
    const progress: ReviewProgressItem = { pull_number: 2, channels: [control('hosted', true), control('cli', true)] };
    const stale = currentNextReviews('review_snapshot_new', [pull(2)], value());
    expect(stale).toBeUndefined();
    expect(reviewQueueBadge(pull(2), progress, ['hosted', 'cli'])?.text).toBe('Review closed');
    expect(reviewQueueBadge(pull(2), undefined, ['hosted', 'cli'])).toBeUndefined();
    progress.channels[0] = control('hosted');
    expect(reviewQueueBadge(pull(2), progress, ['hosted', 'cli'])).toBeUndefined();
    expect(reviewChannelPosition(pull(2), 'review_snapshot_new', 'hosted', stale, progress)).toBeUndefined();
    const fresh = { ...value(), snapshot_id: 'review_snapshot_new' };
    expect(reviewChannelPosition(pull(2), 'review_snapshot_new', 'hosted', fresh, progress)?.text).toBe('Up next');
  });
  it('keeps closure from the PR lanes when the channel set could not be read', () => {
    const progress: ReviewProgressItem = { pull_number: 2, channels: [control('hosted', true), control('cli', true)] };
    expect(reviewQueueBadge(pull(2), progress)?.text).toBe('Review closed');
    expect(reviewQueueBadge(pull(2), { ...progress, pull_number: 3 })).toBeUndefined();
    progress.channels[1] = { ...control('cli'), configured: false, revision: 0, epoch: 0, maximum: 0, taper: 0 };
    expect(reviewQueueBadge(pull(2), progress)).toBeUndefined();
  });
  it('does not close an unbounded grant at its required zero placeholder', () => {
    const progress: ReviewProgressItem = {
      pull_number: 2,
      channels: [
        { ...control('hosted'), maximum_unbounded: true, maximum: 0, minimum: 3000, used: 2000 },
        control('cli', true),
      ],
    };
    expect(reviewQueueBadge(pull(2), progress)).toBeUndefined();
    progress.channels[0] = { ...progress.channels[0], tapered: true, minimum: 0 };
    expect(reviewQueueBadge(pull(2), progress)?.text).toBe('Review closed');
  });
  it('keeps service-derived local nextReviews when older merged rows are not loaded', () => {
    const v = value();
    v.channels = [
      { ...next('hosted', 3), state: 'held', reason: 'local_queue_position', queued_priority: priority(3) },
      { ...next('cli', 2), state: 'held', reason: 'local_queue_position', queued_priority: priority(2) },
    ];
    const pulls = [pull(2), pull(3), pull(4)];
    const progress: ReviewProgressItem[] = pulls.map((p) => ({
      pull_number: p.number,
      channels: [control('hosted', p.number === 2), control('cli')],
    }));
    const current = currentNextReviews(snapshot, pulls, v);
    expect(reviewQueueBadge(pull(2), progress[0])).toBeUndefined();
    expect(reviewQueueBadge(pull(3), progress[1])).toBeUndefined();
    expect(reviewQueueBadge(pull(4), progress[2])).toBeUndefined();
    expect(reviewChannelPosition(pull(2), snapshot, 'cli', current)?.text).toBe('Queue position');
    const unavailable = {
      ...v,
      channels: v.channels.map((c) => ({
        channel: c.channel,
        state: 'unknown' as const,
        reason: 'source_frame_unavailable',
      })),
    };
    expect(reviewChannelPosition(pull(3), snapshot, 'hosted', current, progress[1])?.text).toBe('Queue position');
    expect(reviewChannelPosition(pull(3), snapshot, 'hosted', unavailable, progress[1])).toBeUndefined();
    expect(reviewChannelPosition(pull(2), snapshot, 'cli', unavailable, progress[0])).toBeUndefined();
  });
  it('rejects another snapshot, changed source identity, retired lifecycle and unknown positions', () => {
    expectOpenReview(pull(2));
    const ready = value();
    expect(reviewChannelPosition(pull(2), snapshot, 'hosted', ready)?.text).toBe('Up next');
    expect(reviewChannelPosition(pull(2), 'other', 'hosted', ready)).toBeUndefined();
    const pushed = { ...pull(2), head_sha: 'c'.repeat(40) };
    expectOpenReview(pushed);
    expect(reviewChannelPosition(pushed, snapshot, 'hosted', ready)).toBeUndefined();
    const merged = { ...pull(2), state: 'merged' as const };
    expect(reviewChannelPosition(merged, snapshot, 'hosted', ready)).toBeUndefined();
    expect(reviewQueueBadge(merged)).toBeUndefined();
    expect(reviewQueueBadge(merged, { pull_number: 2, channels: [control('hosted', true)] })).toBeUndefined();
    const unknown = value();
    unknown.channels = unknown.channels.map((c) => ({
      channel: c.channel,
      state: 'unknown',
      reason: 'source_frame_unavailable',
    }));
    expectOpenReview(pull(4));
    expect(reviewChannelPosition(pull(4), snapshot, 'hosted', ready)).toMatchObject({ text: 'Queued', waitingOn: 2 });
    expect(reviewChannelPosition(pull(4), snapshot, 'hosted', unknown)).toBeUndefined();
  });
});

async function connected(): Promise<Api> {
  vi.stubGlobal('location', { origin: 'https://service.example' });
  const json = (body: unknown) =>
    new Response(JSON.stringify(body), { headers: { 'content-type': 'application/json' } });
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL) =>
      String(input).endsWith('/instance')
        ? json({ instance_id: 'instance_one' })
        : String(input).endsWith('/browser-session')
          ? json({
              session_id: 'a'.repeat(32),
              instance_id: 'instance_one',
              project_id: 'project_one',
              expires_at: new Date(Date.now() + 3600000).toISOString(),
              allow_writes: false,
              can_edit_presentation: false,
            })
          : json({ id: 'project_one', name: 'Project', github_repository_id: 123, repository: 'owner/repository' }),
    ),
  );
  const api = Api.resume('project_one', 'a'.repeat(32), 'instance_one');
  await api.connect();
  return api;
}
describe('bounded front response admission', () => {
  it('uses one local scoped cookie read with no provider or mutation route', async () => {
    const api = await connected();
    const read = vi.fn(
      async () => new Response(JSON.stringify(value()), { headers: { 'content-type': 'application/json' } }),
    );
    vi.stubGlobal('fetch', read);
    expect(await api.nextReviews()).toEqual(value());
    expect(read).toHaveBeenCalledTimes(1);
    const [url, init] = read.mock.calls[0] as unknown as [string, RequestInit];
    expect(url).toBe('https://service.example/api/v1/projects/project_one/reviews/next');
    expect(init.method ?? 'GET').toBe('GET');
    expect(new Headers(init.headers).has('authorization')).toBe(false);
    expect(new Headers(init.headers).has('x-fc-worker')).toBe(false);
    api.close();
  });
  it('accepts the display-specific fixes hold without adding response fields', async () => {
    const api = await connected(),
      v = value();
    v.channels = [{ ...next('hosted', 2), state: 'held', reason: 'review_fixes_pending' }];
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => new Response(JSON.stringify(v), { headers: { 'content-type': 'application/json' } })),
    );
    expect(await api.nextReviews()).toEqual(v);
    api.close();
  });
  it('admits a locally checked position without inventing provider observation time', async () => {
    const api = await connected();
    const local = value();
    local.channels = [
      { ...next('cli', 3), state: 'held', reason: 'local_queue_position', source_observed_at: undefined },
    ];
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => new Response(JSON.stringify(local), { headers: { 'content-type': 'application/json' } })),
    );
    expect(await api.nextReviews()).toEqual(local);
    api.close();
  });
  it.each([
    (v: Record<string, unknown>) => ({ ...v, project_id: 'another_project' }),
    (v: Record<string, unknown>) => ({ ...v, channels: [{ ...next('cli', 3), state: ['ready'] }] }),
  ])('refuses malformed or foreign front claims', async (change) => {
    const api = await connected();
    vi.stubGlobal(
      'fetch',
      vi.fn(
        async () =>
          new Response(JSON.stringify(change(value() as unknown as Record<string, unknown>)), {
            headers: { 'content-type': 'application/json' },
          }),
      ),
    );
    await expect(api.nextReviews()).rejects.toMatchObject({ code: 'invalid_response' });
    api.close();
  });
});

describe('independent queued priority during source failure', () => {
  const waiting = (): NextReviews => ({
    ...value(),
    channels: [
      {
        channel: 'hosted',
        state: 'unknown',
        reason: 'source_budget_exhausted',
        checked_at: time,
        source_progress: { verified_pull_count: 0, queue_pull_count: 4, next_unverified_pull_number: 1 },
        queued_priority: { pull_number: 2, head_sha: sha, base_sha: base, base_ref: 'main' },
      },
    ],
  });
  it('keeps priority visible without making a ready claim, including later queued work', () => {
    const v = waiting();
    expectOpenReview(pull(2));
    expect(reviewChannelPosition(pull(2), snapshot, 'hosted', v)).toMatchObject({
      text: 'Source unverified',
      description: expect.stringContaining('Check the current head and base'),
    });
    expectOpenReview(pull(3));
    expect(v.channels[0].state).toBe('unknown');
    expect(v.channels[0].pull_number).toBeUndefined();
    expect(reviewQueueBadge(pull(2), { pull_number: 2, channels: [control('hosted', true)] })?.text).toBe(
      'Review closed',
    );
    expect(reviewChannelPosition(pull(3), snapshot, 'hosted', v)?.text).toBe('Queued');
    const changed = currentNextReviews(snapshot, [{ ...pull(2), head_sha: 'c'.repeat(40) }], v);
    expect(changed?.channels[0]).toMatchObject({ state: 'unknown', reason: 'visible_source_changed' });
    expect(changed?.channels[0]?.queued_priority).toBeUndefined();
    expect(reviewChannelPosition(pull(3), snapshot, 'hosted', changed)).toBeUndefined();
    expect(reviewChannelPosition(pull(2), snapshot, 'hosted', changed)).toBeUndefined();
  });
  it('validates priority shape and accepts source diagnostics', async () => {
    const api = await connected();
    const v = waiting();
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => new Response(JSON.stringify(v), { headers: { 'content-type': 'application/json' } })),
    );
    expect(await api.nextReviews()).toEqual(v);
    v.channels[0].queued_priority!.pull_number = 1.5;
    await expect(api.nextReviews()).rejects.toMatchObject({ code: 'invalid_response' });
    api.close();
  });
});

it.each(['hosted', 'cli'] as const)(
  'shows stored queue position within idle later %s lanes without claiming admission',
  (channel) => {
    const v = value();
    v.channels = [{ ...next(channel, 2), queued_priority: priority(2) }];
    expect(reviewChannelPosition(pull(4), snapshot, channel, v)).toMatchObject({
      text: 'Queued',
      waitingOn: 2,
      description: expect.stringContaining('#2 is ready and takes the next'),
    });
    expect(reviewChannelPosition(pull(4), 'stale', channel, v)).toBeUndefined();
    v.channels[0] = { ...v.channels[0], state: 'held', reason: 'local_queue_position' };
    const unchecked = reviewChannelPosition(pull(4), snapshot, channel, v);
    expect(unchecked).toMatchObject({
      text: 'Queued',
      waitingOn: 2,
      description: expect.stringContaining('has not finished checking its source'),
    });
    expect(unchecked?.description).not.toContain('is ready');
    v.channels[0].queued_priority = undefined;
    expect(reviewChannelPosition(pull(4), snapshot, channel, v)).toBeUndefined();
    v.channels = [{ ...next(channel, 2), state: 'held', reason: 'predecessor_unfinished' }];
    expect(reviewChannelPosition(pull(2), snapshot, channel, v)?.text).toBe('Dependency hold');
  },
);

describe('unread Hosted review hold', () => {
  it('says the lane waits on an unread review even when another PR is the channel front', () => {
    // FireController #134: held for an unread review while #135 was the front.
    const progress: ReviewProgressItem = {
      pull_number: 1,
      channels: [{ ...control('hosted'), unread_reviews: true }, control('cli')],
    };
    expect(reviewChannelPosition(pull(1), snapshot, 'hosted', value(), progress)?.text).toBe('Couldn’t read');
    expect(reviewChannelPosition(pull(1), snapshot, 'cli', value(), progress)?.text).not.toBe('Couldn’t read');
  });
});

it('names the CLI quota wait and a busy CLI account instead of Up next', () => {
  const v = value();
  v.channels = [{ ...next('cli', 4), state: 'held', reason: 'cli_quota_wait', account_wait: 'quota' }];
  expect(reviewChannelPosition(pull(4), snapshot, 'cli', v)?.text).toBe('Quota wait');
  v.channels = [
    { ...next('cli', 4), state: 'held', reason: 'cli_lane_busy', account_wait: 'busy', busy_pull_number: 2 },
  ];
  expect(reviewChannelPosition(pull(4), snapshot, 'cli', v)).toMatchObject({ text: 'Queued', waitingOn: 2 });
  v.channels = [{ ...next('cli', 4), state: 'held', reason: 'cli_lane_busy', account_wait: 'busy' }];
  expect(reviewChannelPosition(pull(4), snapshot, 'cli', v)?.text).toBe('Waiting');
  // The account state reaches every CLI lane owing reviews, not only the front.
  const now = Date.parse('2026-12-06T10:00:00Z');
  v.channels = [
    {
      ...next('cli', 2),
      state: 'held',
      reason: 'review_evidence_pending',
      account_wait: 'quota',
      account_retry_at: '2026-12-06T10:35:00Z',
    },
  ];
  expect(reviewChannelPosition(pull(4), snapshot, 'cli', v, undefined, now)?.text).toBe('Quota wait · in 35m');
});

it.each([
  { state: 'unknown', reason: 'source_budget_exhausted' },
  { state: 'held', reason: 'local_queue_position' },
] as const)('shows the shared CLI account wait at an unchecked priority ($state)', (candidate) => {
  const v = value();
  const now = Date.parse('2026-12-06T10:00:00Z');
  v.channels = [
    {
      ...next('cli', 2),
      ...candidate,
      queued_priority: priority(2),
      account_wait: 'quota',
      account_retry_at: '2026-12-06T10:35:00Z',
    },
  ];
  expect(reviewChannelPosition(pull(2), snapshot, 'cli', v, undefined, now)?.text).toBe('Quota wait · in 35m');
  v.channels[0] = { ...v.channels[0], account_wait: 'busy', busy_pull_number: 1 };
  expect(reviewChannelPosition(pull(2), snapshot, 'cli', v)).toMatchObject({ text: 'Queued', waitingOn: 1 });
  expect(
    reviewChannelPosition(pull(2), snapshot, 'cli', v, { pull_number: 2, channels: [control('cli', true)] }),
  ).toBeUndefined();
  v.channels[0].file_limit_holds = [priority(2)];
  expect(reviewChannelPosition(pull(2), snapshot, 'cli', v)?.text).toBe('Too many files');
});

it('preserves a shared CLI account wait when the selected PR changes source', () => {
  const v = value();
  const now = Date.parse('2026-12-06T10:00:00Z');
  v.channels = [
    {
      ...next('cli', 3),
      queued_priority: priority(2),
      account_wait: 'quota',
      account_retry_at: '2026-12-06T10:35:00Z',
    },
  ];
  const visible = [pull(2), { ...pull(3), head_sha: 'c'.repeat(40) }, pull(4)];
  const current = currentNextReviews(snapshot, visible, v);
  expect(current?.channels[0]).toMatchObject({ state: 'unknown', queued_priority: priority(2) });
  expect(current?.channels[0].pull_number).toBeUndefined();
  expect(reviewChannelPosition(pull(4), snapshot, 'cli', current, undefined, now)?.text).toBe('Quota wait · in 35m');
  v.channels[0] = { ...v.channels[0], file_limit_holds: [priority(4)] };
  const changedPriority = currentNextReviews(snapshot, [{ ...pull(2), head_sha: 'c'.repeat(40) }, pull(3), pull(4)], v);
  expect(changedPriority?.channels[0]).toMatchObject({ state: 'unknown', file_limit_holds: [priority(4)] });
  expect(reviewChannelPosition(pull(3), snapshot, 'cli', changedPriority, undefined, now)?.text).toBe(
    'Quota wait · in 35m',
  );
  expect(reviewChannelPosition(pull(4), snapshot, 'cli', changedPriority)?.text).toBe('Too many files');
  v.channels[0] = { ...v.channels[0], file_limit_holds: undefined, account_wait: 'busy', busy_pull_number: 2 };
  expect(reviewChannelPosition(pull(4), snapshot, 'cli', currentNextReviews(snapshot, visible, v))).toMatchObject({
    text: 'Queued',
    waitingOn: 2,
  });
});
