import { describe, expect, it } from 'vitest';
import { rememberReviewProgress, retainedReviewProgress, reviewProgressQuery } from './review-progress-view';
import type { ReviewProgress } from './review-progress';
import type { Session } from './workspace';

const pull = (number: number, head = 'a') => ({
  number,
  head_sha: head.repeat(40),
  base_sha: 'b'.repeat(40),
  base_ref: 'main',
});
const item = (number: number) => ({ pull_number: number, channels: [] });

it('keeps retrying a failed progress read, and leaves a good one to live events', () => {
  const { refetchInterval } = reviewProgressQuery({} as Session, ['key'], [pull(1)]);
  expect(refetchInterval({ state: { status: 'error' } })).toBe(30_000);
  expect(refetchInterval({ state: { status: 'success' } })).toBe(false);
});

describe('retainedReviewProgress', () => {
  const earlier = '2026-12-20T12:00:00Z';
  const later = '2026-12-20T12:00:00.000000001Z';
  const response = (evaluated_at: string, numbers: number[]): ReviewProgress => ({
    project_id: 'project',
    evaluated_at,
    items: numbers.map(item),
  });
  const previous = rememberReviewProgress('scope', [pull(1), pull(2)], response(earlier, [1, 2]), undefined);

  it('keeps each PR evaluation while navigating between separately evaluated pages', () => {
    const visited = rememberReviewProgress('scope', [pull(2)], response(later, [2]), previous);
    expect(retainedReviewProgress('scope', [pull(1)], undefined, visited)).toEqual(response(earlier, [1]));
    expect(retainedReviewProgress('scope', [pull(2)], undefined, visited)).toEqual(response(later, [2]));
    expect(retainedReviewProgress('scope', [pull(2), pull(1)], undefined, visited)).toEqual(response(earlier, [2, 1]));
    expect(retainedReviewProgress('scope', [pull(2), pull(1, 'c')], undefined, visited)).toEqual(response(later, [2]));
  });

  it('keeps unchanged PRs while a changed page loads and drops a changed head', () => {
    const kept = retainedReviewProgress('scope', [pull(1), pull(2, 'c'), pull(3)], undefined, previous);
    expect(kept?.items).toEqual([item(1)]);
  });

  it('never crosses a workspace scope and prefers the fresh read', () => {
    expect(retainedReviewProgress('other', [pull(1)], undefined, previous)).toBeUndefined();
    const fresh: ReviewProgress = { project_id: 'project', evaluated_at: 'now', items: [item(2)] };
    expect(retainedReviewProgress('scope', [pull(1), pull(2)], fresh, previous)).toEqual(fresh);
  });
});
