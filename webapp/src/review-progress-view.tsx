import { useEffect, useLayoutEffect, useMemo, useRef, type ReactNode } from 'react';
import { useQuery } from '@tanstack/react-query';
import { signalFor, useWorkspace, type Session } from './workspace';
import {
  roundProgressAllowance,
  reviewLaneWork,
  roundProgressStopDetail,
  roundProgressStopReason,
  type ReviewProgress,
  type ReviewProgressItem,
  type ReviewRoundProgress,
} from './review-progress';
import { ReviewLaneDetailsBadge } from './review-attempt-badge';
import { DetailParts } from './detail-separator';
import type { ReviewPullSummary } from './types';
import { recoverOverloaded } from './read-retry';

type ReviewProgressPull = Pick<ReviewPullSummary, 'number' | 'head_sha' | 'base_sha' | 'base_ref'>;

export function reviewProgressQuery(session: Session, key: readonly string[], pulls: readonly ReviewProgressPull[]) {
  // Share the hero and queue read for the same comparisons. A new source
  // comparison must not show cached closure or wait details while it loads.
  const comparisons = pulls
    .map(({ number, head_sha, base_sha, base_ref }) => [number, head_sha, base_sha, base_ref] as const)
    .sort((left, right) => left[0] - right[0]);
  const selected = comparisons.map(([number]) => number);
  return {
    queryKey: [...key, 'reviews', 'current', 'round-progress', comparisons],
    queryFn: async ({ signal }: { signal: AbortSignal }) => {
      const current = signalFor(session, signal);
      const first = await session.api.reviewProgress(selected.slice(0, 100), current);
      const items = [...first.items];
      // One read takes at most 100 PRs. The earliest evaluation time stands for all of them.
      for (let from = 100; from < selected.length; from += 100)
        items.push(...(await session.api.reviewProgress(selected.slice(from, from + 100), current)).items);
      return { ...first, items };
    },
    enabled: selected.length > 0,
    staleTime: Infinity,
    // Live events refresh this read. After a failed one nothing else may, so
    // keep trying; the last known status stays on screen meanwhile.
    refetchInterval: (query: { state: { status: string; error?: unknown } }) =>
      recoverOverloaded(query) || (query.state.status === 'error' ? 30_000 : false),
  };
}

type RetainedProgress = {
  scope: string;
  project_id: string;
  items: Map<number, { comparison: string; item: ReviewProgressItem; evaluated_at: string }>;
};

const comparisonOf = ({ head_sha, base_sha, base_ref }: ReviewProgressPull) =>
  JSON.stringify([head_sha, base_sha, base_ref]);

// Progress responses carry validated UTC RFC3339 timestamps. Pad the
// fractional part so whole seconds and sub-millisecond evaluations sort exactly.
function evaluationOrder(value: string): string {
  const [seconds, fraction = ''] = value.slice(0, -1).split('.');
  return seconds + '.' + fraction.padEnd(9, '0');
}

export function rememberReviewProgress(
  scope: string,
  pulls: readonly ReviewProgressPull[],
  data: ReviewProgress,
  previous: RetainedProgress | undefined,
): RetainedProgress {
  const comparisons = new Map(pulls.map((pull) => [pull.number, comparisonOf(pull)]));
  const items = previous?.scope === scope ? new Map(previous.items) : new Map();
  for (const item of data.items) {
    const comparison = comparisons.get(item.pull_number);
    if (comparison) items.set(item.pull_number, { comparison, item, evaluated_at: data.evaluated_at });
  }
  return { scope, project_id: data.project_id, items };
}

