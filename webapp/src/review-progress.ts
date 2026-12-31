import type { ReviewRoundProgress as WireRound } from './generated/api-types';
import { sessionExpiry } from './browser-session';
import { validOperationWait, type ReviewOperationWait, type ReviewQueueDetails } from './review-operation-wait';
import type { ReviewAttemptSummary } from './types';

interface ReviewActivityIdentity {
  attempt_id: string;
  head_sha: string;
  observed_at: string;
}
export interface ReviewCancelledWait {
  baseline_attempt_id: string;
  head_sha: string;
  cancelled_at: string;
}
export interface ReviewSourceRetry {
  attempt_id: string;
  observed_at: string;
  retry_not_before: string;
  sequence: number;
}
// A bounded recheck of a CodeRabbit allowance query that got no reply in time.
export interface ReviewReplyWait {
  operation_id: string;
  attempt_id: string;
  state: 'waiting' | 'replied' | 'expired' | 'abandoned' | 'superseded';
  checks: number;
  next_check_at?: string;
  deadline_at: string;
  replacement_operation_id?: string;
  outcome?: string;
}
export type ReviewActivityEvidence = ReviewActivityIdentity & { ended_without_result_at?: string } & (
    | { kind: 'cli_process_spawned'; process_started_at: string }
    | {
        kind: 'hosted_processing_observed';
        comment_updated_at: string;
        source_comment_id: number;
        provider_run_id: string;
        trigger_id: string;
      }
    | { kind: 'hosted_check_observed'; trigger_id: string; check_run_id: number; check_started_at: string }
  );

export interface ReviewSubmissionEvidence {
  attempt_id: string;
  head_sha: string;
  trigger_id: string;
  submitted_at: string;
}
// Keep the generated server fields. Narrow only the values checked by the browser.
export interface ReviewRoundProgress extends WireRound {
  channel: 'hosted' | 'cli';
  wait?: ReviewOperationWait;
  queue?: ReviewQueueDetails;
  cancelled_wait?: ReviewCancelledWait;
  activity_evidence?: ReviewActivityEvidence;
  abandoned_hosted_activity?: ReviewActivityEvidence[];
  submission_evidence?: ReviewSubmissionEvidence;
  source_retry?: ReviewSourceRetry;
  reply_wait?: ReviewReplyWait;
}
export interface HostedLaneHold {
  pull_number: number;
  attempt: ReviewAttemptSummary;
  /** CodeRabbit has started this review, so the next PR no longer waits for it. */
  confirmed?: boolean;
}
export interface ReviewProgressItem {
  pull_number: number;
  channels: ReviewRoundProgress[];
  incoming_routes_pending?: number;
  subagent_pending?: number;
  /** A saved review record of this PR can’t be read, so it has no channels. */
  unreadable?: boolean;
  /** Reviews closed, but the head's full CI waits for this PR's place in its stack. */
  full_ci_stack_wait?: boolean;
  hostedLaneHold?: HostedLaneHold;
  hostedCooldownUntil?: string;
  hostedCooldownChatLimit?: boolean;
}
export interface ReviewProgress {
  project_id: string;
  evaluated_at: string;
  items: ReviewProgressItem[];
  hosted_lane_hold?: HostedLaneHold;
  /** When the project's known CodeRabbit rate limit ends; no Hosted review starts before it. */
  hosted_cooldown_until?: string;
  /** That cooldown is CodeRabbit’s chat limit, not its review limit. */
  hosted_cooldown_chat_limit?: boolean;
}

