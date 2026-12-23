import { QueryClient, QueryClientProvider, QueryObserver } from '@tanstack/react-query';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter } from 'react-router';
import { describe, expect, it, vi } from 'vitest';
import { refreshSameSearch, SearchPage } from './search-page';
import type { SearchResults } from './types';
import { WorkspaceContext } from './workspace';

const key = ['instance_one', 'session_one', 'project_one'];
const first = [...key, 'search', 'backup', 'job', ''];
const later = [...key, 'search', 'backup', 'job', 'next'];
const otherKind = [...key, 'search', 'backup', 'note', ''];
const otherQuery = [...key, 'search', 'deploy', 'job', ''];
const otherSession = ['instance_one', 'session_two', 'project_one', 'search', 'backup', 'job', ''];
const initial: SearchResults = {
  project_id: 'project_one',
  query: 'backup',
  kind: 'job',
  counts: { job: 0, note: 0, finding: 0 },
  items: [],
  has_more: false,
  indexing: true,
};
const finished = { ...initial, indexing: false };

function view(client: QueryClient, load: () => Promise<SearchResults>) {
  return renderToStaticMarkup(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/projects/project_one/search?q=backup&kind=job']}>
        <WorkspaceContext.Provider
          value={
            {
              session: {
                project: { id: 'project_one' },
                api: { search: load },
                controller: new AbortController(),
                projectController: new AbortController(),
              },
              key,
              home: '/projects/project_one',
              fail: vi.fn(),
            } as never
          }
        >
          <SearchPage />
        </WorkspaceContext.Provider>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe('submitting the current search again', () => {
  it('refreshes a fresh incomplete result with the actual query provider and preserves other search scopes', async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const load = vi.fn(async () => finished);
    for (const cacheKey of [first, later, otherKind, otherQuery, otherSession]) client.setQueryData(cacheKey, initial);
    const observer = new QueryObserver(client, { queryKey: first, queryFn: load, staleTime: 30_000 });
    const unsubscribe = observer.subscribe(() => {});
    try {
      expect(view(client, load)).toContain('still reading older records');
      expect(load).not.toHaveBeenCalled();
      expect(refreshSameSearch(client, key, 'backup', 'deploy', 'job', true)).toBeUndefined();
      expect(refreshSameSearch(client, key, 'backup', 'backup', 'job', false)).toBeUndefined();
      const refresh = refreshSameSearch(client, key, 'backup', 'backup', 'job', true);
      expect(refresh).toBeDefined();
      await refresh;
      expect(load).toHaveBeenCalledTimes(1);
      expect(client.getQueryData(first)).toEqual(finished);
      expect(view(client, load)).not.toContain('still reading older records');
      expect(client.getQueryState(later)?.isInvalidated).toBe(true);
      for (const cacheKey of [otherKind, otherQuery, otherSession]) {
        expect(client.getQueryState(cacheKey)?.isInvalidated).toBe(false);
        expect(client.getQueryData(cacheKey)).toEqual(initial);
      }
    } finally {
      unsubscribe();
      client.clear();
    }
  });

  it('refreshes the active later page and shares an in-flight read rather than cancelling it', async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    client.setQueryData(first, initial);
    client.setQueryData(later, initial);
    let resolve!: (value: SearchResults) => void;
    const pending = new Promise<SearchResults>((done) => {
      resolve = done;
    });
    let signal: AbortSignal | undefined;
    const load = vi.fn((context: { signal: AbortSignal }) => {
      signal = context.signal;
      return pending;
    });
    const observer = new QueryObserver(client, { queryKey: later, queryFn: load, staleTime: 30_000 });
    const unsubscribe = observer.subscribe(() => {});
    try {
      const one = refreshSameSearch(client, key, 'backup', 'backup', 'job', true);
      const two = refreshSameSearch(client, key, 'backup', 'backup', 'job', true);
      expect(load).toHaveBeenCalledTimes(1);
      expect(signal?.aborted).toBe(false);
      expect(client.getQueryState(first)?.isInvalidated).toBe(true);
      resolve(finished);
      await Promise.all([one, two]);
      expect(observer.getCurrentResult().data).toEqual(finished);
      expect(load).toHaveBeenCalledTimes(1);
    } finally {
      resolve(finished);
      unsubscribe();
      client.clear();
    }
  });
});
