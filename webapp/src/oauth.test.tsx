import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { readFileSync } from 'node:fs';
import { prerender } from 'react-dom/static';
import { createMemoryRouter, RouterProvider } from 'react-router';
import { afterEach, expect, it, vi } from 'vitest';
import App from './App';
import { compactCss } from './css-source.test-support';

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

// The old 28rem table pushed the hidden Actions heading outside a 390px page
// when the project had no Change workers button.
it('fits disconnect confirmation and project details on phones', () => {
  const css = compactCss(readFileSync(new URL('./oauth.css', import.meta.url), 'utf8'));
  const phone = css.split('@media(max-width:650px){')[1];
  expect(phone).toContain('.oauth-app-head{flex-wrap:wrap}');
  expect(phone).not.toContain('.oauth-grant-table{min-width:28rem');
  expect(phone).toContain('.oauth-grant-table tbody tr{display:grid');
  expect(phone).toContain('.oauth-grant-table td[data-label]::before{content:attr(data-label)');
});
