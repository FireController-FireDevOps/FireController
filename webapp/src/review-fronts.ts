import type { ReviewPullSummary } from './types';
import {
  roundProgressHasMore,
  roundProgressStop,
  type ReviewProgressItem,
  type ReviewRoundProgress,
} from './review-progress';

export interface ReviewQueuePriority {
  pull_number: number;
  head_sha: string;
  base_sha: string;
  base_ref: string;
}
export interface ReviewFrontChannel {
  file_limit_holds?: ReviewQueuePriority[];
  queued_priority?: ReviewQueuePriority;
  source_progress?: { verified_pull_count: number; queue_pull_count: number; next_unverified_pull_number?: number };
  review_size?: import('./review-size').ReviewSize;
  channel: 'hosted' | 'cli';
  state: 'ready' | 'held' | 'complete' | 'unknown';
  reason?: string;
  pull_number?: number;
  head_sha?: string;
  base_sha?: string;
  base_ref?: string;
  source_observed_at?: string;
  checked_at?: string;
  selection?: 'automatic' | 'retained' | 'manual';
  account_wait?: 'quota' | 'busy';
  account_retry_at?: string;
  busy_pull_number?: number;
}
export interface ReviewFronts {
  project_id: string;
  configured: boolean;
  repository_id: number;
  configuration_revision: number;
  policy_revision: number;
  snapshot_id?: string;
  queue: number[];
  channels: ReviewFrontChannel[];
}
export interface ReviewQueueBadge {
  kind: 'front' | 'closed' | 'queued' | 'incoming' | 'unknown';
  text: string;
  description: string;
  channels?: ('hosted' | 'cli')[];
}
// A closed lane stops new rounds; an aggregate without a stage does not
// establish that its already-pending work has finished.
export function hasUnclassifiedClosedPending(lane?: ReviewRoundProgress): boolean {
  return (
    !!lane?.configured &&
    lane.closed &&
    lane.pending > 0 &&
    lane.pending_execution === undefined &&
    lane.pending_adjudication === undefined
  );
}

export interface ReviewChannelPosition {
  text: string;
  description?: string;
  checkedAt?: string;
  // The earlier PR this lane waits behind; the lane names it.
  waitingOn?: number;
}

export function formatReviewReason(reason: string): string {
  const words = reason.replaceAll('_', ' ').replace(/\b(?:ci|cli|pr)\b/giu, (acronym) => acronym.toUpperCase());
  return words.charAt(0).toUpperCase() + words.slice(1);
}
export const reviewFixesPending: ReviewChannelPosition = {
  text: 'Fixes pending',
  description: 'See the accepted findings in Review history.',
};
const fileLimitHold: ReviewChannelPosition = {
  text: 'Too many files',
  description:
    'This PR exceeds the project’s Maximum review size. Reduce the file count or explicitly request a review with the file-limit override.',
};
const frontHolds = new Map<string, ReviewChannelPosition>([
  [
    'source_obligations_pending',
    { text: 'Carried work', description: 'Work from an earlier review holds new reviews. See Review history.' },
  ],
  [
    'source_obligations_unavailable',
    { text: 'Held', description: 'FireController could not check earlier review work.' },
  ],
  ['routed_findings_pending', { text: 'Findings pending', description: 'Open Routed findings in Review history.' }],
  [
    'external_hosted_pending',
    { text: 'Manual results pending', description: 'Finish the captured manual review in Review history.' },
  ],
  [
    'hosted_capture_needs_attention',
    {
      text: 'Couldn’t read',
      description:
        'FireController couldn’t read a finished CodeRabbit review of this PR. The review agent records it by hand from the raw comments in Attempts.',
    },
  ],
  [
    'review_evidence_pending',
    { text: 'Results pending', description: 'Check for captured results or decisions in Review history.' },
  ],
  ['review_fixes_pending', reviewFixesPending],
  ['project_file_limit', fileLimitHold],
  [
    'cli_quota_wait',
    {
      text: 'Quota wait',
      description:
        'The CodeRabbit CLI quota is used up, so no CLI review can start yet. FireController checks again automatically.',
    },
  ],
  [
    'predecessor_unfinished',
    { text: 'Dependency hold', description: 'Check the parent PR’s remaining reviews and fixes.' },
  ],
]);