// While a changed page or one changed head loads, keep each PR's last progress
// whose own source comparison is unchanged. A PR whose comparison changed shows
// nothing until its fresh read lands; it never shows another head's closure.
export function retainedReviewProgress(
  scope: string,
  pulls: readonly ReviewProgressPull[],
  current: ReviewProgress | undefined,
  previous: RetainedProgress | undefined,
): ReviewProgress | undefined {
  const hold = (value: ReviewProgress) =>
    value.hosted_lane_hold || value.hosted_cooldown_until
      ? {
          ...value,
          items: value.items.map((item) => ({
            ...item,
            ...(value.hosted_lane_hold ? { hostedLaneHold: value.hosted_lane_hold } : {}),
            ...(value.hosted_cooldown_until ? { hostedCooldownUntil: value.hosted_cooldown_until } : {}),
            ...(value.hosted_cooldown_chat_limit ? { hostedCooldownChatLimit: true } : {}),
          })),
        }
      : value;
  if (current) return hold(current);
  if (previous?.scope !== scope) return undefined;
  const items: ReviewProgressItem[] = [];
  let oldest: string | undefined;
  for (const pull of pulls) {
    const kept = previous.items.get(pull.number);
    if (!kept || kept.comparison !== comparisonOf(pull)) continue;
    items.push(kept.item);
    if (oldest === undefined || evaluationOrder(kept.evaluated_at) < evaluationOrder(oldest))
      oldest = kept.evaluated_at;
  }
  return oldest === undefined ? undefined : { project_id: previous.project_id, evaluated_at: oldest, items };
}

export function useReviewProgress(pulls: readonly ReviewProgressPull[]) {
  const { session, key, fail } = useWorkspace();
  const options = reviewProgressQuery(session, key, pulls);
  const query = useQuery(options);
  useEffect(() => {
    if (query.error) fail(query.error);
  }, [query.error, fail]);
  const scope = JSON.stringify(key);
  const retained = useRef<RetainedProgress | undefined>(undefined);
  const data = useMemo(
    () => (options.enabled ? retainedReviewProgress(scope, pulls, query.data, retained.current) : undefined),
    // pulls is read through the query key, which lists every comparison.
    [scope, JSON.stringify(options.queryKey), query.data, options.enabled],
  );
  useLayoutEffect(() => {
    if (!query.data || !data) return;
    retained.current = rememberReviewProgress(scope, pulls, data, retained.current);
  }, [scope, query.data, data]);
  return { ...query, data };
}
export type ReviewLaneTone = 'ok' | 'working' | 'waiting' | 'blocked' | 'muted';

function laneSummary(
  value: ReviewRoundProgress,
  queued: boolean,
  started: boolean,
  showingFixes: boolean,
  showingAdjudication: boolean,
) {
  const work = reviewLaneWork(value);
  const stopReason = roundProgressStopReason(value);
  const allowance = roundProgressAllowance(value);
  // With fixes due on line 1, a stopped lane leads line 2 with its count
  // ("No more reviews") instead of the stop reason. The wording itself comes
  // only from roundProgressAllowance.
  const lead = showingFixes
    ? stopReason
      ? work.pending > 0
        ? `No more after ${work.pending > 1 ? 'these' : 'this'}`
        : 'No more reviews'
      : allowance
    : (stopReason ?? allowance);
  const queuedNext = !!value.place && work.pending <= 1;
  const held = queuedNext ? ' and 1 queued' : work.pending > 0 ? ` and ${work.pending} pending` : '';
  const beyond = queuedNext
    ? ' "After this" counts beyond the queued review.'
    : work.pending > 0
      ? ' "After this" counts beyond the rounds pending.'
      : '';
  const leadDetail = stopReason
    ? roundProgressStopDetail(value)
    : value.maximum_unbounded
      ? `${value.used} rounds used${held}; no maximum is set.${beyond}`
      : `${value.used} of ${value.maximum} rounds used${held}${value.minimum ? `, at least ${value.minimum} required` : ''}.${beyond}`;
  const rest: { text: string; detail?: string }[] = [];
  // Like the allowance, the streak shows only when it can still complete:
  // the rounds left, pending ones included, cover the clean results it needs.
  const streakReachable =
    value.maximum_unbounded || value.dry >= value.taper || value.maximum - value.used >= value.taper - value.dry;
  if (!stopReason && streakReachable)
    rest.push({
      text: value.dry >= value.taper ? 'Clean streak target met' : `Clean streak ${value.dry}/${value.taper}`,
      detail: `${value.dry} ${value.dry === 1 ? 'review' : 'reviews'} in a row with no accepted findings. This can end reviews once the minimum is met.`,
    });
  let awaitingResult: { text: string } | undefined;
  if (work.execution !== undefined && work.decisions !== undefined) {
    // A wait is named beside the lane's status, except on a closed lane.
    if (!queued && (!value.wait || value.closed) && work.execution > 0) {
      // queued_since names a request that no attempt has taken yet.
      const unstarted = work.unstarted && !started;
      awaitingResult = { text: `${work.execution} ${unstarted ? 'queued' : 'awaiting review result'}` };
      rest.push(awaitingResult);
    }
    if (!showingAdjudication && work.decisions > 0) rest.push({ text: `${work.decisions} awaiting adjudication` });
  } else if (!queued && !value.wait && work.pending > 0) rest.push({ text: `${work.pending} review pending` });
  // A met limit reads as done; a manual close is idle.
  return { stopped: !!stopReason && work.stop !== 'closed', lead, leadDetail, rest, awaitingResult };
}