export function progressPulls(value: unknown): value is number[] {
  return (
    Array.isArray(value) &&
    value.length > 0 &&
    value.length <= 100 &&
    value.every((number) => Number.isSafeInteger(number) && number > 0 && number <= 2147483647) &&
    new Set(value).size === value.length
  );
}
function object(value: unknown): value is Record<string, unknown> {
  return !!value && typeof value === 'object' && !Array.isArray(value);
}
// Required fields only; fields added by a newer service are accepted.
function fields(value: Record<string, unknown>, keys: string[]) {
  return keys.every((key) => Object.hasOwn(value, key));
}
function natural(value: unknown): value is number {
  return Number.isSafeInteger(value) && (value as number) >= 0;
}
function validQueueDetails(value: unknown): value is ReviewQueueDetails {
  if (!object(value) || Object.keys(value).some((key) => !['ahead', 'holding', 'more', 'ahead_count'].includes(key)))
    return false;
  if (
    value.ahead_count !== undefined &&
    (!natural(value.ahead_count) ||
      value.ahead_count > 100 ||
      value.ahead_count < ((value.ahead as unknown[] | undefined)?.length ?? 0))
  )
    return false;
  const ahead = value.ahead,
    holding = value.holding;
  if (ahead !== undefined && (!progressPulls(ahead) || ahead.length > 5)) return false;
  if (holding !== undefined && (!progressPulls(holding) || holding.length > 16)) return false;
  if (value.more !== undefined && (value.more !== true || ahead?.length !== 5)) return false;
  return !!(ahead || holding) && !(ahead && holding && ahead.some((pull) => holding.includes(pull)));
}
function validSourceRetry(value: unknown): value is ReviewSourceRetry {
  return (
    object(value) &&
    fields(value, ['attempt_id', 'observed_at', 'retry_not_before', 'sequence']) &&
    typeof value.attempt_id === 'string' &&
    /^review_attempt_[a-f0-9]{32}$/u.test(value.attempt_id) &&
    !!sessionExpiry(value.observed_at) &&
    !!sessionExpiry(value.retry_not_before) &&
    Date.parse(String(value.retry_not_before)) >= Date.parse(String(value.observed_at)) &&
    natural(value.sequence) &&
    value.sequence >= 1 &&
    value.sequence <= 3
  );
}
function validReplyWait(value: unknown): value is ReviewReplyWait {
  return (
    object(value) &&
    fields(value, ['operation_id', 'attempt_id', 'state', 'checks', 'deadline_at']) &&
    typeof value.operation_id === 'string' &&
    /^review_operation_[a-f0-9]{32}$/u.test(value.operation_id) &&
    typeof value.attempt_id === 'string' &&
    /^review_attempt_[a-f0-9]{32}$/u.test(value.attempt_id) &&
    typeof value.state === 'string' &&
    ['waiting', 'replied', 'expired', 'abandoned', 'superseded'].includes(value.state) &&
    natural(value.checks) &&
    !!sessionExpiry(value.deadline_at) &&
    (value.state === 'waiting' ? !!sessionExpiry(value.next_check_at) : value.next_check_at === undefined) &&
    (value.replacement_operation_id === undefined ||
      (typeof value.replacement_operation_id === 'string' &&
        /^review_operation_[a-f0-9]{32}$/u.test(value.replacement_operation_id))) &&
    (value.outcome === undefined || (typeof value.outcome === 'string' && /^[a-z0-9_]{1,64}$/u.test(value.outcome)))
  );
}
export function validCancelledWait(value: unknown): value is ReviewCancelledWait {
  return (
    object(value) &&
    fields(value, ['baseline_attempt_id', 'head_sha', 'cancelled_at']) &&
    typeof value.baseline_attempt_id === 'string' &&
    /^review_attempt_[a-f0-9]{32}$/u.test(value.baseline_attempt_id) &&
    typeof value.head_sha === 'string' &&
    /^[a-f0-9]{40}$/u.test(value.head_sha) &&
    !!sessionExpiry(value.cancelled_at)
  );
}
export function validSubmissionEvidence(value: unknown): value is ReviewSubmissionEvidence {
  return (
    object(value) &&
    fields(value, ['attempt_id', 'head_sha', 'trigger_id', 'submitted_at']) &&
    typeof value.attempt_id === 'string' &&
    /^review_attempt_[a-f0-9]{32}$/u.test(value.attempt_id) &&
    typeof value.head_sha === 'string' &&
    /^[a-f0-9]{40}$/u.test(value.head_sha) &&
    typeof value.trigger_id === 'string' &&
    /^[1-9][0-9]{0,18}$/u.test(value.trigger_id) &&
    !!sessionExpiry(value.submitted_at)
  );
}
export function validActivityEvidence(value: unknown, channel: string): value is ReviewActivityEvidence {
  if (
    !object(value) ||
    typeof value.attempt_id !== 'string' ||
    !/^review_attempt_[a-f0-9]{32}$/u.test(value.attempt_id) ||
    typeof value.head_sha !== 'string' ||
    !/^[a-f0-9]{40}$/u.test(value.head_sha) ||
    !sessionExpiry(value.observed_at)
  )
    return false;
  const identity = ['attempt_id', 'head_sha', 'kind', 'observed_at'];
  if (
    Object.hasOwn(value, 'ended_without_result_at') &&
    (channel !== 'hosted' || !sessionExpiry(value.ended_without_result_at))
  )
    return false;
  if (channel === 'cli')
    return (
      fields(value, [...identity, 'process_started_at']) &&
      value.kind === 'cli_process_spawned' &&
      !!sessionExpiry(value.process_started_at) &&
      Date.parse(String(value.process_started_at)) <= Date.parse(String(value.observed_at))
    );
  if (channel === 'hosted' && value.kind === 'hosted_check_observed')
    return (
      fields(value, [...identity, 'trigger_id', 'check_run_id', 'check_started_at']) &&
      !!sessionExpiry(value.check_started_at) &&
      Date.parse(String(value.check_started_at)) <= Date.parse(String(value.observed_at)) &&
      Number.isSafeInteger(value.check_run_id) &&
      Number(value.check_run_id) > 0 &&
      typeof value.trigger_id === 'string' &&
      /^[1-9][0-9]{0,18}$/u.test(value.trigger_id)
    );
  return (
    channel === 'hosted' &&
    fields(value, [...identity, 'comment_updated_at', 'source_comment_id', 'provider_run_id', 'trigger_id']) &&
    value.kind === 'hosted_processing_observed' &&
    !!sessionExpiry(value.comment_updated_at) &&
    Date.parse(String(value.comment_updated_at)) <= Date.parse(String(value.observed_at)) &&
    Number.isSafeInteger(value.source_comment_id) &&
    Number(value.source_comment_id) > 0 &&
    typeof value.provider_run_id === 'string' &&
    /^[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}$/u.test(value.provider_run_id) &&
    typeof value.trigger_id === 'string' &&
    /^[1-9][0-9]{0,18}$/u.test(value.trigger_id)
  );
}
export function validRoundProgress(value: unknown, channel: string): value is ReviewRoundProgress {
  if (
    !object(value) ||
    !fields(value, [
      'channel',
      'configured',
      'revision',
      'epoch',
      'closed',
      'minimum',
      'maximum',
      'taper',
      'used',
      'dry',
      'tapered',
      'pending',
      ...(Object.hasOwn(value, 'maximum_unbounded') ? ['maximum_unbounded'] : []),
      ...(Object.hasOwn(value, 'pending_execution') || Object.hasOwn(value, 'pending_adjudication')
        ? ['pending_execution', 'pending_adjudication']
        : []),
      ...(Object.hasOwn(value, 'fixes_pending') ? ['fixes_pending'] : []),
      ...(Object.hasOwn(value, 'retained_adjudication_pending') ? ['retained_adjudication_pending'] : []),
      ...(Object.hasOwn(value, 'wait') ? ['wait'] : []),
      ...(Object.hasOwn(value, 'queue') ? ['queue'] : []),
      ...(Object.hasOwn(value, 'cancelled_wait') ? ['cancelled_wait'] : []),
      ...(Object.hasOwn(value, 'activity_evidence') ? ['activity_evidence'] : []),
      ...(Object.hasOwn(value, 'abandoned_hosted_activity') ? ['abandoned_hosted_activity'] : []),
      ...(Object.hasOwn(value, 'submission_evidence') ? ['submission_evidence'] : []),
      ...(Object.hasOwn(value, 'source_retry') ? ['source_retry'] : []),
      ...(Object.hasOwn(value, 'reply_wait') ? ['reply_wait'] : []),
    ]) ||
    (Object.hasOwn(value, 'maximum_unbounded') && typeof value.maximum_unbounded !== 'boolean') ||
    value.channel !== channel ||
    typeof value.configured !== 'boolean' ||
    typeof value.closed !== 'boolean' ||
    typeof value.tapered !== 'boolean'
  )
    return false;
  if (Object.hasOwn(value, 'unread_reviews') && (typeof value.unread_reviews !== 'boolean' || channel !== 'hosted'))
    return false;
  if (
    Object.hasOwn(value, 'retained_adjudication_pending') &&
    (typeof value.retained_adjudication_pending !== 'boolean' ||
      channel !== 'cli' ||
      !Object.hasOwn(value, 'pending_execution'))
  )
    return false;
  if (
    Object.hasOwn(value, 'fixes_pending') &&
    (typeof value.fixes_pending !== 'boolean' || !Object.hasOwn(value, 'pending_execution'))
  )
    return false;
  if (Object.hasOwn(value, 'wait') && !validOperationWait(value.wait, channel)) return false;
  if (
    Object.hasOwn(value, 'queue') &&
    (!validQueueDetails(value.queue) || !natural(value.pending_execution) || value.pending_execution < 1)
  )
    return false;
  if (Object.hasOwn(value, 'place') || Object.hasOwn(value, 'place_behind')) {
    if (!natural(value.place) || value.place < 1) return false;
    if (value.place === 1 ? value.place_behind !== undefined : !progressPulls([value.place_behind])) return false;
  }
  if (
    Object.hasOwn(value, 'cancelled_wait') &&
    (!Object.hasOwn(value, 'pending_execution') || !validCancelledWait(value.cancelled_wait))
  )
    return false;
  if (
    Object.hasOwn(value, 'submission_evidence') &&
    (channel !== 'hosted' || !validSubmissionEvidence(value.submission_evidence))
  )
    return false;
  if (Object.hasOwn(value, 'activity_evidence') && !validActivityEvidence(value.activity_evidence, channel))
    return false;
  if (
    Object.hasOwn(value, 'abandoned_hosted_activity') &&
    (channel !== 'hosted' ||
      !Array.isArray(value.abandoned_hosted_activity) ||
      value.abandoned_hosted_activity.length > 6 ||
      !value.abandoned_hosted_activity.every((item) => validActivityEvidence(item, channel)))
  )
    return false;
  if (Object.hasOwn(value, 'source_retry') && !validSourceRetry(value.source_retry)) return false;
  if (Object.hasOwn(value, 'reply_wait') && (channel !== 'hosted' || !validReplyWait(value.reply_wait))) return false;
  if (
    Object.hasOwn(value, 'queued_since') &&
    (typeof value.queued_since !== 'string' ||
      !Number.isFinite(Date.parse(value.queued_since)) ||
      !natural(value.pending_execution) ||
      value.pending_execution < 1)
  )
    return false;
  if (
    Object.hasOwn(value, 'deployment_draining') &&
    (value.deployment_draining !== true || !Object.hasOwn(value, 'queued_since'))
  )
    return false;
  const numbers = ['revision', 'epoch', 'minimum', 'maximum', 'taper', 'used', 'dry', 'pending'] as const;
  if (!numbers.every((key) => natural(value[key]))) return false;
  if (
    Object.hasOwn(value, 'pending_execution') &&
    (!natural(value.pending_execution) ||
      !natural(value.pending_adjudication) ||
      value.pending_execution > Number(value.pending) ||
      value.pending_adjudication > Number(value.pending) ||
      value.pending_execution + value.pending_adjudication !== value.pending)
  )
    return false;
  const c = value as unknown as ReviewRoundProgress;
  if (!c.configured) return !c.maximum_unbounded && !c.closed && !c.tapered && numbers.every((key) => c[key] === 0);
  // Adopted grants may start with no allowance or with a prior dry streak.
  // The live request queue cap does not include retained adjudication slots.
  return (
    c.revision > 0 &&
    c.epoch > 0 &&
    c.epoch <= c.revision &&
    (c.maximum_unbounded ? c.maximum === 0 : c.minimum <= c.maximum && c.used <= c.maximum) &&
    c.taper >= 1 &&
    c.taper <= 1000 &&
    c.dry - c.used <= 1000 &&
    (!c.tapered || c.used >= c.minimum)
  );
}
export function validReviewProgress(
  value: unknown,
  project: string,
  pulls: number[],
  validAttempt: (attempt: unknown) => attempt is ReviewAttemptSummary,
): value is ReviewProgress {
  if (
    !object(value) ||
    !fields(value, [
      'project_id',
      'evaluated_at',
      'items',
      ...(Object.hasOwn(value, 'hosted_lane_hold') ? ['hosted_lane_hold'] : []),
      ...(Object.hasOwn(value, 'hosted_cooldown_until') ? ['hosted_cooldown_until'] : []),
    ]) ||
    value.project_id !== project ||
    !sessionExpiry(value.evaluated_at) ||
    (Object.hasOwn(value, 'hosted_cooldown_until') && !sessionExpiry(value.hosted_cooldown_until)) ||
    !Array.isArray(value.items) ||
    value.items.length !== pulls.length
  )
    return false;
  if (Object.hasOwn(value, 'hosted_lane_hold')) {
    const hold = value.hosted_lane_hold;
    if (
      !object(hold) ||
      !fields(hold, ['pull_number', 'attempt']) ||
      !natural(hold.pull_number) ||
      hold.pull_number < 1 ||
      hold.pull_number > 2_147_483_647 ||
      (Object.hasOwn(hold, 'confirmed') && hold.confirmed !== true) ||
      !validAttempt(hold.attempt) ||
      hold.attempt.channel !== 'hosted' ||
      !['active', 'uncertain'].includes(hold.attempt.state) ||
      !/^review_attempt_[a-f0-9]{32}$/u.test(hold.attempt.source_attempt_id)
    )
      return false;
  }
  return value.items.every(
    (item, index) =>
      object(item) &&
      fields(item, [
        'pull_number',
        'channels',
        ...(Object.hasOwn(item, 'subagent_pending') ? ['subagent_pending'] : []),
        ...(Object.hasOwn(item, 'incoming_routes_pending') ? ['incoming_routes_pending'] : []),
      ]) &&
      (!Object.hasOwn(item, 'subagent_pending') || natural(item.subagent_pending)) &&
      (!Object.hasOwn(item, 'incoming_routes_pending') || natural(item.incoming_routes_pending)) &&
      item.pull_number === pulls[index] &&
      Array.isArray(item.channels) &&
      (item.unreadable === true
        ? item.channels.length === 0
        : !Object.hasOwn(item, 'unreadable') &&
          item.channels.length === 2 &&
          validRoundProgress(item.channels[0], 'hosted') &&
          validRoundProgress(item.channels[1], 'cli')),
  );
}
export function roundProgressState(c: ReviewRoundProgress): string {
  return roundProgressStop(c) ? 'No reviews remaining' : 'More rounds allowed';
}

