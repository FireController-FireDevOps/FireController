// State gallery: one PR for each state a review lane, CI pill or merge pill can
// show. Each title names the state, so a page of them reads as a catalogue.
import type { ReviewRoundProgress } from '../../src/review-progress';
import type { ReviewRecordHold } from '../../src/review-record-holds';
import type { PageQuestion } from '../../src/generated/api-types';
import type { ReviewAttemptItem } from '../../src/types';
import {
  ago,
  attempt,
  attemptOf,
  baseOf,
  days,
  headOf,
  hours,
  id,
  minutes,
  project,
  pull,
  run,
  sha,
  workerID,
  type DemoJob,
  type DemoProject,
  type DemoPull,
} from './build';

const at = 'gallery';
const own = project(at, 'State gallery');
type Input = Omit<Parameters<typeof pull>[1], 'number' | 'title'>;
const pulls: DemoPull[] = [];
let number = 100;
function add(title: string, make: (number: number) => Input): void {
  number += 1;
  const input = make(number);
  pulls.push(pull(at, { number, title, ...input, extra: { queue_position: number - 100, ...input.extra } }));
}
const queued = { pending: 1, pending_execution: 1 };
const issued = '4200000001';

// A lane whose newest attempt has not finished.
const open = (
  title: string,
  channel: 'hosted' | 'cli',
  state: ReviewAttemptItem['state'],
  extra: { minutesAgo: number } & Partial<ReviewAttemptItem>,
  progress?: (item: ReviewAttemptItem, n: number) => Partial<ReviewRoundProgress>,
) =>
  add(title, (n) => {
    const item = attempt(at, n, channel, state, extra);
    return { attempts: [item], [channel]: { ...queued, ...progress?.(item, n) } };
  });
// A lane whose newest attempt stopped before a review ran.
const stopped = (
  title: string,
  channel: 'hosted' | 'cli',
  reason: string,
  extra: Partial<ReviewAttemptItem> = {},
  progress?: (item: ReviewAttemptItem) => Partial<ReviewRoundProgress>,
) =>
  add(title, (n) => {
    const item = attempt(at, n, channel, 'held', { minutesAgo: 20, finished: 18, reason, ...extra });
    return { attempts: [item], [channel]: progress?.(item) };
  });

// The front of the queue is an ordinary PR, so every state below keeps its own.
add('Ready for its next review', () => ({}));

open('Checking limits before a review', 'hosted', 'preparing', { minutesAgo: 1 });
open('Checking limits before a CLI review', 'cli', 'preparing', { minutesAgo: 1 });
open('Sending a review request', 'hosted', 'prepared', { minutesAgo: 1 });
open('Posting a review request', 'hosted', 'posting', { minutesAgo: 1 });
open('Review requested, no sign of it yet', 'hosted', 'active', { minutesAgo: 3, trigger_id: issued });
open('Review requested, being watched', 'hosted', 'uncertain', {
  minutesAgo: 4,
  trigger_id: issued,
  reason: 'hosted_observation_pending',
});
open('Hosted review running', 'hosted', 'active', { minutesAgo: 9, trigger_id: issued }, (item, n) => ({
  activity_evidence: {
    attempt_id: item.source_attempt_id,
    head_sha: headOf(at, n),
    kind: 'hosted_check_observed',
    observed_at: ago(7),
    trigger_id: issued,
    check_run_id: 4200000002,
    check_started_at: ago(8),
  },
}));
open('CLI review running', 'cli', 'active', { minutesAgo: 6 }, (item, n) => ({
  activity_evidence: {
    attempt_id: item.source_attempt_id,
    head_sha: headOf(at, n),
    kind: 'cli_process_spawned',
    observed_at: ago(5),
    process_started_at: ago(5),
  },
}));
open('CLI review starting', 'cli', 'active', { minutesAgo: 1 });
open('Stuck: no result after an hour', 'hosted', 'active', { minutesAgo: 70, trigger_id: issued }, (item, n) => ({
  submission_evidence: {
    attempt_id: item.source_attempt_id,
    head_sha: headOf(at, n),
    trigger_id: issued,
    submitted_at: ago(69),
  },
}));
open('Earlier attempt kept on record', 'cli', 'active', { minutesAgo: 3 * hours }, () => ({
  pending: 0,
  pending_execution: 0,
}));

