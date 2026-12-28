import { describe, expect, it, vi } from 'vitest';
import { headerFillsTop, readingEdge, watchProjectTabs } from './header-edge';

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

it('reserves the tabs before a jump, follows wrapping and releases the top of the page on a phone', () => {
  const mast = { getBoundingClientRect: () => ({ height: 53, bottom: 53 }) };
  let height = 45;
  const style = () => ({ setProperty: vi.fn(), removeProperty: vi.fn() });
  const tabs = { style: style(), getBoundingClientRect: () => ({ top: 400, height }) };
  const root = style();
  let phone = false;
  vi.stubGlobal('document', {
    documentElement: { style: root },
    querySelector: (selector: string) => (selector.startsWith('.navigation') ? (phone ? null : tabs) : mast),
  });
  let resize!: () => void;
  const disconnect = vi.fn();
  vi.stubGlobal(
    'ResizeObserver',
    class {
      constructor(update: () => void) {
        resize = update;
      }
      observe() {}
      disconnect = disconnect;
    },
  );
  try {
    const cleanup = watchProjectTabs(tabs as unknown as HTMLElement);
    expect(tabs.style.setProperty).toHaveBeenCalledWith('--mast-height', '53px');
    expect(root.setProperty).toHaveBeenCalledWith('--project-header', '98px');
    expect(readingEdge()).toBe(110);
    height = 75;
    resize();
    expect(root.setProperty).toHaveBeenLastCalledWith('--project-header', '128px');
    expect(readingEdge()).toBe(140);
    phone = true;
    cleanup?.();
    expect(disconnect).toHaveBeenCalledOnce();
    expect(root.removeProperty).toHaveBeenCalledWith('--project-header');
    expect(readingEdge()).toBe(65);
  } finally {
    vi.unstubAllGlobals();
  }
});
