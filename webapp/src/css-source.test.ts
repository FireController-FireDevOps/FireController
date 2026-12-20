import { expect, it } from 'vitest';
import { compactCss } from './css-source.test-support';

it('compacts only CSS whitespace and leaves nonbreaking spaces intact', () => {
  const descendant = '.review-lane .review-round-pill';
  expect(compactCss('\t\r.review-lane\f\n  .review-round-pill\r ')).toBe(descendant);
  expect(compactCss('.review-lane\u00a0.review-round-pill')).not.toBe(descendant);
  expect(compactCss('\u00a0.review-lane\u00a0')).toBe('\u00a0.review-lane\u00a0');
});
