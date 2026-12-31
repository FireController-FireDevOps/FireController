import type { ReviewPullSummary } from './types';
import {
  roundProgressHasMore,
  reviewLaneWork,
  type ReviewProgressItem,
  type ReviewRoundProgress,
} from './review-progress';

export interface ReviewQueuePriority {
  pull_number: number;
  head_sha: string;
  base_sha: string;
  base_ref: string;
}
export interface NextReviewChannel {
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
export interface NextReviews {
  project_id: string;
  configured: boolean;
  repository_id: number;
  configuration_revision: number;
  policy_revision: number;
  snapshot_id?: string;
  queue: number[];
  channels: NextReviewChannel[];
}
export interface ReviewQueueBadge {
  kind: 'closed' | 'running' | 'incoming' | 'subagent' | 'unknown';
  text: string;
  description: string;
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
    'This PR exceeds the project’s Maximum review size. Split the PR, or request a review with the file-limit override.',
};
const laneHolds = new Map<string, ReviewChannelPosition>([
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
function noReviewToQueue(rounds: ReviewRoundProgress | undefined, executing: boolean): boolean {
  return !!rounds && !roundProgressHasMore(rounds) && !executing;
}

function cliAccountPosition(next: NextReviewChannel, now: number): ReviewChannelPosition {
  if (next.account_wait === 'busy')
    return next.busy_pull_number
      ? {
          text: 'Queued',
          waitingOn: next.busy_pull_number,
          description: `The CodeRabbit CLI account is busy with #${next.busy_pull_number}'s review. This PR's CLI review can start when it finishes.`,
        }
      : {
          text: 'Waiting',
          description:
            'Another project’s CLI review is using the shared CodeRabbit CLI account. This PR’s CLI review can start when it finishes.',
        };
  const minutes = next.account_retry_at ? Math.ceil((Date.parse(next.account_retry_at) - now) / 60000) : NaN;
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
  nextReviews?: NextReviews,
  progress?: ReviewProgressItem,
  now = Date.now(),
): ReviewChannelPosition | undefined {
  if (
    pull.state !== 'open' ||
    !nextReviews?.configured ||
    nextReviews.snapshot_id !== snapshot ||
    !nextReviews.queue.includes(pull.number)
  )
    return undefined;
  // An unread Hosted review holds this PR's lane whatever the channel's next PR
  // is doing, so the lane always says why it waits.
  const lane =
    progress?.pull_number === pull.number ? progress.channels.find((item) => item.channel === channel) : undefined;
  const work = reviewLaneWork(lane);
  if (work.unread) {
    const hold = laneHolds.get('hosted_capture_needs_attention');
    if (hold) return hold;
  }
  const next = nextReviews.channels.find((item) => item.channel === channel);
  if (!next) return undefined;
  // A lane with no rounds left waits on nobody; its findings show on its cards.
  if (noReviewToQueue(lane, work.executing)) {
    // An older response may supply the pending total without proving its stage.
    // Report the stored order separately, not a waiting link or a start state.
    if (
      lane?.configured &&
      !work.stop &&
      work.unclassified &&
      !lane.wait &&
      !lane.source_retry &&
      !work.owesWork &&
      !next.account_wait &&
      !next.file_limit_holds?.some((hold) => matchesPriority(pull, hold)) &&
      next.selection !== 'manual' &&
      next.selection !== 'retained' &&
      (next.state === 'ready' || (next.state === 'held' && next.reason === 'local_queue_position')) &&
      (next.pull_number !== pull.number ||
        (next.head_sha === pull.head_sha && next.base_sha === pull.base_sha && next.base_ref === pull.base_ref))
    ) {
      return {
        text: 'Queue order only',
        description: `Position ${nextReviews.queue.indexOf(pull.number) + 1} in stored review order. That does not establish whether a review is queued to run.`,
      };
    }
    return undefined;
  }
  if (next.file_limit_holds?.some((hold) => matchesPriority(pull, hold)))
    return next.checked_at ? { ...fileLimitHold, checkedAt: next.checked_at } : fileLimitHold;
  if (
    next.queued_priority &&
    matchesPriority(pull, next.queued_priority) &&
    (next.state === 'unknown' ||
      (next.state === 'held' &&
        ['reviews_paused', 'local_queue_position', 'restore_recovery_held'].includes(next.reason ?? '')))
  ) {
    if (next.state === 'held' && next.reason === 'reviews_paused')
      return { text: 'Paused', description: 'First in line. New reviews wait until scheduling resumes.' };
    if (next.state === 'held' && next.reason === 'restore_recovery_held')
      return { text: 'Held', description: 'Restored review work still needs operator reconciliation.' };
    if (channel === 'cli' && next.account_wait) return cliAccountPosition(next, now);
    if (next.state === 'unknown')
      return {
        text: 'Source unverified',
        description: 'First in line. Check the current head and base in Review history.',
      };
    return { text: 'Queue position', description: firstInLineUnchecked };
  }
  // The shared CLI account's quota wait or full slots stop every CLI start, so
  // every CLI lane still owing reviews names it, as Hosted lanes name theirs.
  if (channel === 'cli' && next.account_wait) return cliAccountPosition(next, now);
  if (next.pull_number !== pull.number) {
    const priority = next.queued_priority;
    const ahead = priority ? nextReviews.queue.indexOf(priority.pull_number) : -1;
    const here = nextReviews.queue.indexOf(pull.number);
    // Stored order establishes only queue position, never source admission.
    if (!(ahead >= 0 && here > ahead)) return undefined;
    // A local queue position can identify the earlier PR without proving
    // eligibility. Other holds are not positional: selection can skip them.
    const lead = next.pull_number ? nextReviews.queue.indexOf(next.pull_number) : -1;
    if (next.pull_number && lead >= 0 && lead < here) {
      if (next.selection === 'manual' || next.selection === 'retained') return undefined;
      if (next.state === 'held' && next.reason === 'local_queue_position')
        return {
          text: 'Queued',
          waitingOn: next.pull_number,
          description: `#${next.pull_number} is earlier in queue order. FireController has not finished checking its source on GitHub, so the next review is not confirmed.`,
        };
      if (next.state !== 'ready') return undefined;
      const name = channel === 'cli' ? 'CLI' : 'Hosted';
      return {
        text: 'Queued',
        waitingOn: next.pull_number,
        description: `${name} reviews take the first PR in queue order that is ready for one, starting from the top. #${next.pull_number} is ready and takes the next ${name} review before this PR.`,
      };
    }
    return { text: 'Queued', description: 'An earlier PR goes first in queue order.' };
  }
  if (next.head_sha !== pull.head_sha || next.base_sha !== pull.base_sha || next.base_ref !== pull.base_ref)
    return undefined;
  if (next.state === 'held' && !['reviews_paused', 'local_queue_position'].includes(next.reason ?? '')) {
    const label = laneHolds.get(next.reason ?? '') ?? {
      text: next.reason ? formatReviewReason(next.reason) : 'Held',
      description: 'The latest source check held this lane. See Review history for details.',
    };
    return next.checked_at ? { ...label, checkedAt: next.checked_at } : label;
  }
  // Source eligibility is not selection. Only a PR automatic planning will
  // actually pick is Up next; the shared-slot wait is shown by the lane itself.
  if (next.state === 'ready') {
    const checked = next.checked_at ? { checkedAt: next.checked_at } : {};
    if (next.selection === 'retained')
      return {
        text: 'Not scheduled',
        description:
          'Automatic scheduling already selected this PR state. The attempt may have stopped before a review started. Automatic scheduling reconsiders when the comparison or review state changes.',
        ...checked,
      };
    if (next.selection === 'manual')
      return {
        text: 'Ready to request',
        description: 'Checks pass. Automatic reviews are off for this lane, so request a review to start it.',
        ...checked,
      };
    return { text: 'Up next', ...checked };
  }
  if (next.state === 'held' && ['reviews_paused', 'local_queue_position'].includes(next.reason ?? ''))
    return {
      text: 'Queue position',
      description:
        next.reason === 'reviews_paused'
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
export function currentNextReviews(
  snapshot: string,
  pulls: ReviewPullSummary[],
  nextReviews?: NextReviews,
): NextReviews | undefined {
  if (!nextReviews || nextReviews.snapshot_id !== snapshot) return undefined;
  return {
    ...nextReviews,
    channels: nextReviews.channels.map((channel) => {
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

// The PR's own status in the queue. An ordinary open PR has none: its lanes say
// what each review is waiting for.
/** The channels one PR has rounds for. Visitors aren't sent the project's own list of channels. */
export const reviewedChannels = (progress?: ReviewProgressItem) =>
  progress?.channels.filter((item) => item.configured).map((item) => item.channel);

/** Whether a PR has reviews to wait for, for visitors, who aren't sent the queue behind that answer. */
export const awaitsReviews = (progress?: ReviewProgressItem): boolean =>
  !!progress && (progress.unreadable === true || !!reviewedChannels(progress)?.length);

export function reviewQueueBadge(
  pull: ReviewPullSummary,
  progress?: ReviewProgressItem,
  channels?: ('hosted' | 'cli')[],
): ReviewQueueBadge | undefined {
  if (pull.state !== 'open') return undefined;
  const pending = progress?.pull_number === pull.number ? (progress.subagent_pending ?? 0) : 0;
  if (pending > 0)
    return {
      kind: 'subagent',
      text: `${pending} subagent ${pending === 1 ? 'finding' : 'findings'}`,
      description: 'Subagent findings still need a decision or a fix on this PR.',
    };
  const control = (channel: string) =>
    progress?.pull_number === pull.number ? progress.channels.find((item) => item.channel === channel) : undefined;
  // Without a readable channel set (that read can fail, e.g. while the service
  // restarts), the PR's own lanes still decide closure; an unconfigured one
  // still never counts as closed.
  const selected =
    channels ?? (progress?.pull_number === pull.number ? progress.channels.map((item) => item.channel) : []);
  // Closure is retained PR/channel control state, independent of the source
  // snapshot that happens to be loading. Missing controls never mean closed.
  // Closed lanes only stop new rounds: while findings still need a decision
  // or an accepted fix, the PR is still open work rather than closed.
  const lanes = selected.map((channel) => reviewLaneWork(control(channel)));
  if (!lanes.length || !lanes.every((lane) => lane.stop)) return undefined;
  const incoming = progress?.incoming_routes_pending ?? 0;
  if (incoming > 0)
    return {
      kind: 'incoming',
      text: `${incoming} incoming ${incoming === 1 ? 'finding' : 'findings'}`,
      description:
        'Review rounds are used up, but findings routed here from other PRs still need a decision, and a fix if accepted.',
    };
  // Closing a lane stops new rounds, not a review already running on it.
  if (lanes.some((lane) => lane.executing))
    return {
      kind: 'running',
      text: 'Review running',
      description: 'Review rounds are closed, but a review already started is still running.',
    };
  if (lanes.some((lane) => lane.owesWork)) return undefined;
  if (lanes.some((lane) => lane.unclassified))
    return {
      kind: 'unknown',
      text: 'Review status unknown',
      description: 'New rounds are closed, but the stage of existing pending reviews is unavailable.',
    };
  // Only the first PRs of a stack get their full CI run; a deeper one waits
  // for its place, so say so rather than look stuck.
  if (progress?.pull_number === pull.number && progress.full_ci_stack_wait)
    return {
      kind: 'closed',
      text: 'Review closed · full CI waits',
      description:
        'Current configured channels allow no further rounds. Its full CI runs once it moves up to one of the first PRs in its stack; this is not a merge-readiness verdict.',
    };
  return {
    kind: 'closed',
    text: 'Review closed',
    description: 'Current configured channels allow no further rounds; this is not a merge-readiness verdict.',
  };
}
