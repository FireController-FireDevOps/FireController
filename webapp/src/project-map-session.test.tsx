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

function cachedEditorialError(
  kind: 'refresh' | 'next' | 'initial',
  terminal: boolean,
  fetching = false,
  moved = false,
  restart = false,
) {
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
                ...(restart ? { restartCursor: 'next' } : {}),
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
              ...(moved
                ? [
                    {
                      items: [
                        { id: 'section_one', title: 'Moved duplicate', kind: 'section', phases: [], links: [] },
                        { id: 'section_two', title: 'Later section', kind: 'section', phases: [], links: [] },
                      ],
                    },
                  ]
                : []),
            ],
          },
    error,
    isPending: false,
    isLoadingError: kind === 'initial',
    hasNextPage: kind !== 'initial',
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

it('keeps the first occurrence of a moved editorial entry in its link and article', () => {
  const { html } = cachedEditorialError('next', false, false, true);
  expect(html.match(/href="#section_one"/gu)).toHaveLength(1);
  expect(html.match(/id="section_one"/gu)).toHaveLength(1);
  expect(html).toContain('Cached overview');
  expect(html).toContain('Later section');
  expect(html).not.toContain('Moved duplicate');
  expect(html).toContain('data-browser-window-unsafe="true"');
});

it('drops the offending cursor suffix without replacing the retained prefix', () => {
  cachedEditorialError('next', false);
  const options = fixture.select.mock.calls.at(-1)?.[0];
  const first = { items: [{ id: 'one' }], has_more: true, cursor: 'next' };
  const next = { items: [{ id: 'one' }, { id: 'two' }] };
  const safe = options.structuralSharing(undefined, { pages: [first, next], pageParams: [undefined, 'next'] });
  expect(safe).toEqual({ pages: [{ ...first, restartCursor: 'next' }], pageParams: [undefined] });
  expect(options.getNextPageParam(safe.pages[0], safe.pages, undefined, safe.pageParams)).toBeUndefined();
});

it('retains the prefix and offers first-page retry instead of continuing the suspect chain', () => {
  const { html } = cachedEditorialError('next', false, false, false, true);
  expect(html).toContain('Cached overview');
  expect(html).toContain('Retry refreshing Project content');
  expect(html).not.toContain('Load more Project content');
});

describe('cached editorial read errors', () => {
  it('labels a pending refresh as stale content without reporting a failure', () => {
    const { html, fail } = cachedEditorialError('next', false, true, false, true);
    expect(html).toContain('Cached overview');
    expect(html).toContain('Showing previously loaded Project content.');
    expect(html).not.toContain('Project content could not be refreshed.');
    expect(fail).not.toHaveBeenCalled();
  });

  it.each(['refresh', 'next'] as const)('forwards the original terminal %s error', (kind) => {
    const { html, error, fail } = cachedEditorialError(kind, true, false, true);
    expect(html).not.toMatch(/Cached overview|Later section|Project sections/);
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
    expect(html).toContain('Project content could not be refreshed.');
    expect(html).not.toContain('Load more Project content');
    expect(fail).not.toHaveBeenCalled();
  });
});

describe('initial editorial read errors', () => {
  it('offers a first-page retry for a nonterminal read error', () => {
    const { html } = cachedEditorialError('initial', false);
    expect(html).toContain('Retry refreshing Project content');
    expect(html).not.toContain('Project content may be out of date.');
    expect(html).not.toContain('Load more Project content');
  });

  it('forwards a terminal first-page error without offering a retry', () => {
    const { html, error, fail } = cachedEditorialError('initial', true);
    expect(html).not.toContain('Retry refreshing Project content');
    expect(fail).toHaveBeenCalledExactlyOnceWith(error);
  });
});
