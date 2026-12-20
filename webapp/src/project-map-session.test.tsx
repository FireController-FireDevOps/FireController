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
  useEffect: (effect: () => unknown) => {
    fixture.effects.push(effect);
  },
}));
vi.mock('@tanstack/react-query', async (original) => ({
  ...(await original<typeof import('@tanstack/react-query')>()),
  useInfiniteQuery: fixture.select,
}));
vi.mock('./browser-session', async (original) => ({
  ...(await original<typeof import('./browser-session')>()),
  terminalBrowserSession: fixture.isTerminal,
}));

function cachedEditorialError(kind: 'refresh' | 'next', terminal: boolean, fetching = false) {
  const error = new ApiError('synthetic_read_error', 'Synthetic read error');
  const fail = vi.fn();
  fixture.effects.length = 0;
  fixture.isTerminal.mockReset().mockImplementation((candidate) => candidate === error && terminal);
  fixture.select.mockReturnValueOnce({
    data: {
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
          ],
        },
      ],
    },
    error,
    isPending: false,
    hasNextPage: true,
    isFetching: fetching,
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
        <QueryClientProvider client={new QueryClient()}>
          <ProjectMap />
        </QueryClientProvider>
      </WorkspaceContext.Provider>
    </MemoryRouter>,
  );
  for (const effect of fixture.effects) effect();
  return { html, error, fail };
}

describe('cached editorial read errors', () => {
  it.each(['refresh', 'next'] as const)('forwards the original terminal %s error', (kind) => {
    const { error, fail } = cachedEditorialError(kind, true);
    expect(fail).toHaveBeenCalledExactlyOnceWith(error);
  });

  it('disables continuation while the current editorial query is fetching', () => {
    const { html } = cachedEditorialError('next', false, true);
    expect(html).toContain('<button type="button" disabled="">Load more Project content</button>');
  });

  it('preserves cached content on a nonterminal refresh error', () => {
    const { html, fail } = cachedEditorialError('refresh', false);
    expect(html).toContain('Cached overview');
    expect(html).toContain('Retry refreshing Project content');
    expect(html).not.toContain('Load more Project content');
    expect(fail).not.toHaveBeenCalled();
  });
});