// One stop reason per lane. Used-up rounds and a met clean streak are never
// reported as a manual close, even when a close is also recorded.
export function roundProgressStop(c?: ReviewRoundProgress): 'tapered' | 'exhausted' | 'closed' | undefined {
  if (!c?.configured) return undefined;
  if (c.tapered) return 'tapered';
  if (!c.maximum_unbounded && c.used >= c.maximum) return 'exhausted';
  if (c.closed) return 'closed';
}

// The service keeps a known reply in the waiting state until the deadline,
// even when the cooldown rules out another check.
export const replyCooldownElapsed = 'reply_cooldown_window_elapsed';
export const replyCooldown = {
  text: 'No time left for another check',
  detail: 'CodeRabbit replied, but there is no time left for another check before the deadline. No review has started.',
  notice: 'CodeRabbit replied. No time left for another check.',
};
const awaitingReply = {
  text: 'Waiting for CodeRabbit',
  detail: 'FireController asked CodeRabbit whether a review may start and is waiting for the answer.',
  count: '1 waiting for CodeRabbit’s answer',
};

// A lane can owe work on a previous result while a new request is waiting.
// Only execution and unfinalized results reserve rounds. Keep a missing split
// distinct from a confirmed zero, especially on a stopped lane.
export function reviewLaneWork(c?: ReviewRoundProgress) {
  const execution = c?.pending_execution;
  const decisions = c?.pending_adjudication;
  const pending = c?.pending ?? 0;
  const stop = roundProgressStop(c);
  const sourceRetry = c?.wait?.paused ? undefined : c?.source_retry;
  const retained = !!c?.retained_adjudication_pending;
  const fixes = !!c?.fixes_pending;
  const needsDecision = retained || (decisions ?? 0) > 0;
  const waiting = !!(
    c?.wait ||
    c?.queue ||
    c?.place !== undefined ||
    c?.queued_since ||
    c?.source_retry ||
    c?.deployment_draining
  );
  return {
    execution,
    decisions,
    pending,
    stop,
    retained,
    fixes,
    needsDecision,
    owesWork: needsDecision || fixes,
    executing: (execution ?? 0) > 0,
    unclassified: pending > 0 && execution === undefined && decisions === undefined,
    waiting,
    unstarted: !!(c?.queued_since || c?.wait),
    sourceRetry,
    wait: stop || sourceRetry ? undefined : c?.wait,
    stoppedWait: stop && !c?.closed && pending > 0 ? c?.wait : undefined,
    draining: !!c?.deployment_draining,
    unread: !!c?.unread_reviews,
    // A held allowance query reserves no round, even if another review is pending.
    reply:
      c && c.reply_wait?.state === 'waiting'
        ? c.reply_wait.outcome === replyCooldownElapsed
          ? replyCooldown
          : awaitingReply
        : undefined,
  };
}

