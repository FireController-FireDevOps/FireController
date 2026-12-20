import { expect, it } from 'vitest';
import { renderToStaticMarkup } from './detail-markup.test-support';
import type { ReviewRoundProgress } from './review-progress';
import { ReviewProgressView } from './review-progress-view';

const value: ReviewRoundProgress = { channel: 'cli', configured: true, revision: 1, epoch: 1, closed: false,
  minimum: 1, maximum: 3, taper: 2, used: 1, dry: 0, tapered: false, pending: 2, pending_execution: 1, pending_adjudication: 1 };
it('visibly distinguishes retained results and adjudication', () => {
  const html = renderToStaticMarkup(<ReviewProgressView value={value} />);
  expect(html).toContain('1 awaiting review result');
  expect(html).toContain('1 awaiting adjudication');
});
it('does not infer work in an unconfigured lane or equate a closed allowance with review credit', () => {
  expect(renderToStaticMarkup(<ReviewProgressView value={{...value, configured: false}} />)).toBe('');
  const html = renderToStaticMarkup(<ReviewProgressView value={{...value, closed: true, pending: 0, pending_execution: 0, pending_adjudication: 0}} />);
  expect(html).toMatch(/closed/i);
  expect(html).not.toMatch(/approved|merge readiness/u);
});