// "Source checks" are GitHub reads of the PR's current branch and its parent
// PR (resolve.go ResolveSource), never CI. They run when a review can start.
const firstInLineUnchecked =
  'First in queue order. FireController has not yet confirmed this PR’s current branch and parent PR on GitHub; it does that when the lane is free to start a review.';

// A lane has no place in queue order when it can take no review beyond those
// already pending and none of those is still waiting to run: rounds used up, or
// the last round taken by a finished review awaiting adjudication (#144 Hosted
// showed "Queued" beside "No further reviews", 12 Dec 2026). A pending request
// still to run keeps its place.
function noReviewToQueue(rounds?: ReviewRoundProgress): boolean {
  return !!rounds && !roundProgressHasMore(rounds) && !((rounds.pending_execution ?? 0) > 0);
}

function cliAccountPosition(front: ReviewFrontChannel, now: number): ReviewChannelPosition {
  if (front.account_wait === 'busy')
    return front.busy_pull_number
      ? {
          text: 'Queued',
          waitingOn: front.busy_pull_number,
          description: `The CodeRabbit CLI account is busy with #${front.busy_pull_number}'s review. This PR's CLI review can start when it finishes.`,
        }
      : {
          text: 'Waiting',
          description:
            'Another project’s CLI review is using the shared CodeRabbit CLI account. This PR’s CLI review can start when it finishes.',
        };
  const minutes = front.account_retry_at ? Math.ceil((Date.parse(front.account_retry_at) - now) / 60000) : NaN;
  return {
    text:
      minutes > 0
        ? `Quota wait · in ${minutes >= 60 ? `${Math.floor(minutes / 60)}h ${minutes % 60}m` : `${minutes}m`}`
        : 'Quota wait',
    description:
      'The CodeRabbit CLI quota is used up, so no CLI review can start yet. FireController checks again automatically.',
  };
}

export function parentBaseMovedDescription(parentPullNumber?: number): string {
  return parentPullNumber
    ? `Parent PR #${parentPullNumber} changed; this child still targets its earlier base.`
    : 'The parent changed; this child still targets its earlier base.';
}

// A lane the scheduler holds behind an earlier PR in its stack.
export function stackWaitDescription(wait: { pull_number: number; reason: string }): string {
  const cause: Record<string, string> = {
    parent_moved: `#${wait.pull_number}’s base changed. It needs a restack before this PR can be reviewed.`,
    parent_unavailable: `#${wait.pull_number}’s parent merged or closed. It needs a restack before this PR can be reviewed.`,
    pull_draft: `#${wait.pull_number} is a draft. This PR can be reviewed once it is ready.`,
  };
  return (
    cause[wait.reason] ??
    `#${wait.pull_number} is not ready (${formatReviewReason(wait.reason)}). This PR can be reviewed once it is.`
  );
}

