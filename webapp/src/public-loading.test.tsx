import { renderToStaticMarkup } from 'react-dom/server';
import { expect, it } from 'vitest';
import { PublicHistorySkeleton, PublicProjectSkeleton } from './public-loading';

it('announces the published view loading without disclosing a prior page', () => {
  const markup = renderToStaticMarkup(<PublicProjectSkeleton />);
  expect(markup.match(/<main\b/gu)).toHaveLength(1);
  expect(markup).toContain('<main class="public-layout">');
  expect(markup).toContain('<span class="visually-hidden" role="status">Loading published project</span>');
  expect(markup).toContain('aria-hidden="true"');
  expect(markup).not.toMatch(/<a\s|<button\s|<h[1-6]\s/);
});

it('announces loading inside the existing parent landmark when embedded', () => {
  const markup = renderToStaticMarkup(
    <main className="outer-fixture">
      <PublicProjectSkeleton embedded />
    </main>,
  );
  expect(markup.match(/<main\b/gu)).toHaveLength(1);
  expect(markup).toContain('<div class="public-layout">');
  expect(markup).toContain('<span class="visually-hidden" role="status">Loading published project</span>');
});

it('announces published history separately while reserving its layout', () => {
  const markup = renderToStaticMarkup(<PublicHistorySkeleton />);
  expect(markup).toContain('role="status"');
  expect(markup).toContain('Loading published history');
  expect(markup).not.toMatch(/href=|<time\b/);
});