add('Waiting in both queues', () => ({
  hosted: { ...queued, queued_since: ago(12), queue: { ahead: [101], ahead_count: 1 }, place: 2, place_behind: 101 },
  cli: {
    ...queued,
    queued_since: ago(3),
    queue: { ahead: [101, 102, 103, 104, 105], more: true, ahead_count: 9 },
    place: 10,
    place_behind: 109,
  },
}));
add('Queued behind a running review, CLI paused', () => ({
  hosted: { ...queued, queued_since: ago(30), wait: { paused: false, queue_ahead_pull_number: 107 } },
  cli: { ...queued, queued_since: ago(30), wait: { paused: true } },
}));
add('Waiting for a FireController update', () => ({
  hosted: { ...queued, queued_since: ago(2), deployment_draining: true },
  cli: { ...queued, queued_since: ago(2), deployment_draining: true },
}));
add('Rate limited, with a retry time', (n) => {
  const hosted = attempt(at, n, 'hosted', 'held', {
    minutesAgo: 16,
    finished: 15,
    reason: 'hosted_allowance_cooldown',
  });
  const cli = attempt(at, n, 'cli', 'held', { minutesAgo: 26, finished: 25, reason: 'allowance_exhausted' });
  return {
    attempts: [hosted, cli],
    hosted: {
      ...queued,
      queued_since: ago(15),
      wait: { paused: false, baseline_attempt_id: hosted.source_attempt_id, retry_not_before: minutes(24) },
    },
    cli: {
      ...queued,
      queued_since: ago(25),
      wait: {
        paused: false,
        baseline_attempt_id: cli.source_attempt_id,
        retry_not_before: minutes(80),
        cli_allowance: {
          kind: 'cli_exhausted',
          observed_at: ago(25),
          remaining: 0,
          limit: 10,
          full_capacity_in_ms: 105 * 60_000,
          rolling_window_ms: 3_600_000,
        },
      },
    },
  };
});
add('Stopped by CodeRabbit’s chat limit', () => ({
  hosted: {
    ...queued,
    queued_since: ago(15),
    queue: { ahead_count: 1, ahead: [101] },
    wait: {
      paused: false,
      baseline_attempt_id: `review_attempt_${'c'.repeat(32)}`,
      retry_not_before: minutes(19),
    },
    wait_chat_limit: true,
  },
}));
add('Rate limited, retry due now', (n) => {
  const item = attempt(at, n, 'hosted', 'rate_limited', {
    minutesAgo: 60,
    finished: 59,
    reason: 'hosted_allowance_cooldown',
  });
  return {
    attempts: [item],
    hosted: {
      ...queued,
      queued_since: ago(59),
      wait: { paused: false, baseline_attempt_id: item.source_attempt_id, retry_not_before: ago(1) },
    },
  };
});
add('Waiting for GitHub’s request limit', (n) => {
  const item = attempt(at, n, 'cli', 'held', {
    minutesAgo: 9,
    finished: 8,
    reason: 'preparation_source_refresh_provider_rate_limited',
  });
  return {
    attempts: [item],
    cli: {
      ...queued,
      queued_since: ago(10),
      source_retry: {
        attempt_id: item.source_attempt_id,
        observed_at: ago(8),
        retry_not_before: minutes(18),
        sequence: 1,
      },
    },
  };
});

const reply = 'hosted_allowance_reply_pending';
const replyWait = (item: ReviewAttemptItem, state: 'waiting' | 'replied' | 'expired', outcome?: string) => ({
  reply_wait: {
    operation_id: id('review_operation', item.source_attempt_id),
    attempt_id: item.source_attempt_id,
    state,
    checks: 3,
    deadline_at: state === 'waiting' ? minutes(30) : ago(2),
    ...(state === 'waiting' ? { next_check_at: minutes(5) } : {}),
    ...(outcome ? { outcome } : {}),
  },
});
stopped('CodeRabbit has not replied yet', 'hosted', reply, {}, (item) => replyWait(item, 'waiting'));
stopped('CodeRabbit never replied', 'hosted', reply, {}, (item) => replyWait(item, 'expired'));
stopped('CodeRabbit replied, request refused', 'hosted', reply, {}, (item) =>
  replyWait(item, 'replied', 'request_conflict'),
);
stopped('Rate limit lasts past the deadline', 'hosted', reply, {}, (item) =>
  replyWait(item, 'waiting', 'reply_cooldown_window_elapsed'),
);
stopped('Rate limit outlasted the checks', 'hosted', reply, {}, (item) =>
  replyWait(item, 'expired', 'reply_cooldown_window_elapsed'),
);
stopped('Too many checks of the same limit', 'hosted', reply, {}, (item) =>
  replyWait(item, 'expired', 'generation_limit'),
);
stopped('No room for a replacement request', 'hosted', reply, {}, (item) =>
  replyWait(item, 'expired', 'replacement_request_capacity'),
);
stopped('Limit check ended with no reply', 'hosted', reply);
stopped('Limit reply could not be verified', 'hosted', 'hosted_allowance_unproven');
stopped('CLI quota check failed', 'cli', 'allowance_provider_lookup_failed');
stopped('Stopped by GitHub’s request limit', 'cli', 'preparation_source_resolution_provider_rate_limited');
stopped('Stopped behind earlier work', 'cli', 'predecessor_unfinished');
stopped('Stopped: the branch changed', 'cli', 'source_changed');
stopped('Stopped: parent branch moved', 'hosted', 'predecessor_parent_moved');
stopped('Stopped: findings arrived from another PR', 'hosted', 'routed_findings_pending');
stopped('Stopped with no reason recorded', 'cli', '', { state: 'failed', reason: undefined });
stopped('Review finished but could not be imported', 'hosted', 'hosted_finished_incomplete', {
  state: 'failed',
  trigger_id: issued,
});
stopped('Outcome not confirmed', 'cli', 'execution_interrupted', {
  state: 'uncertain',
  finished_at: '',
  duration_seconds: null,
});
stopped('Outcome unknown', 'cli', '', { state: 'unknown', reason: undefined });
stopped('Attempt cancelled', 'cli', '', { state: 'cancelled', reason: undefined });

