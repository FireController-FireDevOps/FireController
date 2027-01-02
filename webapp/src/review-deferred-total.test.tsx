import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderToStaticMarkup } from 'react-dom/server';
import { expect, it, vi } from 'vitest';
import { ApiError } from './api';
import { useDeferredTotal } from './review-deferred-findings';
import { WorkspaceContext } from './workspace';

// Static rendering skips effects, so run them as they are declared.
vi.mock('react', async (load) => ({
  ...(await load<typeof import('react')>()),
  useEffect: (effect: () => void) => effect(),
}));

function Total() {
  return <>{String(useDeferredTotal(27).total)}</>;
}

it('hands a refused count to the workspace, so ended access asks for a new sign-in', async () => {
  const refused = new ApiError('forbidden', 'Access ended', 403);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, retryOnMount: false } } });
  await client.prefetchQuery({
    queryKey: ['k', 'reviews', 'current', 'deferred-findings', 27, 'total'],
    queryFn: () => Promise.reject(refused),
  });
  const fail = vi.fn();
  const session = { api: {}, controller: new AbortController(), project: { id: 'project_one' } };
  try {
    const html = renderToStaticMarkup(
      <QueryClientProvider client={client}>
        <WorkspaceContext.Provider value={{ session, key: ['k'], home: '/projects/one', fail } as never}>
          <Total />
        </WorkspaceContext.Provider>
      </QueryClientProvider>,
    );
    expect(html).toBe('undefined');
    expect(fail).toHaveBeenCalledWith(refused);
  } finally {
    client.clear();
  }
});
