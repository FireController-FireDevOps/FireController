import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { describe, expect, it, vi } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter } from 'react-router';
import { ApiError } from './api';
import { ProjectMap } from './project-map';
import { WorkspaceContext, type WorkspaceValue } from './workspace';

const fixture = vi.hoisted(() => ({
  effects: [] as Array<() => unknown>,
  select: vi.fn(),
  isTerminal: vi.fn(),
}));
vi.mock('react', async (original) => ({
  ...(await original<typeof import('react')>()),
  useEffect: (effect: () => unknown) => { fixture.effects.push(effect); },
}));
vi.mock('@tanstack/react-query', async (original) => ({
  ...(await original<typeof import('@tanstack/react-query')>()),
  useInfiniteQuery: fixture.select,
}));
vi.mock('./browser-session', async (original) => ({
  ...(await original<typeof import('./browser-session')>()),
  terminalBrowserSession: fixture.isTerminal,
}));

function cachedEditorialError(kind: 'refresh' | 'next' | 'initial' | 'pending', terminal: boolean, moved = false) {
  const error = new ApiError('synthetic_read_error', 'Synthetic read error');
  const fail = vi.fn();
  fixture.effects.length = 0;
  fixture.isTerminal.mockReset().mockImplementation((candidate) => candidate === error && terminal);
  fixture.select.mockReturnValueOnce({
    data:
      kind === 'initial'
        ? undefined
        : {
            pages: [
              {
                items: [
                  {
                    id: 'section_one',
                    title: 'Cached overview',
                    kind: 'section',
                    phases: [],
                    links: [],
                  },
                  {
                    id: 'section_two',
                    title: 'Cached second section',
                    kind: 'section',
                    phases: [],
                    links: [],
                  },
                ],
              },
              ...(moved ? [{ items: [], restartCursor: 'next-page' }] : []),
            ],
          },
    error: kind === 'pending' ? undefined : error,
    isFetching: kind === 'pending',
    hasNextPage: moved,
    isPending: false,
    isLoadingError: kind === 'initial',
    isRefetchError: kind === 'refresh',
    isFetchNextPageError: kind === 'next',
  });
  const workspace: WorkspaceValue = {
    session: {} as WorkspaceValue['session'],
    home: '/workspace',
    key: ['inert-fixture'],
    ready: true,
    fail,
    selectWorker: () => undefined,
  };
  const html = renderToStaticMarkup(
    <MemoryRouter>
      <WorkspaceContext.Provider value={workspace}>
        <QueryClientProvider client={new QueryClient()}><ProjectMap /></QueryClientProvider>
      </WorkspaceContext.Provider>
    </MemoryRouter>,
  );
  for (const effect of fixture.effects) effect();
  return { html, error, fail };
}

describe('cached editorial read errors', () => {
  it('keeps stale content neutral while a bounded refresh is pending', () => {
    const { html, fail } = cachedEditorialError('pending', false, true);
    expect(html).toContain('Cached overview');
    expect(html).toContain('Showing previously loaded Project content.');
    expect(html).not.toContain('Project content could not be refreshed.');
    expect(fail).not.toHaveBeenCalled();
  });

  it('drops an overlapping cursor suffix and retains the original prefix', () => {
    cachedEditorialError('next', false);
    const options = fixture.select.mock.calls.at(-1)?.[0];
    const retained = { items: [{ id: 'one' }], has_more: true, cursor: 'next' };
    const overlapping = { items: [{ id: 'one' }, { id: 'two' }] };
    const fresh = { pages: [retained, overlapping], pageParams: [undefined, 'next'] };
    const safe = options.structuralSharing(undefined, fresh);
    expect(safe).toEqual({
      pages: [{ ...retained, restartCursor: 'next' }],
      pageParams: [undefined],
    });
    expect(options.getNextPageParam(safe.pages[0], safe.pages, undefined, safe.pageParams)).toBeUndefined();
  });

  it('withholds continuation and offers a first-page retry for a retained restart', () => {
    const { html } = cachedEditorialError('next', false, true);
    expect(html).toContain('Cached overview');
    expect(html).toContain('Retry refreshing Project content');
    expect(html).not.toContain('Load more Project content');
  });

  it('offers an explicit first-page retry even with no cached content', () => {
    const { html } = cachedEditorialError('initial', false);
    expect(html).toContain('Retry refreshing Project content');
    expect(html).not.toContain('Load more Project content');
    expect(fixture.select.mock.calls.at(-1)?.[0]).toMatchObject({ refetchOnMount: false });
  });

  it('keeps an ordinary continuation failure separate from first-page retry', () => {
    const { html } = cachedEditorialError('next', false);
    expect(html).toContain('More Project content could not be loaded');
    expect(html).not.toContain('Retry refreshing Project content');
  });

  it.each(['refresh', 'next'] as const)('forwards the original terminal %s error', (kind) => {
    const { html, error, fail } = cachedEditorialError(kind, true);
    expect(html).not.toMatch(/Cached overview|Cached second section|Project sections/);
    expect(fail).toHaveBeenCalledExactlyOnceWith(error);
  });

  it('preserves cached content on a nonterminal refresh error', () => {
    const { html, fail } = cachedEditorialError('refresh', false);
    expect(html).toContain('Cached overview');
    expect(html).toContain('Project content could not be refreshed.');
    expect(fail).not.toHaveBeenCalled();
  });
});
