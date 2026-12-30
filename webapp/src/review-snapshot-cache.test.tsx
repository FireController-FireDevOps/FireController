import { QueryClient, type QueryKey } from '@tanstack/react-query';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter, Route, Routes } from 'react-router';
import { describe, expect, it, vi } from 'vitest';
import { ApiError } from './api';
import { ReviewPullView } from './review-workspace';

type CapturedQuery = { queryKey: QueryKey; queryFn: (context: { signal: AbortSignal }) => unknown };

const state = vi.hoisted(() => ({
  reviewPull: vi.fn(),
  query: undefined as CapturedQuery | undefined,
}));

vi.mock('@tanstack/react-query', async (load) => ({
  ...(await load<object>()),
  useQuery: (query: CapturedQuery) => {
    // The pull view also reads progress and nextReviews; capture only the pull read.
    if (query.queryKey.includes('pull')) state.query = query;
    return { isPending: true };
  },
}));
vi.mock('./workspace', async (load) => ({
  ...(await load<object>()),
  useWorkspace: () => ({
    session: { controller: new AbortController(), api: { reviewPull: state.reviewPull } },
    key: ['test-workspace', 'test-source'],
    home: '/project',
  }),
  ReadState: () => null,
}));
vi.mock('./review-routed-findings', () => ({ ReviewRoutedFindings: () => null }));
vi.mock('./review-deferred-findings', () => ({ ReviewDeferredFindings: () => null }));
vi.mock('./review-obligations', () => ({ ReviewObligations: () => null }));

describe('review pull snapshot cache identity', () => {
  it('does not serve a warm current response for an invalid explicit snapshot', async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const current = { snapshot_id: 'present' };
    const archived = { snapshot_id: 'archived' };
    const invalid = new ApiError('not_found', 'No stored observation', 404);
    state.reviewPull.mockImplementation((_number, selection) => {
      if (selection === undefined) return Promise.resolve(current);
      if (selection === 'archived') return Promise.resolve(archived);
      return Promise.reject(invalid);
    });

    const load = (suffix: string) => {
      state.query = undefined;
      renderToStaticMarkup(
        <MemoryRouter initialEntries={['/pull/3251' + suffix]}>
          <Routes>
            <Route path="/pull/:number" element={<ReviewPullView />} />
          </Routes>
        </MemoryRouter>,
      );
      const query = state.query as CapturedQuery | undefined;
      if (!query) throw new Error('ReviewPullView did not register a query');
      return client.fetchQuery({ ...query, staleTime: Infinity });
    };

    try {
      await expect(load('')).resolves.toBe(current);
      await expect(load('?snapshot=current')).rejects.toBe(invalid);
      await expect(load('?snapshot=archived')).resolves.toBe(archived);
      await expect(load('')).resolves.toBe(current);
      await expect(load('?snapshot=archived')).resolves.toBe(archived);
      expect(state.reviewPull.mock.calls.map(([number, selection]) => [number, selection])).toEqual([
        [3251, undefined],
        [3251, 'current'],
        [3251, 'archived'],
      ]);
    } finally {
      client.clear();
    }
  });
});
