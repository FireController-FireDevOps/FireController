import { expect, it, vi } from 'vitest';
import { compactCss } from './css-source.test-support';

it('wraps complete unbroken change titles inside the clipped day panel', async () => {
  const fs = await vi.importActual<{ readFileSync(path: URL, encoding: 'utf8'): string }>('node:fs');
  const css = compactCss(fs.readFileSync(new URL('./changes-page.css', import.meta.url), 'utf8'));
  const shared = compactCss(fs.readFileSync(new URL('./styles.css', import.meta.url), 'utf8'));
  expect(shared.split('.panel{')[1]?.split('}')[0]).toContain('overflow:hidden');
  expect(shared.split('.job-list li>div{')[1]?.split('}')[0]).toContain('min-width:0');
  const heading = css.split('.change-day h4{')[1]?.split('}')[0];
  expect(heading).toContain('overflow-wrap:anywhere');
  expect(heading).not.toMatch(/(?:overflow(?:-[xy])?:(?:hidden|clip)|text-overflow:ellipsis)/u);
});
