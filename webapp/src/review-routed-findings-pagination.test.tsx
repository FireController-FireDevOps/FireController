import { renderToStaticMarkup } from 'react-dom/server';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { ApiError } from './api';
import { ReviewRoutedFindings } from './review-routed-findings';

const fixture = vi.hoisted(() => ({
  query: { error: null as ApiError | null, isFetching: false, refetch: vi.fn() },
  paging: { cursor: 'continuation-token', number: 2, previous: vi.fn(), next: vi.fn() },
  fail: vi.fn(),
}));

vi.mock('@tanstack/react-query', () => ({
  useQuery: () => fixture.query,
  useQueryClient: () => ({ invalidateQueries: vi.fn() }),
}));
vi.mock('react', async (load) => ({
  ...(await load<typeof import('react')>()),
  useEffect: (effect: () => void) => effect(),
}));
vi.mock('./workspace', async (load) => ({
  ...(await load<typeof import('./workspace')>()),
  usePaging: () => fixture.paging,
  useWorkspace: () => ({ session: {}, key: [], fail: fixture.fail }),
}));

describe('Routed findings continuation error', () => {
  beforeEach(() => {
    fixture.query.error = null;
    fixture.query.isFetching = false;
    fixture.paging.number = 2;
    fixture.fail.mockClear();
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

  it('disables pager and retry during a continuation refetch', () => {
    fixture.query.error = new ApiError('store_unavailable', 'later', 503);
    fixture.query.isFetching = true;
    const html = renderToStaticMarkup(<ReviewRoutedFindings />);
    expect(html).toContain('aria-label="Previous routed findings" disabled=""');
    expect(html).toContain('disabled="">Retry routed findings');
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