// Queue position is useful even without a source frame, but is not admission.
// Keep an established hold visible instead of suggesting another request.
export function reviewChannelPosition(
  pull: ReviewPullSummary,
  snapshot: string,
  channel: 'hosted' | 'cli',
  fronts?: ReviewFronts,
  progress?: ReviewProgressItem,
  now = Date.now(),
): ReviewChannelPosition | undefined {
  if (
    pull.state !== 'open' ||
    !fronts?.configured ||
    fronts.snapshot_id !== snapshot ||
    !fronts.queue.includes(pull.number)
  )
    return undefined;
  // An unread Hosted review holds this PR's lane whatever the channel front
  // is doing, so the lane always says why it waits.
  const lane =
    progress?.pull_number === pull.number ? progress.channels.find((item) => item.channel === channel) : undefined;
  if (lane?.unread_reviews) {
    const hold = frontHolds.get('hosted_capture_needs_attention');
    if (hold) return hold;
  }
  const front = fronts.channels.find((item) => item.channel === channel);
  if (!front) return undefined;
  // A lane with no rounds left waits on nobody; its findings show on its cards.
  if (noReviewToQueue(lane)) {
    // An older response may supply the pending total without proving its stage.
    // Report the stored order separately, not a waiting link or a start state.
    if (
      lane?.configured &&
      !roundProgressStop(lane) &&
      lane.pending > 0 &&
      lane.pending_execution === undefined &&
      !lane.wait &&
      !lane.source_retry &&
      !lane.fixes_pending &&
      !lane.retained_adjudication_pending &&
      !front.account_wait &&
      !front.file_limit_holds?.some((hold) => matchesPriority(pull, hold)) &&
      front.selection !== 'manual' &&
      front.selection !== 'retained' &&
      (front.state === 'ready' || (front.state === 'held' && front.reason === 'local_queue_position')) &&
      (front.pull_number !== pull.number ||
        (front.head_sha === pull.head_sha && front.base_sha === pull.base_sha && front.base_ref === pull.base_ref))
    ) {
      return {
        text: 'Queue order only',
        description: `Position ${fronts.queue.indexOf(pull.number) + 1} in stored review order. That does not establish whether a review is queued to run.`,
      };
    }
    return undefined;
  }
  if (front.file_limit_holds?.some((hold) => matchesPriority(pull, hold)))
    return front.checked_at ? { ...fileLimitHold, checkedAt: front.checked_at } : fileLimitHold;
  if (
    front.queued_priority &&
    matchesPriority(pull, front.queued_priority) &&
    (front.state === 'unknown' ||
      (front.state === 'held' &&
        ['reviews_paused', 'local_queue_position', 'restore_recovery_held'].includes(front.reason ?? '')))
  ) {
    if (front.state === 'held' && front.reason === 'reviews_paused')
      return { text: 'Paused', description: 'First in line. New reviews wait until scheduling resumes.' };
    if (front.state === 'held' && front.reason === 'restore_recovery_held')
      return { text: 'Held', description: 'Restored review work still needs operator reconciliation.' };
    if (channel === 'cli' && front.account_wait) return cliAccountPosition(front, now);
    if (front.state === 'unknown')
      return {
        text: 'Source unverified',
        description: 'First in line. Check the current head and base in Review history.',
      };
    return { text: 'Queue position', description: firstInLineUnchecked };
  }
  // The shared CLI account's quota wait or full slots stop every CLI start, so
  // every CLI lane still owing reviews names it, as Hosted lanes name theirs.
  if (channel === 'cli' && front.account_wait) return cliAccountPosition(front, now);
  if (front.pull_number !== pull.number) {
    const priority = front.queued_priority;
    const ahead = priority ? fronts.queue.indexOf(priority.pull_number) : -1;
    const here = fronts.queue.indexOf(pull.number);
    // Stored order establishes only queue position, never source admission.
    if (!(ahead >= 0 && here > ahead)) return undefined;
    // A local queue position can identify the earlier PR without proving
    // eligibility. Other holds are not positional: selection can skip them.
    const lead = front.pull_number ? fronts.queue.indexOf(front.pull_number) : -1;
    if (front.pull_number && lead >= 0 && lead < here) {
      if (front.selection === 'manual' || front.selection === 'retained') return undefined;
      if (front.state === 'held' && front.reason === 'local_queue_position')
        return {
          text: 'Queued',
          waitingOn: front.pull_number,
          description: `#${front.pull_number} is earlier in queue order. FireController has not finished checking its source on GitHub, so the next review is not confirmed.`,
        };
      if (front.state !== 'ready') return undefined;
      const name = channel === 'cli' ? 'CLI' : 'Hosted';
      return {
        text: 'Queued',
        waitingOn: front.pull_number,
        description: `${name} reviews take the first PR in queue order that is ready for one, starting from the top. #${front.pull_number} is ready and takes the next ${name} review before this PR.`,
      };
    }
    return { text: 'Queued', description: 'An earlier PR goes first in queue order.' };
  }
  if (front.head_sha !== pull.head_sha || front.base_sha !== pull.base_sha || front.base_ref !== pull.base_ref)
    return undefined;
  if (front.state === 'held' && !['reviews_paused', 'local_queue_position'].includes(front.reason ?? '')) {
    const label = frontHolds.get(front.reason ?? '') ?? {
      text: front.reason ? formatReviewReason(front.reason) : 'Held',
      description: 'The latest source check held this lane. See Review history for details.',
    };
    return front.checked_at ? { ...label, checkedAt: front.checked_at } : label;
  }
  // Source eligibility is not selection. Only a front automatic planning will
  // actually pick is Up next; the shared-slot wait is shown by the lane itself.
  if (front.state === 'ready') {
    const checked = front.checked_at ? { checkedAt: front.checked_at } : {};
    if (front.selection === 'retained')
      return {
        text: 'Not scheduled',
        description:
          'Automatic scheduling already selected this PR state. The attempt may have stopped before a review started. Automatic scheduling reconsiders when the comparison or review state changes.',
        ...checked,
      };
    if (front.selection === 'manual')
      return {
        text: 'Ready to request',
        description: 'Checks pass. Automatic reviews are off for this lane, so request a review to start it.',
        ...checked,
      };
    return { text: 'Up next', ...checked };
  }
  if (front.state === 'held' && ['reviews_paused', 'local_queue_position'].includes(front.reason ?? ''))
    return {
      text: 'Queue position',
      description:
        front.reason === 'reviews_paused'
          ? 'First in line. New reviews wait until scheduling resumes.'
          : firstInLineUnchecked,
    };
  return undefined;
}

