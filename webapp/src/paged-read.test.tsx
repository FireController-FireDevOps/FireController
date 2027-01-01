import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it, vi } from 'vitest';
import { ApiError } from './api';
import { LoadMore, readPages } from './paged-read';
import type { Page } from './types';

const pages: Record<string, Page<number>> = {
  '': { items: [1, 2], has_more: true, cursor: 'two' },
  two: { items: [3, 4], has_more: true, cursor: 'three' },
  three: { items: [5], has_more: false },
};
const read = () => vi.fn(async (cursor: string) => pages[cursor]);

describe('reading a list as far as it was opened', () => {
  it('joins the pages in order and stops at the end', async () => {
    const all = read();
    expect(await readPages(all, 2)).toEqual({ items: [1, 2, 3, 4], has_more: true, cursor: 'three' });
    expect(all.mock.calls).toEqual([[''], ['two']]);
    expect(await readPages(read(), 9)).toEqual({ items: [1, 2, 3, 4, 5], has_more: false, cursor: undefined });
  });
  it('reads only the next page while the ones before it are still good', async () => {
    const next = read();
    expect((await readPages(next, 2, pages[''])).items).toEqual([1, 2, 3, 4]);
    expect(next.mock.calls).toEqual([['two']]);
  });
  it('starts over once when the list moved on, and no more than once', async () => {
    const moved = new ApiError('validation_failed', 'Queue sorting changed; reload the queue.', 400);
    const once = vi
      .fn()
      .mockRejectedValueOnce(moved)
      .mockImplementation(async (cursor: string) => pages[cursor]);
    expect((await readPages<Page<number>>(once, 2, pages[''])).items).toEqual([1, 2, 3, 4]);
    expect(once.mock.calls).toEqual([['two'], [''], ['two']]);
    const always = vi.fn(async (cursor: string) => {
      if (cursor) throw moved;
      return pages[''];
    });
    await expect(readPages(always, 2)).rejects.toBe(moved);
    expect(always).toHaveBeenCalledTimes(4);
  });
  it('passes other failures on and refuses a page that leads back to itself', async () => {
    const down = new ApiError('store_unavailable', 'later', 503);
    await expect(readPages(vi.fn().mockRejectedValue(down), 2, pages[''])).rejects.toBe(down);
    const loop = async () => ({ items: [1], has_more: true, cursor: 'same' });
    await expect(readPages(loop, 3)).rejects.toMatchObject({ code: 'invalid_response' });
  });
});

describe('Load more', () => {
  const state = {
    data: pages[''] as Page<unknown> | undefined,
    depth: 1,
    retained: false,
    isFetching: false,
    loadingMore: false,
    moreError: null as Error | null,
    more: vi.fn(),
    refetch: vi.fn(),
  };
  const markup = (value: Partial<typeof state>) =>
    renderToStaticMarkup(<LoadMore read={{ ...state, ...value } as never} label="jobs" />);
  it('shows nothing when everything fits', () => {
    expect(markup({ data: pages.three })).toBe('');
    expect(markup({ data: undefined })).toBe('');
  });
  it('offers more, says it is loading, and offers another try after a failure', () => {
    expect(markup({})).toContain('>Load more jobs</button>');
    expect(markup({ isFetching: true, loadingMore: true })).toContain('aria-disabled="true">Loading more…');
    const failed = markup({ depth: 2, moreError: new Error('PRIVATE') });
    expect(failed).toContain('role="alert"');
    expect(failed).toContain('Couldn’t load more jobs.');
    expect(failed).toContain('>Try again</button>');
    expect(failed).not.toContain('PRIVATE');
  });
  it.each([
    { depth: 1, retained: false, unsafe: false },
    { depth: 2, retained: false, unsafe: true },
    { depth: 2, retained: true, unsafe: false },
  ])('marks depth $depth with reload retention $retained as unsafe=$unsafe', ({ depth, retained, unsafe }) => {
    expect(markup({ depth, retained })).toContain(`data-browser-window-unsafe="${unsafe}"`);
    if (unsafe) expect(markup({ depth, retained, data: pages.three })).toContain('data-browser-window-unsafe="true"');
  });
});