type HeldStage = Extract<keyof WireRound, `pending_${string}`>;
type LaneWork = ReturnType<typeof reviewLaneWork>;

// The queue and PR use the same lane. A current result can supply a more
// precise count than the lane, which may also carry older work.
export function laneObligations(
  work: LaneWork,
  current: { showDecisions: boolean; undecided?: number; fixesDue?: number; earlierFixes: boolean },
) {
  const { undecided = 0, fixesDue = 0, earlierFixes } = current;
  const count = work.decisions ?? 0;
  const adjudication =
    current.showDecisions && (undecided > 0 || work.needsDecision)
      ? undecided > 0 && count <= 1
        ? `${undecided} ${undecided === 1 ? 'finding' : 'findings'} to adjudicate`
        : count > 0
          ? `${count} ${count === 1 ? 'review' : 'reviews'} to adjudicate`
          : 'Needs adjudication'
      : undefined;
  const owedFirst = !!adjudication || fixesDue > 0;
  const hasObligation = owedFirst || earlierFixes;
  return {
    adjudication,
    owedFirst,
    hasObligation,
    showEarlierFixes: !hasObligation && work.fixes && work.executing,
    // The obligation or stop takes the first line, hiding the request.
    coveredReply: hasObligation || work.stop ? work.reply : undefined,
  };
}