add('Findings to decide', (n) => {
  const items = [
    run(at, n, 'hosted', { minutesAgo: 40, found: 4, undecided: true }),
    run(at, n, 'cli', { minutesAgo: 25, found: 1, undecided: true }),
  ];
  return {
    runs: items,
    attempts: items.map((item) => attemptOf(at, item)),
    hosted: { pending: 1, pending_adjudication: 1 },
    cli: { used: 3, pending: 1, pending_adjudication: 1 },
  };
});
add('Partial review with findings to decide', (n) => {
  const item = run(at, n, 'cli', {
    minutesAgo: 50,
    found: 2,
    undecided: true,
    outcome: 'failed',
    complete: false,
    retained_undecided: 2,
    coverage_limits: ['files_skipped'],
  });
  return {
    runs: [item],
    attempts: [{ ...attemptOf(at, item), state: 'failed', reason: 'coverage_partial' }],
    cli: { retained_adjudication_pending: true },
  };
});
add('Fixes due', (n) => {
  const items = [
    run(at, n, 'hosted', { minutesAgo: 80, found: 3, accepted: 2, unfixed: 1 }),
    run(at, n, 'cli', { minutesAgo: 65, found: 5, accepted: 3, unfixed: 3 }),
  ];
  return {
    runs: items,
    attempts: items.map((item) => attemptOf(at, item)),
    hosted: { used: 1, fixes_pending: true },
    cli: { used: 4, fixes_pending: true },
  };
});
add('Review stage not reported', () => ({
  hosted: { pending: 1, pending_execution: undefined, pending_adjudication: undefined },
  cli: { pending: 1, pending_execution: undefined, pending_adjudication: undefined, maximum: 1 },
}));
add('Rounds closed, stage not reported', () => ({
  hosted: { closed: true, pending: 1, pending_execution: undefined, pending_adjudication: undefined },
  cli: { closed: true },
}));
add('Rounds closed while a review runs', () => ({
  hosted: { closed: true, ...queued, queued_since: ago(4) },
  cli: { closed: true },
}));
add('Rounds used up', () => ({ hosted: { used: 4 }, cli: { used: 4, closed: true } }));
add('Clean streak met', () => ({
  hosted: { used: 2, dry: 2, tapered: true },
  cli: { used: 3, dry: 2, tapered: true, closed: true },
}));
add('Earlier clean-streak stop kept', () => ({ hosted: { used: 2, dry: 1, tapered: true }, cli: { used: 1 } }));
add('Closed by hand', () => ({ hosted: { closed: true }, cli: { closed: true } }));
add('No limit on rounds', () => ({
  hosted: { used: 7, minimum: 0, maximum: 0, maximum_unbounded: true },
  cli: { used: 1, dry: 1, minimum: 0, maximum: 0, maximum_unbounded: true },
}));
add('Lanes not set up', (n) => {
  const none = { configured: false, revision: 0, epoch: 0, minimum: 0, maximum: 0, taper: 0 };
  return {
    hosted: none,
    cli: none,
    runs: [run(at, n, 'manual', { minutesAgo: 3 * hours, found: 1, source: 'manual' })],
  };
});
add('Incoming findings from other PRs', () => ({ hosted: { closed: true }, cli: { closed: true }, incoming: 2 }));
add('Full CI waits for its place in the stack', () => ({
  hosted: { closed: true },
  cli: { closed: true },
  fullCIWaits: true,
  extra: {
    base_ref: 'feature/three',
    ci_state: 'pending',
    merge_status: { state: 'blocked', reason: 'github_blocked' },
    observation: {
      state: 'current',
      checked_at: ago(2),
      ci_checked_at: ago(2),
      ci_gate_state: 'pending',
      ci_error: 'ci_required_checks_pending',
    },
  },
}));
add('A saved review record that can’t be read', () => ({ unreadable: true }));
const hold = (n: number, record: string, problem: string, actions: ReviewRecordHold['actions'], channel = '') => ({
  project_id: own.id,
  pull_number: n,
  record,
  ...(channel ? { channel } : {}),
  problem,
  actions,
  token: sha(`${at}/${n}/${record}`).padEnd(64, '0'),
});
add('Can’t tell if a review still runs', (n) => ({
  unreadable: true,
  recordHolds: [
    hold(
      n,
      'running_review',
      "Can't tell if the last review is still running.",
      [
        {
          action: 'treat_as_ended',
          label: 'Treat as ended',
          effect:
            "Ends this Hosted review here, without a result, and lets the PR's reviews go on. It isn't counted as used. If CodeRabbit is still working on it, the next review may use up one more of its reviews; a result that still comes in is kept as a review from outside FireController.",
        },
      ],
      'hosted',
    ),
  ],
}));
add('Can’t tell how many reviews are left', (n) => ({
  unreadable: true,
  recordHolds: [
    hold(
      n,
      'rounds',
      "Can't tell how many Hosted reviews are left.",
      [
        {
          action: 'set_reviews_left',
          label: 'Set reviews left',
          effect:
            "Sets how many more Hosted reviews this PR gets, on top of the 2 already done. 0 means no more. Each one uses CodeRabbit's allowance.",
        },
      ],
      'hosted',
    ),
  ],
}));
add('Can’t tell if the PR is paused', (n) => ({
  unreadable: true,
  recordHolds: [
    hold(n, 'pause', "Can't tell if this PR is paused.", [
      {
        action: 'keep_paused',
        label: 'Keep paused',
        effect: 'No automatic reviews of this PR until someone resumes it.',
      },
      { action: 'resume', label: 'Resume', effect: 'Reviews of this PR go on while it has any left.' },
    ]),
  ],
}));
add('A review FireController couldn’t read', (n) => ({
  hosted: { unread_reviews: true },
  attempts: [
    attempt(at, n, 'hosted', 'failed', {
      minutesAgo: 95,
      finished: 80,
      trigger_id: issued,
      reason: 'hosted_finished_incomplete',
    }),
  ],
}));
add('Too many files to review', () => ({
  extra: {
    diff: { files: 143, additions: 12840, deletions: 9310 },
    review_size: {
      pull_number: number,
      suggested_max_pr_files: 80,
      max_review_files: 100,
      files: 143,
      excess_files: 43,
      above_suggested: true,
      message: 'This PR has 143 files, 43 over the limit.',
    },
  },
}));

