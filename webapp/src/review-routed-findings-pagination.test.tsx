import { Children, isValidElement, type ReactNode } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { ApiError } from './api';
import { ReviewRoutedFindings } from './review-routed-findings';

const fixture = vi.hoisted(() => ({
  query: {
    error: null as ApiError | null,
    data: undefined as { items: never[]; has_more: boolean } | undefined,
    isFetching: false,
    refetch: vi.fn(),
  },
  paging: { cursor: 'continuation-token', number: 2, previous: vi.fn(), next: vi.fn() },
  fail: vi.fn(),
  removeQueries: vi.fn(),
}));

vi.mock('@tanstack/react-query', () => ({
  useQuery: () => fixture.query,
  useQueryClient: () => ({ removeQueries: fixture.removeQueries }),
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
  usePaging: () => fixture.paging,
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
    fixture.query.error = null;
    fixture.query.data = undefined;
    fixture.query.isFetching = false;
    fixture.paging.number = 2;
    fixture.fail.mockClear();
    fixture.removeQueries.mockClear();
    fixture.query.refetch.mockClear();
  });

  it('keeps Previous and offers retry after a nonterminal continuation failure', () => {
    fixture.query.error = new ApiError('store_unavailable', 'later', 503);
    const html = renderToStaticMarkup(<ReviewRoutedFindings />);
    expect(html).toContain('Routed findings could not be checked');
    expect(html).toContain('Page 2');
    expect(html).toContain('aria-label="Previous routed findings">Previous');
    expect(html).toContain('aria-label="Next routed findings" disabled=""');
    expect(html).toContain('>Retry routed findings</button>');
  });

  it('retries a failed continuation without evicting cached pages', () => {
    fixture.query.error = new ApiError('store_unavailable', 'later', 503);
    const view = ReviewRoutedFindings({ number: 42 });
    const renderList = view.type as (props: { number: number }) => ReactNode;
    const retry = findRetry(renderList({ number: 42 }));
    expect(retry).toBeDefined();
    retry?.();
    expect(fixture.query.refetch).toHaveBeenCalledOnce();
    expect(fixture.removeQueries).not.toHaveBeenCalled();
  });

  it('disables pager and marks retry unavailable without dropping keyboard focus', () => {
    fixture.query.error = new ApiError('store_unavailable', 'later', 503);
    fixture.query.isFetching = true;
    const html = renderToStaticMarkup(<ReviewRoutedFindings />);
    expect(html).toContain('aria-label="Previous routed findings" disabled=""');
    expect(html).toContain('aria-disabled="true">Retry routed findings');
  });

  it('keeps the cached page beside a failed refresh', () => {
    fixture.query.data = { items: [], has_more: true };
    fixture.query.error = new ApiError('store_unavailable', 'later', 503);
    const html = renderToStaticMarkup(<ReviewRoutedFindings />);
    expect(html).toContain('Routed findings could not be checked');
    expect(html).toContain('No more routes on this page.');
    expect(html).toContain('aria-label="Next routed findings" disabled=""');
  });

  it('offers only retry when loading the first page fails', () => {
    fixture.paging.number = 1;
    fixture.query.error = new ApiError('store_unavailable', 'later', 503);
    const html = renderToStaticMarkup(<ReviewRoutedFindings number={42} />);
    expect(html).toContain('Retry routed findings');
    expect(html).not.toContain('Previous routed findings');
  });

  it.each([
    new ApiError('unauthorized', 'ended', 401),
    new ApiError('forbidden', 'ended', 403),
    new ApiError('instance_mismatch', 'changed', 409),
  ])('forwards terminal failures to workspace reconnect without exposing retry', (error) => {
    fixture.query.error = error;
    const html = renderToStaticMarkup(<ReviewRoutedFindings />);
    expect(fixture.fail).toHaveBeenCalledExactlyOnceWith(error);
    expect(html).not.toContain('Previous routed findings');
    expect(html).not.toContain('Retry routed findings');
  });
});
