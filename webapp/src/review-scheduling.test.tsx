import { readFileSync } from 'node:fs';
import type { ComponentProps } from 'react';
import { describe, expect, it, vi } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter } from 'react-router';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { WorkspaceContext, type Session } from './workspace';
import { BrowserActionMemory } from './browser-actions';
import {
  ReviewSchedulingBar,
  ReviewPullSchedulingControl,
  ReviewPullScheduleBlock,
  RoundSaveStatus,
  agreedGrant,
  remainingGrant,
  earlyStopText,
  moreReviewsLabel,
  roundsOutcomeText,
  roundsStatusText,
  sendRoundChanges,
  reviewSchedulingKey,
  reviewQueuePriorityKey,
} from './review-scheduling';
import { ApiError, type ReviewRoundChange } from './api';
import { heldReviews, type ReviewRoundProgress } from './review-progress';

function fixture(writes: boolean, manager: boolean) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const key = ['scheduling', 'project_one'];
  const api = {
    browserCapabilities: { allow_writes: writes, can_edit_presentation: manager },
    reviewScheduling: vi.fn(),
    pullScheduling: vi.fn(),
    workers: vi.fn(),
  };
  const session = {
    api,
    project: { id: 'project_one' },
    worker: null,
    controller: new AbortController(),
    actions: new BrowserActionMemory(),
  } as unknown as Session;
  client.setQueryData(reviewSchedulingKey(key), {
    project_id: 'project_one',
    revision: 1,
    automatic_hosted: true,
    automatic_cli: true,
    authorizing_worker_id: 'worker_original',
    updated_at: '2026-11-01T00:00:00Z',
    reason: 'provider_hold',
    paused_pulls: [
      {
        project_id: 'project_one',
        pull_number: 7,
        revision: 2,
        paused: true,
        reason: 'Prepared <fixes>',
        actor_id: 'principal_one',
        updated_at: '2026-11-01T00:00:00Z',
      },
    ],
  });
  const render = () =>
    renderToStaticMarkup(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <WorkspaceContext.Provider value={{ session, key, home: '/projects/project_one', fail: vi.fn() }}>
            <ReviewSchedulingBar />
            <ReviewPullSchedulingControl number={7} />
            <ReviewPullSchedulingControl number={8} />
          </WorkspaceContext.Provider>
        </QueryClientProvider>
      </MemoryRouter>,
    );
  return { client, api, render };
}
describe('compact review scheduling controls', () => {
  it.each([
    [false, false],
    [true, false],
    [true, true],
  ])('keeps readonly/writer/manager boundaries (%s,%s)', (writes, manager) => {
    const f = fixture(writes, manager);
    try {
      const html = f.render();
      expect(html).toContain('Automatic Hosted: On');
      expect(html).toContain('Automatic CLI: On');
      expect(html).toContain('Provider hold');
      expect(html).toContain('Reviews paused');
      expect(html).toContain('Prepared &lt;fixes&gt;');
      expect(html).toContain('<span class="review-pause-reason">Prepared &lt;fixes&gt;</span>');
      expect(html).toContain('<summary>Paused by</summary>principal_one');
      expect(html).toContain('<time dateTime="2026-11-01T00:00:00Z"');
      expect(html.includes('<summary>Scheduling</summary>')).toBe(writes);
      expect(html.includes('title="Pause new Hosted and CLI reviews. Reviews already running can finish."')).toBe(
        writes,
      );
      expect(
        html.includes('<summary title="Allow new Hosted and CLI reviews to start again.">Resume Reviews</summary>'),
      ).toBe(writes);
      expect(html.includes('Authorizing worker')).toBe(writes);
      expect(html.includes('href="/projects/project_one/settings?section=reviews"')).toBe(writes);
      // Every editor opens as the same centered dialog, wherever its button sits.
      expect(html.includes('<div class="review-scheduling-editor" popover="manual" role="dialog"')).toBe(writes);
      expect(html.match(/class="review-scheduling-editor"/g)?.length ?? 0).toBe(
        html.match(/class="review-scheduling-editor" popover="manual" role="dialog"/g)?.length ?? 0,
      );
      for (const read of [f.api.reviewScheduling, f.api.pullScheduling, f.api.workers])
        expect(read).not.toHaveBeenCalled();
    } finally {
      f.client.clear();
    }
  });
  it('keeps a pause without a reason or attribution free of empty details', () => {
    const f = fixture(false, false);
    try {
      f.client.setQueryData(reviewSchedulingKey(['scheduling', 'project_one']), {
        paused_pulls: [{ pull_number: 7, paused: true, reason: '' }],
      });
      const html = f.render();
      expect(html).toContain('>Reviews paused</div>');
      expect(html).not.toContain('review-pause-reason');
      expect(html).not.toContain('Paused by');
    } finally {
      f.client.clear();
    }
  });
  it('shows a project-wide Hosted pause on every unpaused PR', () => {
    const f = fixture(false, false);
    const data = f.client.getQueryData<{ automatic_hosted: boolean }>(
      reviewSchedulingKey(['scheduling', 'project_one']),
    );
    f.client.setQueryData(reviewSchedulingKey(['scheduling', 'project_one']), { ...data, automatic_hosted: false });
    try {
      const html = f.render();
      expect(html).toContain('No automatic Hosted reviews will start');
      expect(html.match(/Hosted paused/g)).toHaveLength(1); // PR 8; PR 7 shows its own pause
    } finally {
      f.client.clear();
    }
  });
  it('omits any guessed off/paused state before the shared project read exists', () => {
    const f = fixture(true, true);
    f.client.clear();
    try {
      expect(f.render()).not.toContain('Automatic Hosted: Off');
      expect(f.api.pullScheduling).not.toHaveBeenCalled();
    } finally {
      f.client.clear();
    }
  });
});

