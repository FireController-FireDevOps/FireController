import { describe, expect, it, vi } from 'vitest';
import { compactCss } from './css-source.test-support';
import { headerFillsTop } from './header-edge';

describe('colour above the header', () => {
  it('matches the header near the top of a long page', () => {
    expect(headerFillsTop(0, 800, 5000)).toBe(true);
    // Mid-stretch the browser reports a position above the page.
    expect(headerFillsTop(-120, 800, 5000)).toBe(true);
  });
  it('returns to the page colour before the bottom can show', () => {
    expect(headerFillsTop(400, 800, 5000)).toBe(false);
    for (const page of [1600, 1700, 5000]) expect(headerFillsTop(page - 800, 800, page)).toBe(false);
  });
  it('leaves a short page alone, where both ends stretch at once', () => {
    expect(headerFillsTop(0, 800, 800)).toBe(false);
    expect(headerFillsTop(0, 800, 1599)).toBe(false);
  });
});

it('uses the header colour for the document edge while retaining the canvas colour on the page', async () => {
  const { readFileSync } = await vi.importActual<{ readFileSync(path: URL, encoding: 'utf8'): string }>('node:fs');
  const styles = compactCss(readFileSync(new URL('./styles.css', import.meta.url), 'utf8'));
  expect(styles).toContain(':root.header-edge{background:var(--fc-header_background,#a21f29)}');
  expect(styles).toContain(':root.header-edge body{background:var(--fc-canvas_background,#e8e7e4)}');
});
