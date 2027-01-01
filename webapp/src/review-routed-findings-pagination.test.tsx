import { Children, isValidElement, type ReactNode } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { ApiError } from './api';
import { ReviewRoutedFindings } from './review-routed-findings';

const fixture = vi.hoisted(() => ({
  query: {
    data: undefined as unknown,
    depth: 1,
    retained: false,
    isPending: false,
    isFetching: false,
    loadingMore: false,
    errorUpdateCount: 0,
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
  // The retry test inspects a shallow list render outside React.
  useRef: () => ({ current: null }),
  useCallback: (callback: unknown) => callback,
  useLayoutEffect: () => {},
  useState: <T,>(initial: T) => [initial, vi.fn()],
}));
vi.mock('./review-deferred-findings', () => ({
  ReviewDeferredFindings: () => null,
  useDeferredTotal: () => undefined,
}));
vi.mock('./workspace', async (load) => ({
  ...(await load<typeof import('./workspace')>()),
  useWorkspace: () => ({ session: {}, key: [], fail: fixture.fail }),
}));

function findRetry(element: ReactNode): (() => void) | undefined {
  if (Array.isArray(element)) return element.map(findRetry).find(Boolean);
  if (!isValidElement<{ retry?: () => void; children?: ReactNode }>(element)) return;
  if (element.props.retry) return element.props.retry;
  return Children.toArray(element.props.children).map(findRetry).find(Boolean);
}

describe('Routed findings continuation error', () => {
  beforeEach(() => {
    Object.assign(fixture.query, { data: undefined, depth: 1, isFetching: false, error: null, moreError: null });
    fixture.fail.mockClear();
    fixture.query.refetch.mockClear();
  });

  it('keeps the loaded findings and offers retry after a nonterminal continuation failure', () => {
    Object.assign(fixture.query, {
      depth: 2,
      data: {
        counts: { open: 2, fixed: 0, rejected: 0, resolved: 0 },
        items: [{ id: 'route', kind: 'native', state: 'open', source_pull_numbers: [], title: 'Loaded route' }],
        has_more: true,
        cursor: 'next',
      },
      moreError: new ApiError('store_unavailable', 'later', 503),
    });
    const html = renderToStaticMarkup(<ReviewRoutedFindings number={42} />);
    expect(html).toContain('Loaded route');
    expect(html).toContain('Couldn’t load more routed findings.');
    expect(html).toContain('data-browser-window-unsafe="true"');
    expect(html).toContain('>Try again</button>');
  });

  it('retries a failed read', () => {
    fixture.query.error = new ApiError('store_unavailable', 'later', 503);
    const view = ReviewRoutedFindings({ number: 42 });
    const renderList = view.type as (props: { number: number }) => ReactNode;
    const retry = findRetry(renderList({ number: 42 }));
    expect(retry).toBeDefined();
    retry?.();
    expect(fixture.query.refetch).toHaveBeenCalledOnce();
  });

  it('marks retry unavailable without dropping keyboard focus', () => {
    fixture.query.error = new ApiError('store_unavailable', 'later', 503);
    fixture.query.isFetching = true;
    const html = renderToStaticMarkup(<ReviewRoutedFindings />);
    expect(html).toContain('aria-disabled="true">Try again');
  });

  it('offers only retry when loading the first page fails', () => {
    fixture.query.error = new ApiError('store_unavailable', 'later', 503);
    const html = renderToStaticMarkup(<ReviewRoutedFindings number={42} />);
    expect(html).toContain('Try again');
    expect(html).not.toContain('Load more routed findings');
  });

  it.each([
    new ApiError('unauthorized', 'ended', 401),
    new ApiError('forbidden', 'ended', 403),
    new ApiError('instance_mismatch', 'changed', 409),
  ])('forwards terminal failures to workspace reconnect without exposing retry', (error) => {
    fixture.query.error = error;
    const html = renderToStaticMarkup(<ReviewRoutedFindings />);
    expect(fixture.fail).toHaveBeenCalledExactlyOnceWith(error);
    expect(html).not.toContain('Load more routed findings');
    expect(html).not.toContain('Try again');
  });
});
