import { expect, it, vi } from 'vitest';
import { compactCss } from './css-source.test-support';

it('keeps retained rate-limit details visible on narrow screens without clipping the data', async () => {
  const { readFileSync } = await vi.importActual<{ readFileSync(path: URL, encoding: 'utf8'): string }>('node:fs');
  const css = compactCss(readFileSync(new URL('./review-states.css', import.meta.url), 'utf8'));
  const panel = css.split('.review-quota-panel{')[1]?.split('}')[0];
  const details = css.split('.review-quota-details{')[1]?.split('}')[0];
  expect(panel).toContain('width:min(360px,calc(100vw - 16px))');
  expect(details).toContain('overflow-wrap:anywhere');
  expect(details).toContain('overflow:auto');
  expect(css).toContain('.review-quota-panel[hidden]{display:none');
});