export type ReviewProgressViewProps = {
  highlight?: string;
  /** The previous head's box, kept dimmed until this head's progress loads. */
  stale?: boolean;
  value?: ReviewRoundProgress;
  queued?: boolean;
  /** A review has started, so pending ones are not all still queued. */
  started?: boolean;
  status?: ReactNode;
  tone?: ReviewLaneTone;
  history?: string;
  fixesDue?: number;
  /** The status names fixes from an earlier commit's review, without a count. */
  earlierFixes?: boolean;
  adjudication?: string;
  /** Queue and wait details that follow the round allowance on line 2. */
  after?: { text: string; detail: string }[];
};
/**
 * One lane state box: line 1 is the lane status, line 2 the round summary.
 * Both come from the same retained progress, so a stopped lane can never say
 * it has reviews left. Every line opens its detail on hover, focus or tap.
 */
export function ReviewProgressView({
  highlight = '',
  value,
  queued = false,
  started = false,
  status,
  tone,
  history,
  fixesDue,
  earlierFixes = false,
  adjudication,
  after = [],
  stale = false,
}: ReviewProgressViewProps) {
  const showingFixes = fixesDue !== undefined && fixesDue > 0;
  const explicitStatus = adjudication ? (
    <span>{adjudication}</span>
  ) : showingFixes ? (
    <span>
      {fixesDue} {fixesDue === 1 ? 'fix' : 'fixes'} due
    </span>
  ) : (
    status
  );
  const summary = value?.configured
    ? laneSummary(value, queued, started, showingFixes || earlierFixes, !!adjudication)
    : undefined;
  const promoted = !explicitStatus ? summary?.awaitingResult : undefined;
  const currentStatus = explicitStatus || (promoted && <span>{promoted.text}</span>);
  if (!summary && !currentStatus) return null;
  const channel = value?.channel ?? 'lane';
  const line2 = summary
    ? currentStatus
      ? [
          { text: summary.lead, detail: summary.leadDetail },
          ...after,
          ...summary.rest.filter((part) => part !== promoted),
        ]
      : [...after, ...summary.rest]
    : after;
  // The old stop detail sits with line 1 when line 1 is the round summary.
  const details = [...line2.map((part) => part.detail), currentStatus ? history : undefined].filter(Boolean);
  const resolvedTone = tone ?? (summary?.stopped ? 'ok' : 'muted');
  return (
    <div
      className={`review-current-progress review-lane-state review-lane-state-${resolvedTone}${stale ? ' review-lane-state-stale' : ''}${highlight}`}
      aria-busy={stale || undefined}
      aria-label={value?.configured ? `Current ${value.channel} round limits` : undefined}
    >
      <span className="review-lane-state-label review-progress-state">
        {currentStatus ??
          (summary && (
            <ReviewLaneDetailsBadge channel={channel} text={summary.lead}>
              <span>{[summary.leadDetail, history].filter(Boolean).join(' ')}</span>
            </ReviewLaneDetailsBadge>
          ))}
      </span>
      {line2.length > 0 &&
        (details.length > 0 ? (
          <span className="review-lane-state-summary">
            <ReviewLaneDetailsBadge channel={channel} text={line2.map((part) => part.text).join(' · ')}>
              {details.map((detail) => (
                <span key={detail}>{detail}</span>
              ))}
            </ReviewLaneDetailsBadge>
          </span>
        ) : (
          <span className="review-lane-state-summary">
            <DetailParts text={line2.map((part) => part.text).join(' · ')} />
          </span>
        ))}
    </div>
  );
}