add('Many review rounds', (n) => {
  const unlimited = { minimum: 0, maximum: 0, maximum_unbounded: true };
  const rounds = (channel: 'hosted' | 'cli', gap: number, accepted: number[]) =>
    accepted.map((count, index) =>
      run(at, n, channel, { minutesAgo: 32 + index * gap, found: count + 1, accepted: count }),
    );
  const items = [
    ...rounds('hosted', 480, [0, 0, 1, 0, 2, 1, 3, 5, 6]),
    ...rounds('cli', 104, [0, 0, 0, 2, 1, 0, 3, 1, 4, 2, 0, 3, 5, 2, 1, 3, 4, 2, 5, 3, 4, 1, 5, 3, 6, 4, 2, 5, 6, 4]),
  ].sort((a, b) => Date.parse(b.finished_at) - Date.parse(a.finished_at));
  return {
    runs: items,
    hosted: { used: 9, ...unlimited },
    cli: { used: 30, ...unlimited },
    // CLI has gone quiet while Hosted found a major two rounds ago.
    extra: { levelled_off: { cli: { rounds: 3, average_score: 0 } } },
  };
});
add('Every kind of review result', (n) => {
  const items = [
    run(at, n, 'hosted', { minutesAgo: 30 * hours, found: 7, accepted: 2, routed: 3 }),
    run(at, n, 'hosted', { minutesAgo: 26 * hours, found: 2, accepted: 1, source: 'github-hosted-observer' }),
    run(at, n, 'hosted', { minutesAgo: 20 * hours }),
    run(at, n, 'hosted', { minutesAgo: 15 * hours, outcome: 'failed', complete: false }),
    run(at, n, 'hosted', { minutesAgo: 11 * hours, outcome: 'cancelled', complete: false }),
    run(at, n, 'hosted', { minutesAgo: 8 * hours, outcome: 'rate_limited', complete: false }),
    run(at, n, 'hosted', { minutesAgo: 5 * hours, found: 1 }),
    run(at, n, 'cli', { minutesAgo: 9 * hours, outcome: 'uncertain', complete: false }),
    run(at, n, 'cli', { minutesAgo: 7 * hours, outcome: 'unknown', complete: false, attributable: false }),
    run(at, n, 'cli', { minutesAgo: 90, outcome: 'prepared', complete: false }),
    run(at, n, 'cli', { minutesAgo: 60, outcome: 'posting', complete: false }),
    run(at, n, 'cli', { minutesAgo: 30, outcome: 'active', complete: false }),
    run(at, n, 'subagent', { minutesAgo: 6 * hours, found: 3, accepted: 1 }),
    run(at, n, 'manual', { minutesAgo: 4 * hours, found: 1, accepted: 1, source: 'manual' }),
  ];
  const decisions = items[0].findings;
  // These decisions show the rating before correction alongside the current one.
  decisions[0].original_severity = 'medium';
  decisions[1].original_severity = 'high';
  decisions[1].severity_reason = 'Only an empty feed is affected. Saved articles are still available.';
  decisions[2].original_severity = 'unknown';
  decisions[4].original_severity = 'low';
  decisions[5].original_severity = 'info';
  decisions[5] = { ...decisions[5], disposition: 'deferred', decision_reason: 'Worth doing later.' };
  decisions[6] = {
    ...decisions[6],
    operational_proof: {
      digest: 'a'.repeat(64),
      note: 'Checked on the live page.',
      actor_id: 'credential_demo',
      recorded_at: ago(hours),
    },
  };
  decisions[2].route = {
    ...decisions[2].route!,
    disposition: 'rejected',
    reason: 'Already covered.',
    actor: 'credential_demo',
    decided_at: ago(hours),
  };
  const route = decisions[3].route!;
  decisions[3].route = {
    ...route,
    disposition: 'accepted',
    reason: 'Fixed there.',
    actor: 'credential_demo',
    decided_at: ago(hours),
  };
  decisions[4].route = {
    ...decisions[4].route!,
    state: 'superseded',
    disposition: 'deferred',
    reason: 'Worth doing later.',
  };
  return {
    runs: items,
    attempts: items.slice(0, 3).map((item) => attemptOf(at, item)),
    hosted: { used: 3 },
    cli: { used: 1, maximum: 6 },
  };
});

// CI pills.
const ci = (
  title: string,
  state: 'unknown' | 'pending' | 'success' | 'failure' | 'not_required',
  observation: object,
  extra = {},
) =>
  add(title, () => ({
    extra: {
      ci_state: state,
      observation: { state: 'current', checked_at: ago(2), ci_checked_at: ago(2), ...observation },
      ...extra,
    },
  }));
