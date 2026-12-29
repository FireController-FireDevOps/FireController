import { describe, expect, it } from 'vitest';
import { pulledDown } from './pull-refresh';

describe('pull to refresh', () => {
  const from = { x: 100, y: 200 };
  it('needs a clear pull that is still held out at the end', () => {
    expect(pulledDown(from, { x: 104, y: 300 })).toBe(true);
    expect(pulledDown(from, { x: 104, y: 260 })).toBe(false);
    expect(pulledDown(from, { x: 104, y: 90 })).toBe(false);
  });
  it('ignores a sideways swipe', () => {
    expect(pulledDown(from, { x: 220, y: 300 })).toBe(false);
  });
});
