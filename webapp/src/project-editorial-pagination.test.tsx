import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { expect, it, vi } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter } from 'react-router';
import { ApiError } from './api';
import { ProjectMap } from './project-map';
import { WorkspaceContext, type WorkspaceValue } from './workspace';

const hooks = vi.hoisted(() => ({ useEffect: vi.fn(), useInfiniteQuery: vi.fn() }));
vi.mock('react', async (importOriginal) => ({
  ...(await importOriginal<typeof import('react')>()),
  useEffect: hooks.useEffect,
}));
vi.mock('@tanstack/react-query', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@tanstack/react-query')>()),
  useInfiniteQuery: hooks.useInfiniteQuery,
}));

function pageWithError(error: ApiError) {
  hooks.useEffect.mockClear();
  hooks.useInfiniteQuery.mockReturnValueOnce({
    data: {
      pages: [
        {
          items: [
            {
              id: 'overview',
              kind: 'section',
              title: 'Release overview',
              state: '',
              description: '',
              phases: [],
              links: [],
            },
          ],
        },
      ],
    },
    error,
    isFetchNextPageError: true,
    isPending: false,
    hasNextPage: true,
  });
  const fail = vi.fn();
  const value: WorkspaceValue = {
    session: {} as WorkspaceValue['session'],
    key: ['fixture'],
    home: '/project-fixture',
    ready: true,
    fail,
    selectWorker: () => undefined,
  };
  const html = renderToStaticMarkup(
    <MemoryRouter>
      <WorkspaceContext.Provider value={value}>
        <QueryClientProvider client={new QueryClient()}>
          <ProjectMap />
        </QueryClientProvider>
      </WorkspaceContext.Provider>
    </MemoryRouter>,
  );
  // Server rendering does not run effects. Run only the editorial effect
  // registered for this injected query error and the existing failure handler.
  const effect = hooks.useEffect.mock.calls.find(([, deps]) => deps?.includes(error) && deps?.includes(fail));
  expect(effect).toBeDefined();
  effect?.[0]();
  return { html, fail };
}

it('keeps the desktop editorial body in one column without changing the detail grid', async () => {
  const fs = await vi.importActual<{ readFileSync(path: URL, encoding: 'utf8'): string }>('node:fs');
  const editorialCSS = fs.readFileSync(new URL('./editorial.css', import.meta.url), 'utf8');
  expect(editorialCSS).toMatch(
    /^\.project-editorial-entry\.return_point\s*\{[^}]*grid-template-columns:\s*minmax\(0, 1fr\);/mu,
  );
  expect(editorialCSS).toContain('grid-template-columns: repeat(2, minmax(0, 1fr));');
});

it('hides cached rows immediately and routes a terminal next-page result to the existing reconnect handler', () => {
  const error = new ApiError('unauthorized', 'Reconnect');
  const { html, fail } = pageWithError(error);
  expect(fail).toHaveBeenCalledExactlyOnceWith(error);
  expect(html).not.toContain('Release overview');
  expect(html).not.toContain('More Project content could not be loaded');
});

it('keeps nonterminal pagination errors recoverable in place', () => {
  const { html, fail } = pageWithError(new ApiError('unavailable', 'Try later'));
  expect(fail).not.toHaveBeenCalled();
  expect(html).toContain('More Project content could not be loaded');
  expect(html).toContain('Release overview');
});
