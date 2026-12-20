import { expect, it } from 'vitest';
import { formatReviewReason } from './review-fronts';

it.each([
  ['cli_failed', 'CLI failed'],
  ['ci_pending', 'CI pending'],
  ['pr_closed', 'PR closed'],
  ['waiting_for_cli_and_ci', 'Waiting for CLI and CI'],
  ['capacity_remains', 'Capacity remains'],
])('formats the review reason %s', (reason, display) => {
  expect(formatReviewReason(reason)).toBe(display);
});
