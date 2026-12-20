import { describe, expect, it } from 'vitest';
import { reviewQueueWindowView } from './review-queue-navigation';

describe('review queue view selection', () => {
  it.each([
    ['', 'active'],
    ['?view=active', 'active'],
    ['?view=finished', 'finished'],
    ['?view=recent', 'recent'],
    ['?view=merged', 'merged'],
    ['?view=merged&view=recent', 'active'],
    ['?view=unknown', 'active'],
  ])('uses only the selected supported view for %s', (search, result) => {
    expect(reviewQueueWindowView(search)).toBe(result);
  });
});