describe('per-card Scheduling block', () => {
  const lane = (channel: 'hosted' | 'cli'): ReviewRoundProgress => ({
    channel,
    configured: true,
    revision: 5,
    epoch: 1,
    closed: false,
    minimum: 1,
    maximum: 4,
    taper: 2,
    used: 4,
    dry: 0,
    tapered: false,
    pending: 0,
  });
  const block = (
    writes: boolean,
    channels: ('hosted' | 'cli')[],
    lanes: ReviewRoundProgress[] = [lane('hosted'), lane('cli')],
    runCounts?: { hosted?: number; cli?: number },
    merge?: ComponentProps<typeof ReviewPullScheduleBlock>['merge'],
  ) => {
    const f = fixture(writes, false);
    f.client.setQueryData(reviewQueuePriorityKey(['scheduling', 'project_one']), {
      project_id: 'project_one',
      revision: 1,
      priority_pulls: [],
    });
    const html = renderToStaticMarkup(
      <QueryClientProvider client={f.client}>
        <WorkspaceContext.Provider
          value={{
            session: {
              api: f.api,
              project: { id: 'project_one' },
              worker: null,
              controller: new AbortController(),
              actions: new BrowserActionMemory(),
            } as unknown as Session,
            key: ['scheduling', 'project_one'],
            home: '/projects/project_one',
            fail: vi.fn(),
          }}
        >
          <ReviewPullScheduleBlock
            number={7}
            channels={channels}
            progress={lanes}
            runCounts={runCounts}
            merge={merge}
          />
        </WorkspaceContext.Provider>
      </QueryClientProvider>,
    );
    f.client.clear();
    return html;
  };
  it('groups priority and pause separately from the three rounds controls for writers', () => {
    const html = block(true, ['hosted', 'cli']);
    expect(html).toContain('<h4 class="review-pull-schedule-title">Scheduling</h4>');
    expect(html).toContain('class="review-split review-rounds-split"');
    // Separate buttons stay grouped under their subheadings.
    expect(html).toMatch(
      />Queue<\/p><div class="review-split">[\s\S]*>Review rounds<\/p><div class="review-split review-rounds-split">/u,
    );
    expect(html).toContain('>Priority</button>');
    expect(html).toContain(
      '<summary title="Allow new Hosted and CLI reviews to start again.">Resume Reviews</summary>',
    );
    expect(html.indexOf('<summary aria-label="Close reviews" title=')).toBeGreaterThan(-1);
    expect(html.indexOf('<summary aria-label="Close reviews" title=')).toBeLessThan(
      html.indexOf('<summary aria-label="Hosted rounds" title='),
    );
    expect(html.indexOf('<summary aria-label="Hosted rounds" title=')).toBeLessThan(
      html.indexOf('<summary aria-label="CLI rounds" title='),
    );
    for (const help of [
      'Promote this PR’s stack in Auto order.',
      'Close both review lanes. Reviews already running can finish.',
      'Set how many more Hosted reviews this PR can get.',
      'Set how many more CLI reviews this PR can get.',
    ])
      expect(html).toContain(`title="${help}"`);
    // Each menu offers more reviews, the early stop and closing the lane.
    for (const text of [
      'More reviews',
      'Stops early after 2 clean in a row',
      'Close Hosted Reviews',
      'Close CLI Reviews',
    ])
      expect(html).toContain(text);
    expect(html).toContain('<p>Rounds used up. 4 done.</p>');
    // Nothing was changed, so nothing is said about what saving would do.
    expect(html).not.toContain('in total');
    expect(html).toMatch(/type="submit" disabled="">Save</u);
  });
  it('shows one merge control after priority and pause, using review closure and GitHub state', () => {
    const pull = { number: 7, state: 'open' as const, head_sha: 'a'.repeat(40), base_ref: 'parent/topic' };
    const render = (
      reviewClosed: boolean,
      selected: typeof pull | NonNullable<ComponentProps<typeof ReviewPullScheduleBlock>['merge']>['pull'] = pull,
      writes = true,
    ) => block(writes, ['hosted', 'cli'], undefined, undefined, { pull: selected, reviewClosed });
    const notRequired =
      'GitHub isn’t known to require FireController’s review check on this PR’s base branch, so auto-merge could merge it before reviews finish.';
    const blocked = render(false);
    const helpID = blocked.match(/role="group" tabindex="0" aria-label="Auto-Merge" aria-describedby="([^"]+)"/u)?.[1];
    expect(helpID).toBeTruthy();
    expect(blocked).toContain(`title="${notRequired}"`);
    expect(blocked).toContain(`aria-describedby="${helpID}" disabled="">Auto-Merge</button>`);
    expect(blocked).toContain(`id="${helpID}" class="review-merge-help" role="tooltip">${notRequired}</span>`);
    // Where GitHub waits for the review check, auto-merge can be turned on early.
    const gated = { ...pull, observation: { state: 'current' as const, ci_review_check: 'required' as const } };
    const early = render(false, gated);
    expect(early).toContain(
      'title="Let GitHub merge this PR once reviews finish and its other requirements are met.">Auto-Merge</button>',
    );
    expect(early).not.toContain('review-merge-help-anchor');
    expect(render(false, { ...gated, is_draft: true })).toContain('title="Draft PRs can’t auto-merge."');
    // A PR GitHub could merge now offers Merge, which always waits for reviews.
    const mergeable = render(false, { ...gated, merge_status: { state: 'ready', reason: 'github_clean' } });
    expect(mergeable).toContain('title="Reviews must be closed before using this control."');
    expect(mergeable).toContain('disabled="">Merge</button>');
    const pending = render(true);
    expect(pending).toContain('title="Let GitHub merge this PR when its requirements are met."');
    expect(pending).not.toContain('review-merge-help-anchor');
    expect(pending).toMatch(/Priority<\/button>[\s\S]*Resume Reviews<\/summary>[\s\S]*>Auto-Merge<\/button>/);
    for (const closed of [true, false]) {
      const draft = render(closed, { ...pull, is_draft: true });
      expect(draft).toContain('title="Draft PRs can’t auto-merge."');
      expect(draft).toContain('disabled="">Auto-Merge</button>');
    }
    // Until GitHub confirms it turned auto-merge off, it can still be turned off here.
    expect(
      render(true, {
        ...pull,
        is_draft: true,
        merge_status: { state: 'pending', reason: 'fixture', auto_merge: { method: 'merge', enabled_by: 'fixture' } },
      }),
    ).toContain('title="Turn off GitHub auto-merge for this PR.">Auto-Merge On</button>');
    expect(render(true, { ...pull, merge_status: { state: 'ready', reason: 'github_clean' } })).toContain(
      '>Merge</button>',
    );
    // GitHub refuses to arm auto-merge when only optional checks fail.
    expect(render(true, { ...pull, merge_status: { state: 'pending', reason: 'github_unstable' } })).toContain(
      '>Merge</button>',
    );
    expect(
      render(true, {
        ...pull,
        merge_status: {
          state: 'pending',
          reason: 'github_unstable',
          auto_merge: { method: 'squash', enabled_by: 'fixture' },
        },
      }),
    ).toMatch(/aria-pressed="true"[^>]*>Auto-Merge On<\/button>/);
    // Open reviews never stop anyone turning auto-merge off.
    const armedWhileOpen = render(false, {
      ...pull,
      merge_status: {
        state: 'blocked',
        reason: 'github_blocked',
        auto_merge: { method: 'merge', enabled_by: 'fixture' },
      },
    });
    expect(armedWhileOpen).toContain('title="Turn off GitHub auto-merge for this PR.">Auto-Merge On</button>');
    expect(armedWhileOpen).not.toContain('review-merge-help-anchor');
    // While the merge gate is redone, Merge still works: the press waits.
    const rechecking = { state: 'pending' as const, reason: 'gate_rechecking' };
    expect(render(true, { ...pull, merge_status: rechecking })).toContain(
      'title="Merge this PR once the recheck passes.">Merge</button>',
    );
    const request = { requested_at: '2026-12-26T00:00:00Z', expires_at: '2026-12-26T00:30:00Z' };
    const waiting = render(true, {
      ...pull,
      merge_status: { ...rechecking, merge_request: { state: 'waiting', ...request } },
    });
    expect(waiting).toContain('>Cancel Merge</button>');
    expect(waiting).toContain('Merge is waiting for the recheck, then happens by itself.');
    const dropped = render(true, {
      ...pull,
      merge_status: {
        ...rechecking,
        merge_request: { state: 'dropped', message: 'Not merged. CI failed.', ...request },
      },
    });
    expect(dropped).toContain('>Merge</button>');
    expect(dropped).toContain('Not merged. CI failed.</p>');
    expect(render(true, { ...pull, state: 'merged' })).toBe('');
    expect(render(true, { ...pull, state: 'merged' }, false)).toBe('');
    expect(render(true, pull, false)).not.toContain('review-merge-toggle');
    for (const [state, unavailable_action, action, label] of [
      ['pending', 'enable', 'turn on auto-merge for', 'Auto-Merge'],
      ['pending', 'disable', 'turn off auto-merge for', 'Auto-Merge On'],
      ['ready', 'merge', 'merge', 'Merge'],
    ] as const) {
      const html = render(true, {
        ...pull,
        merge_status: {
          state,
          reason: 'fixture',
          unavailable_action,
          ...(unavailable_action === 'disable' && { auto_merge: { method: 'merge', enabled_by: 'fixture' } }),
        },
      });
      expect(html).toContain(`title="GitHub does not allow the configured credential to ${action} this PR."><button`);
      expect(html).toContain(`disabled="">${label}</button>`);
    }
    expect(
      render(true, { ...pull, merge_status: { state: 'ready', reason: 'github_clean', unavailable_action: 'enable' } }),
    ).toContain('title="Merge this PR on GitHub now.">Merge</button>');
  });
  it('names only the unfinished and uncounted reviews there are', () => {
    const busy = {
      ...lane('hosted'),
      maximum: 33,
      used: 29,
      pending: 3,
      pending_execution: 1,
      pending_adjudication: 2,
    };
    expect(roundsStatusText(busy, 33)).toBe('29 done, 2 waiting for decisions, 1 in progress, 2 earlier not counted.');
    expect(roundsStatusText(busy, 31)).toBe('29 done, 2 waiting for decisions, 1 in progress.');
    // The number counts beyond the reviews already holding a round, and says so.
    const html = block(true, ['hosted'], [busy]);
    expect(html).toMatch(/More reviews after those 3<\/label>(?:(?!<label).)*<input[^>]*value="1"/u);
    // A request held behind a retry wait is queued, not running.
    const wait = { paused: false, retry_not_before: '2026-12-06T07:30:00Z' };
    expect(roundsStatusText({ ...busy, pending: 1, pending_adjudication: 0, wait })).toBe('29 done, 1 queued.');
    expect(roundsStatusText({ ...busy, used: 0, pending: 0, pending_execution: 0, pending_adjudication: 0 })).toBe(
      '0 done.',
    );
  });
  it.each(['hosted', 'cli'] as const)('counts the next %s review once without changing the grant', (channel) => {
    const placed = { ...lane(channel), used: 0, minimum: 2, maximum: 2, place: 3, place_behind: 3659 };
    const requested = { ...placed, pending: 1, pending_execution: 1, pending_adjudication: 0 };
    for (const progress of [placed, requested]) {
      const html = block(true, [channel], [progress]);
      expect(html).toContain('0 done, 1 queued. 1 more after this.');
      expect(html).not.toContain('2 more reviews');
    }
    expect(moreReviewsLabel(placed)).toBe('More reviews, including the 1 queued');
    expect(moreReviewsLabel(requested)).toBe('More reviews after the 1 queued');
    expect(remainingGrant(placed)).toEqual({ minimum: '2', maximum: '2' });
    expect(remainingGrant(requested)).toEqual({ minimum: '1', maximum: '1' });
    expect(roundsOutcomeText(placed, { maximum: 4 })).toBe('Up to 4 reviews in total.');
    expect(roundsOutcomeText(requested, { maximum: 4 })).toBe('Up to 5 reviews in total.');
    const unplaced = { ...placed, place: undefined, place_behind: undefined };
    expect(roundsStatusText(unplaced)).toBe('0 done.');
    expect(moreReviewsLabel(unplaced)).toBe('More reviews');
    expect(block(true, [channel], [unplaced])).not.toContain('after this');
  });

  // FireMUD #3651, 26 Dec 2026: the box said 0 while its last allowed review
  // was queued, and nothing beside the number said that review was counted.
  it('accounts for every review that holds a round beside the number', () => {
    const held = {
      ...lane('hosted'),
      maximum: 9,
      used: 2,
      pending: 1,
      pending_execution: 1,
      pending_adjudication: 0,
    };
    const wait = { paused: false, retry_not_before: '2026-12-26T07:30:00Z' };
    const stamp = '2026-12-26T04:40:00Z';
    for (const [extra, words] of [
      [{ wait }, '1 queued'],
      [{ queue: { ahead_count: 0 } }, '1 queued'],
      [{ place: 2 }, '1 queued'],
      [{ queued_since: stamp }, '1 queued'],
      [{ deployment_draining: true }, '1 queued'],
      [{}, '1 in progress'],
      [{ pending: 2, pending_execution: 2 }, '2 in progress'],
      [{ pending: 2, pending_execution: 2, wait }, '2 queued or in progress'],
      [{ pending_execution: 0, pending_adjudication: 1 }, '1 waiting for decisions'],
      // Neither a missing nor a partly named stage leaves a review out.
      [{ pending_execution: undefined, pending_adjudication: undefined }, '1 not finished'],
    ] as [Partial<ReviewRoundProgress>, string][]) {
      const progress = { ...held, ...extra };
      expect(roundsStatusText(progress)).toBe(`2 done, ${words}.`);
      expect(moreReviewsLabel(progress)).toBe(`More reviews after the ${words}`);
      expect(roundsOutcomeText(progress, { maximum: 4 })).toBe(`Up to ${6 + progress.pending} reviews in total.`);
    }
    for (const execution of [undefined, 0, 1, 2])
      for (const adjudication of [undefined, 0, 1, 2])
        for (const unnamed of [0, 1]) {
          const pending = (execution ?? 0) + (adjudication ?? 0) + unnamed;
          const parts = heldReviews({
            ...held,
            pending,
            pending_execution: execution,
            pending_adjudication: adjudication,
          });
          expect(parts.reduce((sum, part) => sum + parseInt(part, 10), 0)).toBe(pending);
        }
    // Asked CodeRabbit whether a review may start: stored as held, outside
    // pending, so the number still counts it.
    const asking = {
      ...held,
      pending: 0,
      pending_execution: 0,
      reply_wait: {
        operation_id: `review_operation_${'c'.repeat(32)}`,
        attempt_id: `review_attempt_${'c'.repeat(32)}`,
        state: 'waiting' as const,
        checks: 1,
        deadline_at: stamp,
      },
    };
    expect(roundsStatusText(asking)).toBe('2 done, 1 waiting for CodeRabbit’s answer.');
    expect(moreReviewsLabel(asking)).toBe('More reviews, including the 1 waiting for CodeRabbit’s answer');
    expect(remainingGrant(asking).maximum).toBe('7');
    expect(moreReviewsLabel({ ...asking, pending: 1, pending_adjudication: 1 })).toBe(
      'More reviews after the 1 waiting for decisions, including the 1 waiting for CodeRabbit’s answer',
    );
    // Nothing is left for it, so the 0 can't include it; the line above still names it.
    expect(moreReviewsLabel({ ...asking, maximum: 2 })).toBe('More reviews');
    expect(roundsStatusText({ ...asking, closed: true })).toContain('1 waiting for CodeRabbit’s answer');
    const cooldown = {
      ...asking,
      reply_wait: { ...asking.reply_wait, outcome: 'reply_cooldown_window_elapsed', next_check_at: stamp },
    };
    expect(roundsStatusText(cooldown)).toBe('2 done. CodeRabbit replied. No time left for another check.');
    expect(moreReviewsLabel(cooldown)).toBe('More reviews');
    expect(remainingGrant(cooldown)).toEqual(remainingGrant(asking));
    const answered = { ...asking, reply_wait: { ...asking.reply_wait, state: 'replied' as const } };
    expect(roundsStatusText(answered)).toBe('2 done.');
    expect(moreReviewsLabel(answered)).toBe('More reviews');
    expect(moreReviewsLabel({ ...held, pending: 0, pending_execution: 0 })).toBe('More reviews');
    expect(moreReviewsLabel()).toBe('More reviews');
    const full = { ...held, maximum: 3, wait };
    expect(block(true, ['hosted'], [full])).toMatch(
      /More reviews after the 1 queued<\/label>(?:(?!<label).)*<input[^>]*value="0"/u,
    );
  });
  // Ben, 26 Dec 2026: changing the number on the right and saving at the
  // bottom left was a trek each time. Save sits beside the number on every lane.
  it('keeps the rounds Save beside the number and other main buttons last', () => {
    const source = readFileSync(new URL('./review-scheduling.tsx', import.meta.url), 'utf8');
    const rows = source.split('<div className="popup-buttons">').slice(1);
    expect(rows).toHaveLength(5);
    for (const row of rows) {
      const inside = row.slice(0, row.indexOf('</div>'));
      expect(inside.includes('{save}') || inside.split('<button').at(-1)?.includes('className="primary"')).toBe(true);
    }
    const save =
      /aria-label="Increase"[^>]*>\+<\/button><\/div><\/div><button class="primary" type="submit"[^>]*>Save</u;
    for (const closed of [true, false]) {
      const html = block(true, ['hosted'], [{ ...lane('hosted'), closed }]);
      expect(html).toMatch(save);
      expect(html.includes('<button class="text-button" type="button">Close Hosted Reviews<')).toBe(!closed);
    }
  });
  it.each(['hosted', 'cli'] as const)('has one Save for the %s limit and early stop together', (channel) => {
    const html = block(true, [channel], [lane(channel)]);
    expect(html).toContain('Clean reviews in a row');
    expect(html.match(/type="submit"[^>]*>Save<\/button>/gu)).toHaveLength(1);
  });
  it.each(['hosted', 'cli'] as const)('keeps the next %s review when zero more are requested', (channel) => {
    const open = { ...lane(channel), used: 4, minimum: 5, maximum: 6 };
    for (const work of [
      { place: 1, pending: 0 },
      { place: 1, pending: 1, pending_execution: 1 },
      { pending: 1, pending_execution: 1 },
      { pending: 1, pending_adjudication: 1 },
    ]) {
      const progress = { ...open, ...work };
      const html = block(true, [channel], [progress]);
      expect(html).toMatch(/More reviews[^<]*<\/label>(?:(?!<label).)*<input[^>]*min="0"/u);
      expect(roundsOutcomeText(progress, { maximum: 0 })).toBe('Keep the current work. Up to 5 reviews in total.');
    }
    expect(roundsOutcomeText(open, { maximum: 0 })).toContain('Use Close');
    expect(agreedGrant({ maximum: '0', minimum: '1', edited: 'maximum' })).toEqual({ minimum: '0', maximum: '0' });
  });
  it('says what saving would lead to in one total', () => {
    const open = { ...lane('cli'), used: 3, maximum: 5 };
    expect(roundsOutcomeText(open, { maximum: 4 })).toBe('Up to 7 reviews in total.');
    expect(roundsOutcomeText({ ...open, pending: 1 }, { maximum: 4 })).toBe('Up to 8 reviews in total.');
    expect(roundsOutcomeText({ ...open, closed: true }, { maximum: 1 })).toBe(
      'Reviews can start again, up to 4 reviews in total.',
    );
    expect(roundsOutcomeText(open, { streak: 3 })).toBeUndefined();
    const clean = { ...open, used: 3, dry: 1, minimum: 1, taper: 2 };
    expect(roundsOutcomeText(clean, { streak: 1 })).toBe('Saving stops new reviews: already 1 clean in a row.');
    expect(roundsOutcomeText({ ...clean, minimum: 3 }, { streak: 1 })).toBe(
      'Saving may stop new reviews: already 1 clean in a row.',
    );
    expect(roundsOutcomeText({ ...clean, minimum: 4 }, { streak: 1 })).toBeUndefined();
    expect(roundsOutcomeText({ ...clean, dry: 0 }, { streak: 1 })).toBeUndefined();
    expect(roundsOutcomeText({ ...clean, closed: true }, { streak: 1 })).toBeUndefined();
    // A longer streak restarts a lane that stopped early, but never a closed one.
    const early = { ...open, dry: 2, tapered: true };
    expect(roundsOutcomeText(early, { streak: 3 })).toBe('Reviews can start again, up to 5 reviews in total.');
    expect(roundsOutcomeText({ ...early, closed: true }, { streak: 3 })).toBeUndefined();
    expect(earlyStopText(2, 0)).toBe('Stops early after 2 clean in a row');
    expect(earlyStopText(1, 3)).toBe('Stops early after 1 clean review, but not before 3 more');
  });
  it('opens the rounds dialog with what the lane still allows', () => {
    const open = { ...lane('cli'), configured: true, closed: false, tapered: false, dry: 0, taper: 2 };
    expect(remainingGrant({ ...open, minimum: 3, maximum: 6, used: 1, pending: 1 })).toEqual({
      maximum: '4',
      minimum: '1',
    });
    // The minimum is already met.
    expect(remainingGrant({ ...open, minimum: 2, maximum: 6, used: 3, pending: 0 })).toEqual({
      maximum: '3',
      minimum: '0',
    });
    // Nothing more is allowed.
    const none = { maximum: '0', minimum: '0' };
    const unused = { ...open, minimum: 2, maximum: 6, used: 0, pending: 0 };
    expect(remainingGrant({ ...unused, closed: true })).toEqual(none);
    expect(remainingGrant({ ...unused, used: 6 })).toEqual(none);
    expect(remainingGrant({ ...unused, used: 5, pending: 1 })).toEqual(none);
    expect(remainingGrant({ ...unused, configured: false })).toEqual(none);
    expect(remainingGrant()).toEqual(none);
    const html = block(true, ['cli'], [{ ...unused, used: 1 }]);
    expect(html).toMatch(/More reviews<\/label>(?:(?!<label).)*<input[^>]*value="5"/u);
    expect(html).toMatch(/at least this many more<\/label>(?:(?!<label).)*<input[^>]*value="1"/u);
    expect(html).not.toContain('Not saved');
  });
  it('hides a lane button the PR does not have and all controls for read-only viewers', () => {
    const hostedOnly = block(true, ['hosted']);
    expect(hostedOnly).toContain('<summary aria-label="Hosted rounds" title=');
    expect(hostedOnly).not.toContain('CLI rounds');
    expect(hostedOnly).not.toContain('<summary aria-label="Close reviews" title=');
    const readonly = block(false, ['hosted', 'cli']);
    expect(readonly).not.toMatch(/aria-label="(?:Hosted|CLI) rounds"|>Priority</u);
    expect(readonly).not.toContain('<summary aria-label="Close reviews" title=');
    expect(readonly).toContain('Reviews paused');
  });
});

