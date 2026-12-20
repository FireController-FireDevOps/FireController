import { describe, expect, it } from 'vitest';
import { matchesRetainedRunRow, retainedReviewDuration, sameRetainedRun } from './review-history-identity';
import type { ReviewRunDetail, ReviewRunSummary } from './types';

const run = {
  id: 'stored-run',
  source_run_id: 'evidence-id',
  pull_number: 41,
  source: 'native-executor',
  channel: 'cli',
  head_sha: 'a'.repeat(40),
  started_at: '2026-12-20T00:00:00Z',
  finished_at: '2026-12-20T00:01:11Z',
} as ReviewRunSummary;
const snapshot = 'retained-snapshot';
const value = { pull_number: 41, snapshot_id: snapshot, run } as ReviewRunDetail;

describe('retained review identity', () => {
  it('keeps same-run continuation and inline scope bound to all retained coordinates', () => {
    expect(matchesRetainedRunRow(value, 41, snapshot, run)).toBe(true);
    expect(matchesRetainedRunRow({ ...value, snapshot_id: 'other' }, 41, snapshot, run)).toBe(false);
    expect(matchesRetainedRunRow({ ...value, pull_number: 9 }, 41, snapshot, run)).toBe(false);
    for (const changes of [
      { pull_number: 9 },
      { id: 'other' },
      { source: 'another-source' },
      { source_run_id: 'another-evidence' },
      { head_sha: 'b'.repeat(40) },
      { channel: 'hosted' as const },
    ]) {
      const other = { ...run, ...changes };
      expect(sameRetainedRun(run, other)).toBe(false);
      expect(matchesRetainedRunRow({ ...value, run: other }, 41, snapshot, run)).toBe(false);
    }
  });

  it('uses retained timestamps and never reports an external observation as execution duration', () => {
    expect(retainedReviewDuration(run)).toBe('1m 11s');
    expect(retainedReviewDuration({ ...run, started_at: '2026-12-20T0:00:00Z' })).toBe('1m 11s');
    expect(retainedReviewDuration({ ...run, source: 'github-hosted-observer' })).toBeUndefined();
    expect(retainedReviewDuration({ ...run, finished_at: '2026-12-19T23:59:59Z' })).toBeUndefined();
  });
});