ci('CI waiting to start', 'pending', {
  ci_gate_state: 'pending',
  ci_error: 'ci_required_checks_pending',
  ci_timing: { queued_at: ago(3) },
});
ci('CI running', 'pending', {
  ci_gate_state: 'pending',
  ci_review_check: 'required',
  ci_error: 'ci_required_checks_pending',
  ci_timing: { started_at: ago(6), typical_seconds: 900 },
});
ci('CI failed', 'failure', { ci_gate_state: 'failure', ci_required_checks: 6, ci_failed_checks: 3 });
ci('CI not needed', 'not_required', { ci_gate_state: 'not_required' });
ci('CI result is for an older base', 'success', { state: 'comparison_changed', ci_error: 'ci_merge_base_mismatch' });
ci('CI rerun not verified', 'success', { ci_error: 'ci_later_rerun_unproven' });
ci('CI checks not reported', 'unknown', { ci_gate_state: 'unknown', ci_error: 'ci_required_check_missing' });
ci(
  'CI blocked by conflicts',
  'unknown',
  { ci_gate_state: 'unknown', ci_error: 'ci_required_check_missing' },
  {
    mergeability: 'conflicting',
    merge_status: { state: 'blocked', reason: 'github_dirty' },
  },
);
ci('CI check timed out', 'unknown', { state: 'overdue', next_check_at: ago(20), ci_error: 'ci_provider_timeout' });
ci('CI could not be read', 'unknown', {
  state: 'retrying',
  error: 'provider_unavailable',
  next_check_at: minutes(3),
  ci_error: 'ci_provider_rate_limited',
});
ci('CI never checked', 'unknown', { state: 'waiting', checked_at: undefined, ci_checked_at: undefined });
ci('PR not being watched', 'unknown', { state: 'not_enrolled', checked_at: undefined, ci_checked_at: undefined });
ci('GitHub reads turned off', 'unknown', { state: 'unavailable', checked_at: undefined, ci_checked_at: undefined });

// Merge pills. Closed lanes let the merge control and pill show their own state.
const closed = { hosted: { closed: true }, cli: { closed: true } };
const merge = (title: string, extra: Input['extra']) => add(title, () => ({ ...closed, extra }));
merge('Ready to merge', {});
merge('Merge state unknown', {
  mergeability: 'unknown',
  merge_status: { state: 'unknown', reason: 'merge_state_unknown' },
});
merge('Behind its base', { merge_status: { state: 'blocked', reason: 'github_behind' } });
merge('Has conflicts', { mergeability: 'conflicting', merge_status: { state: 'blocked', reason: 'github_dirty' } });
merge('Draft', { is_draft: true, merge_status: { state: 'blocked', reason: 'github_draft' } });
merge('Waiting for merge hooks', { merge_status: { state: 'pending', reason: 'github_has_hooks' } });
merge('Being rechecked after another merge', { merge_status: { state: 'pending', reason: 'gate_rechecking' } });
merge('Merge waiting for the recheck', {
  merge_status: {
    state: 'pending',
    reason: 'gate_rechecking',
    merge_request: { state: 'waiting', requested_at: ago(1), expires_at: ago(-29) },
  },
});
merge('Merge dropped after a failed check', {
  merge_status: {
    state: 'blocked',
    reason: 'github_blocked',
    merge_request: {
      state: 'dropped',
      message: 'Not merged. "Test" failed.',
      requested_at: ago(6),
      expires_at: ago(-24),
    },
  },
});
merge('Auto-merge by merge commit', {
  merge_status: {
    state: 'blocked',
    reason: 'github_blocked',
    auto_merge: { method: 'merge', enabled_by: 'robin-reads', enabled_at: ago(90) },
  },
});
merge('Auto-merge by squash', {
  merge_status: {
    state: 'pending',
    reason: 'github_unstable',
    auto_merge: { method: 'squash', enabled_by: 'robin-reads' },
  },
});
merge('Auto-merge by rebase', {
  merge_status: { state: 'ready', reason: 'github_clean', auto_merge: { method: 'rebase', enabled_by: 'robin-reads' } },
});
merge('Merging not allowed here', {
  merge_status: { state: 'ready', reason: 'github_clean', unavailable_action: 'merge' },
});
merge('Auto-merge cannot be turned on', {
  merge_status: { state: 'blocked', reason: 'github_blocked', unavailable_action: 'enable' },
});
merge('Auto-merge cannot be turned off', {
  merge_status: {
    state: 'blocked',
    reason: 'github_blocked',
    unavailable_action: 'disable',
    auto_merge: { method: 'squash', enabled_by: 'robin-reads' },
  },
});
for (const [title, auto_merge] of [
  ['Only reviews hold the merge', undefined],
  ['Auto-merge on while reviews are open', { method: 'merge', enabled_by: 'robin-reads', enabled_at: ago(12) }],
] as const)
  add(title, () => ({
    extra: {
      ci_state: 'success',
      observation: {
        state: 'current',
        checked_at: ago(2),
        ci_checked_at: ago(2),
        ci_gate_state: 'success',
        ci_review_check: 'holding',
      },
      merge_status: { state: 'blocked', reason: 'github_blocked', auto_merge },
    },
  }));