it('keeps a slow, failed or not yet shown round save on the row', () => {
  const status = (change: Partial<ComponentProps<typeof RoundSaveStatus>>) =>
    renderToStaticMarkup(
      <RoundSaveStatus name="Hosted" busy={false} error={undefined} saved={false} dropped={false} {...change} />,
    );
  expect(status({})).toBe('');
  expect(status({ busy: true })).toContain('Saving…');
  expect(status({ error: new Error('lost') })).toContain('role="alert"');
  expect(status({ saved: true })).toContain('Round change saved.');
  expect(status({ dropped: true })).toContain('Not saved');
  expect(status({ dropped: true, busy: true })).toContain('Saving…');
});

it('keeps "at least" and "up to" from contradicting each other', () => {
  expect(agreedGrant({ maximum: '1', minimum: '2', edited: 'minimum' })).toEqual({ maximum: '2', minimum: '2' });
  expect(agreedGrant({ maximum: '1', minimum: '3', edited: 'maximum' })).toEqual({ maximum: '1', minimum: '1' });
  expect(agreedGrant({ maximum: '15', minimum: '3', edited: 'maximum' })).toEqual({ maximum: '15', minimum: '3' });
  expect(agreedGrant({ maximum: '', minimum: '3', edited: 'maximum' })).toEqual({ maximum: '', minimum: '3' });
});

