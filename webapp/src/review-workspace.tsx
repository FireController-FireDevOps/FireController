import { TryAgain } from './recovery-notice';
import { finishedAt, recentMergedDisplayOrder, recentMergedDisplayDistances } from './review-merged-order';
import { validSubmissionEvidence } from './review-progress';
import {
  hostedImportIncomplete,
  isRetainedActiveAttempt,
  reviewAttemptCause,
  reviewAttemptStatus,
} from './review-attempt-status';
import { SelectedHostedAttempt } from './review-hosted-attempt';
import { HostedUnreadReview } from './review-hosted-unread';
import { ReviewAttemptBadge, ReviewLaneDetailsBadge } from './review-attempt-badge';
import { useReviewPillCapacity } from './review-pill-capacity';
import { useReloadWindow, validQueueWindow, type QueueWindow } from './reload-window';
import { AskAboutThis } from './page-questions';
import {
  githubMergeableNow,
  reviewsOpenMergeHold,
  ReviewSchedulingBar,
  ReviewPriorityStatus,
  ReviewPullScheduleBlock,
  useInCardSchedule,
  useReviewScheduling,
  useReviewPullPause,
} from './review-scheduling';
import {
  operationWaitDescription,
  operationWaitLabel,
  reviewQueueDescription,
  ReviewOperationWaitBadge,
  useReviewWaitNow,
  type ReviewQueueDetails,
} from './review-operation-wait';
import {
  CompactReviewFinding,
  findingSourceAnchor,
  findingsInReadingOrder,
  resolveFindingLink,
  scrollFindingNavigation,
  severityLabels,
} from './review-finding-display';
import { ReviewObligations } from './review-obligations';
import { ReviewRoutedFindings } from './review-routed-findings';
import {
  Fragment,
  useCallback,
  useContext,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
  type ReactNode,
  type RefObject,
} from 'react';
import { Link, useLocation, useNavigationType, useParams, useSearchParams } from 'react-router';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { ApiError, validPullNumber } from './api';
import { terminalBrowserSession } from './browser-session';
import {
  errorText,
  Pager,
  ReadState,
  signalFor,
  usePaging,
  useVisitor,
  useWorkspace,
  type Session,
  type WorkspaceValue,
} from './workspace';
import type { VisitorParts } from './visitor-api';
import { usePresentation, useProjectHeading } from './presentation-context';
import { ReviewArchive, type ReviewArchivePage } from './review-archive';
import { PageSkeleton, ReviewProgressSkeleton, ReviewRoundPlaceholders, ReviewRoundsSkeleton } from './loading';
import { useRetainedRead } from './retained-read';
import { RestoringReadingPosition, scrollToReadingTarget } from './reading-position';
import {
  ReviewFragmentNavigation,
  firstReviewProgressByPull,
  reviewQueueEntryHash,
  reviewQueueHeadHash,
  reviewQueueHeadCursor,
  reviewQueueHeadTarget,
  useReviewQueueJump,
  useReviewQueuePaginationScroll,
} from './review-queue-navigation';
export { reviewQueueHashTarget } from './review-queue-navigation';
import { RelativeTime, UpcomingTime, formatDurationMinutes, relativeAge, useMinuteRefresh } from './relative-time';
import { ReviewLaneDisplay, ReviewRoundPillDisplay, ReviewRowDisplay, reviewRoundCountText } from './review-display';
import { EditorialMarkdown } from './editorial-markdown';
import { githubRepositoryURL } from './github-links';
import { ProjectRecordNotice, ReviewRecordNotice } from './review-record-holds';
import { githubThreadContext } from './review-source-readiness';
import { DetailGap, DetailJoin, DetailParts } from './detail-separator';
import { matchesRetainedRunRow, retainedReviewDuration } from './review-history-identity';
import { Chip, type Tone } from './chip';
import './review-queue.css';
import './review-history.css';
import {
  useReviewProgress,
  ReviewProgressView,
  type ReviewLaneTone,
  type ReviewProgressViewProps,
} from './review-progress-view';
import {
  reviewLaneWork,
  laneObligations,
  roundProgressHasMore,
  type HostedLaneHold,
  type ReviewActivityEvidence,
  type ReviewProgressItem,
  type ReviewRoundProgress,
  type ReviewSourceRetry,
} from './review-progress';
import {
  awaitsReviews,
  currentNextReviews,
  formatReviewReason,
  parentBaseMovedDescription,
  stackWaitDescription,
  reviewQueueBadge,
  reviewChannelPosition,
  reviewedChannels,
  type ReviewChannelPosition,
  type NextReviews,
  type ReviewQueueBadge,
} from './next-reviews';
import { useNextReviews } from './next-reviews-view';
import { useReviewQueueFrame } from './review-frame-view';
import type {
  ReviewGroup,
  ReviewChannel,
  ReviewLevelledOffChannels,
  ReviewRunCounts,
  ReviewAttemptSummary,
  ReviewAttemptItem,
  ReviewFinding,
  ReviewPullSummary,
  ReviewPullStackWait,
  ReviewAcceptedSeverity,
  ReviewRunDetail,
  ReviewRunSummary,
  ReviewSnapshot,
  ReviewAutoMerge,
} from './types';
import { notifyReadingNavigation } from './reading-position';
import { acceptedSeverityForDisplay, ReviewScoreGraphs } from './review-score-graphs';
import { refreshEvery, retryOverloaded } from './read-retry';

