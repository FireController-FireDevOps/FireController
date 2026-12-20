import { useId, useState, type ReactNode } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link } from 'react-router';
import { ApiError } from './api';
import { RelativeTime } from './relative-time';
import { retainedTimestampMillis } from './retained-timestamp';
import type { ReviewFinding, ReviewRunDetail, ReviewRunSummary } from './types';
import { ReadState, signalFor, useWorkspace } from './workspace';
import './review-history.css';

export function reviewDuration(run: ReviewRunSummary): string | undefined {
  // External Hosted observation clocks are not execution start/end receipts.
  if (run.source === 'github-hosted-observer' || !run.started_at || !run.finished_at) return;
  const seconds = Math.floor((retainedTimestampMillis(run.finished_at) - retainedTimestampMillis(run.started_at)) / 1000);
  if (!Number.isFinite(seconds) || seconds < 0) return;
  if (seconds < 60) return seconds + 's';
  if (seconds < 3600) return Math.floor(seconds / 60) + 'm ' + seconds % 60 + 's';
  return Math.floor(seconds / 3600) + 'h ' + Math.floor((seconds % 3600) / 60) + 'm';
}

export function assertInlineReviewIdentity(value: ReviewRunDetail, expected: { number: number; snapshot: string; run: ReviewRunSummary }) {
  if (value.pull_number !== expected.number || value.snapshot_id !== expected.snapshot ||
      value.run.pull_number !== expected.number || value.run.id !== expected.run.id ||
      value.run.channel !== expected.run.channel || value.run.source_run_id !== expected.run.source_run_id ||
      value.run.head_sha !== expected.run.head_sha)
    throw new ApiError('invalid_response', 'The retained run does not match this review history row.');
  return value;
}

type FindingRenderer = (finding: ReviewFinding) => ReactNode;
type Row = { number: number; run: ReviewRunSummary; snapshot: string; head: string; renderFinding: FindingRenderer };

function InlineReviewFindings({ number, run, snapshot, renderFinding }: Row) {
  const { session, key } = useWorkspace();
  const query = useQuery({
    queryKey: [...key, 'reviews', 'snapshot', snapshot, 'inline-run', number, run.id, run.source_run_id, run.head_sha],
    queryFn: async ({ signal }) => assertInlineReviewIdentity(
      await session.api.reviewRun(run.id, snapshot, signalFor(session, signal)), {number, snapshot, run}),
    staleTime: Infinity, retry: false,
  });
  const value = query.data;
  return (
    <div className="review-history-findings">
      <ReadState error={query.error} loading={query.isPending} empty={false}>
        {value && <>
          {value.run.coverage_limits.length > 0 && <section className="review-coverage"><h5>Coverage limitations</h5><ul>
            {value.run.coverage_limits.map((limit, index) => <li key={index}>{limit}</li>)}
          </ul></section>}
          {value.findings.length > 0 ? <ul>{value.findings.map(renderFinding)}</ul> :
            <p className="review-empty">{value.run.found === 0 ? 'No findings reported for this run.' : 'No findings recorded in this source snapshot.'}
              {!value.run.complete && ' The source record is incomplete.'}</p>}
        </>}
      </ReadState>
    </div>
  );
}

export function ReviewHistoryRow({ number, run, snapshot, head, renderFinding }: Row) {
  const { home } = useWorkspace();
  const [open, setOpen] = useState(false);
  const findingsID = useId();
  const summaryID = useId();
  const title = run.channel === 'hosted' ? 'CodeRabbit Hosted' : run.channel === 'cli' ? 'CodeRabbit CLI' :
    run.channel === 'subagent' ? 'Subagent' : 'Manual';
  const date = run.finished_at || run.started_at;
  const duration = reviewDuration(run);
  const attributed = run.attributable && run.finalized && run.complete;
  return (
    <li className="review-history-row" data-run-id={run.id}>
      <div className="review-history-row-heading">
        <button className="review-history-toggle" type="button" aria-expanded={open} aria-controls={findingsID}
          aria-describedby={summaryID + '-timing ' + summaryID + '-counts'}
          aria-label={(open ? 'Hide' : 'Show') + ' findings for ' + title + ' run ' + run.source_run_id} onClick={() => setOpen(value => !value)}>
          <span aria-hidden="true" className="review-history-disclosure">{open ? '▾' : '▸'}</span>
          <span className={'review-history-kind review-history-kind-' + run.channel}>{title}</span>
          <span id={summaryID + '-timing'} className="review-history-age">{run.outcome.replaceAll('_', ' ')} · {date ? <RelativeTime value={date} /> : 'Date unknown'}{duration && ' · ' + duration}</span>
          <span id={summaryID + '-counts'} className="review-history-counts">Found: <strong>{run.found}</strong> · Accepted: <strong>{attributed ? run.accepted : 'Unknown'}</strong> · Routed: <strong>{attributed ? run.routed : 'Unknown'}</strong></span>
        </button>
        <Link className="review-history-details-link" to={home + '/reviews/runs/' + encodeURIComponent(run.id) + '?snapshot=' + encodeURIComponent(snapshot)}>Run details ↗</Link>
      </div>
      <div className="review-history-flags">
        {!run.complete && <span>Incomplete record</span>}
        {!run.attributable && <span>Attribution unconfirmed</span>}
        {!run.finalized && <span>Counts not finalized</span>}
        {!head || !run.head_sha ? <span>Head association unknown</span> : head !== run.head_sha ? <span>Different observed head</span> : null}
      </div>
      <div id={findingsID} hidden={!open}>{open && <InlineReviewFindings key={run.id} number={number} run={run} snapshot={snapshot} head={head} renderFinding={renderFinding} />}</div>
    </li>
  );
}

export function ReviewHistoryInspector({ runs, ...row }: Omit<Row, 'run'> & { runs: readonly ReviewRunSummary[] }) {
  if (!runs.length) return null;
  return <section className="review-timeline" aria-label="Inspect retained findings"><h4>Inspect retained findings</h4>
    <ul className="review-history-run-list">{runs.map(run => <ReviewHistoryRow {...row} key={run.id} run={run} />)}</ul>
  </section>;
}