add('Parent PR changed', () => ({
  extra: {
    parent_pull_number: 101,
    parent_base_moved: true,
    base_ref: 'feature/one',
    stack_waits: [
      { channel: 'hosted', pull_number: 101, reason: 'parent_moved' },
      { channel: 'cli', pull_number: 101, reason: 'pull_draft' },
    ],
  },
}));
add('Record incomplete', () => ({ extra: { complete: false } }));
add('Merged', (n) => {
  const item = run(at, n, 'hosted', { minutesAgo: 9 * hours, found: 2, accepted: 2 });
  return {
    ...closed,
    runs: [item],
    attempts: [
      attemptOf(at, item),
      attempt(at, n, 'cli', 'failed', { minutesAgo: 9 * hours, finished: 8 * hours, reason: 'execution_interrupted' }),
    ],
    extra: { state: 'merged', merged_at: ago(7 * hours), observation: undefined },
  };
});
add('Closed without merging', () => ({
  ...closed,
  extra: { state: 'closed', closed_at: ago(12 * hours), observation: undefined },
}));
add('PR state unknown', () => ({ extra: { state: 'unknown', observation: undefined, merge_status: undefined } }));
add('Reviews paused for this PR', () => ({}));
const pausedPull = pulls.length + 100;

const issue = (kind: string, severity: 'warning' | 'critical', detail: string, extra: object = {}) => ({
  id: id('health_issue', `${kind}/${detail}`),
  kind,
  severity,
  state: 'open',
  first_seen_at: ago(3 * hours),
  last_seen_at: ago(4),
  occurrences: 3,
  detail,
  reminders: 1,
  notified_at: ago(3 * hours),
  last_reminder_at: ago(hours),
  ...extra,
});
type ComputerEventRow = [at: number, state: string, saw: string, did: string];
const computer = (
  name: string,
  state: string,
  free: number,
  stall: number,
  {
    events = [],
    groups = [],
    steps_on = false,
  }: { events?: ComputerEventRow[]; groups?: object[]; steps_on?: boolean } = {},
) => ({
  host: name.toLowerCase().replaceAll(' ', '-'),
  name,
  state,
  since: ago(events[0]?.[0] ?? 2 * days),
  seen_at: ago(state === 'quiet' ? 36 : state === 'off' ? 2 * days : 1),
  steps_on,
  reading: {
    name,
    memory_total_mb: 16384,
    memory_free_mb: free,
    stall_percent: stall,
    disk_total_mb: 512000,
    disk_free_mb: 201000,
    users: [
      { program: 'node', memory_mb: 5400, chat_kind: 'claude', chat_id: 'demo-chat' },
      { program: 'postgres', memory_mb: 640 },
    ],
    groups,
  },
  events: events.map(([at, state, saw, did]) => ({ at: ago(at), state, saw, did })),
});
const unreadablePull = pulls.find((item) => item.unreadable)?.pull.number;
const fault = issue('controller_fault', 'warning', 'A review was imported twice.', { subject: 'reviews' });
const phoneTitles: Record<string, string> = {
  disk_low: 'Server disk nearly full',
  backup_offsite: 'Offsite backup late or failing: Cloud storage',
  coderabbit_chat_limit: 'CodeRabbit chat limit reached: demo',
  computer_quiet: 'Computer not responding: studio',
  branch_ci_failed: 'Checks failing on a shared branch',
  stuck_review_operation: 'Code review stuck',
};
const issues = [
  issue('disk_low', 'critical', 'The data disk has 9% free.'),
  issue('backup_offsite', 'critical', 'No copy has finished for 2 days.', {
    subject: 'Cloud storage',
    last_push_at: ago(50),
  }),
  issue('backup_local', 'warning', 'The last local backup failed.'),
  issue(
    'coderabbit_chat_limit',
    'critical',
    'CodeRabbit’s chat limit stopped the Hosted review of Demo #111 at 05:08 UTC. Every Hosted review on the CodeRabbit account demo waits until 05:27 UTC (19 minutes), then starts again by itself.',
    { subject: 'demo 2026-12-23T05:08:31Z' },
  ),
  issue(
    'computer_quiet',
    'critical',
    'WSL on laptop stopped sending readings at 24 Dec 01:05 UTC. It may be frozen, switched off or offline, and agent chats there may not answer. This clears when readings return.',
    { subject: 'wsl-on-laptop' },
  ),
  issue(
    'contact_missing',
    'warning',
    'Paper Boats has no coordinator, so messages to its coordinator are refused and alerts that nobody else owns reach no one there. Ask a manager of that project to set one on a worker’s page or with project_role_set.',
    { subject: 'project_boats' },
  ),
  issue(
    'ci_read_passed',
    'critical',
    'Moss, coordinator of Demo, passed the CI of #111 at 05:08 UTC because FireController could not read it. Reviews still count, and it ends with a new commit. Reason: Test and Lint passed on GitHub.',
    { subject: 'project_demo/111@aaaaaaaaaaaa' },
  ),
  issue('restore_proof', 'warning', 'The weekly restore check is 2 days late.'),
  issue('memory_high', 'warning', 'Memory use has been over 85% for three checks.'),
  issue('overload', 'warning', 'Some reads were refused.'),
  issue('overload', 'warning', '3 GitHub deliveries were refused.', { subject: 'webhooks' }),
  issue('ci_read_failed', 'warning', 'Required CI could not be read for 2 PRs since 09:10 UTC.'),
  issue('wake_failed', 'warning', 'A worker could not be woken.'),
  issue('wake_stuck', 'warning', 'A worker was woken but has not answered.'),
  issue('branch_ci_failed', 'critical', 'The main branch has failed CI for an hour.', { subject: `${own.id} main` }),
  issue('stuck_review_operation', 'critical', 'A Hosted review of PR #111 has shown no progress for an hour.'),
  fault,
  issue(
    'controller_fault',
    'warning',
    `FireController cannot read a saved review record of PR #${unreadablePull}. Only that PR is held; other PRs go on.`,
    {
      subject: `review_record_unreadable/${own.id}/${unreadablePull}`,
    },
  ),
  issue('unclean_restart', 'warning', 'The service restarted without closing down first.', {
    state: 'resolved',
    resolved_at: ago(5 * hours),
    last_seen_at: ago(6 * hours),
    first_seen_at: ago(6 * hours),
    resolution_note: 'A planned restart of the machine.',
  }),
];
const route = (name: string, kind: 'native' | 'carried' | 'entry', state: string, target: string, title: string) => ({
  id: kind === 'carried' ? id('adoption_obligation', name) : id('review_route', name),
  kind,
  state,
  source_pull_numbers: [102],
  ...(target === 'unassigned' ? {} : { target_pull_number: 103 }),
  target_state: target,
  title,
  revision: 1,
  created_at: ago(5 * hours),
});
const routes = [
  route('open', 'native', 'open', 'open', 'Retry has no upper limit'),
  route('fixed', 'native', 'fixed', 'merged', 'Label is read twice by screen readers'),
  route('rejected', 'native', 'rejected', 'closed', 'Unused helper left behind'),
  route('deferred', 'native', 'deferred', 'open', 'Date is formatted in the server’s time zone'),
  route('unknown', 'native', 'open', 'unknown', 'Missing check for an empty feed'),
  route('entry', 'entry', 'open', 'unassigned', 'Move the old search tests'),
  route('carried', 'carried', 'resolved', 'open', 'A finding carried over from the old review tool'),
  route('carried-open', 'carried', 'open', 'open', 'A carried finding still to settle'),
];
const deferred = {
  project_id: own.id,
  total: 1,
  has_more: false,
  items: [
    {
      pull_number: 152,
      run_id: id('review_run', 'deferred'),
      source_run_id: id('review_evidence', 'deferred'),
      source: 'native-executor',
      channel: 'hosted',
      finding: 5,
      source_finding_id: 'deferred-6',
      title: 'Date is formatted in the server’s time zone',
      severity: 'low',
      reason: 'Worth doing later.',
      actor: 'credential_demo',
      decided_at: ago(20 * hours),
    },
  ],
};

