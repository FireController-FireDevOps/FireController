import { describe, expect, it } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter } from 'react-router';
import { WorkspaceContext, type WorkspaceValue } from './workspace';
import type { ReviewRunDetail, ReviewRunSummary } from './types';
import { assertInlineReviewIdentity, ReviewHistoryRow, reviewDuration } from './review-history-inspector';

const run = {
  id: 'stored-run', source_run_id: 'evidence-id', pull_number: 41, source: 'native-executor',
  channel: 'cli', head_sha: 'a'.repeat(40), outcome: 'completed', complete: true, attributable: true, finalized: true,
  coverage_limits: [], found: 3, accepted: 2, routed: 1, fixed: 0, reviewer: 'test', scope: 'retained',
  started_at: '2026-12-20T00:00:00Z', finished_at: '2026-12-20T00:01:11Z',
} satisfies ReviewRunSummary;
const snapshot = 'retained-snapshot';
const exact = { pull_number: 41, snapshot_id: snapshot, run, findings: [] } as unknown as ReviewRunDetail;

describe('inline retained review inspection', () => {
  it('preserves the exact read identity without accepting another run, pull, snapshot or head', () => {
    const expected = { number: 41, run, snapshot };
    expect(assertInlineReviewIdentity(exact, expected)).toBe(exact);
    for (const value of [
      { ...exact, pull_number: 42 }, { ...exact, snapshot_id: 'another' },
      { ...exact, run: { ...run, pull_number: 42 } }, { ...exact, run: { ...run, id: 'another' } },
      { ...exact, run: { ...run, head_sha: 'b'.repeat(40) } },
      { ...exact, run: { ...run, channel: 'hosted' as const } },
    ]) expect(() => assertInlineReviewIdentity(value, expected)).toThrow('does not match');
  });
  it('keeps run links pinned and withholds unsettled accepted/routed counts', () => {
    const value = { home: '/project-fixture' } as WorkspaceValue;
    const html = renderToStaticMarkup(<MemoryRouter><WorkspaceContext.Provider value={value}>
      <ReviewHistoryRow number={41} run={{ ...run, finalized: false }} snapshot={snapshot} head={'b'.repeat(40)} renderFinding={() => null} />
    </WorkspaceContext.Provider></MemoryRouter>);
    expect(html).toContain('snapshot=retained-snapshot');
    expect(html).toContain('Different observed head');
    expect(html).toContain('Counts not finalized');
    expect(html).toContain('Accepted: <strong>Unknown</strong>');
    expect(html).toContain('aria-expanded="false"');
    expect(html).toContain('aria-label="Show findings for CodeRabbit CLI run evidence-id"');
    const description = html.match(/aria-describedby="([^"]+)"/u)?.[1]?.split(' ');
    expect(description).toHaveLength(2);
    expect(html).toContain('id="' + description?.[0] + '" class="review-history-age">completed');
    expect(html).toContain('1m 11s');
    expect(html).toContain('id="' + description?.[1] + '" class="review-history-counts">Found: <strong>3</strong>');
    expect(html).toContain('Routed: <strong>Unknown</strong>');
  });
  it('uses only valid recorded execution intervals, never external observation times', () => {
    expect(reviewDuration(run)).toBe('1m 11s');
    expect(reviewDuration({ ...run, source: 'github-hosted-observer' })).toBeUndefined();
    expect(reviewDuration({ ...run, finished_at: run.started_at, started_at: run.finished_at })).toBeUndefined();
  });
});
