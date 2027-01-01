import { describe, expect, it, vi } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { prerender } from 'react-dom/static';
import { MemoryRouter, createMemoryRouter, RouterProvider } from 'react-router';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import App, { ProjectPage, Workspace } from './App';
import { WorkspaceContext, type Session } from './workspace';
import type { ProjectMapEntry } from './types';

// Static rendering skips effects. Exercise the settled signed-out page here.
// App.connection.test.tsx checks the first paint before the session lookup.
vi.mock('./session-lookup', () => ({ useSessionLookup: () => true }));

vi.mock('./public-site', async (original) => ({
  ...(await original<typeof import('./public-site')>()),
  PublicProjectAddress: ({ address }: { address: string }) => (
    <div data-public-address={address}>APPROVED_PUBLIC_CONTENT</div>
  ),
}));
vi.mock('./visitor', async (original) => ({
  ...(await original<typeof import('./visitor')>()),
  useVisit: () => ({ status: 'none' }),
}));
vi.mock('./delivery-hero', async (original) => ({
  ...(await original<typeof import('./delivery-hero')>()),
  DeliveryHero: ({ children }: { children: React.ReactNode }) => <div data-private-hero>{children}</div>,
}));
vi.mock('./review-workspace', async (original) => ({
  ...(await original<typeof import('./review-workspace')>()),
  ReviewQueueView: () => <div data-shared-reviews>Current review queue</div>,
}));
const home = '/projects/example';
const session = {
  nonce: 'connection',
  instanceId: 'instance',
  project: {
    id: 'project_one',
    handle: 'example',
    name: 'Example',
    repository: 'owner/example',
    github_repository_id: 1,
  },
  controller: new AbortController(),
  api: { browserCapabilities: { can_edit_presentation: false } },
  actions: { unresolved: 0, subscribe: () => () => {} },
} as unknown as Session;
const key = ['fc', session.nonce, session.instanceId, session.project.id, ''];
const entry: ProjectMapEntry = {
  id: 'entry_current',
  project_id: 'project_one',
  kind: 'section',
  title: 'Current working section',
  description: 'PRIVATE_WORKING_CONTENT',
  state: '',
  where: '',
  next: '',
  trigger: '',
  phases: [],
  links: [],
  archived: false,
  revision: 3,
  created_at: '',
  updated_at: '',
};
function render(path: string, workspace = false) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData([...key, 'map-overview'], { project_id: 'project_one', areas: [], pieces: [], active_jobs: 0 });
  client.setQueryData([...key, 'map-editorial'], {
    pages: [{ items: [entry], has_more: false }],
    pageParams: [undefined],
  });
  try {
    return renderToStaticMarkup(
      <MemoryRouter initialEntries={[path]}>
        <QueryClientProvider client={client}>
          <WorkspaceContext.Provider value={{ session, key, home, fail: () => {} }}>
            {workspace ? (
              <Workspace session={session} metadataStatus="live" reconnectProjectUpdates={() => {}} fail={() => {}} />
            ) : (
              <ProjectPage />
            )}
          </WorkspaceContext.Provider>
        </QueryClientProvider>
      </MemoryRouter>,
    );
  } finally {
    client.clear();
  }
}

describe('one Project view with separate publication authority', () => {
  it.each([
    ['notes', 'Reminders and reference notes your agents left for later.'],
    ['search?q=lantern', 'aria-label="Search jobs, notes and findings"'],
  ])('opens a direct link to %s after its code loads', async (route, expected) => {
    const client = new QueryClient();
    try {
      const { prelude } = await prerender(
        <MemoryRouter initialEntries={[home + '/' + route]}>
          <QueryClientProvider client={client}>
            <Workspace session={session} metadataStatus="live" reconnectProjectUpdates={() => {}} fail={() => {}} />
          </QueryClientProvider>
        </MemoryRouter>,
      );
      const html = await new Response(prelude).text();
      expect(html).toContain(expected);
    } finally {
      client.clear();
    }
  });
  it('opens a linked Settings section after its code loads', async () => {
    const client = new QueryClient();
    try {
      const { prelude } = await prerender(
        <MemoryRouter initialEntries={[`${home}/settings?section=queue-sorting`]}>
          <QueryClientProvider client={client}>
            <Workspace session={session} metadataStatus="live" reconnectProjectUpdates={() => {}} fail={() => {}} />
          </QueryClientProvider>
        </MemoryRouter>,
      );
      const html = await new Response(prelude).text();
      expect(html).toContain('<h2>Settings</h2>');
      expect(html).toContain('<h3>Queue sorting</h3>');
    } finally {
      client.clear();
    }
  });
  it('shows current entries without duplicating Delivery and Reviews', () => {
    const html = render(`${home}/project`);
    expect(html).toContain('PRIVATE_WORKING_CONTENT');
    expect(html).toMatch(/>Private<.*>Public version ↗</u);
    expect(html).toContain('href="/projects/example/project?view=public"');
    expect(html).not.toContain('data-shared-work');
    expect(html).not.toContain('data-shared-reviews');
    expect(html).not.toContain('APPROVED_PUBLIC_CONTENT');
  });
  it("folds the banner on inboxes and workers' pages, one tap from open", () => {
    for (const path of [`${home}/inbox`, `${home}/workers/worker_one`]) {
      const own = render(path, true);
      expect(own).toMatch(/<details class="folded-hero"><summary>[^<]+<\/summary><\/details>/u);
      expect(own).not.toContain('data-private-hero');
      expect(own).toMatch(/<h1 class="visually-hidden">[^<]+<\/h1>/u);
    }
    const html = render(`${home}/jobs`, true);
    expect(html).not.toContain('folded-hero');
    expect(html).toContain('data-private-hero');
  });
  it('selects approved content for preview without rendering current private entries or work', () => {
    const html = render(`${home}/project?view=public`, true);
    expect(html).toContain('APPROVED_PUBLIC_CONTENT');
    expect(html).toMatch(/>Public<.*>Private version ↗</u);
    expect(html).not.toContain('PRIVATE_WORKING_CONTENT');
    expect(html).not.toContain('data-private-hero');
    expect(html).not.toContain('data-shared-work');
    expect(html).not.toContain('data-shared-reviews');
    const navigation = html.match(/<nav class="navigation"[^>]*>(.*?)<\/nav>/u)![1];
    expect(navigation.match(/href="\/projects\/example\/project"/gu)).toHaveLength(1);
    expect(navigation).not.toContain('/map');
    expect(navigation).not.toContain('Project map');
  });
  it('keeps anonymous Project requests on the approved content path even when private entries are cached', () => {
    const client = new QueryClient();
    client.setQueryData([...key, 'map-editorial'], {
      pages: [{ items: [entry], has_more: false }],
      pageParams: [undefined],
    });
    vi.stubGlobal('sessionStorage', { getItem: () => null });
    const router = createMemoryRouter([{ path: '*', element: <App /> }], { initialEntries: [`${home}/project`] });
    try {
      const html = renderToStaticMarkup(
        <QueryClientProvider client={client}>
          <RouterProvider router={router} />
        </QueryClientProvider>,
      );
      expect(html).toContain('APPROVED_PUBLIC_CONTENT');
      expect(html).not.toContain('PRIVATE_WORKING_CONTENT');
      expect(html).not.toContain('data-shared-work');
      expect(html).not.toContain('Working version');
    } finally {
      router.dispose();
      client.clear();
      vi.unstubAllGlobals();
    }
  });
});
