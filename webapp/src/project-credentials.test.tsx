import { expect, it, vi } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import type { ProjectCredential } from './api';
import { ActsAsChoice } from './project-lifecycle';
import { WorkspaceContext, type Session } from './workspace';

const key = ['fc', 'session', 'instance_one', 'project_one', ''];
const login: ProjectCredential = { id: 'credential_one', kind: 'personal', permissions: ['read'] };

it('offers one worker or every worker, but only every worker for a login used elsewhere', () => {
  const client = new QueryClient();
  client.setQueryData([...key, 'workers', 'acts-as'], {
    items: [{ id: 'worker_one', name: 'Builder' }],
    has_more: false,
  });
  const session = { api: {}, controller: new AbortController() } as unknown as Session;
  const render = (item: ProjectCredential, value: string) =>
    renderToStaticMarkup(
      <QueryClientProvider client={client}>
        <WorkspaceContext.Provider
          value={{ session, key, home: '/projects/project_one', ready: true, selectWorker: vi.fn(), fail: vi.fn() }}
        >
          <ActsAsChoice item={item} value={value} onChange={vi.fn()} />
        </WorkspaceContext.Provider>
      </QueryClientProvider>,
    );
  try {
    const one = render(login, 'worker_one');
    expect(one).toContain('Builder');
    expect(one).toContain('Every worker');
    expect(one).toContain('no longer be able to sign in');
    const shared = render({ ...login, other_projects: ['Two'] }, '');
    expect(shared).not.toContain('Builder');
    expect(shared).toContain('Every worker');
    expect(shared).toContain('used in other projects');
  } finally {
    client.clear();
  }
});
