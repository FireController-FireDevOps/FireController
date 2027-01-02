import { expect, it, vi } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import type { ProjectCredential } from './api';
import { BrowserActionMemory } from './browser-actions';
import { ActsAsChoice, CredentialsPanel, WorkerCreatePanel } from './project-lifecycle';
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
        <WorkspaceContext.Provider value={{ session, key, home: '/projects/project_one', fail: vi.fn() }}>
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

it('reopens unknown writes with the exact saved values, even after a grant refresh', async () => {
  const client = new QueryClient();
  const actions = new BrowserActionMemory(() => 'fixture-key');
  const controller = new AbortController();
  const session = { api: {}, controller, actions } as unknown as Session;
  client.setQueryData([...key, 'project-credentials'], [{ ...login, permissions: ['read', 'write'] }]);
  client.setQueryData([...key, 'workers', 'acts-as'], { items: [{ id: 'worker_one', name: 'Builder' }] });
  const retain = async (slot: string[], input: unknown) => {
    await expect(
      actions.run(
        JSON.stringify(slot),
        input,
        async () => {
          throw new Error('lost');
        },
        controller.signal,
      ),
    ).rejects.toThrow('lost');
  };
  await retain(['credential-access', login.id], {
    expected: ['read'],
    permissions: ['read', 'write'],
    actsAs: 'worker_one',
    actor: 'actor',
  });
  await retain(['credential-label', login.id], { label: 'Original label', actor: 'actor' });
  await retain(['credential-add'], {
    credential: 'credential_original',
    permissions: ['read'],
    workers: ['worker_one'],
    actor: 'actor',
  });
  await retain(['worker-create'], { name: 'Original name', workerType: 'permanent', actor: 'actor' });
  try {
    const html = renderToStaticMarkup(
      <QueryClientProvider client={client}>
        <WorkspaceContext.Provider value={{ session, key, home: '/projects/project_one', fail: vi.fn() }}>
          <CredentialsPanel />
          <WorkerCreatePanel />
        </WorkspaceContext.Provider>
      </QueryClientProvider>,
    );
    const inputs = html.match(/<input [^>]*>/gu) ?? [];
    for (const value of ['credential_original', 'Original name', 'Original label', 'worker_one'])
      expect(inputs.find((field) => field.includes(`value="${value}"`))).toContain('disabled=""');
    expect(html).toMatch(/aria-label="Acts as" disabled=""[^>]*>.*?value="worker_one" selected=""/su);
    expect(html).toContain('value="permanent" selected=""');
    expect(html).toContain('type="checkbox" disabled=""');
    expect(html).not.toContain('checked=""');
    expect(html.match(/<button type="button" class="text-button">Try again/g)).toHaveLength(4);
  } finally {
    client.clear();
  }
});

it('shows recorded login dates and identifies unknown dates on earlier logins', () => {
  const client = new QueryClient();
  const session = {
    api: {},
    controller: new AbortController(),
    actions: new BrowserActionMemory(),
  } as unknown as Session;
  const created_at = '2026-10-11T00:00:00Z';
  const last_used_at = '2026-10-12T00:00:00Z';
  client.setQueryData(
    [...key, 'project-credentials'],
    [
      { ...login, created_at, last_used_at },
      { ...login, id: 'credential_earlier' },
    ],
  );
  try {
    const html = renderToStaticMarkup(
      <QueryClientProvider client={client}>
        <WorkspaceContext.Provider value={{ session, key, home: '/projects/project_one', fail: vi.fn() }}>
          <CredentialsPanel />
        </WorkspaceContext.Provider>
      </QueryClientProvider>,
    );
    expect(html).toContain(created_at);
    expect(html).toContain(last_used_at);
    expect(html).toContain('Creation date unknown');
    expect(html).toContain('Last use unknown');
  } finally {
    client.clear();
  }
});
