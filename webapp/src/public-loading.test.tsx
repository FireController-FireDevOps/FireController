import { renderToStaticMarkup } from 'react-dom/server';
import { expect, it } from 'vitest';
import { PublicHistorySkeleton, PublicProjectSkeleton } from './public-loading';

it('announces the published view loading without disclosing a prior page', () => {
  const markup = renderToStaticMarkup(<PublicProjectSkeleton />);
  expect(markup).toContain('role="status"');
  expect(markup).toContain('Loading published project');
  expect(markup).toContain('aria-hidden="true"');
  expect(markup).not.toMatch(/<a\s|<button\s|<h[1-6]\s/);
});

it('announces published history separately while reserving its layout', () => {
  const markup = renderToStaticMarkup(<PublicHistorySkeleton />);
  expect(markup).toContain('role="status"');
  expect(markup).toContain('Loading published history');
  expect(markup).not.toMatch(/href=|<time\b/);
});