export const askedOnPull: PageQuestion[] = [
  {
    id: id('message', 'page/pull/1'),
    question: 'A question about this PR',
    state: 'answered',
    created_at: ago(3 * days),
    replies: [
      {
        id: id('message', 'page/pull/1/reply'),
        worker_id: workerID(at, 'keeper'),
        worker_name: 'Keeper',
        body: 'A reply from the coordinator.',
        created_at: ago(2 * days),
        unread: true,
      },
    ],
  },
];

export const gallery: DemoProject = {
  project: own,
  tagline: 'One example of every state',
  description: 'Each item here is named after the state it shows.',
  workers: [
    { key: 'keeper', name: 'Keeper', seen: 0, role: 'coordinator' },
    { key: 'quiet', name: 'Quiet for a week', seen: 7 * days },
    {
      key: 'paused',
      name: 'Paused with a long reason',
      seen: 2 * hours,
      paused:
        'Waiting for the new machine to arrive, be set up and be tested before any more heavy work is started on it.',
    },
  ],
  jobs: [
    ...(['active', 'blocked', 'parked', 'completed'] as const).map((status, index): DemoJob => ({
      key: status,
      title: {
        active: 'A job in progress',
        blocked: 'A blocked job',
        parked: 'A parked job',
        completed: 'A finished job',
      }[status],
      worker: 'keeper',
      status,
      brief: 'Shows how this state looks.',
      summary: 'One line of progress.',
      ...(status === 'blocked'
        ? {
            blocker: 'Waiting for a decision.',
            blockers: [{ id: 'job_blocker_1', kind: 'text', text: 'Waiting for a decision.' }],
          }
        : {}),
      created: (index + 2) * days,
      updated: (index + 1) * hours,
    })),
    ...(
      [
        ['nothing-to-see', 'A job with nothing to see', { as: 'done', pick: 'none' }],
        ['redundant', 'A redundant job', { as: 'dropped', reason: 'redundant' }],
        ['not-needed', 'A job no longer needed', { as: 'dropped', reason: 'not_needed' }],
        [
          'other',
          'A job dropped for another reason',
          { as: 'dropped', reason: 'other', note: 'The feed it used shut down.' },
        ],
      ] as const
    ).map(([key, title, closed]): DemoJob => ({
      key,
      title,
      worker: 'keeper',
      status: 'completed',
      brief: 'Shows how this state looks.',
      summary: 'One line of progress.',
      closed,
      ...(closed.as === 'done' && {
        finish: {
          doneWhen: [],
          result: { at: 6 * hours, delivered: 'Tidied the build.', howChecked: 'Ran it twice.' },
        },
      }),
      created: 6 * days,
      updated: 6 * hours,
    })),
  ],
  notes: [],
  messages: [],
  map: [],
  pulls,
  next: {
    hosted: {
      pull_number: 101,
      state: 'ready',
      selection: 'automatic',
      checked_at: ago(1),
      file_limit_holds: fileLimit(),
    },
    cli: {
      pull_number: 101,
      state: 'ready',
      selection: 'automatic',
      checked_at: ago(1),
      file_limit_holds: fileLimit(),
    },
  },
  automatic: { hosted: true, cli: true },
  pausedPulls: { [pausedPull]: 'Waiting for the design to settle.' },
  reads: {
    'health/issues': {
      visible: true,
      operators_configured: true,
      operations_home_project_id: own.id,
      issues,
      stuck_work: [
        {
          project_id: own.id,
          project_name: own.name,
          job_id: id('job', `${at}/active`),
          kind: 'job_quiet',
          detail: 'No update for 3 hours.',
          since: ago(3 * hours),
          reminders: 2,
        },
        {
          project_id: own.id,
          project_name: own.name,
          job_id: id('job', `${at}/parked`),
          kind: 'worker_startup_missing',
          detail: 'The new worker has not started.',
          since: ago(40),
          reminders: 1,
          unowned: true,
        },
        {
          project_id: own.id,
          project_name: own.name,
          pull_number: 142,
          detail: '4 findings have waited 40 minutes for a decision.',
          since: ago(40),
          reminders: 1,
        },
        {
          project_id: own.id,
          project_name: own.name,
          pull_number: 111,
          kind: 'stuck_review_operation',
          channel: 'hosted',
          operation_id: id('review_operation', 'stuck'),
          issue_id: issues.find((item) => item.kind === 'stuck_review_operation')!.id,
          related_issue_ids: [fault.id],
          detail: 'No progress for an hour.',
          since: ago(70),
          reminders: 2,
        },
      ],
      page: { has_more: false },
    },
    'health/phone-alerts': {
      items: issues
        .filter((item) => item.severity === 'critical')
        .slice(0, 6)
        .map((item, index) => ({
          id: 40 - index,
          sent_at: ago(20 + index * 5 * hours),
          title: phoneTitles[item.kind] ?? 'FireController needs attention',
          priority: 'urgent',
          body: item.detail,
          issue_id: item.id,
        })),
    },
    'health/computers': {
      project_id: own.id,
      items: [
        computer('studio', 'tight', 1200, 14, {
          groups: [{ name: 'agents.service', memory_mb: 6100, limit_mb: 6144, stall_percent: 22, limit_hits: 41 }],
          events: [
            [
              4,
              'tight',
              'studio is getting tight. Stalled on memory 14% of the last minute, 1.2 GB of 16.0 GB memory free. The group agents.service is stalled 22%, using 6.0 GB of its 6.0 GB limit, which held it back 41 times since the last reading. Biggest user: node, 5.3 GB, worker Builder.',
              'Nothing was done, because FireController only reports for now. It would have held back new workers there and asked 2 workers, if working, not to start anything heavy.',
            ],
            [
              20 * hours,
              'ok',
              'studio has recovered, 6 minutes after it got tight. Stalled on memory 0% of the last minute, 9.1 GB of 16.0 GB memory free.',
              'Nobody had been asked to do anything, so it recovered without FireController.',
            ],
          ],
        }),
        computer('WSL on laptop', 'quiet', 210, 61, {
          events: [
            [
              30,
              'quiet',
              'WSL on laptop has gone quiet: no reading for 6 minutes. It was already very short of memory.',
              'The user is alerted too. It may be frozen, switched off or offline, and chats there may not answer.',
            ],
          ],
        }),
        computer('build-box', 'worse', 420, 48, {
          steps_on: true,
          events: [
            [
              2,
              'worse',
              'build-box is getting worse. Stalled on memory 48% of the last minute, 420 MB of 16.0 GB memory free. Biggest user: node, 5.3 GB, worker Builder.',
              'Worker Builder, if working, will be asked to finish up or stop what is using the most.',
            ],
          ],
        }),
        computer('workshop', 'ok', 9300, 0),
        computer('spare', 'off', 12000, 0),
      ],
    },
    'backup-health': {
      version: 1,
      checked_at: ago(1),
      local: {
        state: 'failed',
        last_success_at: ago(26 * hours),
        last_attempt_at: ago(2 * hours),
        reason: 'disk_full',
      },
      offsite: [
        { label: 'Cloud storage', state: 'overdue', last_success_at: ago(2 * days) },
        { label: 'Second copy', state: 'running', last_success_at: ago(5 * hours), last_attempt_at: ago(3) },
        { label: 'Old disk', state: 'unconfigured' },
        { label: 'New disk', state: 'unknown' },
      ],
      restore: { state: 'healthy', last_success_at: ago(10 * days) },
    },
    [`health/issues/${fault.id}`]: {
      ...fault,
      triage: {
        reference: 'FC-1',
        pull_number: 111,
        channel: 'hosted',
        likely_cause: 'The same delivery arrived twice.',
        github_answers: ['200 for the last 12 reads'],
        review_answers: ['One review found'],
        deploys: ['None today'],
        earlier_this_week: ['Nothing like it'],
        log_lines: ['import skipped: already recorded'],
      },
    },
    'reviews/routed-findings': {
      project_id: own.id,
      view: 'attention',
      pull_number: 0,
      counts: { open: 3, open_major: 1, fixed: 1, rejected: 1, deferred: 1, resolved: 1 },
      items: routes,
      has_more: false,
    },
    'reviews/deferred': deferred,
    'page-questions/pull/101': {
      project_id: own.id,
      truncated: false,
      items: [
        {
          conversation_id: id('conversation', 'page/pull'),
          user_name: 'Robin',
          mine: true,
          questions: askedOnPull,
        },
      ],
    },
  },
};
function fileLimit() {
  const large = pulls.find((item) => item.pull.title === 'Too many files to review')!.pull;
  return [{ pull_number: large.number, head_sha: large.head_sha, base_sha: baseOf(at), base_ref: 'main' }];
}
