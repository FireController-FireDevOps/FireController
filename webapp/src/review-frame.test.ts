import { describe, expect, it } from 'vitest';
import { reviewQueueFrame } from './review-frame';
import { type NextReviews } from './next-reviews';
import { retainedRead } from './retained-read';
import type { ReviewQueue } from './types';

const source = { head_sha: 'a'.repeat(40), base_sha: 'b'.repeat(40), base_ref: 'main' };
function queue(snapshot: string): ReviewQueue {
  return {
    project_id: 'project_one',
    configured: true,
    revision: snapshot === 'old' ? 1 : 2,
    snapshot_id: snapshot,
    source: 'fixture',
    observed_at: '2026-10-26T00:00:00Z',
    recorded_at: '2026-10-26T00:00:00Z',
    cursor: '',
    has_more: false,
    items: [1, 2].map((number) => ({
      number,
      title: `PR ${number}`,
      state: 'open',
      ...source,
      ci_state: 'success',
      mergeability: 'mergeable',
      complete: true,
      run_count: 0,
      run_counts: { hosted: 0, cli: 0, subagent: 0, manual: 0 },
      attempt_count: 0,
      recent_runs: [],
      latest_attempts: [],
    })),
  };
}
function nextReviews(snapshot: string, number = 1): NextReviews {
  return {
    project_id: 'project_one',
    configured: true,
    repository_id: 1,
    configuration_revision: 1,
    policy_revision: 1,
    snapshot_id: snapshot,
    queue: [1, 2],
    channels: [
      {
        channel: 'hosted',
        state: 'ready',
        pull_number: number,
        ...source,
        queued_priority: { pull_number: number, ...source },
      },
    ],
  };
}
describe('coherent review presentation', () => {
  it.each(['queue first', 'next reviews first'])('retains a verified next PR until both reads arrive: %s', (order) => {
    const before = reviewQueueFrame(queue('old'), nextReviews('old'))!;
    const partial =
      order === 'queue first'
        ? reviewQueueFrame(queue('new'), nextReviews('old'))
        : reviewQueueFrame(queue('old'), nextReviews('new'));
    expect(partial).toBeUndefined();
    const displayed = retainedRead('session/project/recent', partial, {
      scope: 'session/project/recent',
      value: before,
    })!;
    expect(displayed).toBe(before);
    const after = reviewQueueFrame(queue('new'), nextReviews('new'))!;
    expect(retainedRead('session/project/recent', after, { scope: 'session/project/recent', value: before })).toBe(
      after,
    );
  });
  it('publishes a genuine next-PR change once its matching queue arrives', () => {
    const changed = reviewQueueFrame(queue('new'), nextReviews('new', 2))!;
    expect(changed.nextReviews?.channels[0].queued_priority?.pull_number).toBe(2);
  });
  it('does not borrow a frame across projects/pages or require nextReviews for an unconfigured queue', () => {
    const before = reviewQueueFrame(queue('old'), nextReviews('old'))!;
    expect(
      retainedRead('other/project/page', undefined, { scope: 'session/project/recent', value: before }),
    ).toBeUndefined();
    expect(reviewQueueFrame(undefined, nextReviews('old'))).toBeUndefined();
    expect(reviewQueueFrame(queue('new'), undefined)).toBeUndefined();
    const empty = { ...queue('new'), configured: false };
    expect(reviewQueueFrame(empty)).toEqual({ queue: empty, nextReviews: undefined });
  });
});
