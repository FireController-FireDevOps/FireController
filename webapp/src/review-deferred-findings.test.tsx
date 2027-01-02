import { renderToStaticMarkup } from 'react-dom/server';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { ApiError } from './api';
import { ReviewDeferredFindings } from './review-deferred-findings';

const fixture = vi.hoisted(() => ({
  query: { data: undefined as undefined | { total: number; items: []; has_more: boolean }, error: null as ApiError | null, isFetching: false, isSuccess: false, refetch: vi.fn() },
  paging: { cursor: 'continuation-token', number: 2, previous: vi.fn(), next: vi.fn() },
  refresh: { isPending: false, isError: false, error: null as ApiError | null, mutate: vi.fn(), reset: vi.fn() },
  fetchQuery: vi.fn(), invalidateQueries: vi.fn(), resetPaging: vi.fn(),
  mutation: { run: undefined as undefined | (() => Promise<unknown>), done: undefined as undefined | (() => Promise<void>), failed: undefined as undefined | (() => void) },
  fail: vi.fn(),
  queryState: { dataUpdateCount: 0 },
  failedRefresh: { current: undefined as unknown },
  disclosureOpen: true,
}));

vi.mock('@tanstack/react-query', () => ({
  useQuery: () => fixture.query,
  useMutation: (options: { mutationFn: () => Promise<unknown>; onSuccess: () => Promise<void>; onError: () => void }) => {
    fixture.mutation.run = options.mutationFn;
    fixture.mutation.done = options.onSuccess;
    fixture.mutation.failed = options.onError;
    return fixture.refresh;
  },
  useQueryClient: () => ({
    fetchQuery: fixture.fetchQuery,
    invalidateQueries: fixture.invalidateQueries,
    getQueryState: () => fixture.queryState,
  }),
}));
vi.mock('react', async load => ({
  ...await load<typeof import('react')>(),
  useState: () => [fixture.disclosureOpen, vi.fn()],
  useRef: () => fixture.failedRefresh,
  useEffect: (effect: () => void) => effect(),
}));
vi.mock('./workspace', async load => ({
  ...await load<typeof import('./workspace')>(),
  usePaging: () => ({ ...fixture.paging, reset: fixture.resetPaging }),
  useWorkspace: () => ({ session: {}, key: [], fail: fixture.fail }),
}));

