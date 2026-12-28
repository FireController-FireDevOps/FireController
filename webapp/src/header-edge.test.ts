import { describe, expect, it } from 'vitest';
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
