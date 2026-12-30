import { afterEach, describe, expect, it, vi } from 'vitest';
import { renderToStaticMarkup } from './detail-markup.test-support';
import { MemoryRouter } from 'react-router';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import type { ReviewRoundProgress as WireRound } from './generated/api-types';
import { roundsStatusText } from './review-scheduling';
import { reviewChannelPosition, reviewQueueBadge, type ReviewQueueBadge } from './next-reviews';
import { ReviewRunsView, reviewRunPillStatus } from './review-workspace';
import { WorkspaceContext, type Session } from './workspace';
import type { ReviewAttemptSummary, ReviewRunSummary } from './types';
import {
  validRoundProgress,
  type HostedLaneHold,
  type ReviewProgressItem,
  type ReviewRoundProgress,
} from './review-progress';

const sizing = vi.hoisted(() => ({ capacity: 6 }));
vi.mock('./review-pill-capacity', () => ({
  useReviewPillCapacity: () => ({ ref: { current: null }, capacity: sizing.capacity, measured: true }),
}));
const archive = vi.hoisted(() => ({ items: [] as ReviewRunSummary[], hasMore: false, busy: false, error: undefined }));
vi.mock('./review-archive', async (original) => ({
  ...(await original<typeof import('./review-archive')>()),
  ReviewArchive: class {
    snapshot = () => archive;
    subscribe = () => () => {};
  },
}));
const head = 'a'.repeat(40),
  stamp = '2026-11-15T05:34:45Z';
const completed: ReviewRunSummary = {
  id: 'run',
  source: 'native-executor',
  source_run_id: 'evidence',
  pull_number: 78,
  channel: 'cli',
  head_sha: head,
  reviewer: 'coderabbit',
  scope: 'admitted comparison',
  coverage_limits: [],
  outcome: 'completed',
  complete: true,
  attributable: true,
  finalized: true,
  current_accepted: 1,
  current_pending_fixes: 0,
  found: 2,
  accepted: 1,
  routed: 0,
  fixed: 1,
  started_at: stamp,
  finished_at: '2026-11-15T05:42:08Z',
};
const attempt: ReviewAttemptSummary = {
  source_attempt_id: `review_attempt_${'a'.repeat(32)}`,
  channel: 'cli',
  head_sha: head,
  state: 'active',
  started_at: stamp,
  finished_at: '',
  duration_seconds: 0,
  source_run_id: 'evidence',
  trigger_id: '',
  provider_review_id: '',
};
const progress: ReviewRoundProgress = {
  channel: 'cli',
  configured: true,
  revision: 1,
  epoch: 1,
  closed: false,
  minimum: 0,
  maximum: 7,
  taper: 2,
  used: 1,
  dry: 0,
  tapered: false,
  pending: 0,
  pending_execution: 0,
  pending_adjudication: 0,
};
const countdownClock = Date.parse('2026-11-15T06:00:00Z');
function freezeCountdownClock() {
  vi.useFakeTimers({ toFake: ['Date'] });
  vi.setSystemTime(countdownClock);
}
afterEach(() => {
  if (vi.isFakeTimers()) vi.useRealTimers();
  archive.items = [];
  sizing.capacity = 6;
});
function markup(
  runs: ReviewRunSummary[],
  attempts: ReviewAttemptSummary[] = [],
  channelProgress?: ReviewRoundProgress,
  position?: { text: string; description?: string; waitingOn?: number },
  hostedLaneHold?: HostedLaneHold,
  pauseReason?: string,
  hostedCooldownUntil?: string,
  hostedCooldownChatLimit?: boolean,
) {
  archive.items = runs;
  const client = new QueryClient();
  const session = { api: { reviewRuns: vi.fn() }, controller: new AbortController() } as unknown as Session;
  try {
    return renderToStaticMarkup(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <WorkspaceContext.Provider
            value={{
              session,
              key: ['fixture'],
              home: '/projects/project',
              fail: () => {},
            }}
          >
            <ReviewRunsView
              pauseReason={pauseReason}
              positions={position ? { cli: position, hosted: position } : undefined}
              number={78}
              snapshot="snapshot"
              head={head}
              attempts={attempts}
              recentRuns={runs}
              expected={runs.length}
              channelTotals={{
                cli: runs.filter((x) => x.complete && x.channel === 'cli').length,
                hosted: runs.filter((x) => x.complete && x.channel === 'hosted').length,
                manual: 0,
                subagent: 0,
              }}
              progress={
                channelProgress
                  ? ({
                      pull_number: 78,
                      channels: [channelProgress],
                      hostedLaneHold,
                      hostedCooldownUntil,
                      hostedCooldownChatLimit,
                    } as ReviewProgressItem)
                  : undefined
              }
            />
          </WorkspaceContext.Provider>
        </QueryClientProvider>
      </MemoryRouter>,
    );
  } finally {
    client.clear();
  }
}
it('shows a PR pause in both lanes while retaining an issued review', () => {
  const hosted = {
    ...attempt,
    channel: 'hosted' as const,
    state: 'held' as const,
    reason: 'hosted_allowance_unproven',
    finished_at: stamp,
    source_run_id: '',
  };
  const cli = { ...attempt, source_run_id: '' };
  const activity_evidence = {
    attempt_id: cli.source_attempt_id,
    head_sha: head,
    observed_at: stamp,
    kind: 'cli_process_spawned' as const,
    process_started_at: stamp,
  };
  const html = markup([], [hosted, cli], { ...progress, activity_evidence }, undefined, undefined, 'Wait for Ben.');
  expect(html).toContain('hosted execution: Paused');
  expect(html).toContain('cli execution: Paused');
  expect(html).toContain('Wait for Ben.');
  expect(html).toContain('review-pill-status">Running');
  expect(html).not.toContain('Quota check failed');
});

describe('three-line review state pills', () => {
  it('shows counts, each captured result status, then age', () => {
    const html = markup([completed]);
    expect(html).toMatch(
      /<strong>2\/1\/0<\/strong><span class="review-pill-status">Finished<\/span><time[^>]*>[\s\S]*?<\/time>/u,
    );
    expect(reviewRunPillStatus({ ...completed, fixed: 0, current_pending_fixes: 1 })).toBe('Fixes pending');
    expect(reviewRunPillStatus({ ...completed, finalized: false })).toBe('Needs adjudication');
    expect(reviewRunPillStatus({ ...completed, finalized: false }, true)).toBe('Closed with PR');
    expect(reviewRunPillStatus({ ...completed, attributable: false })).toBe('Incomplete');
  });
  it('does not show a review with unread findings as an ordinary finished run', () => {
    const missing = { ...completed, missing_findings: true };
    expect(reviewRunPillStatus(missing)).toBe('Incomplete');
    expect(reviewRunPillStatus({ ...missing, current_pending_fixes: 1 })).toBe('Fixes pending');
    expect(reviewRunPillStatus(missing, true)).toBe('Finished');
    const html = markup([missing]);
    expect(html).toContain('review-pill-status">Incomplete');
    expect(html).toContain('Some CodeRabbit findings could not be read');
  });
  it('keeps confirmed running counts, elapsed time and status as distinct lines', () => {
    const evidence = {
      attempt_id: attempt.source_attempt_id,
      head_sha: head,
      observed_at: stamp,
      kind: 'cli_process_spawned' as const,
      process_started_at: stamp,
    };
    const html = markup([], [{ ...attempt, source_run_id: '' }], { ...progress, activity_evidence: evidence });
    expect(html).toMatch(
      /<strong>\?\/\?\/\?<\/strong><span class="review-pill-status">Running<\/span><time[^>]*>[\s\S]*?<\/time>/u,
    );
    expect(html).not.toContain('?/?/?Running');
  });
  it('keeps real partial-case semantics without completed credit', () => {
    const partial = {
      ...completed,
      outcome: 'failed' as const,
      complete: false,
      attributable: false,
      finalized: false,
      found: 15,
      accepted: 0,
      fixed: 0,
      retained_undecided: 15,
    };
    const html = markup(
      [partial],
      [{ ...attempt, state: 'failed', finished_at: partial.finished_at, reason: 'coverage_incomplete' }],
      { ...progress, retained_adjudication_pending: true },
    );
    expect(html).toContain('<strong>15/?/?</strong>');
    expect(html).toContain('>Adjudicating</span>');
    expect(html).not.toContain('aria-label="cli current review state"');
    expect(html).toContain('No completed round');
    expect(html).not.toContain('>Finished</span>');
    expect(html).not.toContain('review-pill-zero');
    expect(
      markup([{ ...partial, finalized: true, retained_undecided: 0, accepted: 3, current_accepted: 3, routed: 2 }]),
    ).toContain('<strong>15/3/2</strong>');
  });
  it('separates an unsettled returned partial result from failed-attempt attention', () => {
    const partial = {
      ...completed,
      found: 3,
      accepted: 1,
      routed: 0,
      fixed: 0,
      retained_undecided: 1,
      outcome: 'failed' as const,
      complete: false,
      attributable: false,
      finalized: false,
    };
    const html = markup(
      [partial],
      [{ ...attempt, state: 'failed', finished_at: partial.finished_at, reason: 'capture_retained' }],
    );
    expect(html).toContain('>Adjudicating</span>');
    // No round progress to show, so the stop stays the label with its detail on tap.
    expect(html).toContain('aria-label="cli current review state"');
    expect(html).toContain('>Last stop · Capture retained<');
    expect(html).toContain('0 runs');
    expect(html).not.toContain('review-pill-running');
    const compact = markup(
      [{ ...partial, retained_undecided: undefined }],
      [{ ...attempt, state: 'failed', finished_at: partial.finished_at, reason: 'capture_retained' }],
    );
    expect(compact).toContain('review-pill-status">Status unknown</span>');
    expect(compact).not.toContain('Adjudication unknown');
    expect(compact).not.toContain('Partial · Needs adjudication');
  });
  it('never lets a stale completion replace an active attempt with matching source identity', () => {
    const html = markup([completed], [attempt], { ...progress, closed: true, pending: 1, pending_execution: 1 });
    expect(html).toContain('review-pill-status">Confirming<');
    expect(html).not.toContain('>Closed</span>');
  });
  it('shows the retained active record without a live pill when current execution is empty', () => {
    const html = markup([], [attempt], progress);
    expect(html).toContain('Retained attempt');
    expect(html).toContain('Current lane readback reports no pending execution');
    expect(html).not.toContain('review-pill-running');
    expect(html).not.toContain('<strong>?/?/?</strong>');
  });
  it('keeps waiting and uncertain states as lane text without invented review pills', () => {
    const wait = markup([], [], { ...progress, wait: { paused: true } });
    expect(wait).toMatch(/review-lane-current-state[\s\S]*?Paused/u);
    expect(wait).not.toContain('<strong>?/?/?</strong>');
    expect(wait).toContain('review-lane-current-state');
    const uncertain = markup([completed], [{ ...attempt, state: 'uncertain' }], progress);
    expect(uncertain).toMatch(/review-lane-current-state[\s\S]*?Check attempt/u);
    expect(uncertain).toContain('review-lane-current-state');
  });
});