const heldStageWords: Record<HeldStage, (work: LaneWork, count: number) => string> = {
  pending_adjudication: () => 'waiting for decisions',
  pending_execution: ({ waiting }, count) =>
    waiting ? (count > 1 ? 'queued or in progress' : 'queued') : 'in progress',
};

/** Include legacy totals even when the service cannot name their stage. */
export function heldReviews(c: ReviewRoundProgress, work = reviewLaneWork(c)): string[] {
  const parts: string[] = [];
  let unnamed = work.pending;
  for (const stage of Object.keys(heldStageWords) as HeldStage[]) {
    const count = c[stage] ?? 0;
    if (count > 0) parts.push(`${count} ${heldStageWords[stage](work, count)}`);
    unnamed -= count;
  }
  if (unnamed > 0) parts.push(`${unnamed} not finished`);
  return parts;
}

// Whether the lane can still take a review beyond those already pending.
export function roundProgressHasMore(c?: ReviewRoundProgress): boolean {
  if (!c?.configured) return true;
  if (roundProgressStop(c)) return false;
  return c.maximum_unbounded || c.maximum - c.used - c.pending > 0;
}

export function roundProgressStopReason(c: ReviewRoundProgress): string | undefined {
  switch (roundProgressStop(c)) {
    case 'tapered':
      return c.dry >= c.taper ? 'Clean streak met' : 'Retained taper stop';
    case 'exhausted':
      return 'Rounds used up';
    case 'closed':
      return 'Closed manually';
  }
}

