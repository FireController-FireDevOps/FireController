import { afterEach, describe, expect, it, vi } from 'vitest';
import { Api } from './api';

const project = {
  id: 'project_one',
  handle: 'firemud',
  name: 'FireMUD',
  github_repository_id: 123,
  repository: 'owner/repo',
};
const json = (value: unknown) =>
  new Response(JSON.stringify(value), { headers: { 'content-type': 'application/json' } });
afterEach(() => {
  vi.unstubAllGlobals();
});
async function connected(selector = project.handle) {
  vi.stubGlobal('location', { origin: 'https://service.example' });
  const api = new Api('private-token', selector);
  vi.stubGlobal(
    'fetch',
    vi
      .fn()
      .mockResolvedValueOnce(json({ instance_id: 'instance_one' }))
      .mockResolvedValueOnce(json(project)),
  );
  await expect(api.connect()).resolves.toEqual(project);
  return api;
}

describe('friendly project browser binding', () => {
  it.each(['firemud', 'project_one', 'legacy-publication', 'a'.repeat(63)])(
    'exchanges through %s and uses only the verified immutable ID for subsequent private reads',
    async (selector) => {
      const api = await connected(selector);
      expect(api.projectId).toBe(project.id);
      const requests: { url: string; init: RequestInit }[] = [];
      vi.stubGlobal(
        'fetch',
        vi.fn(async (input: RequestInfo | URL, init: RequestInit) => {
          requests.push({ url: String(input), init });
          if (init.method === 'POST')
            return json({
              session_id: JSON.parse(String(init.body)).session_id,
              instance_id: 'instance_one',
              project_id: project.id,
              expires_at: '2099-01-01T00:00:00Z',
              allow_writes: false,
              can_edit_presentation: false,
            });
          return json({ items: [], has_more: false });
        }),
      );
      await api.startBrowserSession();
      await api.workers();
      expect(requests.map((r) => new URL(r.url).pathname)).toEqual([
        `/api/v1/projects/${selector}/browser-session`,
        '/api/v1/projects/project_one/workers',
      ]);
      expect(new Headers(requests[1].init.headers).has('authorization')).toBe(false);
      expect(new Headers(requests[1].init.headers).get('x-fc-browser-session')).toMatch(/^[a-f0-9]{32}$/);
      api.close();
    },
  );
  it.each([{ ...project, handle: null }])('refuses malformed handle resolution', async (returned) => {
    vi.stubGlobal('location', { origin: 'https://service.example' });
    const api = new Api('private-token', 'firemud');
    const fetch = vi
      .fn()
      .mockResolvedValueOnce(json({ instance_id: 'instance_one' }))
      .mockResolvedValueOnce(json(returned));
    vi.stubGlobal('fetch', fetch);
    await expect(api.connect()).rejects.toMatchObject({ code: 'invalid_response' });
    expect(fetch).toHaveBeenCalledTimes(2);
    expect(api.instanceId).toBeUndefined();
    api.close();
  });
  it.each(['project_other', 'a'.repeat(64)])(
    'refuses an initial opaque project ID %s resolving to a different identity',
    async (selector) => {
      vi.stubGlobal('location', { origin: 'https://service.example' });
      const api = new Api('private-token', selector);
      vi.stubGlobal(
        'fetch',
        vi
          .fn()
          .mockResolvedValueOnce(json({ instance_id: 'instance_one' }))
          .mockResolvedValueOnce(json(project)),
      );
      await expect(api.connect()).rejects.toMatchObject({ code: 'invalid_response' });
      api.close();
    },
  );
  it('refuses a resumed opaque identity being replaced even if a handle happens to match', async () => {
    vi.stubGlobal('location', { origin: 'https://service.example' });
    const api = Api.resume('project-one', 'a'.repeat(32), 'instance_one');
    vi.stubGlobal(
      'fetch',
      vi
        .fn()
        .mockResolvedValueOnce(json({ instance_id: 'instance_one' }))
        .mockResolvedValueOnce(json({ ...project, handle: 'project-one' })),
    );
    await expect(api.connect()).rejects.toMatchObject({ code: 'invalid_response' });
    api.close();
  });
});