const pageSize = 20;
// GUI times stay relative to now, never a clock time.
function time(value: string): string {
  return relativeAge(value);
}
function terminal(error: unknown): boolean {
  return error instanceof ApiError && terminalBrowserSession(error);
}
// An explicit snapshot, even one spelled "current", must never reuse the warm
// current-view cache: the server may reject it. The current view keeps the
// plain 'current' key that live updates invalidate.
export function reviewSnapshotKey(
  key: readonly unknown[],
  snapshot: string | undefined,
  kind: 'pull' | 'run' | 'rounds-alone',
  item: string | number,
) {
  return [...key, 'reviews', ...(snapshot === undefined ? ['current'] : ['snapshot', snapshot]), kind, item];
}
function useReviewSnapshot(): string | undefined {
  const [params] = useSearchParams();
  // Visitors always read the latest, so a shared link never shows an old page.
  if (useVisitor()) return undefined;
  const values = params.getAll('snapshot');
  return values.length === 0 ? undefined : values.length === 1 ? values[0] : '';
}
function reviewLink(home: string, kind: 'pulls' | 'runs', id: string | number, snapshot: string): string {
  return `${home}/reviews/${kind}/${encodeURIComponent(String(id))}?${new URLSearchParams({ snapshot })}`;
}
/** Whether this person can open what a review found. Visitors can when that review's switch is on. */
function opensRun(visitor: VisitorParts | undefined, run: ReviewRunSummary): boolean {
  if (!visitor) return true;
  return run.channel === 'hosted' ? visitor.hosted_findings : run.channel === 'cli' && visitor.cli_findings;
}
function githubLink({ session, repository }: WorkspaceValue, path: string): string | undefined {
  // A renamed repository reaches the open page before the session's own copy of the project.
  const url = githubRepositoryURL(repository ?? session.project.repository);
  return url ? `${url}/${path}` : undefined;
}
export function reviewLabel(value: string): string {
  const words = value.replaceAll('_', ' ');
  return (words.charAt(0).toUpperCase() + words.slice(1)).replace(/\bci\b/giu, 'CI');
}
function reviewAttemptReason(attempt: ReviewAttemptSummary): string | undefined {
  if (!attempt.reason || !['held', 'uncertain', 'rate_limited', 'failed'].includes(attempt.state)) return undefined;
  const labels: Record<string, string> = {
    hosted_allowance_cooldown: 'Waiting for hosted allowance',
    allowance_exhausted: 'CLI allowance exhausted',
  };
  return Object.hasOwn(labels, attempt.reason) ? labels[attempt.reason] : reviewAttemptCause(attempt);
}
function ReviewNotice({ history = false }: { history?: boolean }) {
  const { home } = useWorkspace();
  return (
    <details className="review-guide fold">
      {/* Opens in place: the page must not follow the queue below it. */}
      <summary onClick={notifyReadingNavigation}>Review states</summary>
      <dl>
        <div>
          <dt>Checking limits</dt>
          <dd>Checking the provider limit before requesting a review. No review has started yet.</dd>
        </div>
        <div>
          <dt>Sending / Requested / Reviewing</dt>
          <dd>A review is being requested or is running. Hover, focus or tap the pill for timing and details.</dd>
        </div>
        <div>
          <dt>Rate limit retry in / Quota wait</dt>
          <dd>The provider limit is used up. FireController checks again at the time shown.</dd>
        </div>
        <div>
          <dt>Chat limit retry in</dt>
          <dd>
            CodeRabbit’s limit on comments is reached, not its review limit. The review stays queued and starts by
            itself afterwards.
          </dd>
        </div>
        <div>
          <dt>Up next</dt>
          <dd>Checked and ready; this channel starts its review the next time it plans.</dd>
        </div>
        <div>
          <dt>1st in CLI queue / 1st in Hosted queue</dt>
          <dd>
            The PR’s place among those waiting for a review, then what it is waiting for: a CodeRabbit limit, or the PR
            before it (“after #N”). A place doesn’t mean its review has been requested yet; the time beside it shows how
            long a requested review has waited. PRs that are paused, held or finished have no place.
          </dd>
        </div>
        <div>
          <dt>Waiting for #N</dt>
          <dd>The next review waits for that PR. If the current review still needs decisions, those come first.</dd>
        </div>
        <div>
          <dt>Last stop</dt>
          <dd>
            The last attempt’s stop reason is in the lane detail; the label shows the current state. See Attempts in
            Review history.
          </dd>
        </div>
        <div>
          <dt>Check attempt</dt>
          <dd>FireController could not confirm the outcome or has no recorded reason.</dd>
        </div>
        <div>
          <dt>Past attempt</dt>
          <dd>Diagnostics retained in review details.</dd>
        </div>
      </dl>
      <p className="review-count-key">
        <strong>Reading rounds:</strong> found / accepted / routed. Highlighted zero-accepted rounds have no accepted
        findings.{' '}
        {history ? (
          'Merged and closed PRs are shown newest first.'
        ) : (
          <>
            Merged and closed PRs from the last 48 hours and the latest two stay here. Full retained history is in{' '}
            <Link to={`${home}/reviews/history`}>Queue history</Link>.
          </>
        )}
      </p>
    </details>
  );
}
function ReviewQueueTechnicalDetails({ value }: { value: ReviewSnapshot }) {
  const details = useRef<HTMLDetailsElement>(null);
  useEffect(() => {
    const outside = (event: PointerEvent) => {
      if (details.current?.open && event.target instanceof Node && !details.current.contains(event.target))
        details.current.open = false;
    };
    const escape = (event: KeyboardEvent) => {
      if (event.key !== 'Escape' || !details.current?.open) return;
      details.current.open = false;
      details.current.querySelector('summary')?.focus();
      event.preventDefault();
    };
    document.addEventListener('pointerdown', outside);
    document.addEventListener('keydown', escape);
    return () => {
      document.removeEventListener('pointerdown', outside);
      document.removeEventListener('keydown', escape);
    };
  }, []);
  return (
    <details ref={details} className="review-technical-details">
      <summary aria-label="Technical details" title="Technical details">
        <svg
          aria-hidden="true"
          width="18"
          height="18"
          viewBox="0 0 24 24"
          fill="none"
          stroke="currentColor"
          strokeWidth="1.8"
          strokeLinecap="round"
        >
          <circle cx="12" cy="12" r="9" />
          <path d="M12 11v6" />
          <circle cx="12" cy="7.5" r=".9" fill="currentColor" stroke="none" />
        </svg>
      </summary>
      <dl className="review-technical-popover">
        <div>
          <dt>Source</dt>
          <dd>{value.source}</dd>
        </div>
        <div>
          <dt title="Timestamp reported by this stored source; individual PR facts can have different ages.">
            Snapshot origin timestamp
          </dt>
          <dd>
            <RelativeTime value={value.observed_at} />
          </dd>
        </div>
        <div>
          <dt title="When this source observation was retained by FireController.">Saved locally</dt>
          <dd>
            <RelativeTime value={value.recorded_at} />
          </dd>
        </div>
        <div>
          <dt>Snapshot</dt>
          <dd>
            <code>{value.snapshot_id}</code>
            <DetailGap />
            revision {value.revision}
          </dd>
        </div>
      </dl>
    </details>
  );
}
type HighlightState = { fingerprint: string; version: number };
export function nextSemanticHighlight(previous: HighlightState | undefined, fingerprint: string): HighlightState {
  if (!previous) return { fingerprint, version: 0 };
  return previous.fingerprint === fingerprint ? previous : { fingerprint, version: previous.version + 1 };
}
function useSemanticHighlight(
  fingerprint: string,
  { history, identity = '', added = false }: { history?: Map<string, string>; identity?: string; added?: boolean } = {},
): string {
  const [state, setState] = useState<HighlightState>(() => ({
    fingerprint: history?.get(identity) ?? fingerprint,
    version: Number(added),
  }));
  // An empty fingerprint marks loading or a change already shown by a tile.
  if (state.fingerprint !== fingerprint)
    setState(nextSemanticHighlight(fingerprint && state.fingerprint ? state : undefined, fingerprint));
  useLayoutEffect(() => {
    if (!history) return;
    history.set(identity, fingerprint);
    if (history.size > 512) history.delete(history.keys().next().value!);
  }, [history, identity, fingerprint]);
  // Moving a row can restart a CSS animation on its descendants. Remove
  // the class when the hold ends, even when reduced motion is enabled.
  useEffect(() => {
    if (!state.version) return;
    const done = setTimeout(
      () => setState((current) => (current === state ? { ...current, version: 0 } : current)),
      3000,
    );
    return () => clearTimeout(done);
  }, [state]);
  return state.version ? ` semantic-change semantic-change-${state.version % 2}` : '';
}
// The review time a lane orders rounds by: finish, else start. This matches
// the server's timeline view.
export function reviewRunTime(run: ReviewRunSummary): number {
  return Date.parse(run.finished_at || run.started_at) || 0;
}
export function runDisplayFingerprint(run: ReviewRunSummary, head: string): string {
  // A known older head has the same pill presentation as a known current head.
  return JSON.stringify([
    run.channel,
    run.outcome,
    run.found,
    run.accepted,
    run.routed,
    run.fixed,
    run.complete,
    run.finalized,
    run.attributable,
    run.retained_undecided,
    run.missing_findings,
    run.current_accepted,
    run.current_pending_fixes,
    run.current_routed,
    run.current_accepted_severity,
    run.finished_at,
    reviewStart(run),
    Boolean(head && run.head_sha),
  ]);
}
export function pullDisplayFingerprint(pull: ReviewPullSummary): string {
  return JSON.stringify([
    pull.number,
    pull.title,
    pull.state,
    pull.ci_state,
    pull.mergeability,
    pull.merge_status,
    ...(pull.priority ? ['priority'] : []),
    ...(pull.parent_base_moved ? ['parent_base_moved'] : []),
    ...(pull.stack_waits?.length ? [pull.stack_waits.map((w) => [w.channel, w.pull_number, w.reason])] : []),
    pull.diff,
    pull.parent_pull_number,
    pull.is_draft,
    pull.merged_at,
    pull.closed_at,
    pull.complete,
    pull.head_sha,
    pull.run_count,
    [pull.run_counts.hosted, pull.run_counts.cli, pull.run_counts.subagent, pull.run_counts.manual],
    pull.attempt_count,
    pull.latest_attempts.map((attempt) => [
      attempt.channel,
      attempt.state,
      attempt.reason,
      attempt.finished_at || attempt.started_at,
    ]),
    pull.recent_runs.map((run) => runDisplayFingerprint(run, pull.head_sha)),
  ]);
}
export function findingDisplayFingerprint(finding: ReviewFinding): string {
  const route = finding.route;
  return JSON.stringify([
    finding.title,
    finding.detail,
    finding.severity,
    finding.disposition,
    finding.decision_reason,
    finding.actor,
    finding.decided_at,
    route
      ? [route.target_pull_number, route.disposition, route.state, route.reason, route.actor, route.decided_at]
      : null,
    route?.fix_sha ?? finding.fix_sha,
    route?.proof_note ?? finding.proof_note,
    route?.fixed_at ?? finding.resolved_at,
    finding.operational_proof,
  ]);
}
function partialCLIResult(run: ReviewRunSummary): boolean {
  return (
    run.source === 'native-executor' &&
    run.channel === 'cli' &&
    ['failed', 'cancelled', 'rate_limited'].includes(run.outcome) &&
    !run.complete &&
    (run.found > 0 || run.finalized)
  );
}
function visibleReviewCounts(run: ReviewRunSummary) {
  const settled = run.finalized || (partialCLIResult(run) && run.retained_undecided === 0);
  // Prefer the current accepted count when supplied. Timeline rows without
  // current counts fall back to the captured count, labeled below.
  return {
    accepted: settled ? (run.current_accepted ?? run.accepted) : ('?' as const),
    routed: settled ? (run.current_routed ?? run.routed) : ('?' as const),
  };
}
function acceptedChangedText(run: ReviewRunSummary): string | undefined {
  if (run.current_accepted === undefined || run.current_accepted === run.accepted) return undefined;
  return `${run.accepted} accepted when this run was captured; ${run.current_accepted} still accepted after later decisions`;
}
function PartialPending({ count }: { count?: number }) {
  if (count === 0) return null;
  return (
    <>
      <DetailGap />
      {count === undefined ? (
        'Adjudication status unknown'
      ) : (
        <>
          {count} undecided
          <DetailGap />
          Needs adjudication
        </>
      )}
    </>
  );
}
function currentFixInventoryText(run: ReviewRunSummary): string {
  return run.current_pending_fixes === undefined || run.current_accepted === undefined
    ? 'Current fix inventory unavailable'
    : `${run.current_accepted} currently accepted; ${run.current_pending_fixes} fixes pending`;
}
export function missingPullFacts(pull: ReviewPullSummary): string[] {
  const missing: string[] = [];
  if (!pull.head_sha) missing.push('Head commit was not captured.');
  if (!pull.base_ref) missing.push('Base branch was not captured.');
  if (!pull.base_sha) missing.push('Base commit was not captured.');
  if (pull.state === 'unknown') missing.push('Open or closed state is unknown.');
  return missing;
}
function ReviewObservationBadge({ value }: { value: ReviewPullSummary['observation'] }) {
  if (!value || ['current', 'not_enrolled', 'waiting'].includes(value.state)) return null;
  // Incomplete Hosted history alone is not shown: it blocks nothing, and as a
  // strip item it broke the row's alignment.
  if (
    value.state === 'retrying' &&
    value.error === 'external_hosted_identity_unproven' &&
    value.hosted_error === value.error
  )
    return null;
  const localChecks: Record<string, [string, string]> = {
    controller_timeout: ['Controller: Timed out', 'FireController reached its check deadline for this PR.'],
    controller_canceled: ['Controller: Check canceled', 'FireController canceled this PR’s check.'],
    controller_overloaded: ['Controller: Busy', 'FireController could not complete the local check for this PR.'],
    controller_unavailable: ['Controller: Check unavailable', 'FireController could not read local state for this PR.'],
  };
  const local = localChecks[value.error ?? ''];
  const checked = value.last_success_at ? `Last successful PR check: ${time(value.last_success_at)}.` : '';
  const reasons: Record<string, string> = {
    provider_unavailable: 'Couldn’t read GitHub.',
    provider_rate_limited: 'GitHub’s request limit was reached.',
    ci_refresh_unavailable: 'Couldn’t refresh CI.',
  };
  const reason = local?.[1] ?? reasons[value.error ?? ''];
  const text = local?.[0] ?? `GitHub: ${reviewLabel(value.state)}`;
  const title = [text, reason, checked].filter(Boolean).join(' ');
  return (
    <span className="badge neutral review-observation-badge" title={title}>
      {text}
    </span>
  );
}
const movingCIReasons: Record<string, string> = {
  ci_merge_base_mismatch: 'GitHub is still testing an older base.',
  ci_merge_pending: 'Waiting for GitHub to prepare the test merge.',
  ci_merge_identity_unproven: 'Couldn’t match GitHub’s test merge to this PR.',
  ci_candidate_changed: 'The PR or its test merge changed while CI was being checked.',
  ci_target_changed: 'The PR changed during the CI check.',
};
const ciChecksHelp = 'Open the PR’s Checks tab on GitHub for workflow progress.';
const pendingCIReasons: Record<string, string> = {
  ci_required_checks_pending: ciChecksHelp,
  ci_required_check_awaiting_workflow: `A workflow is still running and hasn’t reported the required check yet. ${ciChecksHelp}`,
};
function reviewCIVerdict(state: string | undefined) {
  if (state === 'success' || state === 'failure' || state === 'not_required') {
    return {
      state,
      label: `Required CI: ${state === 'not_required' ? 'None' : reviewLabel(state)}`,
      detail: state === 'not_required' ? 'Optional checks are separate.' : '',
    };
  }
  return undefined;
}

export type ReviewCITone = 'ok' | 'working' | 'bad' | 'waiting' | 'none';
// One colour per real state: a verdict keeps its colour (even when stale),
// running or first checks are working, blocked/unverified reads wait.
export function reviewCITone(display: { state: string; label: string }): ReviewCITone {
  if (display.state === 'success') return 'ok';
  if (display.state === 'failure') return 'bad';
  if (display.state === 'not_required') return 'none';
  if (display.label === 'Checking CI' || display.label === 'CI pending') return 'working';
  return 'waiting';
}
export function reviewCIDisplay(pull: ReviewPullSummary) {
  const observation = pull.observation;
  if (pull.parent_base_moved) {
    const previous = reviewCIVerdict(observation?.ci_gate_state) ?? reviewCIVerdict(pull.ci_state);
    if (previous) return previous;
  }
  const reason = observation?.ci_error ?? '';
  if (pull.state === 'open' && !pull.parent_base_moved && reason === 'ci_merge_base_mismatch') {
    return {
      state: 'unknown',
      label: 'CI for previous base',
      detail: 'The visible run does not cover this PR on its current base. Fresh CI needs the updated comparison.',
    };
  }
  if (pull.state === 'open' && reason === 'ci_later_rerun_unproven') {
    return {
      state: 'unknown',
      label: 'CI rerun not verified',
      detail:
        'An older CI run was rerun and hasn’t passed, so the newest pass isn’t proof yet. If the rerun is stuck, cancel it, then start a new run.',
    };
  }
  if (pull.state === 'open' && Object.hasOwn(movingCIReasons, reason)) {
    return { state: 'unknown', label: 'Checking CI', detail: movingCIReasons[reason] };
  }
  const attempted = Boolean(observation?.ci_error || observation?.ci_checked_at);
  // Stored ci_state is reset whenever the stored head/base moves, so it always
  // belongs to this card's comparison. comparison_changed only means another
  // writer published newer facts than the observer's last poll. A failed
  // periodic read keeps that stored verdict and reports only ci_error, so a
  // verdict without a gate state but with a CI error is the last known result.
  const stale = attempted && !observation?.ci_gate_state && Boolean(reason) && Boolean(reviewCIVerdict(pull.ci_state));
  const retained = attempted && !stale ? 'unknown' : pull.ci_state;
  const state = observation?.ci_gate_state ?? retained;
  const verdict = reviewCIVerdict(state);
  if (verdict && stale) {
    return {
      ...verdict,
      stale: true,
      detail: [verdict.detail, 'The latest CI check didn’t finish; showing the last result for this revision.']
        .filter(Boolean)
        .join(' '),
    };
  }
  if (verdict) return verdict;
  // The observer binds these fields to the current head, base SHA and base ref.
  if (observation?.ci_gate_state === 'pending' && Object.hasOwn(pendingCIReasons, reason)) {
    return { state: 'pending', label: 'CI pending', detail: pendingCIReasons[reason] };
  }
  if (attempted || observation?.ci_gate_state === 'unknown' || pull.state !== 'open') {
    const state = 'unknown';
    const gate = observation?.ci_gate_ref;
    const validate = reason === 'ci_validate_passed_gate_missing' || reason === 'ci_validate_passed_base_moved';
    if (
      pull.state === 'open' &&
      gate &&
      gate !== pull.base_ref &&
      observation?.ci_gate_state === 'unknown' &&
      (validate || reason === 'ci_head_passed_gate_missing' || reason === 'ci_head_passed_base_moved')
    ) {
      const moved = pull.parent_base_moved || reason.endsWith('_base_moved');
      const passed = validate ? 'validate passed' : 'Run passed';
      const result = validate
        ? `validate, the check required for ${pull.base_ref}, passed on this commit.`
        : 'A workflow passed on this commit.';
      const update = moved
        ? `The ${pull.base_ref} branch has moved. Check the new comparison before relying on CI. `
        : '';
      return {
        state,
        label: moved ? 'Base moved' : passed,
        scope: moved ? `${passed}, ${gate} unverified` : `${gate} unverified`,
        detail: `${result} ${update}A check required for ${gate} is missing. Merge shows whether GitHub allows merging into ${pull.base_ref}.`,
      };
    }
    if (reason === 'ci_required_check_missing' && pull.state === 'open' && pull.mergeability === 'conflicting') {
      return {
        state: 'pending',
        label: 'CI blocked by conflicts',
        detail: 'GitHub doesn’t run PR checks while the PR has merge conflicts. Resolve them to run CI.',
      };
    }
    if (reason === 'ci_required_check_missing') {
      return {
        state,
        label: 'Checks not reported',
        detail: `A workflow can be running before its required check appears. ${ciChecksHelp}`,
      };
    }
    if (/^ci_(provider_timeout|collection_deadline)(_|$)/u.test(reason)) {
      return { state, label: 'CI check timed out', detail: ciChecksHelp };
    }
    if (/^ci_provider_rate_limited(_|$)/u.test(reason)) {
      return { state, label: 'CI unverified', detail: 'GitHub’s request limit was reached.' };
    }
    if (/^ci_provider_(unavailable|server_error)(_|$)/u.test(reason)) {
      return { state, label: 'CI unverified', detail: 'Couldn’t get the check results from GitHub.' };
    }
    return { state, label: 'CI unverified', detail: ciChecksHelp };
  }
  return { state: 'unknown', label: 'Checking CI', detail: 'Waiting for the first check of this PR revision.' };
}
const autoMergeMethods = { merge: 'merge commit', squash: 'squash', rebase: 'rebase' };
function autoMergeAttribution(value: ReviewAutoMerge): string {
  if (value.enabled_by) return `, enabled by ${value.enabled_by}`;
  return value.enabled_at ? ', enabled' : '';
}
export function autoMergeSummary(autoMerge: ReviewAutoMerge, now = Date.now()): string {
  const when = autoMerge.enabled_at ? ` ${relativeAge(autoMerge.enabled_at, now)}` : '';
  return `Auto-Merge on: ${autoMergeMethods[autoMerge.method]}${autoMergeAttribution(autoMerge)}${when}`;
}
/**
 * `reviewClosed` is the same fact the queue merge control is gated on. When it
 * is known to be false, a PR GitHub could merge now shows **After reviews**
 * rather than Ready, because FireController's merge control is still off. So
 * does a PR GitHub blocks when only FireController's review check holds it.
 * While that fact is still loading, or failed to load, the pill says so
 * instead of showing the merge as Ready. While FireController's merge gate
 * proves the PR again after its base branch moved, it says Rechecking, and once
 * Merge was pressed, Waiting.
 */
export function ReviewMergeStatus({
  pull,
  reviewClosed,
  reviewsMissing,
}: {
  pull: ReviewPullSummary;
  reviewClosed?: boolean;
  reviewsMissing?: 'loading' | 'failed';
}) {
  const status = pull.merge_status ?? { state: 'unknown' as const, reason: 'merge_state_unknown' };
  // Merge now is the same test the queue merge control uses to offer Merge.
  const mergeableNow = githubMergeableNow(status);
  const labels: Record<string, string> = {
    github_behind: 'Behind',
    github_dirty: 'Conflicts',
    github_draft: 'Draft',
    draft: 'Draft',
    gate_rechecking: 'Rechecking',
  };
  const states = { ready: 'Ready', blocked: 'Blocked', pending: 'Waiting', unknown: 'Unknown' };
  const colours = { ready: 'mergeable', blocked: 'conflicting', pending: 'pending', unknown: 'unknown' };
  const tones = { ready: 'ok', blocked: 'bad', pending: 'waiting', unknown: 'none' };
  // Auto-merge renames the pill only; its width share stays the same.
  const autoMerge = status.auto_merge;
  const prefix = autoMerge ? 'Auto-Merge' : 'Merge';
  const afterReviews = `${prefix}: ${autoMerge ? 'After Reviews' : 'After reviews'}`;
  const onlyReviewsHold =
    status.reason === 'github_blocked' && pull.observation?.ci_review_check === 'holding' && !pull.parent_base_moved;
  // Optional checks and Hooks still let GitHub merge now: the pill reads Ready
  // like the control, and the tooltip keeps GitHub's reason.
  const shown = mergeableNow ? 'ready' : status.state;
  const text = `${prefix}: ${mergeableNow ? states.ready : (labels[status.reason] ?? states[status.state])}`;
  const waiting = status.merge_request?.state === 'waiting' || (pull.parent_base_moved && mergeableNow);
  const held = reviewClosed === false && (mergeableNow || onlyReviewsHold);
  const highlight = useSemanticHighlight(
    waiting ? 'Merge: Waiting' : reviewsMissing && mergeableNow ? '' : held ? afterReviews : text,
  );
  if (pull.state === 'merged' || pull.state === 'closed') return null;
  if (status.merge_request?.state === 'waiting')
    return (
      <span
        title="Merge: Waiting. Merge was pressed. It happens by itself once the recheck passes."
        data-tone="waiting"
        className={`badge review-fact-pill review-mergeability review-fact-pending${highlight}`}
      >
        Merge: Waiting
      </span>
    );
  if (pull.parent_base_moved && mergeableNow)
    return (
      <span
        title="Merge: Waiting. Waiting for verified checks on the updated comparison."
        data-tone="waiting"
        className={`badge review-fact-pill review-mergeability review-fact-pending${highlight}`}
      >
        Merge: Waiting
      </span>
    );
  if (held)
    return (
      <span
        title={
          mergeableNow
            ? `${afterReviews}. GitHub allows the merge. ${reviewsOpenMergeHold}`
            : [
                afterReviews,
                'Required CI passed. FireController’s review check holds the merge until reviews finish',
                autoMerge && `${autoMergeSummary(autoMerge)}. GitHub merges this PR when its requirements pass`,
              ]
                .filter(Boolean)
                .join('. ')
        }
        data-tone="waiting"
        className={`badge review-fact-pill review-mergeability review-fact-pending${highlight}`}
      >
        {afterReviews}
      </span>
    );
  if (reviewClosed === undefined && reviewsMissing && mergeableNow)
    return (
      <span
        title={
          reviewsMissing === 'loading'
            ? `${prefix}: Loading. GitHub allows the merge. Loading whether this PR’s reviews are finished.`
            : `${prefix}: Didn’t load. GitHub allows the merge, but this PR’s review progress didn’t load. This page keeps trying.`
        }
        data-tone="none"
        className="badge review-fact-pill review-mergeability review-fact-unknown"
      >
        {prefix}: {reviewsMissing === 'loading' ? 'Loading' : 'Didn’t load'}
      </span>
    );
  const reasons: Record<string, string> = {
    github_blocked: 'Open the PR on GitHub to see what’s blocking the merge.',
    github_behind: 'This PR needs changes from its base branch.',
    github_unstable: 'GitHub allows the merge. A check that isn’t required is pending or failing.',
    github_has_hooks: 'GitHub allows the merge. Its merge hooks are still running.',
    gate_rechecking: 'The base branch moved, so this PR is being checked again. This usually takes about a minute.',
    merge_state_unknown: 'GitHub hasn’t reported whether this PR can merge yet.',
  };
  return (
    <span
      title={[
        text,
        reasons[status.reason],
        autoMerge && `${autoMergeSummary(autoMerge)}. GitHub merges this PR when its requirements pass`,
      ]
        .filter(Boolean)
        .join('. ')}
      data-tone={tones[shown]}
      className={`badge review-fact-pill review-mergeability review-fact-${colours[shown]}${highlight}`}
    >
      {text}
    </span>
  );
}
function reviewSizeTooltip(pull: ReviewPullSummary): string | undefined {
  const size = pull.review_size;
  if (!size) return undefined;
  if (size.unavailable) return 'PR size settings are unavailable.';
  const parts: string[] = [];
  if (size.suggested_max_pr_files)
    parts.push(
      `Suggested maximum PR size: ${size.suggested_max_pr_files} ${size.suggested_max_pr_files === 1 ? 'file' : 'files'}.`,
    );
  if (size.max_review_files)
    parts.push(`Maximum review size: ${size.max_review_files} ${size.max_review_files === 1 ? 'file' : 'files'}.`);
  if (size.remaining_files !== undefined)
    parts.push(`${size.remaining_files} ${size.remaining_files === 1 ? 'file' : 'files'} remaining.`);
  if (size.excess_files !== undefined)
    parts.push(`Maximum exceeded by ${size.excess_files} ${size.excess_files === 1 ? 'file' : 'files'}.`);
  return parts.join(' ') || undefined;
}

function reviewCITooltip(pull: ReviewPullSummary, display: ReturnType<typeof reviewCIDisplay>): string | undefined {
  const gate = pull.observation?.ci_gate_ref;
  const scope =
    gate && pull.base_ref && gate !== pull.base_ref ? `Checks for ${gate} on the PR against ${pull.base_ref}.` : '';
  const checked = pull.observation?.ci_checked_at ? `Last checked ${time(pull.observation.ci_checked_at)}.` : '';
  const previousBase = pull.parent_base_moved ? 'Checks for the base this PR still targets.' : '';
  return [previousBase, display.detail, scope, checked].filter(Boolean).join(' ') || undefined;
}

function reviewElapsedCI(pull: ReviewPullSummary, display: ReturnType<typeof reviewCIDisplay>) {
  const timing = pull.observation?.ci_timing;
  if (!timing || display.label !== 'CI pending' || pull.parent_base_moved) return undefined;
  const start = Date.parse(timing.started_at ?? timing.queued_at ?? '');
  const elapsed = Date.now() - start;
  if (!Number.isFinite(elapsed) || elapsed < -60000) return undefined;
  const duration = formatDurationMinutes(Math.floor(Math.max(elapsed, 0) / 60000));
  if (timing.queued_at) {
    return { label: `CI queued ${duration}`, description: 'Elapsed since FireController received the matching push.' };
  }
  const remaining = (timing.typical_seconds ?? 0) * 1000 - Math.max(elapsed, 0);
  return {
    label: `CI ${duration}`,
    remaining: remaining > 0 ? `~${formatDurationMinutes(Math.ceil(remaining / 60000))} left` : undefined,
    description: 'Elapsed since the first observed required job started.',
  };
}

/**
 * Open PRs whose base is not the PR just before them in their own stack, each
 * with the PR that is (undefined when the base sits further down the queue).
 * Only known open parents count, so PRs based on a branch and separate stacks
 * never appear, and a stack split across pages is judged within each page. PRs
 * into a long-lived branch such as develop aren't a stack on that branch's own PR.
 */
export function stackBreaks(items: ReviewPullSummary[]): Map<number, number | undefined> {
  const open = items.filter((item) => item.state === 'open');
  const parents = new Map(
    open.map((item) => [item.number, item.long_lived_base ? undefined : item.parent_pull_number]),
  );
  const root = (number: number) => {
    const seen = new Set<number>();
    while (!seen.has(number)) {
      seen.add(number);
      number = parents.get(number) ?? number;
    }
    return number;
  };
  const before = new Map<number, number>();
  const breaks = new Map<number, number | undefined>();
  for (const { number } of open) {
    const parent = parents.get(number);
    const stack = root(number);
    const previous = before.get(stack);
    if (parent && previous !== parent && (previous !== undefined || parents.has(parent))) breaks.set(number, previous);
    before.set(stack, number);
  }
  return breaks;
}

function ReviewBaseTarget({ pull, broken }: { pull: ReviewPullSummary; broken?: boolean }) {
  const workspace = useWorkspace();
  const { home } = workspace;
  const branch = pull.base_ref.trim();
  const parent = pull.parent_pull_number;
  const label = parent ? `Based on PR #${parent}` : branch ? `Based on ${branch}` : 'Base unknown';
  if (!label) return null;
  const className = `review-base-target${broken ? ' review-base-broken' : ''}`;
  if (parent)
    return (
      <Link className={className} to={`${home}/reviews/pulls/${parent}`}>
        {label}
      </Link>
    );
  const href = branch ? githubLink(workspace, `tree/${encodeURIComponent(branch)}`) : undefined;
  return href ? (
    <a className={className} href={href} target="_blank" rel="noopener noreferrer">
      {label}
    </a>
  ) : (
    <span className={className}>{label}</span>
  );
}

export function ReviewPullFacts({
  pull,
  status,
  reviewClosed = status && status.kind === 'closed',
  reviewsMissing,
  stackBreak,
  health = true,
  queueSlot,
}: {
  pull: ReviewPullSummary;
  /** Whether to say when FireController couldn’t check this PR. */
  health?: boolean;
  status?: ReviewQueueBadge;
  /** The review queue gives every row a first segment, so the strips line up down the page. */
  queueSlot?: 'queued' | 'loading' | 'unknown';
  /** False for a PR known to be in the review queue; undefined while that is not known. */
  reviewClosed?: boolean;
  reviewsMissing?: 'loading' | 'failed';
  /** Set when the base is not the PR just before this one in its stack; `before` is that PR. */
  stackBreak?: { before?: number };
}) {
  const missing = missingPullFacts(pull);
  const ci = reviewCIDisplay(pull);
  const ciScope = 'scope' in ci ? ci.scope : pull.parent_base_moved ? 'previous base' : pull.observation?.ci_gate_ref;
  const ciScopeLabel = ciScope ? (
    <>
      <DetailGap />
      <span className="review-detail-soft">{ciScope}</span>
    </>
  ) : null;
  useMinuteRefresh(Boolean(pull.observation?.ci_timing) && ci.label === 'CI pending');
  const elapsedCI = reviewElapsedCI(pull, ci);
  // Counts come from the same CI read as the failure verdict; a running count would go stale between reads.
  const failedChecks =
    ci.state === 'failure' && pull.observation?.ci_gate_state === 'failure'
      ? pull.observation.ci_failed_checks
      : undefined;
  const requiredChecks = pull.observation?.ci_required_checks;
  const ciTitle = [
    [elapsedCI?.label ?? ci.label, elapsedCI?.remaining, ciScope].filter(Boolean).join(', '),
    failedChecks && requiredChecks ? `${failedChecks} of ${requiredChecks} required checks failed` : '',
    elapsedCI?.description,
    reviewCITooltip(pull, ci),
  ]
    .filter(Boolean)
    .join('. ');
  const base = pull.parent_pull_number
    ? `Based on PR #${pull.parent_pull_number}`
    : pull.base_ref.trim()
      ? `Based on ${pull.base_ref.trim()}`
      : 'Base unknown';
  const breakTitle = stackBreak
    ? stackBreak.before
      ? `The PR before this one in the stack is #${stackBreak.before}. `
      : 'The PR this one is based on is further down the queue. '
    : '';
  const diffTitle = pull.diff
    ? `${base} · ${pull.diff.files.toLocaleString('en-US')} files · +${pull.diff.additions.toLocaleString('en-US')} / −${pull.diff.deletions.toLocaleString('en-US')} lines`
    : base;
  const ciHighlight = useSemanticHighlight(
    JSON.stringify([ci.label, ciScope, failedChecks, failedChecks && requiredChecks]),
  );
  const primaryHighlight = useSemanticHighlight(
    reviewsMissing ? '' : pull.is_draft ? 'Draft' : (status?.text ?? pull.state),
  );
  const primaryStatus = (
    <>
      {pull.state === 'merged' || pull.state === 'closed' ? (
        <span className={`badge review-state-${pull.state}${primaryHighlight}`} title={reviewLabel(pull.state)}>
          {reviewLabel(pull.state)}
        </span>
      ) : pull.state === 'open' && pull.is_draft ? (
        <span className={`badge review-state-draft${primaryHighlight}`} title="Draft">
          Draft
        </span>
      ) : pull.state === 'open' && status ? (
        <span
          className={`badge review-position-${status.kind}${primaryHighlight}`}
          title={`${status.text}. ${status.description}`}
        >
          {status.text}
        </span>
      ) : pull.state === 'open' && queueSlot === 'queued' ? (
        <span
          className={`badge review-position-queued${primaryHighlight}`}
          title="Review queue. Each lane shows what it is waiting for."
        >
          Review queue
        </span>
      ) : queueSlot === 'unknown' ? (
        <span
          className="badge review-position-unknown"
          title="Review status unknown. This PR’s review rounds didn’t load."
        >
          Review status unknown
        </span>
      ) : queueSlot ? (
        <span className="badge review-position-empty" aria-hidden="true" />
      ) : null}
    </>
  );
  return (
    <div className="review-pull-facts">
      {primaryStatus}
      {(pull.state === 'merged' || pull.state === 'closed') && finishedAt(pull) && (
        <strong className="review-merged-age">
          <RelativeTime value={finishedAt(pull)!} />
        </strong>
      )}
      <span className="badge review-fact-pill review-diff" title={`${breakTitle}${diffTitle}`}>
        <ReviewBaseTarget pull={pull} broken={!!stackBreak} />
        {pull.diff && (
          <>
            <DetailGap />
            {pull.review_size ? (
              <span
                className={`review-file-count${pull.review_size.above_suggested || pull.review_size.excess_files ? ' review-size-exceeded' : ''}`}
                title={reviewSizeTooltip(pull)}
              >
                {pull.diff.files.toLocaleString('en-US')}
              </span>
            ) : (
              pull.diff.files.toLocaleString('en-US')
            )}{' '}
            files
            <DetailGap />
            <span className="review-detail-soft">
              <strong className="review-additions">+{pull.diff.additions.toLocaleString('en-US')}</strong> /{' '}
              <strong className="review-deletions">−{pull.diff.deletions.toLocaleString('en-US')}</strong>
              <span className="review-diff-unit"> lines</span>
            </span>
          </>
        )}
      </span>
      {pull.state !== 'merged' && pull.state !== 'closed' && (
        <span
          title={ciTitle}
          data-tone={reviewCITone(ci)}
          className={`badge review-fact-pill review-ci review-fact-${ci.state}${elapsedCI ? ' review-ci-timed' : ''}${ciHighlight}`}
        >
          {elapsedCI ? (
            <>
              <span className="review-ci-timing-sizer" aria-hidden="true">
                {ci.label}
                {ciScopeLabel}
              </span>
              <span className="review-ci-timing-label">
                <DetailJoin parts={[elapsedCI.label, elapsedCI.remaining, ciScope]} />
              </span>
            </>
          ) : (
            <>
              {/* Ben (18 Dec 2026): phones drop "Required " and the scope so the pill never wraps; the hover detail keeps both. */}
              {ci.label.startsWith('Required ') ? (
                <>
                  <span className="review-ci-required">Required </span>
                  {ci.label.slice('Required '.length)}
                </>
              ) : (
                ci.label
              )}
              {failedChecks ? (
                <>
                  <DetailGap />
                  {failedChecks} failed
                </>
              ) : null}
              {ciScopeLabel}
              {'stale' in ci && ci.stale && (
                <span className="review-ci-stale" role="img" aria-label="Latest check didn’t finish" />
              )}
            </>
          )}
        </span>
      )}
      <ReviewMergeStatus pull={pull} reviewClosed={reviewClosed} reviewsMissing={reviewsMissing} />
      {health && <ReviewObservationBadge value={pull.observation} />}
      {missing.length > 0 && (
        <details className="review-missing-facts">
          <summary>Missing PR details</summary>
          <ul>
            {missing.map((detail) => (
              <li key={detail}>{detail}</li>
            ))}
          </ul>
        </details>
      )}
    </div>
  );
}
// Global stored positions preserve gaps in filtered pages; legacy pages require known predecessors.
export function reviewQueueDistances(
  items: ReviewPullSummary[],
  firstPage: boolean,
  headPosition?: number,
): (number | undefined)[] {
  if (headPosition !== undefined || items.some((item) => item.queue_position !== undefined)) {
    return items.map((item) =>
      headPosition === undefined || item.queue_position === undefined
        ? undefined
        : item.queue_position < headPosition
          ? item.queue_position - headPosition
          : item.queue_position - headPosition + 1,
    );
  }
  let head: number | undefined;
  if (firstPage)
    for (let index = 0; index < items.length; index++) {
      if (items[index].state === 'open') {
        head = index;
        break;
      }
      if (items[index].state !== 'merged' && items[index].state !== 'closed') break;
    }
  return items.map((_, index) => (head === undefined ? undefined : index < head ? index - head : index - head + 1));
}
export function formatQueueDistance(value: number): string {
  return `${value < 0 ? '−' : '+'}${String(Math.abs(value)).padStart(2, '0')}`;
}
export function groupReviewQueue(items: ReviewPullSummary[], groups: ReviewGroup[]) {
  const titles = new Map<number, string>();
  for (const group of groups)
    for (const number of group.pull_numbers) if (!titles.has(number)) titles.set(number, group.title);
  const sections: { title?: string; rows: { pull: ReviewPullSummary; index: number }[] }[] = [];
  items.forEach((pull, index) => {
    const title = titles.get(pull.number),
      previous = sections.at(-1);
    if (previous && previous.title === title) previous.rows.push({ pull, index });
    else sections.push({ title, rows: [{ pull, index }] });
  });
  const occurrences = new Map<string | undefined, number>();
  return sections.map((section) => {
    const occurrence = occurrences.get(section.title) ?? 0;
    occurrences.set(section.title, occurrence + 1);
    return { ...section, key: JSON.stringify([section.title ?? null, occurrence]) };
  });
}
export function ReviewHistoryLink({ number, snapshot }: { number: number; snapshot: string }) {
  const { home } = useWorkspace();
  return (
    <Link
      className="review-details-link"
      to={reviewLink(home, 'pulls', number, snapshot)}
      aria-label={`Review history for PR #${number}`}
    >
      Review history ↗
    </Link>
  );
}
export function ReviewQueueRow({
  pull,
  snapshot,
  order,
  progress,
  progressFailed,
  progressPending,
  nextReviews,
  channels,
  footer,
  anchor = true,
  rail,
  deferPreview = false,
  groupTitle,
  scheduling = true,
  awaitProgress = false,
  ownPage = false,
  stackBreak,
}: {
  pull: ReviewPullSummary;
  snapshot: string;
  order?: { distance?: number; index: number };
  progress?: ReviewProgressItem;
  progressFailed?: boolean;
  progressPending?: boolean;
  nextReviews?: NextReviews;
  channels?: ('hosted' | 'cli')[];
  footer?: ReactNode;
  anchor?: boolean;
  rail?: boolean;
  deferPreview?: boolean;
  groupTitle?: string;
  scheduling?: boolean;
  /** Live views: the status badge waits for this PR's round progress, so a
   * closed PR never looks open while closure loads. */
  awaitProgress?: boolean;
  /** The PR's own page: its title has nowhere further to go. */
  ownPage?: boolean;
  stackBreak?: { before?: number };
}) {
  const workspace = useWorkspace();
  const { session, home } = workspace;
  const { visitor } = session;
  const external = githubLink(workspace, `pull/${pull.number}`);
  const position =
    order &&
    (order.distance === undefined ? String(order.index + 1).padStart(2, '0') : formatQueueDistance(order.distance));
  const badge =
    awaitProgress && !progress
      ? undefined
      : reviewQueueBadge(pull, progress, visitor ? reviewedChannels(progress) : channels);
  const queued = visitor
    ? awaitsReviews(progress)
    : (!awaitProgress || !!progress) &&
      !!nextReviews?.configured &&
      nextReviews.snapshot_id === snapshot &&
      nextReviews.queue.includes(pull.number);
  const reviewClosed = badge ? badge.kind === 'closed' : queued ? false : undefined;
  // The incoming badge replaces the closed badge only when all selected lanes are closed.
  const incomingClosedRail = badge?.kind === 'incoming' ? 'review-rail-incoming-closed ' : '';
  const channelPosition = (channel: 'hosted' | 'cli') =>
    reviewChannelPosition(pull, snapshot, channel, nextReviews, progress);
  const pauseReason = useReviewPullPause(pull.number);
  const incoming =
    anchor && pull.state === 'open' && progress?.pull_number === pull.number
      ? progress.incoming_routes_pending
      : undefined;
  const scheduleChannels = (['hosted', 'cli'] as const).filter((channel) => !channels || channels.includes(channel));
  const roundsProgress = progress?.pull_number === pull.number ? progress.channels : undefined;
  // Only the queue needs a separate scheduling column on wide screens.
  const inCard = useInCardSchedule() || ownPage;
  const schedule = scheduling && !visitor && pull.state === 'open' && (
    <ReviewPullScheduleBlock
      number={pull.number}
      title={pull.title}
      channels={scheduleChannels}
      progress={roundsProgress}
      runCounts={pull.run_counts}
      merge={{ pull, reviewClosed: badge?.kind === 'closed' }}
    />
  );
  // A lane the project's review setup leaves out, with nothing recorded, is not shown.
  const hiddenChannels = (['hosted', 'cli'] as const).filter(
    (channel) =>
      channels &&
      !channels.includes(channel) &&
      !pull.run_counts?.[channel] &&
      !pull.latest_attempts.some((attempt) => attempt.channel === channel),
  );
  return (
    <>
      {!inCard && !visitor && (scheduling || groupTitle) && (
        <li className="review-queue-schedule" aria-hidden={schedule || groupTitle ? undefined : true}>
          {groupTitle && (
            <p className="review-queue-group-title review-schedule-group-title" aria-hidden="true">
              {groupTitle}
            </p>
          )}
          {schedule}
        </li>
      )}
      <ReviewRowDisplay
        id={anchor ? `review-pr-${pull.number}` : undefined}
        lifecycle={pull.state}
        rail={rail ?? !!order}
        position={position}
        positionLabel={
          order &&
          (order.distance === undefined
            ? `Stored order ${position} on this page`
            : `Queue distance ${position}${order.distance === 1 ? ': first open PR' : ''}`)
        }
        number={pull.number}
        title={pull.title}
        wrapTitle={
          ownPage ? undefined : (name) => <Link to={reviewLink(home, 'pulls', pull.number, snapshot)}>{name}</Link>
        }
        githubURL={external}
        className={`${pull.state === 'open' && pull.is_draft ? 'review-row-draft ' : ''}${badge ? `review-status-${badge.kind} ` : ''}${incomingClosedRail}`}
        priority={pull.priority === true}
        facts={
          <ReviewPullFacts
            key={pull.number}
            pull={pull}
            status={badge}
            reviewClosed={reviewClosed}
            reviewsMissing={awaitProgress && !progress ? (progressFailed ? 'failed' : 'loading') : undefined}
            stackBreak={stackBreak}
            health={!visitor}
            queueSlot={order && (progress || !awaitProgress ? 'queued' : progressFailed ? 'unknown' : 'loading')}
          />
        }
        footer={
          <div className="review-row-footer-controls">
            {incoming !== undefined && incoming > 0 && (
              <Link className="review-details-link" to={reviewLink(home, 'pulls', pull.number, snapshot)}>
                {incoming} incoming routed {incoming === 1 ? 'finding' : 'findings'}
              </Link>
            )}
            {footer}
          </div>
        }
      >
        {inCard && schedule}
        {!visitor && <ReviewRecordNotice number={pull.number} unreadable={progress?.unreadable === true} />}
        <ReviewRunsView
          key={pull.number}
          summaryPreview={deferPreview ? 'nearby' : 'eager'}
          readingPrefix={anchor ? `review-pr-${pull.number}` : undefined}
          number={pull.number}
          snapshot={snapshot}
          head={pull.head_sha}
          parentBaseMoved={pull.parent_base_moved === true}
          parentPullNumber={pull.parent_pull_number}
          stackWaits={pull.stack_waits}
          historical={pull.state === 'merged' || pull.state === 'closed'}
          pauseReason={pauseReason}
          attempts={pull.latest_attempts}
          recentRuns={pull.recent_runs}
          expected={pull.run_count}
          channelTotals={pull.run_counts}
          progress={progress}
          progressFailed={progressFailed}
          progressPending={progressPending}
          positions={{ hosted: channelPosition('hosted'), cli: channelPosition('cli') }}
          hiddenChannels={hiddenChannels}
        />
      </ReviewRowDisplay>
    </>
  );
}
export function reviewQueueQuery(
  session: Session,
  key: readonly string[],
  view: 'recent' | 'merged' | 'active' | 'finished',
  cursor = '',
  snapshot = 'current',
  fresh = false,
) {
  return {
    queryKey: [...key, 'reviews', snapshot, 'queue', view, cursor],
    queryFn: ({ signal }: { signal: AbortSignal }) =>
      session.api.reviewQueue({ limit: pageSize, view, ...(cursor ? { cursor } : {}) }, signalFor(session, signal)),
    staleTime: Infinity,
    // Live events refresh the queue and restart this timer, and it pauses in
    // background tabs. It only keeps time-based observation health current.
    refetchInterval: refreshEvery(300_000),
    ...(fresh ? { refetchOnMount: 'always' as const } : {}),
  };
}
function ReviewProgressReadback({ progress }: { progress: ReturnType<typeof useReviewProgress> }) {
  if (progress.error && !progress.data) {
    if (terminal(progress.error) || (progress.error instanceof ApiError && progress.error.code === 'cancelled'))
      return null;
    return (
      <div className="notice">
        <p role="status">Current round limits could not be loaded. Retained review history remains available.</p>
        <TryAgain
          disabled={progress.isFetching}
          onClick={() => {
            void progress.refetch();
          }}
        />
      </div>
    );
  }
  return null;
}

export function ReviewQueueView({ history = false }: { history?: boolean }) {
  // Each view has its own opaque cursor/snapshot lifetime, including navigation
  // between routes that reuse this component type.
  const location = useLocation();
  const { follow } = useContext(ReviewFragmentNavigation);
  const hash = reviewQueueEntryHash(location, useNavigationType(), follow);
  const requestedViews = new URLSearchParams(location.search).getAll('view');
  const requestedView = requestedViews.length === 1 ? requestedViews[0] : undefined;
  const selectedView = history
    ? requestedView === 'finished'
      ? 'finished'
      : 'merged'
    : requestedView === 'active'
      ? 'active'
      : 'recent';
  const jumpToHead = !history && hash === reviewQueueHeadHash;
  // A head jump starts at the current first page, including repeated clicks. A
  // reload repeats the one its address names, but not a tap on the phone's tab.
  return (
    <ReviewQueueWindow
      key={`${selectedView}:${jumpToHead ? location.key : ''}`}
      view={selectedView}
      history={history}
      jumpToHead={jumpToHead}
      hash={hash}
    />
  );
}
function ReviewQueueWindow({
  history,
  view,
  jumpToHead,
  hash,
}: {
  history: boolean;
  view: 'recent' | 'merged' | 'active' | 'finished';
  jumpToHead: boolean;
  hash: string;
}) {
  const label = useProjectHeading('reviews');
  const location = useLocation();
  const { canFollow } = useContext(ReviewFragmentNavigation);
  const restoringPosition = useContext(RestoringReadingPosition);
  const groups = usePresentation()?.review_groups ?? [];
  const { session, key, home } = useWorkspace();
  const { visitor } = session;
  const scope = JSON.stringify([
    session.instanceId,
    session.project.id,
    session.binding?.sessionID ?? session.nonce,
    session.worker?.id ?? '',
    view,
  ]);
  const [window, setWindow, windowSaved] = useReloadWindow<QueueWindow>(
    scope,
    { trail: [''], index: 0, snapshot: 'current' },
    validQueueWindow,
    location.key,
    useNavigationType() === 'POP',
    !jumpToHead,
  );
  const paging = {
    cursor: window.trail[window.index],
    number: window.index + 1,
    previous: () => setWindow((value) => ({ ...value, index: Math.max(0, value.index - 1) })),
    next: (cursor: string) =>
      setWindow((value) => ({
        trail: [...value.trail.slice(0, value.index + 1), cursor],
        index: value.index + 1,
        snapshot: page?.snapshot_id ?? value.snapshot,
      })),
  };
  const continuationSnapshot = window.snapshot;
  const [windowNotice, setWindowNotice] = useState('');
  const query = useQuery(
    reviewQueueQuery(
      session,
      key,
      view,
      paging.cursor,
      paging.number === 1 ? 'current' : continuationSnapshot,
      jumpToHead && paging.number === 1,
    ),
  );
  const nextReviews = useNextReviews(!history && !visitor && !!query.data?.configured);
  // A pinned cursor cannot converge to current nextReviews. Render its latest health
  // overlays without retaining a coherent frame or scheduling futile repairs.
  const frame = useReviewQueueFrame(
    JSON.stringify([...key, 'review-queue', view, paging.cursor]),
    query,
    nextReviews,
    !history && !paging.cursor,
    !visitor,
  );
  const page = history ? query.data : frame?.queue;
  const progress = useReviewProgress(history ? [] : (page?.items ?? []));
  const progressByPull = useMemo(() => firstReviewProgressByPull(progress.data?.items), [progress.data?.items]);
  const currentNext =
    !history && page ? currentNextReviews(page.snapshot_id, page.items, frame?.nextReviews) : undefined;
  const channels =
    !history && frame?.nextReviews?.configured
      ? frame.nextReviews.channels.map((channel) => channel.channel)
      : undefined;
  const storedItems = page ? (history ? page.items : recentMergedDisplayOrder(page.items)) : [];
  const storedDistances = page ? reviewQueueDistances(storedItems, paging.number === 1, page.head_position) : [];
  const distances = history ? storedDistances : recentMergedDisplayDistances(storedItems, storedDistances);
  const breaks = useMemo(() => stackBreaks(history ? [] : (page?.items ?? [])), [history, page?.items]);
  const sections = page ? groupReviewQueue(storedItems, groups) : [];
  // A cached or retained frame can still name yesterday's head. Explicit
  // head navigation waits for its fresh read and matching displayed frame.
  const jumpPage =
    jumpToHead && (query.isFetching || query.error || page?.snapshot_id !== query.data?.snapshot_id) ? undefined : page;
  const jumpUnavailable =
    !query.isFetching &&
    Boolean(
      query.error || (!nextReviews.isFetching && nextReviews.error && page?.snapshot_id !== query.data?.snapshot_id),
    );
  useReviewQueueJump(jumpPage, hash, location.key, restoringPosition, !history, jumpUnavailable, canFollow);
  // A head jump follows continuations until the page holding the head loads.
  // Any manual page change ends the search, so Previous never bounces back.
  const seekingHead = useRef(jumpToHead && !history);
  const followedCursor = useRef('');
  const headCursor =
    seekingHead.current && !restoringPosition && jumpPage?.cursor !== followedCursor.current
      ? reviewQueueHeadCursor(jumpPage)
      : undefined;
  useEffect(() => {
    if (!jumpPage || restoringPosition || !canFollow() || jumpPage.cursor === followedCursor.current) return;
    if (!headCursor) {
      seekingHead.current = false;
      return;
    }
    followedCursor.current = headCursor;
    paging.next(headCursor);
    // paging.next is recreated each render; the cursor identifies the step.
  }, [canFollow, headCursor, jumpPage, restoringPosition]);
  useEffect(() => {
    if (
      paging.number > 1 &&
      query.error instanceof ApiError &&
      (query.error.code === 'invalid_cursor' || query.error.status === 404)
    ) {
      setWindow({ trail: [''], index: 0, snapshot: 'current' });
      setWindowNotice('The saved queue page is unavailable. Showing the first page.');
    }
  }, [query.error, paging.number]);
  const paginationHead = !history && paging.number === 1 ? reviewQueueHeadTarget(page) : undefined;
  const requestPageScroll = useReviewQueuePaginationScroll(
    paging.cursor,
    !query.isFetching && !!page && page.snapshot_id === query.data?.snapshot_id,
    !!query.error,
    paginationHead,
  );
  const navigation = {
    ...paging,
    reloadRetained: windowSaved && validQueueWindow(window),
    previous: () => {
      seekingHead.current = false;
      requestPageScroll();
      paging.previous();
    },
    next: (cursor: string) => {
      seekingHead.current = false;
      requestPageScroll();
      paging.next(cursor);
    },
  };
  return (
    <section
      id="review-queue"
      data-reading-region="reviews"
      data-reading-ready={!query.isPending}
      data-browser-window-unsafe={paging.number > 1 && !navigation.reloadRetained}
      aria-labelledby="review-queue-title"
    >
      <div className="delivery-section-heading tab-heading">
        <h2 id="review-queue-title">
          {view === 'finished' ? 'Finished PR history' : history ? 'Queue history' : label}
        </h2>
        <div className="review-queue-tools">
          {!history && !visitor && <ReviewSchedulingBar />}
          {history ? (
            <Link className="review-details-link review-queue-history-link" to={`${home}/reviews`}>
              Back to review queue ↗
            </Link>
          ) : (
            <Link className="review-details-link review-queue-history-link" to={`${home}/reviews/history`}>
              Queue history ↗
            </Link>
          )}
          {history ? (
            view === 'finished' ? (
              <Link className="review-details-link review-queue-history-link" to={`${home}/reviews/history`}>
                Merged PRs only
              </Link>
            ) : (
              <Link
                className="review-details-link review-queue-history-link"
                to={`${home}/reviews/history?view=finished`}
              >
                Finished PR history
              </Link>
            )
          ) : (
            <Link
              className="review-details-link review-queue-history-link"
              to={`${home}/reviews${view === 'active' ? '' : '?view=active'}`}
            >
              {view === 'active' ? 'Recent queue' : 'Active PRs only'}
            </Link>
          )}
          {page?.configured && !visitor && <ReviewQueueTechnicalDetails value={page} />}
        </div>
      </div>
      <div className="panel review-page-body">
        <>
          {windowNotice && (
            <p className="notice" role="status">
              {windowNotice}
            </p>
          )}
          {!history && !visitor && (
            <>
              <ProjectRecordNotice />
              <ReviewRoutedFindings
                ready={!!query.error || (!!page && (!page.items.length || !!progress.data || !!progress.error))}
              />
            </>
          )}
          <ReadState read={query} error={query.error} loading={query.isPending} empty={false} retained={!!page}>
            {page &&
              (page.configured ? (
                <>
                  {!visitor && <ReviewNotice history={history} />}
                  {!history && nextReviews.error && <p className="notice">Review position could not be loaded.</p>}
                  {!history && <ReviewProgressReadback progress={progress} />}
                  <section
                    id="review-queue-list"
                    data-reading-anchor="review-queue-list"
                    className="review-queue-panel"
                  >
                    {sections.map((section, sectionIndex) => (
                      <section
                        key={section.key}
                        className={`review-queue-group${section.title ? '' : ' review-queue-ungrouped'}`}
                        {...(section.title ? { 'aria-labelledby': `review-group-${sectionIndex}` } : {})}
                      >
                        {section.title && (
                          <h3 id={`review-group-${sectionIndex}`} className="review-queue-group-title">
                            {section.title}
                          </h3>
                        )}
                        <ul className={`review-queue${visitor ? ' review-queue-alone' : ''}`}>
                          {section.rows.map(({ pull, index }, rowIndex) => (
                            <ReviewQueueRow
                              key={pull.number}
                              groupTitle={rowIndex === 0 ? section.title : undefined}
                              deferPreview
                              pull={pull}
                              snapshot={page.snapshot_id}
                              order={{ distance: distances[index], index }}
                              progress={history ? undefined : progressByPull.get(pull.number)}
                              progressFailed={!!progress.error}
                              nextReviews={currentNext}
                              channels={channels}
                              awaitProgress={!history}
                              stackBreak={breaks.has(pull.number) ? { before: breaks.get(pull.number) } : undefined}
                            />
                          ))}
                        </ul>
                      </section>
                    ))}
                    {page.items.length === 0 && (
                      <p className="empty">
                        {history
                          ? view === 'finished'
                            ? 'No finished pull requests in queue history.'
                            : 'No merged pull requests in queue history.'
                          : 'No pull requests in the review queue.'}
                      </p>
                    )}
                    {(page.has_more || paging.number > 1) && (
                      <Pager
                        paging={navigation}
                        page={page}
                        label={history ? 'queue history' : 'review queue'}
                        busy={query.isFetching}
                      />
                    )}
                  </section>
                </>
              ) : (
                <section className="panel empty">
                  <h3>No review queue yet</h3>
                </section>
              ))}
          </ReadState>
        </>
      </div>
    </section>
  );
}
// Read a width-sized preview with bounded refill pages. Failed starts stay
// in full history and cannot consume completed-round preview slots.
type CompletedPreviewPage = ReviewArchivePage<ReviewRunSummary> & { previewLimited?: boolean };
export async function readCompletedRunPreview(
  read: (cursor: string | undefined, signal: AbortSignal) => Promise<ReviewArchivePage<ReviewRunSummary>>,
  signal: AbortSignal,
  capacity = 6,
): Promise<CompletedPreviewPage> {
  let first: ReviewArchivePage<ReviewRunSummary> | undefined;
  let cursor: string | undefined;
  const cursors = new Set<string>(),
    ids = new Set<string>(),
    completed: ReviewRunSummary[] = [];
  for (let pages = 0; pages < Math.ceil(capacity / 100) * 3; pages++) {
    signal.throwIfAborted();
    const page = await read(cursor, signal);
    signal.throwIfAborted();
    if (
      (first &&
        (['project_id', 'revision', 'snapshot_id', 'source', 'observed_at', 'recorded_at'] as const).some(
          (field) => page[field] !== first![field],
        )) ||
      page.items.some((run) => ids.has(run.id)) ||
      (page.has_more && (!page.cursor || cursors.has(page.cursor)))
    )
      throw new ApiError('invalid_response', 'The retained round preview returned an inconsistent continuation.');
    first ??= page;
    for (const run of page.items) {
      ids.add(run.id);
      if (run.outcome === 'completed') completed.push(run);
    }
    if (page.cursor) cursors.add(page.cursor);
    if (completed.length >= capacity || !page.has_more || pages === Math.ceil(capacity / 100) * 3 - 1) {
      const omittedCompleted = completed.length > capacity;
      return {
        ...page,
        items: completed.slice(0, capacity),
        // The raw cursor comes after every item in this page, including omitted completed runs.
        ...(omittedCompleted ? { has_more: true, cursor: undefined } : {}),
        // Full slots need no notice: older rounds are always in full history.
        ...(completed.length < capacity && page.has_more ? { previewLimited: true } : {}),
      };
    }
    cursor = page.cursor;
  }
  throw new ApiError('invalid_response', 'The retained round preview is unavailable.');
}
function useReviewArchive<T extends ReviewRunSummary | ReviewAttemptItem>(
  feed: 'runs' | 'attempts',
  number: number,
  snapshot: string,
  expected: number,
  channel?: ReviewChannel,
  limit = pageSize,
  view?: 'timeline',
  completedPreview: number | false = false,
  enabled = true,
  retainPreviousSnapshot = true,
  // Queue lanes pass the pull's run-display fingerprint. Their cache then
  // follows the PR's own runs instead of the project-wide snapshot, so a
  // review change on another PR neither refetches nor redraws this lane.
  contentKey?: string,
) {
  const { session, key } = useWorkspace();
  const read = useCallback(
    (cursor: string | undefined, signal: AbortSignal) => {
      const options = {
        snapshot,
        limit,
        ...(view ? { view } : {}),
        ...(channel ? { channel } : {}),
        ...(cursor ? { cursor } : {}),
      };
      return (
        completedPreview
          ? readCompletedRunPreview(
              (next, selectedSignal) =>
                session.api.reviewRuns(number, { ...options, ...(next ? { cursor: next } : {}) }, selectedSignal),
              signalFor(session, signal),
              completedPreview,
            )
          : feed === 'runs'
            ? session.api.reviewRuns(number, options, signalFor(session, signal))
            : session.api.reviewAttempts(number, options, signalFor(session, signal))
      ) as Promise<ReviewArchivePage<T> & { previewLimited?: boolean }>;
    },
    [session.api, session.controller, feed, number, snapshot, channel, limit, view, completedPreview],
  );
  const scope = JSON.stringify([
    key,
    number,
    feed,
    channel,
    limit,
    view,
    completedPreview,
    // A queue lane's own content key, not the project snapshot, decides when
    // its retained pages are stale. Another PR's change keeps them; a change to
    // this PR's runs drops them so old pills never stand in for new runs.
    contentKey ?? (retainPreviousSnapshot ? undefined : snapshot),
  ]);
  const readCurrent = useRef(read);
  useLayoutEffect(() => {
    readCurrent.current = read;
  }, [read]);
  const archive = useMemo(
    () =>
      new ReviewArchive<T>(
        (cursor, signal) => readCurrent.current(cursor, signal),
        (item) => ('id' in item ? item.id : JSON.stringify([item.source, item.source_attempt_id])),
      ),
    [scope],
  );
  const query = useQuery({
    queryKey: [
      ...key,
      ...(contentKey === undefined ? ['reviews', snapshot] : [reviewLaneRunsDomain]),
      'pull',
      number,
      feed,
      ...(channel ? [channel] : []),
      ...(view ? [view] : []),
      'archive-first',
      limit,
      ...(completedPreview && completedPreview !== limit ? [completedPreview] : []),
      ...(contentKey === undefined ? [] : [contentKey]),
    ],
    queryFn: ({ signal }) => read(undefined, signal),
    enabled: enabled && expected > 0,
    staleTime: Infinity,
  });
  const first = useRetainedRead(scope, query.data, expected > 0);
  const missing = useMemo(
    () =>
      expected > 0 && first?.items.length === 0 && !first.previewLimited
        ? new ApiError('invalid_response', 'The retained review history is missing its expected rounds.')
        : undefined,
    [expected, first],
  );
  const error = query.error ?? missing;
  const state = useSyncExternalStore(archive.subscribe, archive.snapshot, archive.snapshot);
  const loadingFirst = expected > 0 && !first && query.isPending;
  useLayoutEffect(() => {
    archive.reset(first, loadingFirst);
  }, [archive, first, loadingFirst]);
  useLayoutEffect(() => {
    const cancel = () => archive.cancel();
    session.controller.signal.addEventListener('abort', cancel, { once: true });
    return () => {
      session.controller.signal.removeEventListener('abort', cancel);
      cancel();
    };
  }, [archive, session.controller]);
  const current = !first || contentKey !== undefined || first.snapshot_id === snapshot;
  const retryingFirst = !first && query.isFetched && query.isFetching;
  const canRetryFirst = current && state.items.length === 0 && ((!!error && !terminal(error)) || retryingFirst);
  const displayedExpected = useRetainedRead(`${scope}:count`, current ? expected : undefined, expected > 0) ?? expected;
  return {
    ...state,
    previewLimited: first?.previewLimited ?? false,
    expected: displayedExpected,
    snapshot: state.snapshot ?? first?.snapshot_id ?? snapshot,
    busy: state.busy || query.isFetching || !current,
    error: error ?? state.error,
    loading: expected > 0 && !first && query.isPending && state.items.length === 0,
    retryFirst: canRetryFirst
      ? () => {
          if (!query.isFetching) void query.refetch({ cancelRefetch: false });
        }
      : undefined,
    more: () => {
      if (!query.isFetching && current) void archive.more();
    },
  };
}
function ArchiveProgress({
  shown,
  expected,
  snapshot,
  label,
  hasMore,
  busy,
  more,
}: {
  shown: number;
  expected: number;
  snapshot: string;
  label: string;
  hasMore: boolean;
  busy: boolean;
  more(): void;
}) {
  if (!hasMore && shown === expected) return null;
  return (
    <div className="pager">
      <span>
        {shown} of {expected} {label}
        {!hasMore && <small>History count changed; refresh to reload.</small>}
      </span>
      {hasMore && (
        <button type="button" onClick={more} disabled={busy}>
          Load more {label}
        </button>
      )}
    </div>
  );
}
export function ReviewAttempts({
  number,
  snapshot,
  expected: latestExpected,
  sourceRetries = [],
}: {
  number: number;
  snapshot: string;
  expected: number;
  sourceRetries?: ReviewSourceRetry[];
}) {
  const { session } = useWorkspace();
  const [open, setOpen] = useState(false);
  const archive = useReviewArchive<ReviewAttemptItem>(
    'attempts',
    number,
    snapshot,
    latestExpected,
    undefined,
    pageSize,
    undefined,
    false,
    open,
  );
  // A closed archive can still hold its previous snapshot. The badge
  // always belongs to the PR currently displayed.
  const expected = open ? archive.expected : latestExpected;
  return (
    <section className="panel review-attempts" aria-label={`PR #${number} attempts`}>
      <details className="fold" onToggle={(event) => setOpen(event.currentTarget.open)}>
        <summary>Attempts ({expected})</summary>
        {!!archive.error && (
          <ReadState error={archive.error} loading={false} empty={false}>
            {null}
          </ReadState>
        )}
        {archive.loading ? (
          open && <PageSkeleton rows={2} label="Loading retained attempts" />
        ) : archive.items.length === 0 ? (
          <p className="empty-line">{expected === 0 ? 'No attempts recorded.' : 'No attempts loaded.'}</p>
        ) : (
          <ul>
            {archive.items.map((attempt) => {
              const reason = reviewAttemptReason(attempt);
              const retry =
                attempt.source === 'native-executor' &&
                attempt.state === 'held' &&
                attempt.reason === 'source_rate_limit_wait'
                  ? sourceRetries.find((candidate) => candidate.attempt_id === attempt.source_attempt_id)
                  : undefined;
              return (
                <li key={JSON.stringify([attempt.source, attempt.source_attempt_id])}>
                  <div>
                    <span className="review-channel">{attempt.channel}</span>
                    <strong>{reviewLabel(attempt.state)}</strong>
                    {reason && (
                      <>
                        <small>Reason</small>
                        <span title={attempt.reason}>{reason}</span>
                      </>
                    )}
                    {retry && (
                      <>
                        <small>Next retry</small>
                        <UpcomingTime value={retry.retry_not_before} />
                      </>
                    )}
                  </div>
                  <div>
                    <small>Original source</small>
                    <span>{attempt.source}</span>
                  </div>
                  <div>
                    <small>Started</small>
                    {attempt.started_at ? <RelativeTime value={attempt.started_at} /> : 'Unknown'}
                  </div>
                  <div>
                    <small>Duration</small>
                    {attempt.duration_seconds === null ? 'Unknown' : `${attempt.duration_seconds}s`}
                  </div>
                  <div>
                    <small>Head</small>
                    <code>{attempt.head_sha || 'Unknown'}</code>
                  </div>
                  <div>
                    <small>Source attempt / run</small>
                    <span>{attempt.source_attempt_id}</span>
                    <span>{attempt.source_run_id || 'No run attached'}</span>
                  </div>
                  <SelectedHostedAttempt
                    key={JSON.stringify([
                      session.nonce,
                      session.project.id,
                      snapshot,
                      attempt.source_attempt_id,
                      attempt.head_sha,
                    ])}
                    number={number}
                    snapshot={snapshot}
                    attempt={attempt}
                  />
                  {attempt.state === 'failed' && hostedImportIncomplete(attempt) && (
                    <HostedUnreadReview attemptID={attempt.source_attempt_id} />
                  )}
                </li>
              );
            })}
          </ul>
        )}
        <ArchiveProgress
          shown={archive.items.length}
          expected={expected}
          snapshot={snapshot}
          label="attempts"
          hasMore={archive.hasMore}
          busy={archive.busy}
          more={archive.more}
        />
      </details>
    </section>
  );
}
export function ReviewPullView() {
  const { number: rawNumber = '' } = useParams();
  const number = /^[1-9][0-9]*$/u.test(rawNumber) ? Number(rawNumber) : NaN;
  const validNumber = validPullNumber(number) && String(number) === rawNumber;
  const snapshot = useReviewSnapshot();
  const { session, key, home } = useWorkspace();
  const { visitor } = session;
  const query = useQuery({
    queryKey: reviewSnapshotKey(key, snapshot, 'pull', validNumber ? number : 'invalid'),
    queryFn: ({ signal }) => session.api.reviewPull(number, snapshot, signalFor(session, signal)),
    enabled: validNumber,
    staleTime: Infinity,
  });
  const value = query.data;
  useReviewScheduling(!visitor && value?.pull.state === 'open');
  const nextReviews = useNextReviews(!visitor && !!value);
  const currentPull = snapshot === undefined && value?.pull.state === 'open' ? value.pull : undefined;
  const progress = useReviewProgress(currentPull ? [currentPull] : []);
  const currentProgress = progress.data?.items.find((item) => item.pull_number === number);
  const sourceRetries = currentProgress?.channels.flatMap((channel) => reviewLaneWork(channel).sourceRetry ?? []);
  const currentNext = value ? currentNextReviews(value.snapshot_id, [value.pull], nextReviews.data) : undefined;
  const channels = nextReviews.data?.configured
    ? nextReviews.data.channels.map((channel) => channel.channel)
    : undefined;
  const queueLink = (
    <Link className="review-details-link" to={`${home}/reviews${reviewQueueHeadHash}`}>
      Review queue ↗
    </Link>
  );
  if (!validNumber) {
    return (
      <article className="review-detail-page">
        {queueLink}
        <p className="notice" role="alert">
          Invalid pull request number.
        </p>
      </article>
    );
  }
  return (
    <article className="review-detail-page">
      {(value || (!visitor && snapshot !== undefined)) && (
        <nav className="review-detail-links">
          {value && queueLink}
          {!visitor && snapshot !== undefined && (
            <Link className="review-details-link" to={`${home}/reviews/pulls/${number}`}>
              See current finding follow-through
            </Link>
          )}
        </nav>
      )}
      {!visitor && snapshot === undefined && (
        <Fragment key={number}>
          <ReviewRoutedFindings number={number} />
          <ReviewObligations number={number} excludeRoutes />
        </Fragment>
      )}
      <ReadState read={query} error={query.error} loading={query.isPending} empty={false}>
        {value && (
          <>
            {!visitor && value.pull.state === 'open' && <ReviewPriorityStatus />}
            {currentPull && <ReviewProgressReadback progress={progress} />}
            <ul className="review-queue review-detail-overview" aria-label={`PR #${value.pull.number} overview`}>
              <ReviewQueueRow
                pull={value.pull}
                snapshot={value.snapshot_id}
                progress={currentProgress}
                progressFailed={!!progress.error}
                nextReviews={currentNext}
                channels={channels}
                awaitProgress={!!currentPull}
                anchor={false}
                rail
                ownPage
              />
            </ul>
            {snapshot === undefined && !visitor && (
              <AskAboutThis key={`ask-${number}`} page="pull" pageId={String(number)} />
            )}
            <ReviewRoundHistory
              key={number}
              number={number}
              snapshot={value.snapshot_id}
              head={value.pull.head_sha}
              expected={value.pull.run_count}
              channelTotals={value.pull.run_counts}
              levelledOff={value.pull.levelled_off}
              context={
                !visitor && (
                  <ReviewGitHubThreads pull={value.pull} snapshot={value.snapshot_id} nextReviews={nextReviews.data} />
                )
              }
            />
            {!visitor && (
              <footer className="review-detail-technical">
                <details className="fold review-comparison-details">
                  <summary>Comparison and source details</summary>
                  <dl className="review-ref-grid">
                    <div>
                      <dt>Observed head</dt>
                      <dd>
                        <code>{value.pull.head_sha || 'Unknown'}</code>
                      </dd>
                    </div>
                    <div>
                      <dt>Base</dt>
                      <dd>
                        {value.pull.base_ref || 'Unknown'}
                        <code>{value.pull.base_sha}</code>
                      </dd>
                    </div>
                    {value.pull.state === 'open' && value.pull.merge_status?.auto_merge && (
                      <div>
                        <dt>Auto-Merge</dt>
                        <dd>
                          <ReviewAutoMergeDetail value={value.pull.merge_status.auto_merge} />
                        </dd>
                      </div>
                    )}
                    <div>
                      <dt>Source</dt>
                      <dd>{value.source}</dd>
                    </div>
                    <div>
                      <dt>Snapshot origin timestamp</dt>
                      <dd>{time(value.observed_at)}</dd>
                    </div>
                    <div>
                      <dt>Recorded</dt>
                      <dd>{time(value.recorded_at)}</dd>
                    </div>
                    <div>
                      <dt>Snapshot</dt>
                      <dd>
                        <code>{value.snapshot_id}</code>
                        <DetailGap />
                        revision {value.revision}
                      </dd>
                    </div>
                  </dl>
                </details>
                <ReviewAttempts
                  key={`attempts:${number}`}
                  number={number}
                  snapshot={value.snapshot_id}
                  expected={value.pull.attempt_count}
                  sourceRetries={sourceRetries}
                />
              </footer>
            )}
          </>
        )}
      </ReadState>
      {!value && query.error instanceof ApiError && query.error.code === 'invalid_response' && (
        <ReviewRoundsAlone key={`rounds:${number}`} number={number} snapshot={snapshot} />
      )}
    </article>
  );
}
// Rounds have their own read, so an unreadable PR summary must not hide them.
export function ReviewRoundsAlone({ number, snapshot }: { number: number; snapshot?: string }) {
  const { session, key, fail } = useWorkspace();
  const query = useQuery({
    queryKey: reviewSnapshotKey(key, snapshot, 'rounds-alone', number),
    queryFn: ({ signal }) =>
      session.api.reviewRuns(
        number,
        { limit: 100, view: 'timeline', ...(snapshot ? { snapshot } : {}) },
        signalFor(session, signal),
      ),
    staleTime: Infinity,
  });
  useEffect(() => {
    if (query.error) fail(query.error);
  }, [query.error, fail]);
  const page = query.data;
  const count = (channel: ReviewChannel) =>
    page?.items.filter((run) => run.channel === channel && run.outcome === 'completed').length ?? 0;
  return (
    <section className="panel review-history review-round-history" aria-label={`PR #${number} review rounds`}>
      <div className="section-heading">
        <h3>Review rounds</h3>
      </div>
      <p>
        {page?.has_more
          ? 'The rest of this page could not be read. These are its latest 100 rounds.'
          : 'The rest of this page could not be read. Its rounds are still here.'}
      </p>
      <ReviewHistoryGroups
        number={number}
        runs={page?.items ?? []}
        snapshot={page?.snapshot_id ?? snapshot ?? ''}
        head={page?.items[0]?.head_sha ?? ''}
        partial={page?.has_more ?? false}
        loading={query.isPending}
        failed={!!query.error}
        // Round numbers count back from the full total, which only a complete page gives.
        channelTotals={
          page?.has_more
            ? { hosted: 0, cli: 0, subagent: 0, manual: 0 }
            : { hosted: count('hosted'), cli: count('cli'), subagent: count('subagent'), manual: count('manual') }
        }
      />
    </section>
  );
}
function ReviewAutoMergeDetail({ value }: { value: ReviewAutoMerge }) {
  const method = autoMergeMethods[value.method];
  return (
    <>
      {method[0].toUpperCase() + method.slice(1)}
      {autoMergeAttribution(value)}
      {value.enabled_at && (
        <>
          {' '}
          <RelativeTime value={value.enabled_at} label="Enabled" />
        </>
      )}
    </>
  );
}
function reviewStart(run: ReviewRunSummary): { value: string; label: string } | undefined {
  if (run.display_start_at)
    return {
      value: run.display_start_at,
      label: run.channel === 'hosted' ? 'Assumed start (CodeRabbit activity seen)' : 'Started',
    };
  if (run.source === 'github-hosted-observer')
    return run.display_request_at
      ? { value: run.display_request_at, label: 'Assumed start (review requested)' }
      : undefined;
  if (!run.started_at) return undefined;
  return {
    value: run.started_at,
    label:
      run.source === 'native-executor' && run.channel === 'hosted' ? 'Assumed start (review requested)' : 'Started',
  };
}
function reviewEndLabel(run: ReviewRunSummary): string {
  return run.source === 'github-hosted-observer' ? 'Published' : 'Finished';
}
function reviewAge(run: ReviewRunSummary, start = reviewStart(run)): { value: string; label: string } | undefined {
  return (
    start ?? (run.finished_at ? { value: run.finished_at, label: `${reviewEndLabel(run)} (start unknown)` } : undefined)
  );
}
// A merged or closed PR needs no more adjudication; its findings stay on record.
export function reviewRunPillStatus(run: ReviewRunSummary, closedPull = false): string {
  const adjudicate = closedPull ? 'Closed with PR' : 'Needs adjudication';
  if (partialCLIResult(run)) {
    if ((run.retained_undecided ?? 0) > 0) return adjudicate;
    if (!run.finalized && run.retained_undecided === undefined && (run.current_pending_fixes ?? 0) === 0)
      return 'Status unknown';
  } else {
    if (!run.complete || !run.attributable) return 'Incomplete';
    if (!run.finalized) return adjudicate;
  }
  if ((run.current_pending_fixes ?? 0) > 0) return 'Fixes pending';
  if (run.missing_findings && !closedPull) return 'Incomplete';
  return run.current_pending_fixes === undefined ? 'Reviewed' : 'Finished';
}
function CompactRunPill({
  added,
  run,
  snapshot,
  head,
  highlights,
  closedPull,
}: {
  run: ReviewRunSummary;
  snapshot: string;
  head: string;
  highlights: Map<string, string>;
  closedPull: boolean;
  added: boolean;
}) {
  const { home } = useWorkspace();
  const opens = opensRun(useVisitor(), run);
  const start = reviewStart(run);
  const endLabel = reviewEndLabel(run);
  const age = reviewAge(run, start);
  const partial = partialCLIResult(run);
  const { accepted, routed } = visibleReviewCounts(run);
  const highlight = useSemanticHighlight(runDisplayFingerprint(run, head), {
    history: highlights,
    identity: JSON.stringify([run.source, run.source_run_id]),
    added,
  });
  const warnings = [
    partial
      ? run.finalized
        ? 'Finalized counts from the paths reviewed'
        : 'Counts from retained findings. No completed round'
      : !run.complete && 'Incomplete record',
    !partial && !run.attributable && 'Attribution unconfirmed',
    run.missing_findings && 'Some CodeRabbit findings could not be read',
    (!head || !run.head_sha) && 'Head association unknown',
  ]
    .filter(Boolean)
    .join('. ');
  const description = `${reviewRoundCountText(run.found, accepted, routed)} (found / accepted / routed). ${partial ? 'Partial review' : reviewLabel(run.outcome)}. ${start ? `${start.label} ${time(start.value)}` : 'Start time unknown'}.${run.finished_at ? ` ${endLabel} ${time(run.finished_at)}.` : ''}${warnings ? ` ${warnings}.` : ''} ${currentFixInventoryText(run)}.`;
  const status = reviewRunPillStatus(run, closedPull);
  return (
    <ReviewRoundPillDisplay
      found={run.found}
      accepted={accepted}
      routed={routed}
      className={`review-pill-${partial ? 'partial' : run.outcome} ${status === 'Finished' ? 'review-pill-finished' : 'review-pill-waiting'}${highlight}`}
      status={
        status === 'Needs adjudication' ? (
          'Adjudicating'
        ) : status === 'Fixes pending' && run.current_pending_fixes !== undefined ? (
          <DetailParts text={`Fixes due · ${run.current_pending_fixes}`} />
        ) : status === 'Fixes pending' ? (
          'Fixes due'
        ) : (
          status
        )
      }
      zeroAccepted={
        run.outcome === 'completed' &&
        run.complete &&
        run.attributable &&
        run.finalized &&
        !run.missing_findings &&
        run.current_accepted === 0 &&
        run.current_pending_fixes === 0
      }
      title={description}
      label={opens ? `Open ${run.channel} run ${run.source_run_id}: ${description}` : description}
      wrap={opens ? (content) => <Link {...content} to={reviewLink(home, 'runs', run.id, snapshot)} /> : undefined}
    >
      {age ? (
        <RelativeTime value={age.value} label={age.label} />
      ) : (
        <span className="review-pill-age" aria-hidden="true">
          —
        </span>
      )}
    </ReviewRoundPillDisplay>
  );
}
function RunningReviewPill({
  added,
  pending,
  evidence,
  attemptID,
  channel,
  attention,
  submittedAt,
  awaitingStart,
  importIncomplete,
  waitingForResult,
  abandoned,
  abandonedAt,
  stage,
  explanation,
}: {
  added?: boolean;
  pending?: boolean;
  stage?: string;
  explanation?: string;
  evidence?: ReviewActivityEvidence;
  attemptID: string;
  channel: ReviewChannel;
  attention?: string;
  submittedAt?: string;
  awaitingStart?: boolean;
  importIncomplete?: boolean;
  waitingForResult?: boolean;
  abandoned?: boolean;
  abandonedAt?: string;
}) {
  const cli = evidence?.kind === 'cli_process_spawned';
  const ended = abandoned && evidence ? evidence.ended_without_result_at : undefined;
  const date =
    ended ??
    abandonedAt ??
    (evidence
      ? waitingForResult
        ? evidence.observed_at
        : evidence.kind === 'cli_process_spawned'
          ? evidence.process_started_at
          : evidence.kind === 'hosted_check_observed'
            ? evidence.check_started_at
            : evidence.observed_at
      : submittedAt);
  const estimated = !evidence && !!submittedAt;
  const timeLabel = ended
    ? 'Newer CodeRabbit check finished'
    : abandonedAt
      ? 'Abandoned'
      : waitingForResult
        ? evidence
          ? 'Last recorded CodeRabbit activity'
          : 'Request acknowledged'
        : evidence
          ? cli
            ? 'CLI started'
            : evidence.kind === 'hosted_check_observed'
              ? 'CodeRabbit check started'
              : 'Assumed start (CodeRabbit activity seen)'
          : awaitingStart
            ? 'Requested'
            : 'Estimated start (request submission acknowledged)';
  const timing = date ? `${timeLabel} ${time(date)}` : 'Start time unknown';
  const description =
    ended && evidence
      ? `Hosted review for ${evidence.head_sha.slice(0, 8)} ended without a result after a newer review completed. ${timing}.`
      : waitingForResult
        ? `Hosted review waiting for result. ${attention ?? ''} ${timing}.`
        : importIncomplete
          ? `${attention} Finding count unverified. ${timing}.`
          : `${channel === 'cli' ? 'CLI' : 'Hosted'} ${
              attention
                ? 'review needs attention. ' + attention
                : awaitingStart
                  ? explanation
                    ? `review ${stage?.toLowerCase()}. ${explanation}`
                    : 'review requested. Waiting for a start signal.'
                  : abandoned && evidence
                    ? `review for ${evidence.head_sha.slice(0, 8)} was abandoned. FireController stopped waiting. CodeRabbit may still return a result.`
                    : 'review running.'
            } Counts pending. ${timing}.`;
  const instanceID = useId();
  const label = ended
    ? 'No result'
    : waitingForResult
      ? 'Waiting'
      : importIncomplete
        ? 'Import failed'
        : attention
          ? 'Needs attention'
          : abandoned
            ? 'Abandoned'
            : (stage ?? (awaitingStart ? 'Requested' : 'Running'));
  const highlight = useSemanticHighlight(pending ? '' : label, { added });
  const detailID = `review-attention-${attemptID}-${instanceID}`;
  return (
    <>
      <ReviewRoundPillDisplay
        found="?"
        accepted="?"
        routed="?"
        className={`${attention ? 'review-pill-partial' : awaitingStart || abandoned ? '' : 'review-pill-running'}${highlight}`}
        status={label}
        title={description}
        label={description}
        wrap={(content) =>
          attention ? <button {...content} type="button" popoverTarget={detailID} /> : <span {...content} role="img" />
        }
      >
        {date ? (
          estimated && !awaitingStart && !waitingForResult ? (
            <span className="review-pill-age">
              ~ <RelativeTime value={date} label={timeLabel} />
            </span>
          ) : (
            <RelativeTime value={date} label={timeLabel} />
          )
        ) : (
          <span className="review-pill-age" title="Start time unknown">
            —
          </span>
        )}
      </ReviewRoundPillDisplay>
      {attention && (
        <div id={detailID} popover="auto" className="review-attention-detail">
          <p>{description}</p>
          <button type="button" popoverTarget={detailID} popoverTargetAction="hide">
            Close
          </button>
        </div>
      )}
    </>
  );
}
const laneAttemptLabels: Partial<Record<string, { tone?: 'active' | 'alert' }>> = {
  'Up next': { tone: 'active' },
  'Not scheduled': { tone: 'alert' },
  'Too many files': { tone: 'alert' },
  'Source unverified': { tone: 'alert' },
  'Checking rate limit': { tone: 'active' },
  'Checking quota': { tone: 'active' },
  Reviewing: { tone: 'active' },
  'Waiting for parent': { tone: 'alert' },
  'Dependency hold': { tone: 'alert' },
  Held: { tone: 'alert' },
  'Needs agent attention': { tone: 'alert' },
  'Allowance unverified': { tone: 'alert' },
  'Allowance reply missing': { tone: 'alert' },
  'Import incomplete': { tone: 'alert' },
  'Carried work': { tone: 'alert' },
  'Findings pending': { tone: 'alert' },
  'Manual results pending': { tone: 'alert' },
  'Results pending': { tone: 'alert' },
  'Status unknown': { tone: 'alert' },
};

// Ben's lane wording (Dec 2026). Internal status names stay for logic and
// history; only the displayed label changes. The detail keeps the full text.
const laneWording: Record<string, string> = {
  'Checking rate limit': 'Checking limits',
  'Checking quota': 'Checking limits',
  Starting: 'Sending',
  Confirming: 'Reviewing',
  'Queue position': 'Queued · 1st',
  'Waiting for parent': 'Parent changed',
  'Dependency hold': 'Waiting',
  'Last stop · Dependency hold': 'Waiting',
  'Last stop · GitHub rate limit': 'GitHub limit',
  'Fixes pending': 'Fixes due',
  'Findings pending': 'Routed findings',
  'Manual results pending': 'Routed findings',
  'Results pending': 'Routed findings',
  'Import incomplete': 'Import failed',
  'CodeRabbit didn’t reply': 'No reply from CodeRabbit',
  'CodeRabbit replied · request refused': 'Check attempt',
  'CLI quota check failed': 'Quota check failed',
  'Allowance unverified': 'Quota check failed',
  'Allowance reply missing': 'Quota check failed',
  'Needs agent attention': 'Check attempt',
  'Status unknown': 'Check attempt',
  Held: 'Check attempt',
  'Source unverified': 'Checking PR',
  'Status unavailable': 'Update failed',
  Pending: 'Status unknown',
  'Attempt cancelled': 'Cancelled',
};
// Waiting states that a place in the queue replaces on line 1.
const placedLabels = [
  'Queued',
  'Up next',
  'Queue position',
  'Source unverified',
  'Waiting',
  'Waiting for FireController update',
];
const ordinal = (n: number) =>
  `${n}${n % 100 >= 11 && n % 100 <= 13 ? 'th' : (['th', 'st', 'nd', 'rd'][n % 10] ?? 'th')}`;
/**
 * The displayed lane label for an internal status. A second part (a place,
 * count or time) is added only when the server provides it; " · " renders as
 * a spaced gap.
 */
export function laneLabelText(
  text: string,
  facts: {
    waitingOn?: number;
    queue?: ReviewQueueDetails;
    parent?: number;
    githubRetryAt?: string;
    routed?: number;
    now?: number;
  } = {},
): string {
  if (facts.waitingOn) return `Waiting · #${facts.waitingOn}`;
  if (text === 'Queued' && facts.githubRetryAt) {
    // A GitHub request limit is delaying source preparation; say when it lifts.
    const minutes = Math.ceil((Date.parse(facts.githubRetryAt) - (facts.now ?? Date.now())) / 60000);
    if (minutes > 0)
      return `GitHub limit · in ${minutes >= 60 ? `${Math.floor(minutes / 60)}h ${minutes % 60}m` : `${minutes}m`}`;
  }
  if (text === 'Findings pending' && facts.routed) return `Routed findings · ${facts.routed}`;
  if (text.startsWith('Waiting for CodeRabbit · '))
    return text.replace('Waiting for CodeRabbit', 'Awaiting CodeRabbit');
  if (text === 'Queued') {
    const queue = facts.queue;
    // A full count gives the place; otherwise only an untruncated ahead list.
    const ahead = queue?.ahead_count ?? (queue && !queue.more ? (queue.ahead?.length ?? 0) : undefined);
    return queue && ahead !== undefined ? `Queued · ${ordinal(ahead + 1)}` : 'Queued';
  }
  if ((text === 'Dependency hold' || text === 'Last stop · Dependency hold') && facts.parent)
    return `Waiting · #${facts.parent}`;
  return laneWording[text] ?? text;
}

// "Not scheduled" never explains itself: name the real reason instead.
export function notScheduledReason(
  channel: ReviewChannel,
  attempt: ReviewAttemptSummary | undefined,
  runs: ReviewRunSummary[],
  head: string,
): { text: string; description: string } {
  const name = channel === 'cli' ? 'CLI' : 'Hosted';
  if (
    attempt &&
    attempt.head_sha === head &&
    ['held', 'rate_limited'].includes(attempt.state) &&
    ['allowance_exhausted', 'hosted_allowance_cooldown'].includes(attempt.reason ?? '')
  )
    return channel === 'cli'
      ? {
          text: 'Quota wait',
          description:
            'The last automatic attempt on this commit stopped because the CLI quota was used up. Automatic CLI tries again when the commit or review state changes, or request a review.',
        }
      : {
          text: 'Rate limit',
          description:
            'The last automatic attempt on this commit stopped on CodeRabbit’s rate limit. Automatic Hosted tries again when the commit or review state changes, or request a review.',
        };
  if (runs.some((run) => run.channel === channel && run.head_sha === head && run.outcome === 'completed'))
    return {
      text: 'Reviewed this commit',
      description: `Automatic ${name} already reviewed this commit. It runs again after a new push or a review state change, or request a review.`,
    };
  const stop = attempt && attempt.head_sha === head && attempt.state === 'held' ? attempt.reason : undefined;
  if (stop === 'project_file_limit')
    return {
      text: 'Too many files',
      description: `This PR changes more files than the Maximum review size, so automatic ${name} stopped before a review started. Automatic reviews never go over that limit. Split the PR, raise the limit, or request a review with the file-limit override.`,
    };
  if (channel === 'cli' && (stop === 'allowance_timeout' || stop === 'allowance_provider_lookup_failed'))
    return {
      text: 'Quota check failed',
      description:
        'CodeRabbit’s quota check timed out or failed, so no review started. This is not a limit: FireController retries the check automatically after 1, 2, 5, 10, 20 and 30 minutes. After that, request a review.',
    };
  return {
    text: 'Tried this commit',
    description: `Automatic ${name} already tried this commit and the attempt stopped${stop ? ` (${formatReviewReason(stop)})` : ''} without a finished review. If that stop was not a normal wait, FireController retries it automatically after 1, 2, 5, 10, 20 and 30 minutes and then alerts the PR's owner. It also runs again after a new push or a review state change, or request a review.`,
  };
}

function ReviewLane({
  number,
  channel,
  title,
  runs,
  attempts,
  snapshot,
  head,
  loading,
  failed,
  highlights,
  historical = false,
  progress,
  progressFailed,
  progressPending,
  hostedLaneHold,
  hostedCooldownUntil,
  hostedCooldownChatLimit,
  total,
  positionHint,
  parentBaseMoved,
  parentPullNumber,
  stackWait,
  pauseReason,
  readingAnchor,
  updateFailed,
  notice,
  capacity = 6,
  laneRef,
  recentRuns,
  recentSnapshot,
  currentTotal,
  previewPending,
  announcePreviewLoading,
  sixSlots = false,
  incomingRoutes,
  onHold = false,
  controls,
}: {
  /** A saved review of this PR can’t be read, so nothing starts in this lane. */
  onHold?: boolean;
  controls?: ReactNode;
  sixSlots?: boolean;
  incomingRoutes?: number;
  number: number;
  channel: ReviewChannel;
  title: string;
  runs: ReviewRunSummary[];
  attempts: ReviewAttemptSummary[];
  snapshot: string;
  head: string;
  loading: boolean;
  failed: boolean;
  highlights: Map<string, string>;
  historical?: boolean;
  compact?: boolean;
  progress?: ReviewRoundProgress;
  /** The current progress read failed, so missing progress is not just loading. */
  progressFailed?: boolean;
  progressPending?: boolean;
  total: number;
  positionHint?: ReviewChannelPosition;
  parentBaseMoved?: boolean;
  parentPullNumber?: number;
  /** This lane is held behind an earlier PR in the stack (scheduler fact). */
  stackWait?: ReviewPullStackWait;
  hostedLaneHold?: HostedLaneHold;
  hostedCooldownUntil?: string;
  hostedCooldownChatLimit?: boolean;
  pauseReason?: string;
  readingAnchor?: string;
  updateFailed?: boolean;
  notice?: ReactNode;
  capacity?: number;
  laneRef?: RefObject<HTMLElement | null>;
  recentRuns: ReviewRunSummary[];
  recentSnapshot: string;
  currentTotal: number;
  previewPending?: boolean;
  announcePreviewLoading?: boolean;
}) {
  // A queued lane shows how long it has waited; a started one shows elapsed on its pill instead.
  const queuedSince = !historical && progress?.queued_since ? progress.queued_since : undefined;
  const hostedHold = channel === 'hosted' && !historical ? hostedLaneHold : undefined;
  const holder = hostedHold?.pull_number === number ? hostedHold.attempt : undefined;
  const attempt = holder ?? [...attempts].reverse().find((item) => item.channel === channel);
  const retainedActive = !historical && !holder && isRetainedActiveAttempt(attempt, progress, head);
  const activeAttempt =
    !retainedActive &&
    attempt &&
    !attempt.finished_at &&
    ['preparing', 'prepared', 'posting', 'active'].includes(attempt.state);
  const returned =
    !activeAttempt && attempt?.source_run_id
      ? recentRuns.find(
          (run) =>
            run.source === 'native-executor' &&
            run.source_run_id === attempt.source_run_id &&
            run.channel === channel &&
            run.head_sha === attempt.head_sha &&
            (run.outcome === 'completed' || partialCLIResult(run)),
        )
      : undefined;
  const statusAttempt =
    returned &&
    partialCLIResult(returned) &&
    (attempt?.reason === 'coverage_partial' ||
      (returned.retained_undecided === 0 &&
        returned.current_pending_fixes === 0 &&
        ['coverage_incomplete', 'capture_retained'].includes(attempt?.reason ?? ''))) &&
    attempt?.state === 'failed'
      ? { ...attempt, reason: 'cli_partial_settled' }
      : attempt;
  // How an old attempt ended says nothing to a visitor.
  const shownAttempt = useVisitor() && historical ? undefined : statusAttempt;
  const attemptStatus = reviewAttemptStatus(shownAttempt, progress, positionHint, historical, head);
  // While the current progress is still loading, the lane claims nothing yet.
  const status = attemptStatus?.text === 'Status unavailable' && !progressFailed ? undefined : attemptStatus;
  useMinuteRefresh(!!queuedSince || !!status?.refreshOnMinute);
  const running = returned ? undefined : status?.activity?.evidence;
  const waitingForResult = status?.text === 'Waiting for result';
  // This capture-stage reason proves a finished Hosted response was observed.
  // A posted trigger alone does not prove a review ran. Never substitute the
  // attempt journal/preparation time when no provider-start signal survives.
  const finishedUncaptured =
    !historical &&
    !returned &&
    attempt?.channel === 'hosted' &&
    attempt.state === 'uncertain' &&
    attempt.reason === 'hosted_finished_inventory_unproven' &&
    /^[1-9]\d*$/.test(attempt.trigger_id);
  const submission = progress?.submission_evidence;
  const submittedAt =
    !historical &&
    ((holder && status?.kind !== 'attention') || waitingForResult || status?.text === 'Import incomplete') &&
    submission &&
    validSubmissionEvidence(submission) &&
    submission.attempt_id === attempt?.source_attempt_id &&
    submission.head_sha === attempt.head_sha &&
    submission.trigger_id === attempt.trigger_id
      ? submission.submitted_at
      : undefined;
  // Any started attempt keeps a pill, whatever the round allowance says: a
  // requested review stays visible until it returns or fails. Preparation
  // (source and limit checks) has requested nothing and often ends in a limit
  // wait, so it stays a lane badge rather than a pill that appears and vanishes.
  const checking = !!activeAttempt && attempt?.state === 'preparing';
  const liveAttempt =
    !historical && !returned && !!attempt && ((!!activeAttempt && !checking) || attempt.state === 'uncertain');
  const providerPill = !!holder || !!running || finishedUncaptured;
  const attemptPill = providerPill || liveAttempt;
  const attention =
    status?.kind === 'attention'
      ? [
          status.cause,
          waitingForResult
            ? status.description
            : holder
              ? 'This attempt still holds the Hosted lane.'
              : status.description,
          holder && holder.head_sha !== head
            ? `Review head ${holder.head_sha.slice(0, 8)} is older than the displayed head.`
            : undefined,
        ]
          .filter(Boolean)
          .join(' ')
      : undefined;
  // Terminal round controls already appear in the lane progress summary.
  // Keep actionable waits and unfinished work, not a duplicate unknown-count pill.
  const terminalStatus = ['Closed', 'Cap reached', 'Clean streak met', 'Retained taper stop'].includes(
    status?.text ?? '',
  );
  // A stale "Last stop" is history: the lane shows its current state and the
  // old stop moves into the tap/hover detail. Without a current state to show
  // (no round progress or queue position), the stop stays the label.
  const lastStop =
    status?.kind === 'history' && !historical && !retainedActive && (positionHint || progress?.configured)
      ? status
      : undefined;
  const candidateBadge =
    (returned && (status?.activity || status?.text === 'Import incomplete')) ||
    providerPill ||
    terminalStatus ||
    // The attempt pill's middle row carries a live attempt's moving stage.
    (liveAttempt && status?.activity)
      ? undefined
      : lastStop
        ? positionHint
        : status;
  const paused = !historical && pauseReason !== undefined;
  const pauseOnly = paused && !activeAttempt && attempt?.state !== 'uncertain';
  const work = reviewLaneWork(progress);
  const roundStop = work.stop;
  const waiting = paused || historical ? undefined : work.wait;
  const laneIdle = (gate: boolean | undefined) =>
    gate &&
    !historical &&
    !activeAttempt &&
    !waiting &&
    !roundStop &&
    !terminalStatus &&
    (!candidateBadge ||
      ('kind' in candidateBadge && candidateBadge.kind === 'history') ||
      ['Queued', 'Up next', 'Not scheduled', 'Ready to request', 'Queue position', 'Source unverified'].includes(
        candidateBadge.text,
      ));
  // The scheduler holds this lane behind an earlier PR in the stack. Its own
  // stale base wins (Parent changed); otherwise name the PR it waits on.
  const stackBadge =
    !parentBaseMoved && stackWait && laneIdle(true)
      ? { text: 'Dependency hold', waitingOn: stackWait.pull_number, description: stackWaitDescription(stackWait) }
      : undefined;
  const waitingForParent = laneIdle(parentBaseMoved);
  const partials = channel === 'cli' ? recentRuns.filter(partialCLIResult) : [];
  const completed = runs.filter((run) => run.channel === channel && run.outcome === 'completed');
  const pills = [
    ...completed.map((run) =>
      returned?.id === run.id ? { run: returned, snapshot: recentSnapshot } : { run, snapshot },
    ),
    ...partials.map((run) => ({ run, snapshot: recentSnapshot })),
    ...(returned?.outcome === 'completed' && !completed.some((run) => run.id === returned.id)
      ? [{ run: returned, snapshot: recentSnapshot }]
      : []),
  ];
  // Only the latest result on the displayed head can supply the lane title.
  // Older obligations remain on their own review pills.
  const currentResult = recentRuns.reduce<ReviewRunSummary | undefined>(
    (latest, run) => {
      if (run.channel !== channel || run.head_sha !== head || run.source !== 'native-executor') return latest;
      return !latest || reviewRunTime(run) > reviewRunTime(latest) ? run : latest;
    },
    returned?.head_sha === head ? returned : undefined,
  );
  const fixesDue =
    !historical &&
    !paused &&
    !attemptPill &&
    currentResult &&
    reviewRunPillStatus(currentResult) === 'Fixes pending' &&
    (currentResult.retained_undecided ?? 0) === 0
      ? currentResult.current_pending_fixes
      : undefined;
  const resultStatus = candidateBadge?.text === 'Needs adjudication' || candidateBadge?.text === 'Fixes pending';
  const heldBadge: ReviewChannelPosition | undefined =
    onHold && !historical && !paused && !attemptPill && !checking
      ? { text: 'On hold', description: 'A saved review of this PR can’t be read.' }
      : undefined;
  const badge = pauseOnly
    ? undefined
    : heldBadge
      ? heldBadge
      : stackBadge
        ? stackBadge
        : waitingForParent
          ? { text: 'Waiting for parent', description: parentBaseMovedDescription(parentPullNumber) }
          : candidateBadge?.text === 'Fixes pending' && !historical
            ? // The lane's own fixes come before another PR's turn, which moves
              // to the second line (Ben, 20 Dec 2026), and before a closed or
              // used-up lane, which looks finished only once nothing is owed.
              candidateBadge
            : resultStatus
              ? // Result statuses stay on their cards, but a lane still owing
                // reviews behind a ready earlier PR names it.
                historical || !positionHint?.waitingOn
                ? undefined
                : positionHint
              : candidateBadge;
  const waitsInHosted =
    !paused &&
    hostedHold &&
    !holder &&
    !heldBadge &&
    !liveAttempt &&
    !waiting &&
    !resultStatus &&
    progress?.configured &&
    !roundStop &&
    (!badge ||
      ['Queued', 'Up next', 'Not scheduled', 'Ready to request', 'Queue position', 'Source unverified'].includes(
        badge.text,
      ));
  // A running review holds the lane only until CodeRabbit confirms its start
  // (Ben, 12 Dec 2026); after that the next PR waits for the limit or its turn.
  const waitingOnHosted = waitsInHosted && !hostedHold.confirmed;
  const label = badge && laneAttemptLabels[badge.text];
  const notScheduled = badge?.text === 'Not scheduled' ? notScheduledReason(channel, attempt, runs, head) : undefined;
  const waitingOn = badge === candidateBadge || badge === positionHint ? badge?.waitingOn : undefined;
  const stackWaitOn = stackBadge && badge === stackBadge ? stackBadge.waitingOn : undefined;
  // Ben (12 Dec 2026): a parent with a stale base reads "Stale parent · #N" in
  // the alert colour, apart from amber queue waits; other stack holds keep
  // "Waiting · #N".
  const staleParent = !!stackWaitOn && stackWait?.reason === 'parent_moved';
  const queueDescription = reviewQueueDescription(progress?.queue, channel);
  const queueDetails = !historical && badge?.text === 'Queued' ? queueDescription : undefined;
  // "Waiting #N" is one state with one colour (parked amber, build spec
  // section 2), whichever path names the PR it waits on: a Hosted hold, a
  // queue position or a dependency hold.
  const waitingOnPull =
    !!waitingOnHosted ||
    (!!stackWaitOn && !staleParent) ||
    (!!badge &&
      !notScheduled &&
      laneLabelText(badge.text, { waitingOn, parent: parentPullNumber }).startsWith('Waiting · #'));
  // Every waiting lane reads the same way (Ben, 25 Dec 2026): its place in the
  // queue on line 1, then the one thing it waits for. A hold, a pause or work of
  // its own that is still owed keeps its own label.
  const placed =
    !!progress?.place &&
    !historical &&
    !paused &&
    !attemptPill &&
    !checking &&
    !heldBadge &&
    !stackBadge &&
    !waitingForParent &&
    !resultStatus &&
    !fixesDue &&
    !roundStop &&
    !waiting?.paused &&
    (!badge || placedLabels.includes(badge.text) || /^Quota wait\b/u.test(badge.text));
  // CodeRabbit's limit is the project's: a card without its own wait still
  // names the known one, whichever PR was told about it.
  const sharedWait =
    channel === 'hosted' &&
    hostedCooldownUntil &&
    Date.parse(hostedCooldownUntil) > Date.now() &&
    !waiting &&
    !paused &&
    (placed || waitsInHosted || (badge && ['Queued', 'Up next', 'Queue position'].includes(badge.text)))
      ? { paused: false, retry_not_before: hostedCooldownUntil }
      : undefined;
  const cliRetry = placed && channel === 'cli' && waiting?.retry_not_before ? waiting : undefined;
  const cliRetryNow = useReviewWaitNow(cliRetry?.retry_not_before);
  const accountWait =
    placed && channel === 'cli' && positionHint && /^(?:Quota wait\b|Waiting$)/u.test(positionHint.text)
      ? positionHint
      : undefined;
  const placeAfter = waitingOnHosted
    ? hostedHold.pull_number
    : (progress?.place_behind ?? (channel === 'cli' ? positionHint?.waitingOn : undefined));
  // What a placed lane waits for, once no Hosted limit explains it.
  const placeWait: { text: string; detail: string } | undefined = !placed
    ? undefined
    : cliRetry
      ? {
          text: operationWaitLabel(cliRetry, cliRetryNow, channel),
          detail: operationWaitDescription(cliRetry, cliRetryNow, channel) ?? '',
        }
      : accountWait
        ? { text: accountWait.text, detail: accountWait.description ?? '' }
        : badge?.text === 'Waiting for FireController update'
          ? { text: badge.text, detail: badge.description ?? '' }
          : placeAfter
            ? {
                text: `after #${placeAfter} ${channel === 'cli' ? 'CLI' : 'Hosted'}`,
                detail: waitingOnHosted
                  ? `#${placeAfter}’s review was requested first, and CodeRabbit hasn’t confirmed that it started.`
                  : `#${placeAfter} is before this PR in the queue.`,
              }
            : undefined;
  const laneTone: ReviewLaneTone = paused
    ? 'muted'
    : placed
      ? placeWait || sharedWait || waiting?.retry_not_before
        ? 'waiting'
        : 'muted'
      : waitingOnPull || sharedWait
        ? 'waiting'
        : notScheduled
          ? ['Quota wait', 'Rate limit'].includes(notScheduled.text)
            ? 'waiting'
            : notScheduled.text === 'Too many files'
              ? 'blocked'
              : 'muted'
          : waiting
            ? waiting.paused
              ? 'muted'
              : waiting.retry_not_before
                ? 'waiting'
                : 'muted'
            : (badge && 'kind' in badge && badge.kind === 'attention') || label?.tone === 'alert'
              ? 'blocked'
              : label?.tone === 'active' || checking
                ? 'working'
                : resultStatus ||
                    ['Needs adjudication', 'Fixes pending', 'Pending', 'Quota wait', 'Waiting'].includes(
                      badge?.text.split(' · ')[0] ?? '',
                    )
                  ? 'waiting'
                  : badge || waitingOnHosted
                    ? 'muted'
                    : roundStop
                      ? 'ok'
                      : liveAttempt || providerPill
                        ? 'working'
                        : 'muted';
  const sentence = (text?: string) => (text && !/[.!?]$/u.test(text) ? `${text}.` : text);
  const lastStopDetail = lastStop
    ? [`Last stop: ${lastStop.text.replace(/^Last stop · /u, '')}.`, sentence(lastStop.cause), lastStop.description]
        .filter(Boolean)
        .join(' ')
    : undefined;
  const channelName = channel === 'cli' ? 'CLI' : channel === 'hosted' ? 'Hosted' : undefined;
  const waitIsProviderRetry =
    channel === 'hosted' &&
    !!waiting?.retry_not_before &&
    !waiting.paused &&
    waiting.queue_ahead_pull_number === undefined;
  // Queue position and a provider's retry clock are independent facts.
  const queued = (badge?.text === 'Queued' && !progress?.source_retry) || waitIsProviderRetry;
  const waitingLabel = (pull: number) => `Waiting for #${pull}${channelName ? ` ${channelName}` : ''}`;
  const queueLabel = (queue: ReviewQueueDetails | undefined, age = true) => {
    const ahead = progress?.place
      ? progress.place - 1
      : (queue?.ahead_count ?? (queue && !queue.more ? (queue.ahead?.length ?? 0) : undefined));
    const label = ahead !== undefined && channelName ? `${ordinal(ahead + 1)} in ${channelName} queue` : 'Queued';
    return age && queuedSince ? `${label} · ${relativeAge(queuedSince).replace(/ ago$/u, '')}` : label;
  };
  const blockedBy = waitingOnHosted
    ? hostedHold.pull_number
    : waitingForParent
      ? parentPullNumber
      : (stackWaitOn ?? waiting?.queue_ahead_pull_number ?? waitingOn ?? positionHint?.waitingOn);
  const undecided =
    currentResult && reviewRunPillStatus(currentResult) === 'Needs adjudication'
      ? currentResult.retained_undecided
      : undefined;
  const earlierFixes = !fixesDue && badge?.text === 'Fixes pending';
  const {
    adjudication: ownAdjudication,
    hasObligation: currentObligation,
    owedFirst,
    coveredReply,
    showEarlierFixes,
  } = laneObligations(work, {
    showDecisions: !!progress && !historical && !paused && !activeAttempt && !attemptPill,
    undecided,
    fixesDue,
    earlierFixes,
  });
  const nextTarget = `#${blockedBy}${channelName && !waitingForParent && !stackWaitOn ? ` ${channelName}` : ''}`;
  const nextAfter =
    // No "next review" when the pending ones already use the last rounds.
    blockedBy && (ownAdjudication || earlierFixes) && roundProgressHasMore(progress)
      ? { text: `after ${nextTarget}`, detail: `The next review waits for ${nextTarget}.` }
      : undefined;
  const after: { text: string; detail: string }[] = [];
  // Line 1 names what is owed now, so a review queued behind it is named here.
  const showNextQueue = !nextAfter && currentObligation && queued;
  if (showNextQueue) {
    const text = queueLabel(progress?.queue);
    after.push({ text, detail: queueDescription ?? text });
  }
  // Its own wait can end before the limit that holds the whole lane.
  const laneOutlasts =
    waitIsProviderRetry && Date.parse(hostedCooldownUntil ?? '') > Date.parse(waiting?.retry_not_before ?? '');
  // Decisions or fixes on line 1 replace the wait that line 1 would show.
  // A stopped lane keeps what it already asked for, but line 1 leaves its wait
  // out. A closed one shows no countdown, only the count of what is pending.
  const stoppedWait = paused || historical ? undefined : work.stoppedWait;
  const coveredWait = !nextAfter && owedFirst && waiting ? waiting : stoppedWait;
  const rateLimit = !waitIsProviderRetry
    ? sharedWait
      ? { ...sharedWait, chatLimit: hostedCooldownChatLimit }
      : coveredWait && { ...coveredWait, chatLimit: progress?.wait_chat_limit }
    : laneOutlasts
      ? { paused: false, retry_not_before: hostedCooldownUntil, chatLimit: hostedCooldownChatLimit }
      : waiting && { ...waiting, chatLimit: progress?.wait_chat_limit };
  const retryNow = useReviewWaitNow(rateLimit?.retry_not_before);
  if (rateLimit) {
    after.push({
      text: rateLimit.paused ? 'Next review paused' : operationWaitLabel(rateLimit, retryNow, channel),
      detail: [operationWaitDescription(rateLimit, retryNow, channel), showNextQueue ? undefined : queueDescription]
        .filter(Boolean)
        .join(' '),
    });
  }
  if (placeWait && !rateLimit) after.push(placeWait);
  if (!historical && !paused && coveredReply) after.push(coveredReply);
  // A queued review takes line 1, so fixes from an earlier commit follow it.
  if (!historical && !paused && showEarlierFixes)
    after.push({ text: 'Fixes due', detail: 'An earlier review still has fixes due.' });
  if (nextAfter) after.push(nextAfter);
  const currentStatus = (paused || (!providerPill && (placed || waiting || badge || waitingOnHosted))) && (
    <span className="review-lane-current-state" aria-label={`${channel} current review state`}>
      {paused && (
        <ReviewLaneDetailsBadge channel={channel} text="Paused">
          <span>{pauseReason || 'New reviews are paused for this PR.'} Issued reviews keep collecting.</span>
        </ReviewLaneDetailsBadge>
      )}
      {placed && (
        <ReviewLaneDetailsBadge channel={channel} text={queueLabel(progress?.queue)}>
          <span>
            {queuedSince
              ? 'This review has been requested.'
              : 'This review hasn’t been requested yet. FireController requests it when its turn comes.'}
          </span>
        </ReviewLaneDetailsBadge>
      )}
      {!placed && waitIsProviderRetry && !badge && <span>{queueLabel(progress?.queue, false)}</span>}
      {!placed && waiting && !waitIsProviderRetry && (
        <ReviewOperationWaitBadge wait={waiting} channel={channel} queue={progress?.queue} />
      )}
      {placed ? null : waitingOnHosted ? (
        <ReviewLaneDetailsBadge channel={channel} text={waitingLabel(hostedHold.pull_number)}>
          <span>
            {hostedHold.attempt.reason === 'hosted_finished_inventory_unproven'
              ? `CodeRabbit finished #${hostedHold.pull_number}, but its results could not be verified. That attempt still holds the Hosted lane.`
              : `The Hosted attempt on #${hostedHold.pull_number} still holds the lane.`}
          </span>
        </ReviewLaneDetailsBadge>
      ) : (
        badge && (
          <span data-lane-label-tone={label?.tone}>
            {queueDetails ? (
              <ReviewLaneDetailsBadge channel={channel} text={queueLabel(progress?.queue)}>
                <span>{queueDetails}</span>
              </ReviewLaneDetailsBadge>
            ) : (
              <ReviewAttemptBadge
                key={attempt?.source_attempt_id}
                channel={channel}
                status={{
                  ...badge,
                  ...notScheduled,
                  text:
                    notScheduled?.text ??
                    (stackWaitOn
                      ? staleParent
                        ? `Stale parent · #${stackWaitOn}`
                        : laneLabelText(badge.text, { waitingOn: stackWaitOn })
                      : waitingOn
                        ? waitingLabel(waitingOn)
                        : queued && badge.text === 'Queued'
                          ? queueLabel(progress?.queue)
                          : laneLabelText(badge.text, {
                              waitingOn,
                              queue: progress?.queue,
                              parent: parentPullNumber,
                              githubRetryAt: progress?.source_retry?.retry_not_before,
                              routed: incomingRoutes,
                            })),
                }}
                submittedAt={badge.text === 'Import incomplete' ? submittedAt : undefined}
              />
            )}
          </span>
        )
      )}
    </span>
  );
  const abandoned = !historical && channel === 'hosted' ? (progress?.abandoned_hosted_activity ?? []) : [];
  const slots = Math.max(0, capacity - Number(attemptPill));
  const history: (
    | { time: number; run: ReviewRunSummary; snapshot: string }
    | { time: number; evidence: ReviewActivityEvidence; abandonedAt?: string }
  )[] = pills.map(({ run, snapshot }) => ({ time: reviewRunTime(run), run, snapshot }));
  const attemptEnd = new Map(
    attempts
      .filter((item) => item.channel === channel && item.finished_at)
      .map((item) => [item.source_attempt_id, item.finished_at]),
  );
  for (const evidence of abandoned) {
    const abandonedAt = attemptEnd.get(evidence.attempt_id);
    const fallback = evidence.kind === 'hosted_check_observed' ? evidence.check_started_at : evidence.observed_at;
    history.push({
      time: Date.parse(evidence.ended_without_result_at || abandonedAt || fallback) || 0,
      evidence,
      abandonedAt,
    });
  }
  // Select the newest attempts, then display them chronologically so the
  // newest history tile sits immediately before the live activity on the right.
  const visiblePills = history
    .sort((a, b) => b.time - a.time)
    .slice(0, slots)
    .reverse();
  const placeholders = previewPending ? Math.max(0, Math.min(currentTotal, slots) - visiblePills.length) : 0;
  const completedTotal = returned?.outcome === 'completed' ? currentTotal : total;
  const currentBox: ReviewProgressViewProps = {
    value: progress,
    queued: placed || queued || checking,
    started: attemptPill,
    status: currentStatus || undefined,
    tone: currentObligation ? 'waiting' : laneTone,
    history: lastStopDetail,
    fixesDue,
    earlierFixes,
    adjudication: ownAdjudication,
    after,
  };
  // Ben (18 Dec 2026): after a new commit, the previous head's progress box
  // stays, dimmed, until this head's progress arrives, so the row keeps its height.
  const keptBox = useRef<{ head: string; box: ReviewProgressViewProps } | undefined>(undefined);
  const staleBox = !historical && !progress && keptBox.current?.head !== head ? keptBox.current?.box : undefined;
  useLayoutEffect(() => {
    if (progress && !historical) keptBox.current = { head, box: currentBox };
  });
  // A new snapshot can remount pills and a wider screen can reveal old
  // rounds. Only a growing count or a newly started attempt is a new tile.
  const previous = useRef<{ count: number; attempt?: string }>(undefined);
  const activeID = attemptPill ? attempt?.source_attempt_id : undefined;
  const newRun = !!previous.current && currentTotal > previous.current.count;
  const newAttempt = !!previous.current && !!activeID && previous.current.attempt !== activeID;
  useLayoutEffect(() => {
    if (progress && !loading && !previewPending) previous.current = { count: currentTotal, attempt: activeID };
  });
  const laneHighlight = useSemanticHighlight(
    progress && !activeID && !newRun
      ? JSON.stringify([laneTone, badge?.text, paused, roundStop, waitingOn, placed && progress.place, ownAdjudication])
      : '',
  );
  const starting = !historical && !paused && !attemptPill && !currentTotal && (checking || work.executing);
  const progressBox = staleBox ? { ...staleBox, stale: true } : currentBox;
  return (
    <ReviewLaneDisplay
      laneRef={laneRef}
      readingAnchor={readingAnchor}
      title={title}
      status={
        updateFailed && (
          <span
            className="badge review-lane-update-failed"
            title="The latest review history didn’t load. This page keeps trying."
          >
            Update failed
          </span>
        )
      }
      metadata={`${completedTotal} ${completedTotal === 1 ? 'run' : 'runs'}`}
      metadataTitle="Past reviews stay in history when the PR changes."
    >
      {progressPending &&
      !progress &&
      !staleBox &&
      !currentStatus &&
      !historical &&
      (channel === 'hosted' || channel === 'cli') ? (
        <ReviewProgressSkeleton />
      ) : (
        <ReviewProgressView {...progressBox} highlight={laneHighlight} />
      )}
      {/* One body row, so the tiles of lanes side by side start on the same line. */}
      <div className="review-lane-body">
        {placeholders > 0 && announcePreviewLoading && (
          <span className="visually-hidden" role="status">
            Loading retained rounds
          </span>
        )}
        {visiblePills.length > 0 || attemptPill || placeholders > 0 ? (
          <div className={`review-round-pills review-recent-rounds${sixSlots ? ' review-round-slots' : ''}`}>
            {visiblePills.map((pill) =>
              'run' in pill ? (
                <CompactRunPill
                  key={pill.run.id}
                  added={newRun && pill === visiblePills.at(-1)}
                  run={pill.run}
                  snapshot={pill.snapshot}
                  head={head}
                  highlights={highlights}
                  closedPull={historical}
                />
              ) : (
                <RunningReviewPill
                  key={pill.evidence.attempt_id}
                  attemptID={pill.evidence.attempt_id}
                  evidence={pill.evidence}
                  channel={channel}
                  abandoned
                  abandonedAt={pill.abandonedAt}
                />
              ),
            )}
            <ReviewRoundPlaceholders count={placeholders} />
            {attemptPill && attempt && (
              <RunningReviewPill
                key={attempt.source_attempt_id}
                added={newAttempt}
                pending={!progress && !progressFailed && !historical}
                attemptID={attempt.source_attempt_id}
                evidence={running}
                submittedAt={submittedAt}
                channel={channel}
                attention={attention}
                importIncomplete={status?.text === 'Import incomplete'}
                waitingForResult={waitingForResult}
                awaitingStart={(!!holder || liveAttempt) && !running && !attention}
                stage={running || holder ? undefined : status?.activity?.stage}
                explanation={running || holder ? undefined : status?.activity?.explanation}
              />
            )}
          </div>
        ) : loading ? (
          <ReviewRoundsSkeleton count={total} />
        ) : starting ? (
          <div className="review-start-slot" aria-hidden="true">
            <ReviewRoundsSkeleton count={1} decorative />
          </div>
        ) : null}
        {(failed || (!loading && !completed.length && returned?.outcome !== 'completed' && total > 0 && !notice)) && (
          <p className="review-lane-empty">Round history could not be loaded.</p>
        )}
        {notice}
        {controls}
      </div>
    </ReviewLaneDisplay>
  );
}
// Run display fields change only through a new or updated recent run (count,
// head or recent fingerprints) or a finding decision, fix or route on an older
// run. Those events refresh this domain explicitly (project-metadata.ts).
export const reviewLaneRunsDomain = 'review-lane-runs';
function laneContentKey(
  recentRuns: ReviewRunSummary[],
  number: number,
  channel: ReviewChannel,
  total: number,
  head: string,
): string {
  return JSON.stringify([
    total,
    head,
    recentRuns
      .filter((run) => run.pull_number === number && run.channel === channel)
      .map((run) => [run.id, runDisplayFingerprint(run, head)]),
  ]);
}
function ChannelReviewLane({
  number,
  summaryPreview = false,
  inRange = true,
  ...props
}: Omit<
  Parameters<typeof ReviewLane>[0],
  | 'runs'
  | 'loading'
  | 'failed'
  | 'highlights'
  | 'recentSnapshot'
  | 'currentTotal'
  | 'previewPending'
  | 'announcePreviewLoading'
> & { number: number; summaryPreview?: boolean; inRange?: boolean }) {
  // Hosted and CLI lanes always show the six most recent rounds in six equal
  // slots; older rounds stay in Review history. Other lanes keep measuring.
  // Narrow lanes (the delivery hero) keep measuring so tiles stay readable.
  const pillCapacity = useReviewPillCapacity();
  const { ref, measured } = pillCapacity;
  const sixSlots = (props.channel === 'hosted' || props.channel === 'cli') && (!measured || pillCapacity.capacity >= 5);
  const capacity = sixSlots ? 6 : pillCapacity.capacity;
  // The retained mixed preview is a newest-first prefix of this same snapshot.
  // A short prefix can render immediately even when the lane needs more.
  const wanted = Math.min(capacity, props.total);
  const seed = summaryPreview
    ? props.recentRuns
        .filter((run) => run.pull_number === number && run.channel === props.channel && run.outcome === 'completed')
        .sort((a, b) => reviewRunTime(b) - reviewRunTime(a))
        .slice(0, wanted)
    : [];
  const needsArchive = seed.length < wanted;
  const archive = useReviewArchive<ReviewRunSummary>(
    'runs',
    number,
    props.snapshot,
    props.total,
    props.channel,
    Math.min(100, capacity),
    // Lanes show the newest rounds by review time. Recording order differs
    // when an older external Hosted review is captured late.
    'timeline',
    capacity,
    measured && inRange && needsArchive,
    !summaryPreview,
    summaryPreview ? laneContentKey(props.recentRuns, number, props.channel, props.total, props.head) : undefined,
  );
  const highlights = useRef(new Map<string, string>()).current;
  const runs = archive.items.length > 0 ? archive.items : seed;
  if (terminal(archive.error))
    return (
      <ReadState error={archive.error} loading={false} empty={false}>
        {null}
      </ReadState>
    );
  const notice = archive.previewLimited ? (
    <p className="notice">
      Recent-round preview is limited. <ReviewHistoryLink number={number} snapshot={archive.snapshot} />
    </p>
  ) : undefined;
  return (
    <ReviewLane
      {...props}
      number={number}
      laneRef={ref}
      capacity={capacity}
      sixSlots={sixSlots}
      total={archive.expected}
      snapshot={summaryPreview ? props.snapshot : archive.snapshot}
      runs={runs}
      loading={needsArchive && archive.loading}
      failed={!!archive.error && runs.length === 0}
      updateFailed={!!archive.error && runs.length > 0}
      notice={notice}
      highlights={highlights}
      recentSnapshot={props.snapshot}
      currentTotal={props.total}
      previewPending={summaryPreview && needsArchive && archive.loading}
      announcePreviewLoading={inRange}
    />
  );
}

function useReviewPreviewInRange(deferred: boolean) {
  const ref = useRef<HTMLElement>(null);
  const [near, setNear] = useState(false);
  useEffect(() => {
    const row = ref.current?.closest('li') ?? ref.current;
    if (!deferred || !row) return;
    if (typeof IntersectionObserver === 'undefined') {
      setNear(true);
      return;
    }
    const observer = new IntersectionObserver((entries) => setNear(entries.at(-1)?.isIntersecting ?? false), {
      rootMargin: '300px 0px',
    });
    observer.observe(row);
    return () => observer.disconnect();
  }, [deferred]);
  return { ref, inRange: !deferred || near };
}

export function ReviewRunsView({
  number,
  snapshot,
  head,
  parentBaseMoved,
  parentPullNumber,
  stackWaits,
  attempts,
  recentRuns = [],
  detail = false,
  compact = false,
  historical = false,
  progress,
  progressFailed,
  progressPending,
  channelTotals,
  positions = {},
  readingPrefix,
  summaryPreview,
  pauseReason,
  laneControls,
  hiddenChannels = [],
}: {
  laneControls?: Partial<Record<ReviewChannel, ReactNode>>;
  /** Lanes the project's review setup leaves out and that have nothing recorded. */
  hiddenChannels?: readonly ReviewChannel[];
  pauseReason?: string;
  summaryPreview?: 'eager' | 'nearby';
  historical?: boolean;
  readingPrefix?: string;
  number: number;
  snapshot: string;
  head: string;
  parentBaseMoved?: boolean;
  parentPullNumber?: number;
  stackWaits?: ReviewPullStackWait[];
  attempts: ReviewAttemptSummary[];
  recentRuns?: ReviewRunSummary[];
  expected: number;
  detail?: boolean;
  compact?: boolean;
  progress?: ReviewProgressItem;
  progressFailed?: boolean;
  progressPending?: boolean;
  channelTotals: ReviewRunCounts;
  positions?: Partial<Record<ReviewChannel, ReviewChannelPosition>>;
}) {
  const { ref, inRange } = useReviewPreviewInRange(summaryPreview === 'nearby');
  const lane = (channel: ReviewChannel, title: string) => (
    <ChannelReviewLane
      key={channel}
      summaryPreview={!!summaryPreview}
      inRange={inRange}
      readingAnchor={readingPrefix ? `${readingPrefix}-${channel}` : undefined}
      number={number}
      channel={channel}
      title={title}
      attempts={attempts}
      recentRuns={recentRuns}
      snapshot={snapshot}
      head={head}
      compact={compact}
      historical={historical}
      pauseReason={pauseReason}
      parentBaseMoved={parentBaseMoved}
      parentPullNumber={parentPullNumber}
      stackWait={stackWaits?.find((wait) => wait.channel === channel)}
      total={channelTotals[channel]}
      progress={progress?.channels.find((item) => item.channel === channel)}
      progressFailed={progressFailed}
      progressPending={progressPending}
      incomingRoutes={progress?.incoming_routes_pending}
      onHold={progress?.unreadable}
      hostedLaneHold={progress?.hostedLaneHold}
      hostedCooldownUntil={progress?.hostedCooldownUntil}
      hostedCooldownChatLimit={progress?.hostedCooldownChatLimit}
      positionHint={positions[channel]}
      controls={laneControls?.[channel]}
    />
  );
  const otherChannels = (
    [
      ['manual', 'Manual reviews'],
      ['subagent', 'Subagent Reviews'],
    ] as const
  ).filter(([channel]) => channelTotals[channel] > 0 || attempts.some((attempt) => attempt.channel === channel));
  return (
    <section
      ref={ref}
      className={compact ? 'review-history delivery-head-history' : detail ? 'panel review-history' : 'review-history'}
      aria-label={`PR #${number} recent review rounds`}
    >
      {detail && (
        <div className="section-heading">
          <h3>Review rounds</h3>
          <span className="small-label">Shown rounds · oldest to newest per channel</span>
        </div>
      )}
      <div className="review-lanes">
        {!hiddenChannels.includes('hosted') && lane('hosted', 'Hosted CodeRabbit')}
        {!hiddenChannels.includes('cli') && lane('cli', 'CLI CodeRabbit')}
        {!compact && otherChannels.map(([channel, title]) => lane(channel, title))}
      </div>
    </section>
  );
}

export function InlineReviewFindings({
  number,
  run,
  snapshot,
}: {
  number: number;
  run: ReviewRunSummary;
  snapshot: string;
}) {
  const { session, key } = useWorkspace();
  const query = useQuery({
    queryKey: [
      ...key,
      'reviews',
      snapshot,
      'inline-run',
      number,
      run.id,
      run.source,
      run.source_run_id,
      run.channel,
      run.head_sha,
    ],
    queryFn: async ({ signal }) => {
      const value = await session.api.reviewRun(run.id, snapshot, signalFor(session, signal));
      if (!matchesRetainedRunRow(value, number, snapshot, run))
        throw new ApiError('invalid_response', 'The retained review run does not match this history row.');
      return value;
    },
    staleTime: Infinity,
    gcTime: 5 * 60_000,
    retry: retryOverloaded,
  });
  const value = query.data;
  return (
    <div className="review-history-findings">
      {/* Keep private evidence hidden when its current snapshot cannot be verified. */}
      <ReadState retained={false} read={query} error={query.error} loading={query.isPending} empty={false}>
        {value && (
          <>
            <ReviewCoverageLimits limits={value.run.coverage_limits} />
            {value.findings.length ? (
              <ul>
                {findingsInReadingOrder(value.findings).map(({ finding }) => (
                  <ReviewFindingView key={finding.source_finding_id} finding={finding} />
                ))}
              </ul>
            ) : (
              <p className="empty-line">
                {value.run.found === 0
                  ? 'No findings reported for this run.'
                  : 'No findings recorded in this source snapshot.'}
                {!value.run.complete && ' The source record is incomplete.'}
              </p>
            )}
          </>
        )}
      </ReadState>
    </div>
  );
}
export const reviewDuration = retainedReviewDuration;
export function ReviewAcceptedCounts({ run }: { run: ReviewRunSummary }) {
  if (visibleReviewCounts(run).accepted === '?')
    return (
      <Chip tone="good" className="review-count-accepted">
        Accepted: <strong>?</strong>
      </Chip>
    );
  const changed = acceptedChangedText(run);
  if (changed) {
    // Later decisions changed the accepted set: show the current split.
    const current = acceptedSeverityForDisplay(run);
    const was = <small className="review-count-was"> (was {run.accepted})</small>;
    if (!current?.complete)
      return (
        <Chip tone="good" className="review-count-accepted" title={changed}>
          Accepted: <strong>{run.current_accepted}</strong>
          {was}
        </Chip>
      );
    return (
      <Chip tone="good" className="review-count-accepted" title={`${changed} · Major / Minor / Trivial`}>
        Accepted: <AcceptedSplit counts={current} />
        {was}
      </Chip>
    );
  }
  const captured = run.current_accepted === undefined ? <small className="review-count-was"> (captured)</small> : null;
  const counts = acceptedSeverityForDisplay(run);
  if (!counts?.complete)
    return (
      <Chip
        tone="good"
        className="review-count-accepted"
        title="Accepted severity breakdown unavailable for this retained record"
      >
        Accepted: <strong>{run.accepted}</strong>
        {captured}
      </Chip>
    );
  return (
    <Chip tone="good" className="review-count-accepted" title={`${run.accepted} accepted · Major / Minor / Trivial`}>
      Accepted: <AcceptedSplit counts={counts} />
      {captured}
    </Chip>
  );
}
function AcceptedSplit({ counts }: { counts: ReviewAcceptedSeverity }) {
  return (
    <>
      <strong>
        {counts.major}/{counts.minor}/{counts.trivial}
      </strong>
      {counts.unknown > 0 && (
        <>
          <DetailGap />
          {counts.unknown} severity unknown
        </>
      )}
    </>
  );
}
/** 340, 1.2k, 12k, 1.2M: rounded down, so a count never shows as more than it is. */
function shortCount(value: number): string {
  if (value < 1000) return String(value);
  const [scale, unit] = value < 1_000_000 ? [1000, 'k'] : [1_000_000, 'M'];
  const scaled = value / scale;
  return `${scaled < 10 ? Math.floor(scaled * 10) / 10 : Math.floor(scaled)}${unit}`;
}
const roundNames = { hosted: 'CodeRabbit Hosted', cli: 'CodeRabbit CLI', subagent: 'Subagent', manual: 'Manual' };
/** Which review of its PR this is: "CodeRabbit CLI #6". */
const reviewRoundName = (run: ReviewRunSummary, ordinal?: number) =>
  `${roundNames[run.channel]}${ordinal ? ` #${ordinal}` : ''}`;
/** When a review ran, how long it took and how much it read. */
function ReviewRunFacts({ run }: { run: ReviewRunSummary }) {
  const duration = reviewDuration(run);
  const age = reviewAge(run);
  return (
    <>
      {age ? <RelativeTime value={age.value} label={age.label} /> : <span title="Start time unknown">—</span>}
      {duration && (
        <>
          <DetailGap />
          <span className="review-history-duration">{duration}</span>
        </>
      )}
      {run.files !== undefined && (
        <>
          <DetailGap />
          <span className="review-history-files" title="File count retained for this exact review round">
            {run.files} {run.files === 1 ? 'file' : 'files'}
          </span>
        </>
      )}
      {run.lines && (
        <>
          <DetailGap />
          <span
            className="review-history-lines"
            title={`This round reviewed +${run.lines.additions.toLocaleString('en-US')} / −${run.lines.deletions.toLocaleString('en-US')} lines`}
          >
            +{shortCount(run.lines.additions)} −{shortCount(run.lines.deletions)}
          </span>
        </>
      )}
    </>
  );
}
export function ReviewHistoryRow({
  number,
  run,
  snapshot,
  head,
  ordinal,
}: {
  number: number;
  run: ReviewRunSummary;
  snapshot: string;
  head: string;
  ordinal?: number;
}) {
  const { home } = useWorkspace();
  const opens = opensRun(useVisitor(), run);
  const [open, setOpen] = useState(false);
  const round = reviewRoundName(run, ordinal);
  const partial = partialCLIResult(run);
  const findingsID = useId();
  const summary = (
    <>
      <span className={`review-history-kind review-history-kind-${run.channel}`}>{round}</span>
      <span className="review-history-age" id={`${findingsID}-summary`}>
        <span title={currentFixInventoryText(run)}>{reviewRunPillStatus(run)}</span>
        <DetailGap />
        <ReviewRunFacts run={run} />
      </span>
      <span className="review-history-counts" id={`${findingsID}-counts`}>
        <Chip className="review-count-found">
          Found: <strong>{run.found}</strong>
        </Chip>
        <ReviewAcceptedCounts run={run} />
        <Chip tone="due" className="review-count-routed">
          Routed: <strong>{visibleReviewCounts(run).routed}</strong>
        </Chip>
      </span>
    </>
  );
  return (
    <li className={`review-history-row review-history-row-${run.channel}`} data-run-id={run.id}>
      <div className="review-history-row-heading">
        {opens ? (
          <button
            className="review-history-toggle"
            type="button"
            aria-expanded={open}
            aria-controls={findingsID}
            aria-describedby={`${findingsID}-summary ${findingsID}-counts`}
            aria-label={`${open ? 'Hide' : 'Show'} findings for ${round}`}
            onClick={() => setOpen((value) => !value)}
          >
            <span className="review-history-disclosure" aria-hidden="true">
              {open ? '▾' : '▸'}
            </span>
            {summary}
          </button>
        ) : (
          <div className="review-history-toggle">{summary}</div>
        )}
        {opens && (
          <Link
            className="review-history-details-link"
            to={reviewLink(home, 'runs', run.id, snapshot)}
            aria-label={`Open ${round} run details`}
          >
            Run details ↗
          </Link>
        )}
      </div>
      <div className="review-history-flags">
        {partial ? (
          <span className="review-warning">
            Partial review
            <PartialPending count={run.retained_undecided} />
          </span>
        ) : (
          <>
            {run.outcome !== 'completed' && <span>{reviewLabel(run.outcome)}</span>}
            {!run.complete && <span className="review-warning">Incomplete record</span>}
            {!run.attributable && <span className="review-warning">Attribution unconfirmed</span>}
          </>
        )}
        {!head || !run.head_sha ? <span className="review-warning">Head association unknown</span> : null}
      </div>
      <div id={findingsID} hidden={!open}>
        {open && <InlineReviewFindings number={number} run={run} snapshot={snapshot} />}
      </div>
    </li>
  );
}
// The archive supplies newest-first, snapshot-bound chronological pages. Reversing
// the loaded prefix displays oldest-to-newest without re-sorting partial pages.
export function ReviewHistoryGroups({
  number,
  runs,
  snapshot,
  head,
  loading,
  failed,
  initialFailure,
  channelTotals,
}: {
  number: number;
  runs: ReviewRunSummary[];
  snapshot: string;
  head: string;
  partial: boolean;
  loading: boolean;
  failed: boolean;
  initialFailure?: string;
  channelTotals: ReviewRunCounts;
}) {
  const remaining = { ...channelTotals };
  const rows = runs
    .map((run) => ({ run, ordinal: run.outcome === 'completed' ? remaining[run.channel]-- : undefined }))
    .reverse();
  const total = Object.values(channelTotals).reduce((a, b) => a + b, 0);
  const unavailable = !loading && rows.length === 0 && (failed || total > 0);
  const announcement = loading
    ? 'Loading retained rounds'
    : unavailable
      ? ['Round history could not be loaded.', initialFailure].filter(Boolean).join(' ')
      : '';
  return (
    <div className="review-timeline">
      <p role="status" className={unavailable ? 'empty-line' : 'visually-hidden'}>
        {announcement}
      </p>
      {loading && (
        <div aria-hidden="true">
          <PageSkeleton rows={3} label="Loading retained rounds" />
        </div>
      )}
      {!loading && rows.length > 0 && (
        <ul className="review-history-run-list">
          {rows.map(({ run, ordinal }) => (
            <ReviewHistoryRow
              key={run.id}
              number={number}
              run={run}
              snapshot={snapshot}
              head={head}
              ordinal={ordinal !== undefined && ordinal > 0 ? ordinal : undefined}
            />
          ))}
        </ul>
      )}
    </div>
  );
}
// This optional detail-page context reads retained facts once; it never starts
// a provider refresh and stays absent when readiness or applicability is unknown.
export function ReviewGitHubThreads({
  pull,
  snapshot,
  nextReviews,
}: {
  pull: ReviewPullSummary;
  snapshot: string;
  nextReviews?: NextReviews;
}) {
  const { session, key, fail } = useWorkspace();
  const enabled =
    !!nextReviews?.configured &&
    nextReviews.project_id === session.project.id &&
    nextReviews.snapshot_id === snapshot &&
    nextReviews.queue.includes(pull.number) &&
    nextReviews.repository_id === session.project.github_repository_id;
  const query = useQuery({
    queryKey: [
      ...key,
      'reviews',
      'current',
      'source-readiness',
      pull.number,
      snapshot,
      pull.head_sha,
      pull.base_sha,
      pull.base_ref,
      nextReviews?.configuration_revision,
    ],
    queryFn: ({ signal }) => session.api.reviewSourceReadiness(pull.number, signalFor(session, signal)),
    enabled,
    staleTime: Infinity,
    retry: retryOverloaded,
    refetchOnWindowFocus: false,
  });
  useEffect(() => {
    if (terminal(query.error)) fail(query.error);
  }, [query.error, fail]);
  const context = query.error
    ? undefined
    : githubThreadContext(query.data, session.project, pull, snapshot, nextReviews);
  return context ? (
    <a href={context.url} target="_blank" rel="noreferrer noopener" title={context.title}>
      {context.count} unresolved GitHub {context.count === 1 ? 'thread' : 'threads'} ↗
    </a>
  ) : null;
}
export function ReviewRoundHistory({
  number,
  snapshot,
  head,
  channelTotals: latestTotals,
  expected: latestExpected,
  levelledOff,
  context,
}: {
  number: number;
  snapshot: string;
  head: string;
  expected: number;
  channelTotals: ReviewRunCounts;
  levelledOff?: ReviewLevelledOffChannels;
  context?: ReactNode;
}) {
  const { key, fail } = useWorkspace();
  const visitor = useVisitor();
  const archive = useReviewArchive<ReviewRunSummary>(
    'runs',
    number,
    snapshot,
    latestExpected,
    undefined,
    25,
    'timeline',
  );
  const channelTotals =
    useRetainedRead(
      JSON.stringify([key, number, 'timeline-counts']),
      archive.snapshot === snapshot ? latestTotals : undefined,
    ) ?? latestTotals;
  const expected = archive.expected;
  const countChanged = !archive.hasMore && archive.items.length > 0 && archive.items.length !== expected;
  const terminalError = terminal(archive.error);
  const initialError = !terminalError && archive.items.length === 0 ? archive.error : undefined;
  useEffect(() => {
    if (initialError) fail(initialError);
  }, [initialError, fail]);
  if (terminalError)
    return (
      <ReadState error={archive.error} loading={false} empty={false}>
        {null}
      </ReadState>
    );
  return (
    <section className="panel review-history review-round-history" aria-label={`PR #${number} review rounds`}>
      <div className="section-heading">
        <h3>Review rounds</h3>
        <span className="small-label">{archive.snapshot === snapshot && context}</span>
      </div>
      {!!archive.error && !initialError && (
        <ReadState error={archive.error} loading={false} empty={false}>
          {null}
        </ReadState>
      )}
      {!archive.loading && (
        <ReviewScoreGraphs
          runs={archive.items}
          channelTotals={channelTotals}
          partial={archive.hasMore}
          levelledOff={levelledOff}
          findings={(run) =>
            opensRun(visitor, run) && <InlineReviewFindings number={number} run={run} snapshot={archive.snapshot} />
          }
        />
      )}
      <div className="review-timeline-continuation">
        <span>
          {(archive.hasMore || countChanged) && `${archive.items.length} of `}
          {expected} {expected === 1 ? 'round' : 'rounds'}
          {countChanged && ' · History count changed; refresh to reload.'}
        </span>
        {archive.hasMore && (
          <button type="button" disabled={archive.busy} onClick={archive.more}>
            Load earlier rounds
          </button>
        )}
      </div>
      <ReviewHistoryGroups
        number={number}
        runs={archive.items}
        snapshot={archive.snapshot}
        head={head}
        partial={archive.hasMore}
        loading={archive.loading}
        failed={!!archive.error}
        initialFailure={initialError ? errorText(initialError) : undefined}
        channelTotals={channelTotals}
      />
      {archive.retryFirst && <TryAgain disabled={archive.busy} onClick={archive.retryFirst} />}
    </section>
  );
}

export function ReviewFindingView({ finding, id }: { finding: ReviewFinding; id?: string }) {
  return <CompactReviewFinding finding={finding} id={id} />;
}

function ReviewCoverageLimits({ limits }: { limits: string[] }) {
  return limits.length ? (
    <section className="panel review-coverage">
      <h3>Source coverage limitations</h3>
      <ul>
        {limits.map((limit, index) => (
          <li key={index}>{limit}</li>
        ))}
      </ul>
    </section>
  ) : null;
}
function CapturedComparisonAssessment({ evidenceId }: { evidenceId: string }) {
  const [open, setOpen] = useState(false);
  const { key } = useWorkspace();
  const queryClient = useQueryClient();
  const assessmentKey = [...key, 'reviews', 'policy-assessment', evidenceId];
  function close() {
    void queryClient.cancelQueries({ queryKey: assessmentKey, exact: true });
    setOpen(false);
  }
  return (
    <section className="panel review-assessment" aria-label="PR review policy assessment">
      <div className="section-heading">
        <div>
          <h3>PR review policy</h3>
          <p>Current project requirements and completed PR review progress.</p>
        </div>
        <button type="button" aria-expanded={open} onClick={() => (open ? close() : setOpen(true))}>
          {open ? 'Close assessment' : 'Assess review policy'}
        </button>
      </div>
      {open && <CapturedComparisonResult evidenceId={evidenceId} />}
    </section>
  );
}
export function CapturedComparisonRefusal({ code }: { code: 'review_held' | 'review_capacity' }) {
  return (
    <div className="notice" role="alert">
      {code === 'review_held'
        ? 'The project repository no longer matches this captured comparison. Ask an administrator to verify the repository binding.'
        : 'This assessment exceeds the supported review-history capacity. Ask an operator to address the retained history limit.'}
    </div>
  );
}
export function CapturedComparisonResult({ evidenceId }: { evidenceId: string }) {
  const { session, key } = useWorkspace();
  // Unmounting consumes the request signal and removes this query immediately.
  // Every explicit reopen reads current policy, rather than showing cached proof.
  const query = useQuery({
    queryKey: [...key, 'reviews', 'policy-assessment', evidenceId],
    queryFn: ({ signal }) => session.api.reviewPolicyAssessment(evidenceId, signalFor(session, signal)),
    staleTime: Infinity,
    gcTime: 0,
    refetchOnMount: 'always',
  });
  // Durable refusals need operator action. Authorization and cancellation keep
  // their existing ReadState/session handling, independent of the refusal code.
  if (
    query.error instanceof ApiError &&
    !terminal(query.error) &&
    (query.error.code === 'review_held' || query.error.code === 'review_capacity')
  )
    return <CapturedComparisonRefusal code={query.error.code} />;
  const value = query.data;
  return (
    <ReadState read={query} error={query.error} loading={query.isPending} empty={false}>
      {value && (
        <div className="review-assessment-result">
          {query.isFetching && <p role="status">Refreshing assessment…</p>}
          <dl className="review-ref-grid">
            <div>
              <dt>Assessment state</dt>
              <dd>
                <span className="badge neutral">{reviewLabel(value.state)}</span>
              </dd>
            </div>
            <div>
              <dt>Policy revision</dt>
              <dd>{value.policy_revision}</dd>
            </div>
            <div>
              <dt>Captured target</dt>
              <dd>
                PR #{value.anchor.pull_number}
                <code>{value.anchor.candidate_sha}</code>
              </dd>
            </div>
            <div>
              <dt>Captured source observed</dt>
              <dd>
                <RelativeTime value={value.anchor.observed_at} />
              </dd>
            </div>
            <div>
              <dt>Captured comparison base</dt>
              <dd>
                <code>{value.anchor.base_sha}</code>
              </dd>
            </div>
            <div>
              <dt>Policy evaluated</dt>
              <dd>
                <RelativeTime value={value.evaluated_at} />
              </dd>
            </div>
          </dl>
          {value.incoming_routes_capacity && (
            <p className="notice">Incoming route inspection reached its supported capacity; policy remains held.</p>
          )}
          {(value.incoming_routes_pending ?? 0) > 0 && (
            <p className="notice">
              {value.incoming_routes_pending} incoming routed finding obligation(s) remain pending.
            </p>
          )}
          {(value.source_obligations_pending ?? 0) > 0 && (
            <p className="notice">{value.source_obligations_pending} carried source obligation(s) remain pending.</p>
          )}
          {value.state === 'unconfigured' ? (
            <p className="notice">Project review requirements are unconfigured.</p>
          ) : (
            <div className="review-assessment-channels">
              {value.channels.map((channel) => (
                <section
                  key={channel.channel}
                  aria-label={`${channel.channel === 'hosted' ? 'Hosted' : 'CLI'} assessment`}
                >
                  <h4>{channel.channel === 'hosted' ? 'Hosted' : 'CLI'}</h4>
                  <dl>
                    <div>
                      <dt>Review credit earned</dt>
                      <dd>{channel.covered ? 'Yes' : 'No'}</dd>
                    </div>
                    <div>
                      <dt>Pending</dt>
                      <dd>{channel.pending ? 'Yes' : 'No'}</dd>
                    </div>
                    {channel.rounds_configured && (
                      <div>
                        <dt>Review rounds</dt>
                        <dd>{channel.rounds_complete ? 'Finished' : 'More required'}</dd>
                      </div>
                    )}
                  </dl>
                </section>
              ))}
            </div>
          )}
          <p className="item-meta">
            Completed review progress survives later Git changes. This does not refresh GitHub, assess CI or declare
            merge readiness.
          </p>
        </div>
      )}
    </ReadState>
  );
}
export function startedAheadText(pulls: number[]): string {
  const names = new Intl.ListFormat('en', { type: 'conjunction' }).format(pulls.map((number) => `#${number}`));
  return `This review started before ${names}, ahead of it in the queue. ${
    pulls.length === 1 ? 'That PR' : 'Those PRs'
  } could not be checked within two minutes, so the free review slot went to this one.`;
}
/** What to doubt about a review, before its result is read. */
function ReviewRunWarnings({ run, headUnknown }: { run: ReviewRunSummary; headUnknown: boolean }) {
  const partial = partialCLIResult(run);
  const missing = !run.complete || !run.attributable;
  if (!missing && run.outcome === 'completed' && !run.missing_findings && !headUnknown && !run.coverage_limits.length)
    return null;
  return (
    <div className="review-run-warnings" role="note" aria-label="Review warnings">
      {partial ? (
        <strong>
          Partial review
          <PartialPending count={run.retained_undecided} />
        </strong>
      ) : (
        <>
          {run.outcome !== 'completed' && <strong>{reviewLabel(run.outcome)}</strong>}
          {!run.complete && <strong>Incomplete record</strong>}
          {!run.attributable && <strong>Attribution unconfirmed</strong>}
        </>
      )}
      {missing && <p>This run has incomplete or unattributed source evidence. Counts are historical observations.</p>}
      {run.missing_findings && <p>Some CodeRabbit findings could not be read.</p>}
      {headUnknown && <p>Head association is unknown.</p>}
      {run.coverage_limits.map((limit, index) => (
        <p key={index}>{limit}</p>
      ))}
    </div>
  );
}
const runTone = (status: string): Tone =>
  ['Finished', 'Reviewed'].includes(status)
    ? 'good'
    : ['Incomplete', 'Status unknown'].includes(status)
      ? 'bad'
      : 'due';
/** Which review this was, how it ended and what it found, above its findings. */
function ReviewRunHeading({
  value,
  title,
  headUnknown,
  head,
}: {
  head?: string;
  value: ReviewRunDetail;
  title?: string;
  headUnknown: boolean;
}) {
  const { home } = useWorkspace();
  const run = partialCLIResult(value.run)
    ? {
        ...value.run,
        retained_undecided: value.findings.filter((finding) => finding.disposition === 'unadjudicated').length,
      }
    : value.run;
  const status = reviewRunPillStatus(run);
  const { accepted, routed } = visibleReviewCounts(run);
  const changed = accepted === '?' ? undefined : acceptedChangedText(run);
  const severities = new Map<string, number>();
  for (const { finding } of findingsInReadingOrder(value.findings)) {
    const name = severityLabels[finding.display_severity ?? finding.severity];
    severities.set(name, (severities.get(name) ?? 0) + 1);
  }
  return (
    <header className="review-run-heading">
      <ReviewRunWarnings run={run} headUnknown={headUnknown} />
      {run.channel === 'hosted' && run.outcome === 'completed' && head && run.head_sha && head !== run.head_sha && (
        <p role="note">
          Hosted reviewed {run.head_sha.slice(0, 8)}. This PR is at {head.slice(0, 8)}. If the changes differ, another
          review may be needed.
        </p>
      )}
      <div className="review-run-title">
        <h2>{reviewRoundName(run, value.round)}</h2>
        <Chip tone={runTone(status)} large className="review-run-status" title={currentFixInventoryText(run)}>
          {status}
        </Chip>
      </div>
      <p className="review-run-pull">
        <Link to={reviewLink(home, 'pulls', value.pull_number, value.snapshot_id)}>
          #{value.pull_number} {title}
        </Link>
      </p>
      <p className="review-run-facts">
        <ReviewRunFacts run={run} />
      </p>
      {run.found > 0 && (
        <>
          <p className="review-run-tally">
            <span>
              Found: <strong>{run.found}</strong>
            </span>
            <DetailGap />
            <span title={changed}>
              Accepted: <strong>{accepted}</strong>
              {changed && ` (was ${run.accepted})`}
            </span>
            <DetailGap />
            <span>
              Fixed: <strong>{run.fixed}</strong>
            </span>
            <DetailGap />
            <span>
              Routed: <strong>{routed}</strong>
            </span>
          </p>
          <div className="review-run-severities">
            {[...severities].map(([name, count]) => (
              <Chip
                key={name}
                large
                tone={name.startsWith('Major') ? 'bad' : name.startsWith('Minor') ? 'due' : 'plain'}
              >
                {name}: <strong>{count}</strong>
              </Chip>
            ))}
          </div>
        </>
      )}
    </header>
  );
}
/** Where the record came from: what a person needs only when something looks wrong. */
function ReviewRunRecord({ value, head }: { value: ReviewRunDetail; head?: string }) {
  const { run } = value;
  const start = reviewStart(run);
  const facts: [string, ReactNode][] = [
    ['Reviewer', run.reviewer || 'Reviewer unknown'],
    ['Scope', run.scope],
    [start?.label ?? 'Started', start ? time(start.value) : 'Unknown'],
    [reviewEndLabel(run), run.finished_at ? time(run.finished_at) : 'Unknown'],
    ['Run head', <code>{run.head_sha || 'Unknown'}</code>],
    ['Observed PR head', <code>{head || 'Unknown'}</code>],
    ['Original run source', run.source],
    ['Source', value.source],
    ['Snapshot origin timestamp', time(value.observed_at)],
    ['Recorded', time(value.recorded_at)],
    [
      'Snapshot',
      <>
        <code>{value.snapshot_id}</code>
        <DetailGap />
        revision {value.revision}
      </>,
    ],
  ];
  return (
    <details className="review-guide fold review-run-record">
      <summary onClick={notifyReadingNavigation}>Run details</summary>
      {run.channel === 'hosted' && run.outcome === 'completed' && head && head === run.head_sha && (
        <p>If retargeting changed which files or lines this PR affects, it may need another review.</p>
      )}
      {!!value.started_ahead_of?.length && <p>{startedAheadText(value.started_ahead_of)}</p>}
      <dl>
        {facts.map(([name, fact]) => (
          <div key={name}>
            <dt>{name}</dt>
            <dd>{fact}</dd>
          </div>
        ))}
      </dl>
      {run.source === 'native-executor' && /^review_evidence_[a-f0-9]{32}$/u.test(run.source_run_id) && (
        <CapturedComparisonAssessment key={run.source_run_id} evidenceId={run.source_run_id} />
      )}
    </details>
  );
}
export function ReviewRunView() {
  const { runId = '' } = useParams();
  const snapshot = useReviewSnapshot();
  const { session, key, home } = useWorkspace();
  const query = useQuery({
    queryKey: reviewSnapshotKey(key, snapshot, 'run', runId),
    queryFn: ({ signal }) => session.api.reviewRun(runId, snapshot, signalFor(session, signal)),
    staleTime: Infinity,
  });
  const value = query.data;
  const location = useLocation();
  const findingLink = value ? resolveFindingLink(location.hash, value.findings) : undefined;
  const targetID = findingLink?.id;
  const findingNavigation = JSON.stringify([key, location.key, runId, location.hash]);
  const findingScroll = useRef({ navigation: '', scrolled: false });
  useEffect(() => {
    scrollFindingNavigation(
      findingScroll.current,
      findingNavigation,
      targetID,
      (id) => document.getElementById(id),
      scrollToReadingTarget,
    );
  }, [findingNavigation, targetID, value?.snapshot_id, query.error, query.isPending]);
  const pull = useQuery({
    queryKey: reviewSnapshotKey(key, value?.snapshot_id ?? snapshot, 'pull', value?.pull_number ?? 'unknown'),
    queryFn: ({ signal }) => session.api.reviewPull(value!.pull_number, value!.snapshot_id, signalFor(session, signal)),
    enabled: !!value,
    staleTime: Infinity,
  });
  return (
    <>
      <Link
        className="back-link review-run-back"
        to={value ? reviewLink(home, 'pulls', value.pull_number, value.snapshot_id) : `${home}/reviews`}
      >
        ← {value ? `PR #${value.pull_number} history` : 'Review queue'}
      </Link>
      <ReadState read={query} error={query.error} loading={query.isPending} empty={false}>
        {value && (
          <>
            <section className="panel review-findings">
              <ReviewRunHeading
                value={value}
                title={pull.data?.pull.title}
                head={pull.data?.pull.head_sha}
                headUnknown={!pull.isPending && !pull.error && (!value.run.head_sha || !pull.data?.pull.head_sha)}
              />
              <h3 className="visually-hidden">Findings</h3>
              <ReadState read={pull} error={pull.error} loading={false} empty={false}>
                {null}
              </ReadState>
              {findingLink?.missing && (
                <p className="notice" role="status">
                  This finding is no longer available in this review run.
                </p>
              )}
              {value.findings.length ? (
                <ul>
                  {findingsInReadingOrder(value.findings).map(({ finding }) => (
                    <ReviewFindingView
                      key={finding.source_finding_id}
                      finding={finding}
                      id={findingSourceAnchor(finding.source_finding_id)}
                    />
                  ))}
                </ul>
              ) : (
                <p className="empty">
                  No findings recorded for this run.{!value.run.complete ? ' The source record is incomplete.' : ''}
                </p>
              )}
            </section>
            {!session.visitor && <ReviewRunRecord value={value} head={pull.data?.pull.head_sha} />}
          </>
        )}
      </ReadState>
    </>
  );
}