// Tap/hover detail for the short stop label.
export function roundProgressStopDetail(c: ReviewRoundProgress): string | undefined {
  switch (roundProgressStop(c)) {
    case 'tapered':
      return c.dry >= c.taper
        ? `${c.dry} reviews in a row had no accepted findings, meeting your clean-streak target of ${c.taper}. Set more rounds or raise the target to continue.`
        : 'This lane retains an earlier taper stop. The current clean-streak count does not establish that the target was met. Set more rounds or raise the target to continue.';
    case 'exhausted':
      return c.maximum > 0
        ? `Rounds used up (your limit): ${c.used} of ${c.maximum} used. Set more rounds to continue.`
        : 'Rounds used up (your limit). Set more rounds to continue.';
    case 'closed':
      return 'Closed manually. Set rounds to reopen this lane.';
  }
}

const reviewsNoun = (n: number) => (n === 1 ? 'review' : 'reviews');

// A place counts the next review for display before a request reserves it.
// Until then the editable grant still includes that review (B06).
export function queuedInGrant(c?: ReviewRoundProgress) {
  return !!c?.place && c.pending === 0 && roundProgressHasMore(c);
}

// Only outcomes the rules can reach: an open channel ends early only after a
// completed review leaves the minimum met and the clean streak at the taper
// target, so the earliest stop is whichever of those comes later. The count
// excludes rounds still pending (queued, running or awaiting adjudication),
// whose own completions can already end the lane.
//
// This is the only place lane counts are worded, for every lane and state
// (fixes due included): "N more reviews", and "N more after this" while a
// review is pending or has a place. Never "runs" or "further" (Ben, 20 Dec 2026).
export function roundProgressAllowance(c: ReviewRoundProgress): string {
  if (roundProgressStop(c)) return 'No reviews remaining';
  const held = queuedInGrant(c) ? 1 : c.pending;
  const after = held > 1 ? 'after these' : 'after this';
  const count = (n: number) => (held > 0 ? `${n} more ${after}` : `${n} more ${reviewsNoun(n)}`);
  const earliest = Math.max(c.minimum - c.used - held, c.taper - c.dry - held, held > 0 ? 0 : 1);
  if (c.maximum_unbounded) {
    if (earliest === 0) return held > 0 ? `More allowed ${after}` : 'More reviews allowed';
    return `At least ${count(earliest)}`;
  }
  const most = c.maximum - c.used - held;
  if (most <= 0) return held > 0 ? `No more ${after}` : 'No more reviews';
  if (earliest >= most) return count(most);
  if (earliest === 0) return `Up to ${count(most)}`;
  return held > 0 ? `${earliest} to ${most} more ${after}` : `${earliest} to ${most} more reviews`;
}
