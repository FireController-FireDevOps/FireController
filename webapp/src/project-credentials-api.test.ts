import { afterEach, describe, expect, it, vi } from 'vitest';
import { Api } from './api';

const project = { id: 'project_one', name: 'One', github_repository_id: 1, repository: 'owner/repo' };
const clients: Api[] = [];
const json = (value: unknown, status = 200) =>
  new Response(JSON.stringify(value), { status, headers: { 'content-type': 'application/json' } });
async function connected(manager = true) {
  vi.stubGlobal('location', { origin: 'https://service.example' });
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) =>
      String(input).endsWith('/instance')
        ? json({ instance_id: 'instance_one' })
        : String(input).endsWith('/browser-session')
          ? json({
              session_id: JSON.parse(String(init?.body)).session_id,
              instance_id: 'instance_one',
              project_id: project.id,
              expires_at: '2099-01-01T00:00:00Z',
              allow_writes: true,
              can_edit_presentation: manager,
            })
          : json(project),
    ),
  );
  const api = new Api('PRIVATE_CREDENTIAL', project.id);
  clients.push(api);
  await api.connect();
  await api.startBrowserSession();
  return api;
}
afterEach(() => {
  clients.splice(0).forEach((api) => api.close());
  vi.unstubAllGlobals();
});

// The Access panel's Change access control (docs/project-lifecycle.md#changing-access).
describe('project credential access change', () => {
  it('sends the seen permissions as expected_permissions with the new level and original key', async () => {
    const api = await connected();
    const calls: { method?: string; path: string; body: unknown; key: string | null }[] = [];
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        calls.push({
          method: init?.method,
          path: new URL(String(input)).pathname,
          body: JSON.parse(String(init?.body)),
          key: new Headers(init?.headers).get('idempotency-key'),
        });
        return json({
          id: 'credential_one',
          project_id: project.id,
          outcome: 'updated',
          permissions: ['read', 'write', 'manage'],
        });
      }),
    );
    await api.updateProjectCredentialPermissions(
      'credential_one',
      ['read', 'write'],
      ['read', 'write', 'manage'],
      '',
      '',
      'access_key',
    );
    expect(calls).toEqual([
      {
        method: 'PUT',
        path: `/api/v1/projects/${project.id}/credentials/credential_one`,
        body: { expected_permissions: ['read', 'write'], permissions: ['read', 'write', 'manage'] },
        key: 'access_key',
      },
    ]);
  });
  it('sends who a read-only login acts as once it can write', async () => {
    const api = await connected();
    const bodies: unknown[] = [];
    vi.stubGlobal(
      'fetch',
      vi.fn(async (_: RequestInfo | URL, init?: RequestInit) => {
        bodies.push(JSON.parse(String(init?.body)));
        return json({
          id: 'credential_one',
          project_id: project.id,
          outcome: 'updated',
          permissions: ['read', 'write'],
        });
      }),
    );
    for (const actsAs of ['worker_one', '*'])
      await api.updateProjectCredentialPermissions('credential_one', ['read'], ['read', 'write'], actsAs, '', 'key');
    const change = { expected_permissions: ['read'], permissions: ['read', 'write'] };
    expect(bodies).toEqual([
      { ...change, connector_worker_id: 'worker_one' },
      { ...change, any_worker: true },
    ]);
  });
  it('reports a concurrent change as a refusal and never dispatches invalid or non-manager requests', async () => {
    const api = await connected();
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        json(
          {
            error: { code: 'credential_permissions_changed', message: 'changed' },
            request_id: 'request_one',
          },
          409,
        ),
      ),
    );
    await expect(
      api.updateProjectCredentialPermissions('credential_one', ['read'], ['read', 'write'], '', '', 'key'),
    ).rejects.toMatchObject({ code: 'credential_permissions_changed', outcomeUnknown: false });
    const none = vi.fn();
    vi.stubGlobal('fetch', none);
    expect(() => api.updateProjectCredentialPermissions('credential_one', ['read'], ['admin'], '', '', 'key')).toThrow(
      expect.objectContaining({ code: 'invalid_request' }),
    );
    expect(() => api.updateProjectCredentialPermissions('bad/path', ['read'], ['read'], '', '', 'key')).toThrow(
      expect.objectContaining({ code: 'invalid_request' }),
    );
    const writer = await connected(false);
    vi.stubGlobal('fetch', none);
    await expect(
      writer.updateProjectCredentialPermissions('credential_one', ['read'], ['manage'], '', '', 'key'),
    ).rejects.toMatchObject({ code: 'not_permitted' });
    expect(none).not.toHaveBeenCalled();
  });
});