describe("lane header for the current round's fixes", () => {
  it('keeps a final Hosted round visibly unfinished without suggesting a new run', () => {
    const run = { ...completed, channel: 'hosted' as const, current_pending_fixes: 3 };
    const capped = { ...progress, channel: 'hosted' as const, used: 11, maximum: 11 };
    const pending = markup([run], [], capped);
    expect(pending).toContain('>3 fixes due</span>');
    expect(pending).toContain('No more reviews');
    expect(pending).not.toContain('>Rounds used up</span>');
    expect(pending).toContain('review-pill-status">Fixes due');
    const settled = markup([{ ...run, current_pending_fixes: 0 }], [], capped);
    expect(settled).toContain('Rounds used up');
    expect(settled).not.toContain('No more reviews');
    expect(settled).not.toContain('3 fixes due');
  });

  it('shows the CLI run count once, then restores the wait when the fixes are recorded', () => {
    const run = { ...completed, current_pending_fixes: 2 };
    const available = { ...progress, used: 16, maximum: 17 };
    const position = { text: 'Dependency hold', waitingOn: 3434 };
    const pending = markup([run], [], available, position);
    expect(pending).toContain('>2 fixes due</span>');
    expect(pending.match(/>1 more review/gu)).toHaveLength(1);
    // One run left cannot reach the 2-review clean streak, so it stays hidden.
    expect(pending).not.toContain('Clean streak');
    expect(pending.split('aria-label="CLI CodeRabbit"')[1]).not.toContain('#3434');
    const settled = markup([{ ...run, current_pending_fixes: 0 }], [], available, position);
    expect(settled.split('aria-label="CLI CodeRabbit"')[1]).toContain('#3434');
    expect(settled).not.toContain('2 fixes due');
  });

  it('does not promote a different head or hide a running attempt', () => {
    const run = { ...completed, current_pending_fixes: 2 };
    expect(markup([{ ...run, head_sha: 'b'.repeat(40) }], [], progress)).not.toContain('>2 fixes due</span>');
    expect(markup([run], [attempt], { ...progress, pending: 1, pending_execution: 1 })).not.toContain(
      '>2 fixes due</span>',
    );
    expect(markup([run], [], progress, undefined, undefined, 'Paused for review')).not.toContain('>2 fixes due</span>');
  });
});