function matchesPriority(pull: ReviewPullSummary, priority: ReviewQueuePriority): boolean {
  return (
    pull.state === 'open' &&
    pull.number === priority.pull_number &&
    pull.head_sha === priority.head_sha &&
    pull.base_sha === priority.base_sha &&
    pull.base_ref === priority.base_ref
  );
}

// A contradictory loaded blocker invalidates that whole channel's explanation,
// including later Queued labels. An unloaded predecessor can still be a hold.
export function currentReviewFronts(
  snapshot: string,
  pulls: ReviewPullSummary[],
  fronts?: ReviewFronts,
): ReviewFronts | undefined {
  if (!fronts || fronts.snapshot_id !== snapshot) return undefined;
  return {
    ...fronts,
    channels: fronts.channels.map((channel) => {
      const queued = pulls.find((item) => item.number === channel.queued_priority?.pull_number);
      if (queued && channel.queued_priority && !matchesPriority(queued, channel.queued_priority))
        channel = { ...channel, queued_priority: undefined };
      const pull = pulls.find((item) => item.number === channel.pull_number);
      if (
        !pull ||
        (pull.state === 'open' &&
          pull.head_sha === channel.head_sha &&
          pull.base_sha === channel.base_sha &&
          pull.base_ref === channel.base_ref)
      )
        return channel;
      return {
        channel: channel.channel,
        state: 'unknown',
        reason: 'visible_source_changed',
        queued_priority: channel.queued_priority,
        file_limit_holds: channel.file_limit_holds,
        // Account-level waits survive invalidation of one PR comparison.
        account_wait: channel.account_wait,
        account_retry_at: channel.account_retry_at,
        busy_pull_number: channel.busy_pull_number,
      };
    }),
  };
}

