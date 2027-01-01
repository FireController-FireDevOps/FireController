import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter } from 'react-router';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { ApiError } from './api';
import { ReviewDeferredFindings } from './review-deferred-findings';

const fixture = vi.hoisted(() => ({
  query: {
    data: undefined as unknown,
    depth: 1,
    retained: false,
    isFetching: false,
    loadingMore: false,
    error: null as ApiError | null,
    moreError: null as ApiError | null,
    more: vi.fn(),
    refetch: vi.fn(),
  },
  fail: vi.fn(),
}));

vi.mock('./paged-read', async (load) => ({
  ...(await load<typeof import('./paged-read')>()),
  usePages: () => fixture.query,
}));
vi.mock('react', async (load) => ({
  ...(await load<typeof import('react')>()),
  useEffect: (effect: () => void) => effect(),
}));
vi.mock('./workspace', async (load) => ({
  ...(await load<typeof import('./workspace')>()),
  useWorkspace: () => ({ session: {}, key: [], fail: fixture.fail }),
}));

describe('Deferred findings continuation error', () => {
  beforeEach(() => {
    Object.assign(fixture.query, { data: undefined, depth: 1, isFetching: false, error: null, moreError: null });
    fixture.fail.mockClear();
  });

  it('keeps the loaded findings and offers retry after a nonterminal continuation failure', () => {
    const loaded = { run_id: 'run', finding: 1, pull_number: 7, title: 'Loaded finding', decided_at: '' };
    Object.assign(fixture.query, {
      depth: 2,
      data: { items: [loaded], has_more: true, cursor: 'next' },
      moreError: new ApiError('store_unavailable', 'later', 503),
    });
    const html = renderToStaticMarkup(
      <MemoryRouter>
        <ReviewDeferredFindings />
      </MemoryRouter>,
    );
    expect(html).toContain('Loaded finding');
    expect(html).toContain('Couldn’t load more deferred findings.');
    expect(html).toContain('>Try again</button>');
    expect(html).toContain('data-browser-window-unsafe="true"');
  });

  it.each([false, true])('offers initial-page retry without Load more (fetching: %s)', (fetching) => {
    fixture.query.error = new ApiError('store_unavailable', 'later', 503);
    fixture.query.isFetching = fetching;
    const html = renderToStaticMarkup(<ReviewDeferredFindings />);
    expect(html).toContain('Deferred findings could not be loaded');
    expect(html).toContain(
      `aria-label="Try again to load deferred findings"${fetching ? ' disabled=""' : ''}>Try again`,
    );
    expect(html).not.toContain('Load more deferred findings');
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
    expect(html).not.toContain('Load more deferred findings');
    expect(html).not.toContain('Try again to load deferred findings');
  });
});
