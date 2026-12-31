import { useCallback, useId, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link } from 'react-router';
import { ApiError } from './api';
import { terminalBrowserSession } from './browser-session';
import { ReadState, signalFor, useWorkspace } from './workspace';
import { ReviewArchiveMore, useReviewArchive } from './review-archive-view';
import type { ReviewArchivePage } from './review-archive';
import { CompactReviewFinding } from './review-finding-display';
import { retainedReviewDuration, matchesRetainedRunRow } from './review-history-identity';
import { RelativeTime } from './relative-time';
import { acceptedSeverityForDisplay, ReviewScoreGraphs } from './review-score-graphs';
import type { ReviewAcceptedSeverity, ReviewFinding, ReviewRunSummary, ReviewRunCounts } from './types';
import './review-history.css';

function terminal(error: unknown): boolean {
  return error instanceof ApiError && terminalBrowserSession(error);
}
function reviewLink(home: string, kind: 'runs', id: string, snapshot: string): string {
  return home + '/reviews/' + kind + '/' + encodeURIComponent(id) + '?' + new URLSearchParams({ snapshot });
}
function reviewLabel(value: string): string {
  return value.replaceAll('_', ' ');
}
function reviewAge(run: ReviewRunSummary): { value: string; label: string } | undefined {
  const value = run.started_at || run.finished_at;
  return value ? { value, label: run.started_at ? 'Started' : 'Finished' } : undefined;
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
function partialPendingText(count?: number): string {
  return count === undefined
    ? ' · Adjudication status unknown'
    : count > 0
      ? ' · ' + count + ' undecided · Needs adjudication'
      : '';
}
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
  return run.current_pending_fixes === undefined
    ? 'Reviewed'
    : run.current_pending_fixes > 0
      ? 'Fixes pending'
      : 'Finished';
}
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
    retry: false,
  });
  const value = query.data;
  return (
    <div className="review-history-findings">
      <ReadState error={query.error} loading={query.isPending} empty={false}>
        {value && (
          <>
            <ReviewCoverageLimits limits={value.run.coverage_limits} />
            {value.findings.length ? (
              <ul>
                {value.findings.map((finding) => (
                  <ReviewFindingView key={finding.source_finding_id} finding={finding} />
                ))}
              </ul>
            ) : (
              <p className="review-empty">
                {value.run.found === 0
                  ? 'No findings reported for this run.'
                  : 'No findings recorded in this source snapshot.'}
                {!value.run.complete && ' The source record is incomplete.'}
              </p>
            )}
          </>
        )}
      </ReadState>
      {!!query.error && !terminal(query.error) && (
        <button
          type="button"
          onClick={() => {
            void query.refetch();
          }}
          disabled={query.isFetching}
        >
          Retry findings
        </button>
      )}
    </div>
  );
}
export const reviewDuration = retainedReviewDuration;
export function ReviewAcceptedCounts({ run }: { run: ReviewRunSummary }) {
  if (visibleReviewCounts(run).accepted === '?')
    return (
      <span className="review-count review-count-accepted">
        Accepted: <strong>?</strong>
      </span>
    );
  const changed = acceptedChangedText(run);
  if (changed) {
    // Later decisions changed the accepted set: show the current split.
    const current = acceptedSeverityForDisplay(run);
    const was = <small className="review-count-was"> (was {run.accepted})</small>;
    if (!current?.complete)
      return (
        <span className="review-count review-count-accepted" title={changed}>
          Accepted: <strong>{run.current_accepted}</strong>
          {was}
        </span>
      );
    return (
      <span className="review-count review-count-accepted" title={`${changed} · Major / Minor / Trivial`}>
        Accepted: <AcceptedSplit counts={current} />
        {was}
      </span>
    );
  }
  const captured = run.current_accepted === undefined ? <small className="review-count-was"> (captured)</small> : null;
  const counts = acceptedSeverityForDisplay(run);
  if (!counts?.complete)
    return (
      <span
        className="review-count review-count-accepted"
        title="Accepted severity breakdown unavailable for this retained record"
      >
        Accepted: <strong>{run.accepted}</strong>
        {captured}
      </span>
    );
  return (
    <span className="review-count review-count-accepted" title={`${run.accepted} accepted · Major / Minor / Trivial`}>
      Accepted: <AcceptedSplit counts={counts} />
      {captured}
    </span>
  );
}
function AcceptedSplit({ counts }: { counts: ReviewAcceptedSeverity }) {
  return (
    <>
      <strong>
        {counts.major}/{counts.minor}/{counts.trivial}
      </strong>
      {counts.critical > 0 && <> · {counts.critical} Critical</>}
      {counts.unknown > 0 && <> · {counts.unknown} severity unknown</>}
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
  const [open, setOpen] = useState(false);
  const title =
    run.channel === 'hosted'
      ? 'CodeRabbit Hosted'
      : run.channel === 'cli'
        ? 'CodeRabbit CLI'
        : run.channel === 'subagent'
          ? 'Subagent'
          : 'Manual';
  const round = `${title}${ordinal ? ` #${ordinal}` : ''}`;
  const duration = reviewDuration(run);
  const age = reviewAge(run);
  const partial = partialCLIResult(run);
  const findingsID = useId();
  return (
    <li className={`review-history-row review-history-row-${run.channel}`} data-run-id={run.id}>
      <div className="review-history-row-heading">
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
          <span className={`review-history-kind review-history-kind-${run.channel}`}>{round}</span>
          <span className="review-history-age" id={`${findingsID}-summary`}>
            <span
              title={
                run.current_pending_fixes === undefined || run.current_accepted === undefined
                  ? 'Current fix inventory unavailable'
                  : `${run.current_accepted} currently accepted; ${run.current_pending_fixes} fixes pending`
              }
            >
              {reviewRunPillStatus(run)}
            </span>{' '}
            · {age ? <RelativeTime value={age.value} label={age.label} /> : <span title="Start time unknown">—</span>}
            {duration && (
              <>
                {' '}
                <span className="review-history-duration">· {duration}</span>
              </>
            )}
            {run.files !== undefined && (
              <>
                {' '}
                <span className="review-history-files" title="File count retained for this exact review round">
                  · {run.files} {run.files === 1 ? 'file' : 'files'}
                </span>
              </>
            )}
          </span>
          <span className="review-history-counts" id={`${findingsID}-counts`}>
            <span className="review-count review-count-found">
              Found: <strong>{run.found}</strong>
            </span>
            <ReviewAcceptedCounts run={run} />
            <span className="review-count review-count-routed">
              Routed: <strong>{visibleReviewCounts(run).routed}</strong>
            </span>
          </span>
        </button>
        <Link
          className="review-history-details-link"
          to={reviewLink(home, 'runs', run.id, snapshot)}
          aria-label={`Open ${round} run details`}
        >
          Run details ↗
        </Link>
      </div>
      <div className="review-history-flags">
        {partial ? (
          <span className="review-warning">Partial review{partialPendingText(run.retained_undecided)}</span>
        ) : (
          <>
            {run.outcome !== 'completed' && <span>{reviewLabel(run.outcome)}</span>}
            {!run.complete && <span className="review-warning">Incomplete record</span>}
            {!run.attributable && <span className="review-warning">Attribution unconfirmed</span>}
          </>
        )}
        {!head || !run.head_sha ? (
          <span className="review-warning">Head association unknown</span>
        ) : head !== run.head_sha ? (
          <span>Different observed head</span>
        ) : null}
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
  channelTotals,
}: {
  number: number;
  runs: ReviewRunSummary[];
  snapshot: string;
  head: string;
  partial: boolean;
  loading: boolean;
  failed: boolean;
  channelTotals: ReviewRunCounts;
}) {
  const remaining = { ...channelTotals };
  const rows = runs
    .map((run) => ({ run, ordinal: run.outcome === 'completed' ? remaining[run.channel]-- : undefined }))
    .reverse();
  const total = Object.values(channelTotals).reduce((a, b) => a + b, 0);
  const unavailable = !loading && rows.length === 0 && (failed || total > 0);
  return (
    <div className="review-timeline">
      <p role="status" className={unavailable ? 'review-empty' : loading ? undefined : 'visually-hidden'}>
        {loading ? 'Loading retained rounds…' : unavailable ? 'Round history could not be loaded.' : ''}
      </p>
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
export function ReviewFindingView({ finding }: { finding: ReviewFinding }) {
  return <CompactReviewFinding finding={finding} />;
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

const reviewRoundIdentity = (row: ReviewRunSummary) => row.id;

export function ReviewRoundHistory({
  number,
  snapshot,
  head,
  channelTotals,
  expected,
}: {
  number: number;
  snapshot: string;
  head: string;
  channelTotals: ReviewRunCounts;
  expected: number;
}) {
  const { session, key } = useWorkspace();
  const read = useCallback(
    (cursor: string, signal: AbortSignal) =>
      session.api.reviewRuns(
        number,
        { snapshot, view: 'timeline', limit: 8, ...(cursor ? { cursor } : {}) },
        signalFor(session, signal),
      ),
    [session, number, snapshot],
  );
  const query = useQuery({
    queryKey: [...key, 'reviews', 'snapshot', snapshot, 'pull', number, 'timeline'],
    queryFn: ({ signal }) => read('', signal),
    enabled: expected > 0,
    staleTime: Infinity,
  });
  const archive = useReviewArchive(read, reviewRoundIdentity, query.data);
  const error = query.error ?? archive.error;
  if (terminal(error))
    return (
      <ReadState error={error} loading={false} empty={false}>
        {null}
      </ReadState>
    );
  return (
    <section className="panel review-history review-round-history" aria-label={`PR #${number} review rounds`}>
      <div className="section-heading">
        <h3>Review rounds</h3>
        <span className="small-label">
          {expected} {expected === 1 ? 'run' : 'runs'}
        </span>
      </div>
      <ReviewScoreGraphs runs={archive.items} channelTotals={channelTotals} partial={archive.hasMore} />
      <ReviewHistoryGroups
        number={number}
        runs={archive.items}
        snapshot={snapshot}
        head={head}
        partial={archive.hasMore}
        loading={query.isPending && expected > 0}
        failed={!!query.error}
        channelTotals={channelTotals}
      />
      {!query.data && (query.isError || (query.isFetched && query.isFetching)) && (
        <button
          type="button"
          onClick={() => {
            void query.refetch();
          }}
          disabled={query.isFetching}
        >
          Retry round history
        </button>
      )}
      <ReviewArchiveMore
        busy={archive.busy}
        error={archive.error}
        hasMore={archive.hasMore}
        more={archive.more}
        label="rounds"
      />
    </section>
  );
}

export function OptionalReviewTimeline(props: Parameters<typeof ReviewRoundHistory>[0]) {
  const [open, setOpen] = useState(false);
  if (!props.expected) return null;
  return (
    <details className="panel" onToggle={(event) => setOpen(event.currentTarget.open)}>
      <summary>Browse retained review history</summary>
      {open && <ReviewRoundHistory {...props} />}
    </details>
  );
}

export function reviewRunObservedTotals(run: ReviewRunSummary): string {
  const counts = visibleReviewCounts(run);
  const changed =
    counts.accepted !== '?' && run.current_accepted !== undefined && run.current_accepted !== run.accepted;
  return `${run.found} found · Accepted: ${counts.accepted}${changed ? ` (was ${run.accepted})` : ''} · Routed: ${counts.routed}`;
}