// Current source/control explanations never apply to another loaded snapshot.
// Merge-head distance, old attempts and completed history do not select fronts.
export function reviewQueueBadges(
  pull: ReviewPullSummary,
  snapshot: string,
  fronts?: ReviewFronts,
  progress?: ReviewProgressItem,
  channels?: ('hosted' | 'cli')[],
): ReviewQueueBadge[] {
  if (pull.state !== 'open') return [];
  const names = (channels: string[]) =>
    channels.map((channel) => (channel === 'hosted' ? 'Hosted' : 'CLI')).join(' + ');
  const control = (channel: string) =>
    progress?.pull_number === pull.number ? progress.channels.find((item) => item.channel === channel) : undefined;
  const closed = (channel: string) => {
    const value = control(channel);
    return (
      !!value?.configured &&
      (value.closed || value.tapered || (!value.maximum_unbounded && value.used >= value.maximum))
    );
  };
  // Without a readable channel set (the fronts read can fail, e.g. while the
  // service restarts), the PR's own lanes still decide closure; an
  // unconfigured one still never counts as closed.
  const selected =
    channels ??
    (fronts?.configured
      ? fronts.channels.map((channel) => channel.channel)
      : progress?.pull_number === pull.number
        ? progress.channels.map((item) => item.channel)
        : []);
  // Closure is retained PR/channel control state, independent of the source
  // snapshot that happens to be loading. Missing controls never mean closed.
  // Closed lanes only stop new rounds: while findings still need a decision
  // or an accepted fix, the PR stays in the review queue rather than closed.
  if (selected.length > 0 && selected.every(closed)) {
    const lanes = selected.map(control);
    const incoming = progress?.incoming_routes_pending ?? 0;
    if (incoming > 0)
      return [
        {
          kind: 'incoming',
          text: `${incoming} incoming ${incoming === 1 ? 'finding' : 'findings'}`,
          description:
            'Review rounds are used up, but findings routed here from other PRs still need a decision, and a fix if accepted.',
        },
      ];
    // Closing a lane stops new rounds, not a review already running on it.
    if (lanes.some((lane) => (lane?.pending_execution ?? 0) > 0))
      return [
        {
          kind: 'queued',
          text: 'Review running',
          description: 'Review rounds are closed, but a review already started is still running.',
        },
      ];
    if (
      lanes.some(
        (lane) => (lane?.pending_adjudication ?? 0) > 0 || lane?.retained_adjudication_pending || lane?.fixes_pending,
      )
    )
      return [
        {
          kind: 'queued',
          text: 'Review queue',
          description: 'Review rounds are used up, but findings still need a decision or an accepted fix.',
        },
      ];
    if (lanes.some(hasUnclassifiedClosedPending))
      return [
        {
          kind: 'unknown',
          text: 'Review status unknown',
          description: 'New rounds are closed, but the stage of existing pending reviews is unavailable.',
        },
      ];
    return [
      {
        kind: 'closed',
        text: 'Review closed',
        description: 'Current configured channels allow no further rounds; this is not a merge-readiness verdict.',
      },
    ];
  }
  if (!fronts?.configured || fronts.snapshot_id !== snapshot || !fronts.queue.includes(pull.number)) return [];
  const positions = new Map(fronts.queue.map((number, index) => [number, index]));
  const priorities = fronts.channels.flatMap((channel) => {
    const priority = channel.queued_priority;
    if (!priority) return [];
    const index = positions.get(priority.pull_number);
    return index === undefined ? [] : [{ channel: channel.channel, priority, index }];
  });
  const first = Math.min(...priorities.map((item) => item.index));
  const position = positions.get(pull.number)!;
  if (position === first) {
    const channels = priorities
      .filter((item) => item.index === first && matchesPriority(pull, item.priority) && !closed(item.channel))
      .map((item) => item.channel);
    if (channels.length)
      return [
        {
          kind: 'front',
          text: 'Review front',
          channels,
          description: `First PR with ${names(channels)} review rounds remaining. Each channel shows its own readiness and execution status.`,
        },
      ];
  }
  if (position <= first) return [];

  return [{ kind: 'queued', text: 'Review queue', description: 'Behind the first PR with review rounds remaining.' }];
}
