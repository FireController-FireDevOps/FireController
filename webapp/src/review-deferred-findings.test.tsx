import { renderToStaticMarkup } from 'react-dom/server';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { ApiError } from './api';
import { ReviewDeferredFindings } from './review-deferred-findings';

const fixture = vi.hoisted(() => ({
  query: { error: null as ApiError | null, isFetching: false, refetch: vi.fn() },
  paging: { cursor: 'continuation-token', number: 2, previous: vi.fn(), next: vi.fn() },
  fail: vi.fn(),
}));

vi.mock('@tanstack/react-query', () => ({ useQuery: () => fixture.query }));
vi.mock('react', async (load) => ({
  ...(await load<typeof import('react')>()),
  useState: () => [true, vi.fn()],
  useEffect: (effect: () => void) => effect(),
}));
vi.mock('./workspace', async (load) => ({
  ...(await load<typeof import('./workspace')>()),
  usePaging: () => fixture.paging,
  useWorkspace: () => ({ session: {}, key: [], fail: fixture.fail }),
}));

describe('Deferred findings continuation error', () => {
  beforeEach(() => {
    fixture.query.error = null;
    fixture.query.isFetching = false;
    fixture.paging.number = 2;
    fixture.fail.mockClear();
  });

  it('keeps Previous and offers retry after a nonterminal continuation failure', () => {
    fixture.query.error = new ApiError('store_unavailable', 'later', 503);
    const html = renderToStaticMarkup(<ReviewDeferredFindings />);
    expect(html).toContain('Deferred findings could not be loaded');
    expect(html).toContain('Page 2');
    expect(html).toContain('aria-label="Previous deferred findings">Previous');
    expect(html).toContain('aria-label="Next deferred findings" disabled=""');
    expect(html).toContain('aria-label="Try again to load deferred findings">Try again');
  });

  it.each([false, true])('offers initial-page retry without a pager (fetching: %s)', (fetching) => {
    fixture.paging.number = 1;
    fixture.query.error = new ApiError('store_unavailable', 'later', 503);
    fixture.query.isFetching = fetching;
    const html = renderToStaticMarkup(<ReviewDeferredFindings />);
    expect(html).toContain('Deferred findings could not be loaded');
    expect(html).toContain(
      `aria-label="Try again to load deferred findings"${fetching ? ' disabled=""' : ''}>Try again`,
    );
    expect(html).not.toContain('Previous deferred findings');
  });

  it('disables pager and retry during a continuation refetch', () => {
    fixture.query.error = new ApiError('store_unavailable', 'later', 503);
    fixture.query.isFetching = true;
    const html = renderToStaticMarkup(<ReviewDeferredFindings />);
    expect(html).toContain('aria-label="Previous deferred findings" disabled=""');
    expect(html).toContain('aria-label="Try again to load deferred findings" disabled=""');
  });

  it.each([
    new ApiError('unauthorized', 'ended', 401),
    new ApiError('forbidden', 'ended', 403),
    new ApiError('instance_mismatch', 'changed', 409),
  ])('forwards terminal failures to workspace reconnect without exposing retry', (error) => {
    fixture.query.error = error;
    const html = renderToStaticMarkup(<ReviewDeferredFindings />);
    expect(fixture.fail).toHaveBeenCalledExactlyOnceWith(error);
    expect(html).toContain('Connect again');
    expect(html).not.toContain('Previous deferred findings');
    expect(html).not.toContain('Try again to load deferred findings');
  });
});
