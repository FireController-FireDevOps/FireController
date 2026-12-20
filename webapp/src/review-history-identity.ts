import { retainedTimestampMillis } from './retained-timestamp';
import type { ReviewRunDetail, ReviewRunSummary } from './types';

export function sameRetainedRun(a: ReviewRunSummary, b: ReviewRunSummary): boolean {
  return (
    a.id === b.id &&
    a.pull_number === b.pull_number &&
    a.source === b.source &&
    a.source_run_id === b.source_run_id &&
    a.channel === b.channel &&
    a.head_sha === b.head_sha
  );
}

export function matchesRetainedRunRow(
  value: ReviewRunDetail,
  number: number,
  snapshot: string,
  run: ReviewRunSummary,
): boolean {
  return (
    value.pull_number === number &&
    run.pull_number === number &&
    value.snapshot_id === snapshot &&
    sameRetainedRun(value.run, run)
  );
}

export function retainedReviewDuration(run: ReviewRunSummary): string | undefined {
  if (run.source === 'github-hosted-observer' || !run.started_at || !run.finished_at) return undefined;
  const seconds = Math.floor(
    (retainedTimestampMillis(run.finished_at) - retainedTimestampMillis(run.started_at)) / 1000,
  );
  if (!Number.isFinite(seconds) || seconds < 0) return undefined;
  if (seconds < 60) return `${seconds}s`;
  if (seconds < 3600) return `${Math.floor(seconds / 60)}m ${seconds % 60}s`;
  return `${Math.floor(seconds / 3600)}h ${Math.floor((seconds % 3600) / 60)}m`;
}
