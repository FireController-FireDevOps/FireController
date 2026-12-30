import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { prerender } from 'react-dom/static';
import { createMemoryRouter, RouterProvider } from 'react-router';
import { afterEach, expect, it, vi } from 'vitest';
import App from './App';

afterEach(() => vi.unstubAllGlobals());

async function open(path: string) {
  vi.stubGlobal('window', { location: { search: '' } });
  const router = createMemoryRouter([{ path: '*', element: <App /> }], { initialEntries: [path] });
  try {
    const { prelude } = await prerender(
      <QueryClientProvider client={new QueryClient()}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    );
    return await new Response(prelude).text();
  } finally {
    router.dispose();
  }
}

// Their code loads on its own, so each address must still open its own page.
it('opens the connected app pages at their addresses', async () => {
  const [apps, consent] = [await open('/oauth/apps'), await open('/oauth/authorize?client_id=app')];
  expect(apps).toContain('Connected apps');
  expect(consent).toContain('oauth-page');
  expect(consent).not.toContain('Connected apps');
});