describe('aggregate channel holds do not relabel a clean result', () => {
  it.each([{ pending_adjudication: 1, pending: 1 }, { fixes_pending: true }])(
    'keeps latest clean result finished while older work stays outstanding: %j',
    (gate) => {
      const older = { ...completed, id: 'older', source_run_id: 'older', fixed: 0, current_pending_fixes: 1 };
      const html = markup(
        [older, completed],
        [{ ...attempt, state: 'completed', finished_at: completed.finished_at }],
        { ...progress, ...gate },
      );
      const latest = html.split('aria-label="Open cli run evidence:')[1].split('</a>')[0];
      expect(latest).toContain('review-pill-status">Finished');
      expect(latest).not.toContain('review-pill-status">Fixes due · 1<');
      expect(latest).not.toContain('review-pill-status">Needs adjudication');
      // The lane's bar names the owed work; the clean card stays as it was.
      expect(html).toMatch(/review-lane-state-waiting[\s\S]*(?:1 review to adjudicate|Fixes due)/u);
      expect(html.match(/review-pill-status">Fixes due/gu)).toHaveLength(1);
    },
  );
});

describe('adjudication indicator age', () => {
  it.each(['cli', 'hosted'] as const)(
    'uses the exact returned %s review start, not preparation or finish',
    (channel) => {
      const run = { ...completed, channel, finalized: false, display_start_at: '2026-11-15T05:35:00Z' };
      const html = markup([run], [{ ...attempt, channel, state: 'completed', finished_at: run.finished_at }], {
        ...progress,
        channel,
        pending: 1,
        pending_adjudication: 1,
      });
      expect(html).not.toContain(`aria-label="${channel} current review state"`);
      const indicator = html.split(`aria-label="Open ${channel} run evidence:`)[1].split('</a>')[0];
      expect(indicator).toContain('<span class="review-pill-status">Adjudicating</span>');
      expect(indicator).toContain('dateTime="2026-11-15T05:35:00Z"');
      expect(indicator).not.toContain(`dateTime="${stamp}"`);
      expect(indicator).not.toContain(`dateTime="${run.finished_at}"`);
    },
  );
  it('keeps the retained partial start on its real review, not the lane indicator', () => {
    const run = {
      ...completed,
      outcome: 'failed' as const,
      complete: false,
      attributable: false,
      finalized: false,
      retained_undecided: 1,
    };
    const html = markup([run], [{ ...attempt, state: 'failed', finished_at: run.finished_at }], {
      ...progress,
      retained_adjudication_pending: true,
    });
    expect(html).not.toContain('aria-label="cli current review state"');
    expect(html.split('aria-label="Open cli run evidence:')[1]).toContain(`dateTime="${stamp}"`);
  });
  it.each(['different-run', 'different-head', 'settled', 'active'])(
    'does not invent an adjudication start for %s',
    (scenario) => {
      const run = { ...completed, finalized: scenario === 'settled' };
      const a: ReviewAttemptSummary = {
        ...attempt,
        state: scenario === 'active' ? 'active' : 'completed',
        finished_at: scenario === 'active' ? '' : run.finished_at,
        source_run_id: scenario === 'different-run' ? 'unrelated' : run.source_run_id,
        head_sha: scenario === 'different-head' ? 'b'.repeat(40) : head,
      };
      const html = markup([run], [a], { ...progress, pending: 1, pending_adjudication: 1 });
      const indicator = html.split('aria-label="cli current review state"')[1]?.split('</h4>')[0];
      expect(indicator).toBeUndefined();
    },
  );
});

describe('complete persisted current-state mapping in both review lanes', () => {
  for (const channel of ['cli', 'hosted'] as const) {
    for (const withCompleted of [false, true]) {
      const cases: [string, Partial<ReviewRoundProgress>][] = [
        ['Queued', { pending: 1, pending_execution: 1 }],
        ['Needs adjudication', { pending: 1, pending_adjudication: 1 }],
        ['Fixes pending', { fixes_pending: true }],
        ['Closed', { closed: true }],
        ['Cap reached', { used: 7 }],
        ['Retained taper stop', { tapered: true }],
      ];
      it.each(cases)(
        `${channel} current %s uses the correct lane presentation with completed=${withCompleted}`,
        (label, changes) => {
          const runs = withCompleted ? [{ ...completed, channel }] : [];
          const attempts = withCompleted
            ? [{ ...attempt, channel, state: 'completed' as const, finished_at: completed.finished_at }]
            : [];
          const html = markup(runs, attempts, { ...progress, channel, ...changes });
          const current = html.split(`aria-label="${channel} current review state"`)[1]?.split('</span></div>')[0];
          if (label === 'Retained taper stop') {
            expect(current).toBeUndefined();
            expect(html).toContain('Retained taper stop');
            expect(html).not.toContain('Clean streak met');
          } else if (label === 'Closed' || label === 'Cap reached') {
            expect(current).toBeUndefined();
            expect(html).toMatch(/Closed manually|Rounds used up|Clean streak met/u);
          } else if (label === 'Needs adjudication') {
            expect(current).toBeUndefined();
            expect(html).toContain('1 review to adjudicate');
          } else if (label === 'Fixes pending') {
            expect(current).toContain('Fixes due');
          } else {
            expect(current).toBeDefined();
            expect(html).toContain('review-lane-current-state');
            expect(current).not.toContain('<strong>?/?/?</strong>');
            expect(current).toContain(label);
          }
          if (withCompleted) expect(html).toContain('review-pill-status">Finished');
        },
      );
    }
    it(`${channel} retains real execution ahead of stale completed/capped state`, () => {
      const active = { ...attempt, channel, trigger_id: channel === 'hosted' ? '42' : '' };
      const base = { attempt_id: active.source_attempt_id, head_sha: head, observed_at: stamp };
      const activity_evidence =
        channel === 'cli'
          ? { ...base, kind: 'cli_process_spawned' as const, process_started_at: stamp }
          : {
              ...base,
              kind: 'hosted_processing_observed' as const,
              trigger_id: '42',
              comment_updated_at: stamp,
              source_comment_id: 42,
              provider_run_id: '11111111-2222-4333-8444-555555555555',
            };
      const html = markup([{ ...completed, channel }], [active], {
        ...progress,
        channel,
        closed: true,
        used: 7,
        activity_evidence,
      });
      expect(html).toContain('review-pill-running');
      expect(html).toContain('review-pill-status">Running');
      expect(html).not.toContain(`aria-label="${channel} current review state"`);
    });
    it(`${channel} shows its retained provider wait despite older completed results`, () => {
      const wait = {
        paused: false,
        baseline_attempt_id: attempt.source_attempt_id,
        retry_not_before: '2099-01-01T00:00:00Z',
      };
      const html = markup(
        [{ ...completed, channel }],
        [{ ...attempt, channel, state: 'completed', finished_at: completed.finished_at }],
        { ...progress, channel, wait },
      );
      expect(html).toContain(`aria-label="${channel} current review state"`);
      expect(html).toContain(channel === 'cli' ? 'Quota wait' : 'Rate limit · retry in ');
      expect(html).toContain('review-pill-status">Finished');
      if (channel === 'hosted') {
        const held = {
          ...attempt,
          channel,
          state: 'held' as const,
          reason: 'hosted_allowance_unproven',
          finished_at: completed.finished_at,
          trigger_id: '',
          source_run_id: '',
        };
        const old = markup([{ ...completed, channel }], [held], { ...progress, channel });
        expect(old).toContain('Quota check failed');
        expect(old).not.toContain('Check attempt');
        const observed = markup([{ ...completed, channel }], [held], { ...progress, channel, wait });
        expect(observed).toContain('Rate limit · retry in ');
        expect(observed).not.toContain('Quota check failed');
      }
    });
  }
});

it.each(['cli', 'hosted'] as const)(
  'keeps persisted results and dependency holds inside %s pills, not PR facts',
  (channel) => {
    for (const [label, shown] of [
      ['Results pending', 'Routed findings'],
      ['Dependency hold', 'Waiting'],
    ]) {
      for (const runs of [[], [{ ...completed, channel }]]) {
        const html = markup(runs, [], { ...progress, channel }, { text: label });
        const lane = html.split(`aria-label="${channel} current review state"`)[1];
        expect(html).toContain('review-lane-current-state');
        expect(lane).not.toContain('<strong>?/?/?</strong>');
        expect(lane).toContain(`>${shown}<`);
        expect(html).not.toContain('review-pull-facts');
      }
    }
  },
);

describe('terminal channel state stays in lane progress', () => {
  it.each([{ closed: true }, { used: 7 }, { tapered: true, dry: 2 }])(
    'does not add a redundant terminal pill: %j',
    (terminal) => {
      const html = markup([completed], [], { ...progress, ...terminal });
      expect(html).toMatch(/Closed manually|Rounds used up|Clean streak met/u);
      expect(html).not.toContain('aria-label="cli current review state"');
      expect(html).not.toMatch(/>Closed<|>Cap reached</u);
      expect(html).toMatch(/review-pill-status">Finished<\/span><time/u);
    },
  );
  it.each(['hosted', 'cli'] as const)('hides the old %s countdown after closure', (channel) => {
    const wait = {
      paused: false,
      baseline_attempt_id: attempt.source_attempt_id,
      retry_not_before: '2099-01-01T00:00:00Z',
    };
    const html = markup([{ ...completed, channel }], [], {
      ...progress,
      channel,
      closed: true,
      wait,
      pending: 1,
      pending_execution: 1,
    });
    expect(html).toMatch(/Closed manually|Rounds used up|Clean streak met/u);
    expect(html).toContain('review-pill-status">Finished');
    expect(html).not.toContain(`aria-label="${channel} current review state"`);
    expect(html).not.toMatch(/Rate limit · retry in |Quota wait/u);
  });
  it('preserves actionable pending adjudication despite closed rounds', () => {
    const html = markup([completed], [], { ...progress, closed: true, pending: 1, pending_adjudication: 1 });
    expect(html).not.toContain('aria-label="cli current review state"');
    expect(html).toContain('1 review to adjudicate');
  });
});

it('shows multiple reviews to adjudicate without implying a finding count', () => {
  const run = { ...completed, finalized: false };
  const html = markup([run], [{ ...attempt, state: 'completed', finished_at: run.finished_at }], {
    ...progress,
    pending: 2,
    pending_adjudication: 2,
  });
  expect(html).not.toContain('aria-label="cli current review state"');
  expect(html).toContain('<span class="review-pill-status">Adjudicating</span>');
  expect(html).toContain('2 reviews to adjudicate');
});

describe('lane state never displaces actual review history', () => {
  it.each([1, 2, 4, 6, 8, 12])('fills %i measured slots (six fixed slots once five fit)', (capacity) => {
    sizing.capacity = capacity;
    const runs = Array.from({ length: 12 }, (_, i) => ({ ...completed, id: `run-${i}`, source_run_id: `source-${i}` }));
    for (const state of [
      { wait: { paused: true } },
      { closed: true },
      { used: 7 },
      { pending: 1, pending_adjudication: 1 },
    ]) {
      const html = markup(runs, [], { ...progress, ...state });
      expect([...html.matchAll(/aria-label="Open cli run /gu)]).toHaveLength(capacity >= 5 ? 6 : capacity);
      expect(html).not.toContain('review-pill-current');
      expect(html).not.toContain('<strong>?/?/?</strong>');
    }
  });
});

describe('honest review-start labels', () => {
  it.each([undefined, '2026-11-15T05:35:00Z'])(
    'marks existing Hosted start proxy as assumed without changing its timestamp',
    (display_start_at) => {
      const run = { ...completed, channel: 'hosted' as const, display_start_at };
      const html = markup([run], [], { ...progress, channel: 'hosted' });
      const label = display_start_at ? 'Assumed start (CodeRabbit activity seen)' : 'Assumed start (review requested)';
      expect(html).toContain(label);
      expect(html).toContain(`dateTime="${display_start_at || stamp}" title="${label}: `);
      expect(html).not.toContain(`dateTime="${run.finished_at}"`);
    },
  );
  it('does not label proven CLI process start as assumed', () => {
    const html = markup([{ ...completed, display_start_at: '2026-11-15T05:35:00Z' }]);
    expect(html).toContain('title="Started: ');
    expect(html).not.toContain('Assumed start');
  });
  it('uses publication age when the returned Hosted findings have no start evidence', () => {
    const run = {
      ...completed,
      source: 'github-hosted-observer',
      channel: 'hosted' as const,
      started_at: completed.finished_at,
      finalized: false,
    };
    const html = markup([run]);
    expect(html).toContain('>Adjudicating</span>');
    expect(html).toContain('Start time unknown');
    expect(html).toContain(`dateTime="${run.finished_at}" title="Published (start unknown): `);
    expect(html).not.toContain('Assumed start');
    const requested = '2026-11-15T05:34:00Z';
    const matched = markup([{ ...run, display_request_at: requested }]);
    expect(matched).toContain(`dateTime="${requested}" title="Assumed start (review requested): `);
    expect(matched).not.toContain(`dateTime="${run.finished_at}"`);
    const observed = '2026-11-15T05:35:00Z';
    const started = markup([{ ...run, display_request_at: requested, display_start_at: observed }]);
    expect(started).toContain(`dateTime="${observed}" title="Assumed start (CodeRabbit activity seen): `);
  });
  it('uses an explicitly labeled finish fallback and shows a dash if both times are missing', () => {
    const run = { ...completed, started_at: '' };
    const finished = markup([run]);
    expect(finished).toContain(`dateTime="${run.finished_at}" title="Finished (start unknown): `);
    const undated = markup([{ ...run, finished_at: '' }]);
    expect(undated).toContain('Start time unknown');
    expect(undated).not.toContain('<time');
  });
});

describe('current finding obligations remain distinct from frozen counts', () => {
  it.each(['native-executor', 'github-hosted-observer', 'worker-subagent', 'imported'])(
    'uses proven current dispositions for %s',
    (source) => {
      const corrected = {
        ...completed,
        source,
        found: 3,
        accepted: 3,
        fixed: 2,
        current_accepted: 2,
        current_pending_fixes: 0,
      };
      const html = markup([corrected]);
      // The round shows the current accepted count; the capture count is a detail.
      expect(html).toContain('<strong>3/2/0</strong>');
      expect(html).toContain('review-pill-status">Finished</span>');
      expect(html).toContain('2 currently accepted; 0 fixes pending.');
      if (source !== 'github-hosted-observer') expect(html).toContain(`dateTime="${stamp}"`);
      else expect(html).toContain('Start time unknown');
      expect(reviewRunPillStatus({ ...corrected, current_accepted: 3, current_pending_fixes: 1 })).toBe(
        'Fixes pending',
      );
    },
  );
  it('never derives completion or pending from frozen subtraction when current inventory is absent', () => {
    for (const fixed of [0, 1, 2]) {
      const unknown = { ...completed, fixed, current_accepted: undefined, current_pending_fixes: undefined };
      expect(reviewRunPillStatus(unknown)).toBe('Reviewed');
      expect(markup([unknown])).toContain('Current fix inventory unavailable.');
      expect(markup([unknown])).not.toContain('Fix status unknown');
    }
  });
  it('keeps partial retained adjudication and fix obligations without completed credit', () => {
    const partial = {
      ...completed,
      outcome: 'failed' as const,
      complete: false,
      attributable: false,
      finalized: false,
      retained_undecided: 0,
      accepted: 3,
      current_accepted: 2,
      current_pending_fixes: 0,
    };
    expect(reviewRunPillStatus(partial)).toBe('Finished');
    expect(reviewRunPillStatus({ ...partial, current_pending_fixes: 1 })).toBe('Fixes pending');
    expect(reviewRunPillStatus({ ...partial, retained_undecided: 1 })).toBe('Needs adjudication');
    expect(reviewRunPillStatus({ ...partial, current_pending_fixes: undefined })).toBe('Reviewed');
    const fixes = markup(
      [{ ...partial, found: 17, accepted: 13, current_accepted: 13, current_pending_fixes: 13 }],
      [],
      {
        ...progress,
        fixes_pending: true,
      },
    );
    expect(fixes).not.toContain('aria-label="cli current review state"');
    expect(fixes).toContain('review-pill-partial');
    expect(fixes).toContain('<strong>17/13/0</strong><span class="review-pill-status">Fixes due · 13</span>');
  });
});

it('does not celebrate frozen zero acceptance after a current acceptance becomes pending', () => {
  const zero = { ...completed, accepted: 0, fixed: 0, current_accepted: 0, current_pending_fixes: 0 };
  expect(markup([zero])).toContain('review-pill-zero');
  const pending = { ...zero, current_accepted: 1, current_pending_fixes: 1 };
  expect(markup([pending])).toContain('review-pill-status">Fixes due · 1<');
  expect(markup([pending])).not.toContain('review-pill-zero');
  expect(markup([{ ...zero, current_accepted: undefined, current_pending_fixes: undefined }])).not.toContain(
    'review-pill-zero',
  );
});

it('preserves a proven uncertain review as one partial pill with its original start and tap details', () => {
  const start = '2026-11-15T05:35:10Z';
  const signal = {
    attempt_id: attempt.source_attempt_id,
    head_sha: head,
    observed_at: start,
    kind: 'cli_process_spawned' as const,
    process_started_at: start,
  };
  const uncertain = { ...attempt, state: 'uncertain' as const, source_run_id: '', reason: 'capture_retention_failed' };
  const html = markup([], [uncertain], { ...progress, closed: true, activity_evidence: signal });
  expect(html).toMatch(
    /<strong>\?\/\?\/\?<\/strong><span class="review-pill-status">Needs attention<\/span><time[^>]*dateTime="2026-11-15T05:35:10Z"/u,
  );
  expect(html).toContain('review-pill-partial');
  expect(html).toContain('popoverTarget=');
  expect(html).toContain('popover="auto"');
  expect(html).toContain('The review result could not be retained');
  expect(html).not.toContain('aria-label="cli current review state"');
  expect(html).not.toContain('review-pill-running');
  expect(html).toContain('0 runs');
  expect(html).not.toContain(`dateTime="${stamp}"`);
  for (const wrong of [
    { ...signal, attempt_id: 'review_attempt_other' },
    { ...signal, head_sha: 'f'.repeat(40) },
  ]) {
    // An unmatched signal never lends its start time; the unfinished
    // attempt still keeps its own pill.
    const unmatched = markup([], [uncertain], { ...progress, activity_evidence: wrong });
    expect(unmatched).toContain('review-pill-partial');
    expect(unmatched).not.toContain('dateTime="2026-11-15T05:35:10Z"');
  }
  expect(markup([], [uncertain], progress)).not.toContain('dateTime="2026-11-15T05:35:10Z"');
});

it('keeps a pill for every started attempt, even without a lane hold or with the round closed', () => {
  const pending = {
    ...attempt,
    channel: 'hosted' as const,
    source_run_id: '',
    trigger_id: '42',
    state: 'uncertain' as const,
    reason: 'hosted_observation_pending',
  };
  const preparing = { ...attempt, channel: 'hosted' as const, source_run_id: '', state: 'preparing' as const };
  const current = { ...progress, channel: 'hosted' as const };
  const prepared = { ...preparing, state: 'prepared' as const };
  for (const unfinished of [pending, prepared])
    for (const channelProgress of [current, { ...current, closed: true }]) {
      const html = markup([], [unfinished], channelProgress);
      expect(html).toMatch(
        /<strong>\?\/\?\/\?<\/strong><span class="review-pill-status">(Requested|Sending|Needs attention)/u,
      );
    }
  // The limit check has requested nothing: a stable lane badge, never a pill
  // that appears and then vanishes when the check finds a rate limit.
  for (const channelProgress of [current, { ...current, closed: true }, { ...current, pending_execution: 1 }]) {
    const html = markup([], [preparing], channelProgress);
    expect(html).not.toContain('<strong>?/?/?</strong>');
    expect(html).toContain('>Checking limits</span>');
    expect(html).not.toContain('awaiting review result');
  }
  const failed = { ...preparing, state: 'failed' as const, finished_at: stamp, reason: 'review_round_closed' };
  expect(markup([], [failed], { ...current, closed: true })).not.toContain('<strong>?/?/?</strong>');
});

it('keeps a verified Hosted request visible while scheduled observation takes over', () => {
  const requested = { ...attempt, channel: 'hosted' as const, source_run_id: '', trigger_id: '42' };
  const pending = { ...requested, state: 'uncertain' as const, reason: 'hosted_observation_pending' };
  const current = { ...progress, channel: 'hosted' as const, pending: 1, pending_execution: 1 };
  const render = (
    holder: ReviewAttemptSummary,
    activity_evidence?: ReviewRoundProgress['activity_evidence'],
    submission_evidence?: ReviewRoundProgress['submission_evidence'],
  ) =>
    markup([], [requested], { ...current, activity_evidence, submission_evidence }, undefined, {
      pull_number: 78,
      attempt: holder,
    });
  const processing = {
    kind: 'hosted_processing_observed' as const,
    attempt_id: requested.source_attempt_id,
    head_sha: head,
    trigger_id: '42',
    observed_at: stamp,
    comment_updated_at: stamp,
    source_comment_id: 43,
    provider_run_id: '11111111-2222-4333-8444-555555555555',
  };
  for (const html of [render(requested), render(pending), render(pending, { ...processing, trigger_id: '43' })]) {
    expect(html).toContain('review-pill-status">Requested');
    expect(html).toContain('title="Start time unknown">—');
    expect(html).not.toMatch(/Needs attention|Check attempt|review-pill-status">Running/u);
  }
  const submission = {
    attempt_id: requested.source_attempt_id,
    head_sha: head,
    trigger_id: '42',
    submitted_at: '2026-11-15T05:34:52Z',
  };
  const clock = vi.spyOn(Date, 'now').mockReturnValue(Date.parse(stamp) + 60_000);
  for (const holder of [requested, pending]) {
    const html = render(holder, undefined, submission);
    expect(html).toMatch(
      /review-pill-status">Requested<\/span><time[^>]*dateTime="2026-11-15T05:34:52Z"[^>]*title="Requested: /u,
    );
  }
  for (const wrong of [
    { ...submission, attempt_id: `review_attempt_${'b'.repeat(32)}` },
    { ...submission, head_sha: 'b'.repeat(40) },
    { ...submission, trigger_id: '43' },
  ]) {
    expect(render(requested, undefined, wrong)).toContain('title="Start time unknown">—');
  }
  expect(markup([], [pending], current)).toContain('review-pill-status">Requested<');
  expect(render(pending, processing)).toContain('review-pill-status">Running');
  clock.mockReturnValue(Date.parse(submission.submitted_at) + 45 * 60_000);
  for (const html of [render(requested, undefined, submission), render(pending, processing)]) {
    expect(html).toContain('review-pill-status">Waiting<');
    expect(html).toContain('No result is verified.');
    expect(html).not.toContain('review-pill-status">Running');
    expect(html).not.toContain('Estimated start');
  }
  expect(render(pending, { ...processing, trigger_id: '43' })).toContain('review-pill-status">Requested');
  clock.mockReturnValue(Date.parse(stamp) + 60_000);
  const observedAt = '2026-11-15T05:35:11Z';
  const running = render(pending, { ...processing, observed_at: observedAt }, submission);
  expect(running).toContain(
    '<span class="review-lane-state-label review-progress-state"><span>1 awaiting review result</span></span>',
  );
  expect(running).toContain('1 to 5 more after this · Clean streak 0/2');
  expect(running).toContain(`dateTime="${observedAt}" title="Assumed start (CodeRabbit activity seen): `);
  expect(running).not.toContain(`dateTime="${submission.submitted_at}"`);
  expect(render({ ...pending, reason: 'trigger_post_unproven' })).toContain('review-pill-status">Needs attention');
  expect(render({ ...pending, trigger_id: '' })).toContain('review-pill-status">Needs attention');
  clock.mockRestore();
});

it('keeps hosted uncertain evidence matched to its trigger and replaces it with its exact result', () => {
  const signal = {
    attempt_id: attempt.source_attempt_id,
    head_sha: head,
    observed_at: stamp,
    kind: 'hosted_processing_observed' as const,
    comment_updated_at: stamp,
    source_comment_id: 12,
    provider_run_id: '11111111-2222-4333-8444-555555555555',
    trigger_id: '42',
  };
  const uncertain = {
    ...attempt,
    channel: 'hosted' as const,
    state: 'uncertain' as const,
    source_run_id: '',
    trigger_id: '42',
    reason: 'hosted_finished_inventory_unproven',
  };
  const current = { ...progress, channel: 'hosted' as const, activity_evidence: signal };
  const html = markup([], [uncertain], current);
  expect(html).toContain('review-pill-partial');
  expect(html).toContain('Import failed');
  expect(html).not.toContain('aria-label="hosted current review state"');
  const mismatched = markup([], [{ ...uncertain, trigger_id: '43' }], current);
  expect(mismatched).toContain('review-pill-partial');
  expect(mismatched).toContain('Start time unknown');
  expect(mismatched).not.toContain('<time');
  const returned = markup(
    [{ ...completed, channel: 'hosted' }],
    [{ ...uncertain, source_run_id: completed.source_run_id }],
    current,
  );
  expect(returned).not.toContain('review-pill-partial');
  expect(returned).toContain('<strong>2/1/0</strong>');
});

it('shows the original attempt as Abandoned without counting it as pending', () => {
  const oldHead = 'b'.repeat(40);
  const cancelled = {
    ...attempt,
    channel: 'hosted' as const,
    state: 'cancelled' as const,
    head_sha: oldHead,
    finished_at: stamp,
    source_run_id: '',
    trigger_id: '42',
  };
  const activity = {
    attempt_id: cancelled.source_attempt_id,
    head_sha: oldHead,
    kind: 'hosted_check_observed' as const,
    trigger_id: '42',
    observed_at: stamp,
    check_started_at: stamp,
    check_run_id: 174,
  };
  const current = { ...progress, channel: 'hosted' as const, abandoned_hosted_activity: [activity] };
  const html = markup([], [cancelled], current);
  expect(html).toContain('review-pill-status">Abandoned');
  expect(html).toContain(`review for ${oldHead.slice(0, 8)} was abandoned. FireController stopped waiting.`);
  expect(html).toContain('CodeRabbit may still return a result.');
  expect(html).not.toContain('review-pill-running');
  expect(html).not.toContain('awaiting review result');
  const older = {
    ...completed,
    id: 'old-run',
    source_run_id: 'old-run',
    channel: 'hosted' as const,
    finished_at: '2026-11-01T00:00:00Z',
  };
  const newer = { ...older, id: 'new-run', source_run_id: 'new-run', finished_at: '2026-12-01T00:00:00Z' };
  sizing.capacity = 2;
  const mixed = markup([older, newer], [cancelled], current);
  expect(mixed).toContain('Open hosted run new-run');
  expect(mixed).not.toContain('Open hosted run old-run');
  expect(mixed).toContain('review-pill-status">Abandoned');
  expect(mixed.indexOf('review-pill-status">Abandoned')).toBeLessThan(mixed.indexOf('Open hosted run new-run'));
  sizing.capacity = 6;
  const replacement = {
    ...cancelled,
    source_attempt_id: `review_attempt_${'c'.repeat(32)}`,
    state: 'active' as const,
    finished_at: '',
    head_sha: head,
    trigger_id: '43',
  };
  const both = markup([], [cancelled, replacement], { ...current, pending: 1, pending_execution: 1 });
  expect(both).toContain('review-pill-status">Abandoned');
  expect(both).toContain('review-pill-status">Requested');
  expect(both).toContain('1 awaiting review result');
  expect(both).not.toContain('2 awaiting review result');
  expect(both).not.toContain('review-pill-status">Running');
  const ended = markup([], [cancelled], {
    ...current,
    abandoned_hosted_activity: [{ ...activity, ended_without_result_at: '2026-12-13T08:54:07Z' }],
  });
  expect(ended).toContain('review-pill-status">No result');
  expect(ended).toContain('Newer CodeRabbit check finished');
  expect(ended).not.toContain('review-pill-running');
  expect(
    markup([{ ...completed, head_sha: oldHead, channel: 'hosted' }], [cancelled], {
      ...current,
      abandoned_hosted_activity: [],
    }),
  ).not.toContain('review-pill-status">Abandoned');
});

it('shows an older Hosted capacity holder and identifies it from another waiting row', () => {
  const holder: ReviewAttemptSummary = {
    ...attempt,
    channel: 'hosted',
    state: 'uncertain',
    head_sha: 'b'.repeat(40),
    source_run_id: '',
    trigger_id: '42',
    reason: 'hosted_finished_inventory_unproven',
  };
  const current = { ...progress, channel: 'hosted' as const, used: 0 };
  const newer: ReviewAttemptSummary = {
    ...holder,
    source_attempt_id: `review_attempt_${'c'.repeat(32)}`,
    state: 'completed',
    head_sha: head,
    reason: undefined,
    finished_at: '2026-11-15T06:00:00Z',
  };
  const blocked = markup([], [newer], current, undefined, { pull_number: 78, attempt: holder });
  expect(blocked.match(/review-pill-status">Import failed/g)).toHaveLength(1);
  expect(blocked).toContain('CodeRabbit finished. FireController could not verify all findings.');
  expect(blocked).toContain('This attempt still holds the Hosted lane.');
  expect(blocked).toContain('Review head bbbbbbbb is older');
  expect(blocked).toContain('0 runs');
  expect(blocked).not.toContain('>Running</span>');
  const waiting = markup([], [], current, undefined, { pull_number: 87, attempt: holder });
  expect(waiting).toContain('Waiting for #87 Hosted');
  // Every "Waiting #N" path uses the one waiting colour.
  expect(waiting).toContain('review-lane-state-waiting');
  expect(waiting).toContain('CodeRabbit finished #87, but its results could not be verified.');
  expect(waiting).not.toContain('review-pill-status">Import incomplete');
  expect(markup([], [], { ...current, closed: true }, undefined, { pull_number: 87, attempt: holder })).not.toContain(
    'Waiting on #87',
  );
  expect(markup([], [], { ...current, closed: true }, undefined, { pull_number: 87, attempt: holder })).not.toContain(
    'Waiting for #87 Hosted',
  );
  expect(markup([], [newer], current)).not.toContain('holds the Hosted lane');
});

it('names a running Hosted review as the blocker only until CodeRabbit confirms its start', () => {
  freezeCountdownClock();
  const running = { ...attempt, channel: 'hosted' as const, source_run_id: '', trigger_id: '42' };
  const current = { ...progress, channel: 'hosted' as const, used: 0 };
  const until = new Date(Date.now() + 42 * 60_000 - 100).toISOString();
  const card = (confirmed: boolean, position?: { text: string; waitingOn?: number }) =>
    markup(
      [],
      [],
      current,
      position,
      { pull_number: 87, attempt: running, ...(confirmed ? { confirmed } : {}) },
      undefined,
      until,
    );
  // The project's limit shows either way.
  for (const confirmed of [false, true]) expect(card(confirmed)).toContain('Rate limit · retry in 42m');
  expect(card(false)).toContain('Waiting for #87 Hosted');
  expect(card(true)).not.toContain('#87');
  const next = card(true, { text: 'Queued', waitingOn: 88 });
  expect(next).toMatch(/Waiting for #88 Hosted[\s\S]*Rate limit · retry in 42m/u);
  expect(next).not.toContain('#87');
});

describe('every waiting lane shows its place, then what it waits for', () => {
  const until = new Date(countdownClock + 42 * 60_000 - 100).toISOString();
  const lane = (channel: 'cli' | 'hosted', html: string) =>
    (html.split(`aria-label="${channel} current review state"`)[1] ?? '').split('<section class="review-lane"')[0]!;
  const card = (
    channel: 'cli' | 'hosted',
    value: Partial<ReviewRoundProgress>,
    position?: { text: string; description?: string; waitingOn?: number },
    hold?: HostedLaneHold,
    cooldown?: string,
    paused?: string,
  ) => lane(channel, markup([], [], { ...progress, channel, ...value }, position, hold, paused, cooldown));
  const running = { ...attempt, channel: 'hosted' as const, source_run_id: '', trigger_id: '42' };

  it.each(['hosted', 'cli'] as const)('counts a place once before and after a %s request', (channel) => {
    const third = { place: 3, place_behind: 3659, minimum: 2, maximum: 2, used: 0 };
    for (const pending of [0, 1]) {
      const html = card(channel, { ...third, pending, pending_execution: pending });
      expect(html).toMatch(/3rd in (Hosted|CLI) queue[\s\S]*1 more after this[\s\S]*after #3659/u);
      expect(html).not.toMatch(/2 more reviews|1 awaiting review result/u);
    }
    expect(card(channel, { ...third, maximum: 3 })).toContain('1 to 2 more after this');
    expect(card(channel, { ...third, maximum: 1, minimum: 1 })).toContain('No more after this');
    expect(card(channel, { ...third, maximum_unbounded: true, maximum: 0 })).toContain('At least 1 more after this');
    const unplaced = markup([], [], { ...progress, channel, minimum: 2, maximum: 2, used: 0 });
    expect(unplaced).toContain('2 more reviews');
    expect(unplaced).not.toContain('after this');
  });

  it('names the Hosted limit first, then the PR before it', () => {
    freezeCountdownClock();
    const third = { place: 3, place_behind: 88 };
    const limited = card('hosted', third, { text: 'Queued', waitingOn: 87 }, undefined, until);
    expect(limited).toMatch(/3rd in Hosted queue[\s\S]*Rate limit · retry in 42m/u);
    expect(limited).not.toMatch(/Waiting for #|after #/u);
    // The same with no hint from the queue read at all.
    expect(card('hosted', third, undefined, undefined, until)).toMatch(/3rd in Hosted queue[\s\S]*Rate limit/u);
    expect(card('hosted', third)).toMatch(/3rd in Hosted queue[\s\S]*after #88 Hosted/u);
    expect(card('hosted', { place: 1 }, { text: 'Up next' })).toContain('1st in Hosted queue');
  });

  it('names a FireController update that holds the queue', () => {
    const queued = { pending: 1, pending_execution: 1, queued_since: new Date().toISOString() };
    for (const channel of ['hosted', 'cli'] as const) {
      expect(card(channel, { ...queued, deployment_draining: true })).toContain('Waiting for FireController update');
      expect(card(channel, queued)).not.toContain('FireController update');
    }
  });

  it('names a running review only before CodeRabbit confirms it', () => {
    const hold = { pull_number: 87, attempt: running };
    expect(card('hosted', { place: 1 }, undefined, hold)).toMatch(/1st in Hosted queue[\s\S]*after #87 Hosted/u);
    expect(card('hosted', { place: 1 }, undefined, { ...hold, confirmed: true })).not.toContain('#87');
  });

  it('keeps the time a requested review has waited beside its place', () => {
    freezeCountdownClock();
    const queued_since = new Date(Date.now() - 5 * 60_000).toISOString();
    const requested = card('hosted', { place: 2, place_behind: 88, pending: 1, pending_execution: 1, queued_since });
    expect(requested).toMatch(/2nd in Hosted queue · 5m/u);
    expect(requested).toContain('This review has been requested.');
    expect(card('hosted', { place: 2, place_behind: 88 })).toContain('hasn’t been requested yet');
  });

  it('reads the same on CLI', () => {
    freezeCountdownClock();
    const second = { place: 2, place_behind: 88 };
    expect(card('cli', second)).toMatch(/2nd in CLI queue[\s\S]*after #88 CLI/u);
    expect(card('cli', second, { text: 'Quota wait · in 20m', description: 'Used up.' })).toMatch(
      /2nd in CLI queue[\s\S]*Quota wait · in 20m/u,
    );
    expect(card('cli', { place: 1 }, { text: 'Queued', waitingOn: 87 })).toMatch(
      /1st in CLI queue[\s\S]*after #87 CLI/u,
    );
    const wait = { paused: false, baseline_attempt_id: attempt.source_attempt_id, retry_not_before: until };
    expect(card('cli', { place: 1, pending: 1, pending_execution: 1, wait })).toMatch(
      /1st in CLI queue[\s\S]*Quota wait · in 42m/u,
    );
  });

  it('leaves a pause, a hold and owed work to their own labels', () => {
    freezeCountdownClock();
    const second = { place: 2, place_behind: 88 };
    expect(card('hosted', second, undefined, undefined, until, 'Fix in progress')).not.toContain('in Hosted queue');
    expect(card('hosted', second, { text: 'Too many files' })).not.toContain('in Hosted queue');
    expect(card('hosted', { ...second, fixes_pending: true })).not.toContain('in Hosted queue');
  });
});

it('shows proven finished Hosted capture without inventing a start or calling trigger-only attempts finished', () => {
  const proven = {
    ...attempt,
    channel: 'hosted' as const,
    state: 'uncertain' as const,
    source_run_id: '',
    trigger_id: '42',
    reason: 'hosted_finished_inventory_unproven',
  };
  const html = markup([], [proven]);
  expect(html).toContain('review-pill-partial');
  expect(html).toContain('Import failed');
  expect(html).toContain('Start time unknown');
  expect(html).not.toContain('<time');
  expect(html).not.toContain('aria-label="hosted current review state"');
  for (const change of [
    { trigger_id: '' },
    { trigger_id: '0' },
    { trigger_id: '00' },
    { trigger_id: 'invalid' },
    { state: 'posting' as const },
    { reason: 'provider_outcome_unknown' },
    { channel: 'cli' as const },
  ]) {
    // Without the finished-capture proof the unfinished attempt still keeps
    // a pill, but never gains a start time.
    const html = markup([], [{ ...proven, ...change }]);
    expect(html).toContain('<strong>?/?/?</strong>');
    expect(html).not.toMatch(/<strong>\?\/\?\/\?<\/strong><span class="review-pill-status">[^<]*<\/span><time/u);
  }
  const recovered = markup(
    [{ ...completed, channel: 'hosted' }],
    [{ ...proven, source_run_id: completed.source_run_id }],
  );
  expect(recovered).not.toContain('review-pill-partial');
  expect(recovered).not.toContain('Import failed');
});

it('prefers a clearly estimated matched request submission over unknown time, never preparation', () => {
  const proven = {
    ...attempt,
    channel: 'hosted' as const,
    state: 'uncertain' as const,
    source_run_id: '',
    trigger_id: '42',
    reason: 'hosted_finished_inventory_unproven',
  };
  const submitted = '2026-11-15T05:35:10Z';
  const submission = {
    attempt_id: proven.source_attempt_id,
    head_sha: head,
    trigger_id: '42',
    submitted_at: submitted,
  };
  const current = { ...progress, channel: 'hosted' as const, submission_evidence: submission };
  const html = markup([], [proven], current);
  expect(html).toContain('Estimated start (request submission acknowledged)');
  expect(html).toContain(`dateTime="${submitted}"`);
  expect(html).toContain('review-pill-age">~ ');
  expect(html).not.toContain(`dateTime="${stamp}"`);
  expect(html).not.toContain('Start time unknown');
  for (const change of [
    { attempt_id: 'review_attempt_' + 'f'.repeat(32) },
    { head_sha: 'f'.repeat(40) },
    { trigger_id: '43' },
    { submitted_at: 'invalid' },
  ]) {
    const rejected = markup([], [proven], { ...current, submission_evidence: { ...submission, ...change } });
    expect(rejected).toContain('Start time unknown');
    expect(rejected).not.toContain('<time');
  }
  const signal = {
    attempt_id: proven.source_attempt_id,
    head_sha: head,
    observed_at: '2026-11-15T05:36:00Z',
    kind: 'hosted_processing_observed' as const,
    comment_updated_at: submitted,
    source_comment_id: 12,
    provider_run_id: '11111111-2222-4333-8444-555555555555',
    trigger_id: '42',
  };
  const observed = markup([], [proven], { ...current, activity_evidence: signal });
  expect(observed).toContain(`dateTime="${signal.observed_at}"`);
  expect(observed).not.toContain('Estimated start');
});

it('dates the incomplete-import label from the exact request after the Hosted slot is released', () => {
  const released = {
    ...attempt,
    channel: 'hosted' as const,
    state: 'failed' as const,
    source_run_id: '',
    trigger_id: '42',
    reason: 'hosted_finished_incomplete',
  };
  const submitted = '2026-11-15T05:35:10Z';
  const submission = {
    attempt_id: released.source_attempt_id,
    head_sha: head,
    trigger_id: '42',
    submitted_at: submitted,
  };
  const current = { ...progress, channel: 'hosted' as const, submission_evidence: submission };
  const html = markup([], [released], current);
  expect(html).toContain('Import failed');
  expect(html).toContain('Request acknowledged');
  expect(html).toContain(`dateTime="${submitted}"`);
  expect(html).toContain('0 runs');
  expect(html).not.toContain('review-pill-running');
  expect(
    markup([], [released], { ...current, submission_evidence: { ...submission, trigger_id: '43' } }),
  ).not.toContain('<time');
});

describe('queue position, provider retry, and current decisions are independent', () => {
  it('shows a verified Hosted position plus its retry clock without a redundant request count', () => {
    freezeCountdownClock();
    const wait = { paused: false, retry_not_before: new Date(Date.now() + 3 * 60_000 - 100).toISOString() };
    const hosted = { ...progress, channel: 'hosted' as const, pending: 1, pending_execution: 1, wait };
    const third = markup([], [], { ...hosted, queue: { ahead_count: 2 } });
    expect(third).toMatch(/review-lane-state-label[^>]*>[\s\S]*3rd in Hosted queue[\s\S]*review-lane-state-summary/u);
    expect(third).toMatch(/review-lane-state-summary[^>]*>[\s\S]*Rate limit · retry in 3m · Clean streak 0\/2/u);
    expect(third).not.toMatch(/review request pending|awaiting review result/u);
    const unknown = markup([], [], { ...hosted, queue: { ahead: [138], more: true } });
    expect(unknown).toContain('>Queued</span>');
    expect(unknown).not.toContain('in Hosted queue');
  });

  it('shows the project’s known Hosted rate limit on a card without its own wait', () => {
    freezeCountdownClock();
    const until = new Date(Date.now() + 42 * 60_000 - 100).toISOString();
    const queued = {
      ...progress,
      channel: 'hosted' as const,
      pending: 1,
      pending_execution: 1,
      queue: { ahead_count: 0 },
    };
    const card = (value: ReviewRoundProgress, at?: string, position?: { text: string }, paused?: string) =>
      markup([], [], value, position, undefined, paused, at);
    expect(card(queued, until)).toMatch(/1st in Hosted queue[\s\S]*Rate limit · retry in 42m · Clean streak/u);
    expect(card({ ...queued, pending: 0, pending_execution: 0 }, until, { text: 'Up next' })).toContain(
      'Rate limit · retry in 42m',
    );
    // Its own wait stays, once; a paused, CLI or ended wait shows nothing.
    const own = { ...queued, wait: { paused: false, retry_not_before: until } };
    expect(card(own, until)).toBe(card(own));
    expect(card(queued)).not.toContain('Rate limit');
    expect(card(queued, until, undefined, 'Fix in progress')).not.toContain('Rate limit');
    expect(card({ ...queued, channel: 'cli' }, until)).not.toContain('Rate limit');
    expect(card(queued, new Date(Date.now() - 1000).toISOString())).not.toContain('Rate limit');
  });

  it('names CodeRabbit’s chat limit instead of the review limit', () => {
    freezeCountdownClock();
    const at = (minutes: number) => new Date(Date.now() + minutes * 60_000 - 100).toISOString();
    const queued = {
      ...progress,
      channel: 'hosted' as const,
      pending: 1,
      pending_execution: 1,
      queue: { ahead_count: 0 },
    };
    const card = (value: ReviewRoundProgress, until?: string, chat?: boolean) =>
      markup([], [], value, undefined, undefined, undefined, until, chat);
    const own = { ...queued, wait: { paused: false, retry_not_before: at(19) } };
    expect(card(queued, at(19), true)).toMatch(/1st in Hosted queue[\s\S]*Chat limit · retry in 19m/u);
    expect(card({ ...own, wait_chat_limit: true })).toContain('Chat limit · retry in 19m');
    expect(card(queued, at(19), true)).toContain(
      'CodeRabbit’s chat limit is reached. It counts comments, not reviews, so this is not the normal review limit. The review stays in the queue and FireController tries again in 19m.',
    );
    expect(card({ ...own, wait: { ...own.wait, retry_not_before: at(-1) }, wait_chat_limit: true })).toContain(
      'Chat limit · retry due',
    );
    expect(card(queued, at(19), true)).not.toContain('Rate limit');
    expect(card(own, at(19), false)).toContain('Rate limit · retry in 19m');
    // A later limit on the whole lane replaces the card's own earlier time.
    const later = card(own, at(40), true);
    expect(later).toContain('Chat limit · retry in 40m');
    expect(later).not.toContain('Rate limit');
  });

  it('puts the Hosted queue position and retry on the round summary line during adjudication', () => {
    freezeCountdownClock();
    const wait = { paused: false, retry_not_before: new Date(Date.now() + 42 * 60_000 - 100).toISOString() };
    const hosted = {
      ...progress,
      channel: 'hosted' as const,
      maximum: 4,
      pending: 2,
      pending_execution: 1,
      pending_adjudication: 1,
      queue: { ahead_count: 1, ahead: [138] },
      wait,
    };
    const html = markup([], [], hosted);
    expect(html.match(/class="review-lane-state-(?:label|summary)\b/gu)).toEqual([
      'class="review-lane-state-label',
      'class="review-lane-state-summary',
    ]);
    expect(html).toContain('>1 review to adjudicate</span>');
    expect(html).toContain(
      'Up to 1 more after these · 2nd in Hosted queue · Rate limit · retry in 42m · Clean streak 0/2',
    );
    expect(html).toContain('Ahead in queue: #138.');
    expect(html).toContain(
      'CodeRabbit’s rate limit is used up, so no review has started. FireController checks again in 42m.',
    );
    expect(markup([], [], { ...hosted, configured: false })).toContain(
      '2nd in Hosted queue · Rate limit · retry in 42m',
    );
  });

  it('distinguishes a CLI queue position from a PR blocking the next review', () => {
    const first = markup([], [], { ...progress, pending: 1, pending_execution: 1, queue: { ahead_count: 0 } });
    expect(first).toContain('1st in CLI queue');
    expect(first).not.toMatch(/review request pending|awaiting review result/u);
    expect(markup([], [], progress, { text: 'Dependency hold', waitingOn: 138 })).toContain('Waiting for #138 CLI');
  });

  it('shows how long a request has queued, and drops it once the review starts', () => {
    freezeCountdownClock();
    const queued_since = new Date(Date.now() - 14 * 60_000 - 5_000).toISOString();
    const waiting = { ...progress, pending: 1, pending_execution: 1, queue: { ahead_count: 0 }, queued_since };
    expect(markup([], [], waiting)).toContain('1st in CLI queue · 14m');
    const started = { ...attempt, state: 'active' as const, finished_at: '' };
    expect(markup([], [started], waiting)).not.toMatch(/queue|14m/u);
  });

  it('puts fixes due from an earlier commit ahead of the wait for another PR', () => {
    const position = { text: 'Queued', waitingOn: 3596 };
    const old = { ...completed, head_sha: 'b'.repeat(40), current_pending_fixes: 2 };
    const lane = (fixes_pending: boolean) =>
      markup([old], [], { ...progress, fixes_pending }, position).split('aria-label="CLI CodeRabbit"')[1];
    expect(lane(true)).toMatch(/review-lane-state-label[\s\S]*Fixes due[\s\S]*after #3596 CLI/u);
    expect(lane(true)).not.toContain('Waiting for #3596');
    expect(lane(false)).toContain('Waiting for #3596 CLI');
  });

  it('names every unfinished review beside whatever is owed now', () => {
    freezeCountdownClock();
    const wait = { paused: false, retry_not_before: new Date(Date.now() + 42 * 60_000).toISOString() };
    const queued_since = new Date(Date.now() - 60_000).toISOString();
    const source_retry = {
      attempt_id: `review_attempt_${'c'.repeat(32)}`,
      observed_at: queued_since,
      retry_not_before: wait.retry_not_before,
      sequence: 1,
    };
    const missing: string[] = [];
    for (const channel of ['hosted', 'cli'] as const)
      for (const [owed, run, shown] of [
        ['nothing', completed, /./u],
        ['fixes', { ...completed, current_pending_fixes: 1, fixed: 0 }, /1 fix due/u],
        ['decisions', completed, /1 review to adjudicate/u],
        ['older fixes', { ...completed, head_sha: 'b'.repeat(40), current_pending_fixes: 1, fixed: 0 }, /Fixes due/u],
      ] as [string, ReviewRunSummary, RegExp][])
        for (const [state, given, named] of [
          ['queued', { queue: { ahead_count: 1, ahead: [138] } }, /2nd in \w+ queue/u],
          ['requested', { queued_since }, /\bqueued\b|in \w+ queue/iu],
          ['rate limited', { wait }, /retry in|Quota wait · in 42m/u],
          ['paused', { wait: { paused: true } }, /paused/iu],
          ['behind another PR', { wait: { paused: false, queue_ahead_pull_number: 138 } }, /#138|Waiting/u],
          ['updating', { queued_since, deployment_draining: true }, /queued|update/iu],
          // GitHub's own request limit holds it back.
          ['retrying', { source_retry }, /GitHub|awaiting review result/u],
          // No attempt is known yet, so it still reads as queued.
          ['just taken', {}, /queued/iu],
        ] as [string, Partial<ReviewRoundProgress>, RegExp][])
          for (const stop of [undefined, 'streak', 'closed']) {
            // A lane that stopped still has the review it already asked for.
            const extra = {
              ...given,
              ...(stop === 'streak' && { tapered: true, dry: 2 }),
              ...(stop === 'closed' && { closed: true }),
            };
            const pending_adjudication = owed === 'decisions' ? 1 : 0;
            const box = markup([{ ...run, channel }], [], {
              ...progress,
              channel,
              pending: 1 + pending_adjudication,
              pending_execution: 1,
              pending_adjudication,
              fixes_pending: owed.includes('fixes'),
              ...extra,
            })
              .split(`aria-label="Current ${channel} round limits"`)[1]
              .split('review-pill')[0];
            if (!(named.test(box) || (stop && /1 (?:awaiting review result|queued)/u.test(box))) || !shown.test(box))
              missing.push(`${channel}, ${owed}, ${state}, ${stop}: ${box.replace(/<[^>]*>/gu, ' ')}`);
          }
    expect(missing).toEqual([]);
    const reply_wait = {
      operation_id: `review_operation_${'c'.repeat(32)}`,
      attempt_id: `review_attempt_${'c'.repeat(32)}`,
      state: 'waiting' as const,
      checks: 1,
      deadline_at: wait.retry_not_before,
    };
    const decision = { ...progress, channel: 'hosted' as const, pending: 1, pending_adjudication: 1 };
    expect(markup([], [], { ...decision, reply_wait })).toContain('Waiting for CodeRabbit');
    expect(markup([], [], decision)).not.toContain('Waiting for CodeRabbit');
  });

  it('keeps a Hosted reply beside earlier fixes and every stop reason', () => {
    const channel = 'hosted' as const;
    const reply_wait = {
      operation_id: `review_operation_${'c'.repeat(32)}`,
      attempt_id: attempt.source_attempt_id,
      state: 'waiting' as const,
      checks: 1,
      next_check_at: stamp,
      deadline_at: stamp,
    };
    const old = { ...completed, channel, head_sha: 'b'.repeat(40), current_pending_fixes: 2 };
    for (const given of [{ fixes_pending: true }, { closed: true }, { used: 7 }, { tapered: true, dry: 2 }]) {
      const lane = { ...progress, channel, ...given, reply_wait };
      const box = markup('fixes_pending' in given ? [old] : [], [], lane)
        .split('aria-label="Current hosted round limits"')[1]
        .split('review-pill')[0];
      expect(box).toContain('Waiting for CodeRabbit');
      expect(box).toMatch(/Fixes due|Closed manually|Rounds used up|Clean streak met/u);
      expect(roundsStatusText(lane)).toContain('1 waiting for CodeRabbit’s answer');
      const cooldown = { ...lane, reply_wait: { ...reply_wait, outcome: 'reply_cooldown_window_elapsed' } };
      const answered = markup([], [], cooldown);
      expect(answered).toContain('No time left for another check');
      expect(answered).not.toContain('Waiting for CodeRabbit');
      expect(roundsStatusText(cooldown)).toContain('CodeRabbit replied.');
    }
  });

  // FireMUD #3634, 25 Dec 2026: a push moved the head past a review that still
  // owed two fixes, and the closed lane's bar said only "Closed manually".
  it.each(
    (['hosted', 'cli'] as const).flatMap((channel) =>
      (
        [
          ['Closed manually', { closed: true }],
          ['Rounds used up', { used: 7 }],
          ['Rounds used up', { used: 7, closed: true }],
          ['Clean streak met', { tapered: true, dry: 2, taper: 2 }],
        ] as [string, Partial<ReviewRoundProgress>][]
      ).map(([label, stop]) => ({ channel, label, stop })),
    ),
  )('a stopped $channel lane says "$label" only once nothing is owed: $stop', ({ channel, label, stop }) => {
    const old = { ...completed, channel, head_sha: 'b'.repeat(40), current_pending_fixes: 2 };
    const bar = (owed: Partial<ReviewRoundProgress>) =>
      markup([old], [], { ...progress, channel, ...stop, ...owed })
        .split(`aria-label="Current ${channel} round limits"`)[1]
        .split('review-pill')[0];
    const fixes = bar({ fixes_pending: true });
    expect(fixes).toMatch(/Fixes due[\s\S]*No more reviews/u);
    expect(fixes).not.toContain(`>${label}<`);
    // The owed work leads; the stop reason may follow on the second line.
    expect(bar({ pending: 1, pending_adjudication: 1 })).toMatch(
      /review-progress-state"><span>1 review to adjudicate[\s\S]*review-lane-state-summary/u,
    );
    expect(bar({})).toContain(label);
  });

  it('puts the exact current findings ahead of a block on a later review', () => {
    const run = { ...completed, finalized: false, found: 26, retained_undecided: 26 };
    const adjudicating = { ...progress, pending: 1, pending_adjudication: 1 };
    const position = { text: 'Dependency hold', waitingOn: 138 };
    const result = markup([run], [], adjudicating, position);
    // Two lines: the wait folds onto the round summary (Ben, 12 Dec 2026).
    expect(result).toMatch(/26 findings to adjudicate[\s\S]*more after this · after #138 CLI/u);
    expect(result.match(/class="review-lane-state-summary"/gu)).toHaveLength(1);
    expect(result).not.toContain('1 awaiting adjudication');
    const old = markup([{ ...run, head_sha: 'b'.repeat(40) }], [], adjudicating, position);
    expect(old).toContain('1 review to adjudicate');
    expect(old).not.toContain('26 findings to adjudicate');
    expect(markup([run], [], { ...adjudicating, closed: true }, position)).not.toContain('after #138');
    // The pending review uses the last round: nothing comes next (#142 CLI, 12 Dec 2026).
    const last = markup([run], [], { ...adjudicating, used: adjudicating.maximum - 1 }, position);
    expect(last).toContain('No more after this');
    expect(last).not.toContain('after #138');
  });
});

// Each server field that changes unfinished work must be exercised on all
// three surfaces. Only identity, counters and separate history are exempt.
type LaneSignal = Exclude<
  keyof WireRound,
  | 'channel'
  | 'revision'
  | 'epoch'
  | 'configured'
  | 'minimum'
  | 'maximum_unbounded'
  | 'used'
  | 'dry'
  | 'taper'
  | 'abandoned_hosted_activity'
  | 'cancelled_wait'
  | 'submission_evidence'
  | 'activity_evidence'
  | 'place_behind'
  | 'wait_chat_limit'
>;
type LaneExample<K extends LaneSignal> = {
  given: Partial<ReviewRoundProgress> & Required<Pick<ReviewRoundProgress, K>>;
  popup: RegExp;
  queue: ReviewQueueBadge['kind'] | undefined;
  page: RegExp;
};

it('agrees about outstanding work in the popup, queue and PR lane', () => {
  const pull = {
    number: 78,
    title: 'Review',
    state: 'open' as const,
    head_sha: head,
    base_sha: 'b'.repeat(40),
    base_ref: 'main',
    ci_state: 'unknown' as const,
    mergeability: 'unknown' as const,
    complete: false,
    run_count: 0,
    run_counts: { cli: 0, hosted: 0, subagent: 0, manual: 0 },
    attempt_count: 0,
    recent_runs: [],
    latest_attempts: [],
  };
  const request = { pending: 1, pending_execution: 1 };
  const stopped = { closed: true };
  const decision = { pending: 1, pending_adjudication: 1 };
  const examples = {
    pending: {
      given: { ...stopped, pending: 1, pending_execution: undefined, pending_adjudication: undefined },
      popup: /1 not finished/u,
      queue: 'unknown',
      page: /1 review pending/u,
    },
    pending_execution: {
      given: { ...stopped, ...request },
      popup: /1 in progress/u,
      queue: 'running',
      page: /1 awaiting review result/u,
    },
    pending_adjudication: {
      given: { ...stopped, ...decision },
      popup: /1 waiting for decisions/u,
      queue: undefined,
      page: /1 review to adjudicate/u,
    },
    retained_adjudication_pending: {
      given: { ...stopped, retained_adjudication_pending: true },
      popup: /^Closed manually. 1 done[.]$/u,
      queue: undefined,
      page: /Needs adjudication/u,
    },
    fixes_pending: {
      given: { ...stopped, fixes_pending: true },
      popup: /^Closed manually. 1 done[.]$/u,
      queue: undefined,
      page: /Fixes due/u,
    },
    closed: { given: stopped, popup: /Closed manually/u, queue: 'closed', page: /Closed manually/u },
    maximum: { given: { maximum: 1 }, popup: /Rounds used up/u, queue: 'closed', page: /Rounds used up/u },
    tapered: {
      given: { tapered: true, dry: 2 },
      popup: /Clean streak met/u,
      queue: 'closed',
      page: /Clean streak met/u,
    },
    wait: { given: { ...request, wait: { paused: true } }, popup: /1 queued/u, queue: undefined, page: /paused/iu },
    queued_since: {
      given: { ...request, queued_since: stamp },
      popup: /1 queued/u,
      queue: undefined,
      page: /queued/iu,
    },
    queue: {
      given: { ...request, queue: { ahead: [20] } },
      popup: /1 queued/u,
      queue: undefined,
      page: /2nd in CLI queue/u,
    },
    place: {
      given: { ...request, place: 2, place_behind: 20 },
      popup: /1 queued/u,
      queue: undefined,
      page: /2nd in CLI queue/u,
    },
    deployment_draining: {
      given: { ...request, queued_since: stamp, deployment_draining: true },
      popup: /1 queued/u,
      queue: undefined,
      page: /FireController update/u,
    },
    source_retry: {
      given: {
        ...request,
        source_retry: {
          attempt_id: attempt.source_attempt_id,
          observed_at: stamp,
          retry_not_before: stamp,
          sequence: 1,
        },
      },
      popup: /1 queued/u,
      queue: undefined,
      page: /Queued/u,
    },
    reply_wait: {
      given: {
        ...decision,
        channel: 'hosted',
        reply_wait: {
          operation_id: 'review_operation_' + 'a'.repeat(32),
          attempt_id: attempt.source_attempt_id,
          state: 'waiting',
          checks: 1,
          deadline_at: stamp,
          next_check_at: stamp,
        },
      },
      popup: /1 waiting for CodeRabbit’s answer/u,
      queue: undefined,
      page: /Waiting for CodeRabbit/u,
    },
    unread_reviews: {
      given: { channel: 'hosted', unread_reviews: true },
      popup: /^1 done[.]$/u,
      queue: undefined,
      page: /Couldn’t read/u,
    },
  } satisfies { [K in LaneSignal]: LaneExample<K> };
  for (const [field, example] of Object.entries(examples)) {
    const lane = { ...progress, ...example.given };
    expect.soft(validRoundProgress(JSON.parse(JSON.stringify(lane)), lane.channel), field).toBe(true);
    const item = { pull_number: pull.number, channels: [lane] };
    const badge = reviewQueueBadge(pull, item);
    const position = reviewChannelPosition(
      pull,
      'snapshot',
      lane.channel,
      {
        project_id: 'project',
        configured: true,
        repository_id: 1,
        configuration_revision: 1,
        policy_revision: 1,
        snapshot_id: 'snapshot',
        queue: [pull.number],
        channels: [],
      },
      item,
    );
    expect.soft(roundsStatusText(lane), field).toMatch(example.popup);
    expect.soft(badge?.kind, field).toBe(example.queue);
    const box = markup([], [], lane, position)
      .split(`aria-label="Current ${lane.channel} round limits"`)[1]
      .split('review-pill')[0];
    expect.soft(box.replace(/<[^>]+>/gu, ' '), field).toMatch(example.page);
  }
});