describe('one Save for a limit and an early stop', () => {
  const changes: ReviewRoundChange[] = [
    { action: 'grant', minimum: 0, maximum: 4 },
    { action: 'taper', taper: 3 },
  ];
  const receipt = (revision: number) => ({
    pull_number: 7,
    channel: 'cli' as const,
    revision,
    epoch: 1,
    outcome: 'granted' as const,
  });
  it('sends each change on the revision the last one made, under its own steady key', async () => {
    const send = vi.fn(async (revision: number) => receipt(revision + 1));
    expect(await sendRoundChanges({ revision: 5, changes }, 'key', send)).toEqual({
      revision: 7,
      sent: ['grant', 'taper'],
    });
    expect(send.mock.calls).toEqual([
      [5, changes[0], 'key'],
      [6, changes[1], 'key_taper'],
    ]);
  });
  it('reports what was saved when the second change is refused, and retries both when its outcome is unknown', async () => {
    const fail = (error: unknown) => vi.fn().mockResolvedValueOnce(receipt(6)).mockRejectedValueOnce(error);
    const refused = new ApiError('review_round_revision_conflict', 'changed', 409);
    expect(await sendRoundChanges({ revision: 5, changes }, 'key', fail(refused))).toEqual({
      revision: 6,
      sent: ['grant'],
      refused,
    });
    const lost = new ApiError('connection_failed', 'lost', 0, true);
    await expect(sendRoundChanges({ revision: 5, changes }, 'key', fail(lost))).rejects.toBe(lost);
  });
});