describe('Deferred findings continuation error', () => {
  beforeEach(() => {
    fixture.query.error = null;
    fixture.query.data = undefined;
    fixture.refresh.error = null;
    fixture.refresh.isPending = false;
    fixture.query.isFetching = false;
    fixture.query.isSuccess = false;
    fixture.queryState.dataUpdateCount = 0;
    fixture.failedRefresh.current = undefined;
    fixture.refresh.isError = false;
    fixture.refresh.reset.mockClear();
    fixture.disclosureOpen = true;
    fixture.paging.number = 2;
    fixture.fail.mockClear();
    fixture.fetchQuery.mockReset();
    fixture.invalidateQueries.mockReset();
    fixture.resetPaging.mockReset();
  });

  it('keeps a bounded refresh visible after an empty result', () => {
    fixture.paging.number = 1;
    fixture.query.data = { total: 0, items: [], has_more: false };
    expect(renderToStaticMarkup(<ReviewDeferredFindings />)).toContain('Refresh deferred findings');
  });

  it('fetches only the live first page, and resets continuation only after success', async () => {
    renderToStaticMarkup(<ReviewDeferredFindings number={42} />);
    fixture.fetchQuery.mockRejectedValueOnce(new Error('offline'));
    await expect(fixture.mutation.run?.()).rejects.toThrow('offline');
    expect(fixture.invalidateQueries).not.toHaveBeenCalled();
    expect(fixture.resetPaging).not.toHaveBeenCalled();

    fixture.fetchQuery.mockResolvedValueOnce({ total: 0, items: [], has_more: false });
    await fixture.mutation.run?.();
    expect(fixture.fetchQuery).toHaveBeenLastCalledWith(expect.objectContaining({
      queryKey: ['reviews', 'current', 'deferred-findings', 42, ''],
      staleTime: 0,
      retry: false,
    }));
    await fixture.mutation.done?.();
    expect(fixture.invalidateQueries).toHaveBeenCalledWith(expect.objectContaining({
      queryKey: ['reviews', 'current', 'deferred-findings', 42], refetchType: 'none',
    }));
    expect(fixture.resetPaging).toHaveBeenCalledOnce();
  });

  it('retains the current count and page when refresh fails', () => {
    fixture.query.data = { total: 19, items: [], has_more: false };
    fixture.refresh.error = new ApiError('store_unavailable', 'later', 503);
    const html = renderToStaticMarkup(<ReviewDeferredFindings />);
    expect(html).toContain('<strong>19</strong>');
    expect(html).toContain('Page 2');
    expect(html).toContain('Refresh deferred findings');
    expect(html).toContain('Deferred findings could not be loaded');
  });

  it('clears a local refresh error only after a newer successful read of the same cursor', () => {
    fixture.query.data = { total: 19, items: [], has_more: false };
    fixture.query.isSuccess = true;
    fixture.queryState.dataUpdateCount = 4;
    renderToStaticMarkup(<ReviewDeferredFindings />);
    fixture.refresh.error = new ApiError('store_unavailable', 'later', 503);
    fixture.refresh.isError = true;
    fixture.mutation.failed?.();
    expect(renderToStaticMarkup(<ReviewDeferredFindings />)).toContain('Deferred findings could not be loaded');
    expect(fixture.refresh.reset).not.toHaveBeenCalled();

    fixture.queryState.dataUpdateCount += 1;
    expect(renderToStaticMarkup(<ReviewDeferredFindings />)).not.toContain('Deferred findings could not be loaded');
    expect(fixture.refresh.reset).toHaveBeenCalledOnce();
  });

  it('shows a continuation page error when the disclosure is collapsed', () => {
    fixture.disclosureOpen = false;
    fixture.query.error = new ApiError('store_unavailable', 'later', 503);
    const html = renderToStaticMarkup(<ReviewDeferredFindings />);
    expect(html).toContain('Deferred findings could not be loaded');
    expect(html).toContain('data-fc-read-error="true"');
    expect(html).not.toContain('Retry loading deferred findings');
  });

  it('keeps Previous and offers retry after a nonterminal continuation failure', () => {
    fixture.query.error = new ApiError('store_unavailable', 'later', 503);
    const html = renderToStaticMarkup(<ReviewDeferredFindings />);
    expect(html).toContain('Deferred findings could not be loaded');
    expect(html).toContain('Page 2');
    expect(html).toContain('aria-label="Previous deferred findings">Previous');
    expect(html).toContain('aria-label="Next deferred findings" disabled=""');
    expect(html).toContain('aria-label="Retry loading deferred findings">Retry');
  });

  it.each([false, true])('offers initial-page retry without a pager (fetching: %s)', (fetching) => {
    fixture.paging.number = 1;
    fixture.query.error = new ApiError('store_unavailable', 'later', 503);
    fixture.query.isFetching = fetching;
    const html = renderToStaticMarkup(<ReviewDeferredFindings />);
    expect(html).toContain('Deferred findings could not be loaded');
    expect(html).toContain(`aria-label="Retry loading deferred findings"${fetching ? ' disabled=""' : ''}>Retry`);
    expect(html).not.toContain('Previous deferred findings');
  });

  it('disables pager and retry during a continuation refetch', () => {
    fixture.query.error = new ApiError('store_unavailable', 'later', 503);
    fixture.query.isFetching = true;
    const html = renderToStaticMarkup(<ReviewDeferredFindings />);
    expect(html).toContain('aria-label="Previous deferred findings" disabled=""');
    expect(html).toContain('aria-label="Retry loading deferred findings" disabled=""');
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
    expect(html).not.toContain('Retry loading deferred findings');
  });

  it.each([
    ['continuation', 'unauthorized', 401],
    ['continuation', 'forbidden', 403],
    ['continuation', 'instance_mismatch', 409],
    ['refresh', 'unauthorized', 401],
    ['refresh', 'forbidden', 403],
    ['refresh', 'instance_mismatch', 409],
  ] as const)('prioritizes terminal %s %s over the other request error', (source, code, status) => {
    const terminal = new ApiError(code, 'ended', status);
    const unavailable = new ApiError('store_unavailable', 'later', 503);
    fixture.query.data = { total: 19, items: [], has_more: false };
    fixture.refresh.error = source === 'refresh' ? terminal : unavailable;
    fixture.query.error = source === 'continuation' ? terminal : unavailable;
    const html = renderToStaticMarkup(<ReviewDeferredFindings />);
    expect(fixture.fail).toHaveBeenCalledExactlyOnceWith(terminal);
    expect(html).toContain('Connect again');
    expect(html).not.toContain('Previous deferred findings');
    expect(html).not.toContain('Retry loading deferred findings');
    expect(html).not.toContain('Refresh deferred findings');
    expect(html).not.toContain('<strong>19</strong>');
  });
});
