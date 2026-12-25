import type { ComponentProps } from 'react';
import { describe, expect, it, vi } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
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
  reviewSchedulingKey,
} from './review-scheduling';
import type { ReviewRoundProgress } from './review-progress';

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
      <QueryClientProvider client={client}>
        <WorkspaceContext.Provider value={{ session, key, home: '/projects/project_one', fail: vi.fn() }}>
          <ReviewSchedulingBar />
          <ReviewPullSchedulingControl number={7} />
          <ReviewPullSchedulingControl number={8} />
        </WorkspaceContext.Provider>
      </QueryClientProvider>,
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
      expect(html.includes('<summary>Scheduling</summary>')).toBe(writes);
      expect(html.includes('title="Pause new Hosted and CLI reviews. Reviews already running can finish."')).toBe(
        writes,
      );
      expect(
        html.includes('<summary title="Allow new Hosted and CLI reviews to start again.">Resume Reviews</summary>'),
      ).toBe(writes);
      expect(html.includes('Authorizing worker')).toBe(writes);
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
      'Manage Hosted round limits and the clean-streak target.',
      'Manage CLI round limits and the clean-streak target.',
    ])
      expect(html).toContain(`title="${help}"`);
    // Each menu offers more rounds, the clean-streak target and closing the lane.
    for (const text of ['Set remaining rounds', 'Clean-streak target', 'Close Hosted Lane', 'Close CLI Lane'])
      expect(html).toContain(text);
    expect(html).toContain(
      '4 of 4 rounds taken: 4 decided, 0 awaiting adjudication · Rounds used up. Clean-streak target 2.',
    );
    expect(html).not.toContain('not counted');
    // The input counts rounds from now; the live line shows the resulting total.
    expect(html).toContain('New limit: 5 total, so 1 new review can start.');
    expect(html).toContain('1 more beyond 4 done: cap 5 total, minimum 4 total');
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
  it('breaks rounds taken into decided, awaiting and running work and names uncounted runs', () => {
    const busy = {
      ...lane('hosted'),
      maximum: 33,
      used: 29,
      pending: 3,
      pending_execution: 1,
      pending_adjudication: 2,
    };
    const html = block(true, ['hosted'], [busy], { hosted: 33 });
    expect(html).toContain(
      '32 of 33 rounds taken: 29 decided, 2 awaiting adjudication, 1 queued or running. Clean-streak target 2.',
    );
    // A request held behind a retry wait is queued, not running, and the new
    // limit says it keeps its round rather than that nothing can start.
    const waiting = {
      ...lane('hosted'),
      maximum: 32,
      used: 27,
      pending: 1,
      pending_execution: 1,
      pending_adjudication: 0,
      wait: { paused: false, retry_not_before: '2026-12-06T07:30:00Z' },
    };
    const queued = block(true, ['hosted'], [waiting]);
    expect(queued).toContain('28 of 32 rounds taken: 27 decided, 0 awaiting adjudication, 1 queued.');
    expect(queued).toContain(
      'New limit: 32 total: the 1 review already holding a round keeps it, and 4 more reviews can start after it.',
    );
    expect(queued).toContain('More rounds beyond the 27 done and 1 pending, up to');
    expect(html).toContain('<p>2 runs not counted</p>');
    // One more is a round beyond the three reviews already holding one.
    expect(html).toContain('1 more beyond 29 done and 3 pending: cap 33 total');
    expect(html).toContain(
      'New limit: 33 total: the 3 reviews already holding a round keep them, and 1 more review can start after them.',
    );
    // Matching counts add no line.
    expect(block(true, ['hosted'], [busy], { hosted: 31 })).not.toContain('not counted');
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
    // Nothing more is allowed, so the smallest grant that reopens the lane.
    const smallest = { maximum: '1', minimum: '0' };
    const unused = { ...open, minimum: 2, maximum: 6, used: 0, pending: 0 };
    expect(remainingGrant({ ...unused, closed: true })).toEqual(smallest);
    expect(remainingGrant({ ...unused, used: 6 })).toEqual(smallest);
    expect(remainingGrant({ ...unused, used: 5, pending: 1 })).toEqual(smallest);
    expect(remainingGrant({ ...unused, configured: false })).toEqual(smallest);
    expect(remainingGrant()).toEqual(smallest);
    const html = block(true, ['cli'], [{ ...unused, used: 1 }]);
    expect(html).toMatch(/up to<input[^>]*value="5"/u);
    expect(html).toMatch(/At least this many more<input[^>]*value="1"/u);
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
