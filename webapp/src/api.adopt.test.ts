import { afterEach, describe, expect, it, vi } from 'vitest';
import { Api, ApiError } from './api';

function json(value: unknown, status = 200) {
  return new Response(JSON.stringify(value), { status, headers: { 'content-type': 'application/json' } });
}
function adopted(body: string) {
  const { session_id } = JSON.parse(body) as { session_id: string };
  return {
    session_id,
    instance_id: 'instance_one',
    project_id: 'project_one',
    expires_at: new Date(Date.now() + 3600000).toISOString().replace(/\.\d+Z$/u, 'Z'),
    allow_writes: false,
    can_edit_presentation: false,
  };
}

afterEach(() => vi.unstubAllGlobals());

describe('browser-wide sign-in adoption', () => {
  it('offers a fresh selector without credentials', async () => {
    vi.stubGlobal('location', { origin: 'https://service.example' });
    const fetch = vi.fn(async (_input: RequestInfo | URL, init?: RequestInit) => json(adopted(String(init?.body))));
    vi.stubGlobal('fetch', fetch);
    const view = await Api.adoptBrowserSession('firemud');
    const [url, init] = fetch.mock.calls[0];
    expect(String(url)).toBe('https://service.example/api/v1/projects/firemud/browser-session/adopt');
    expect(init?.method).toBe('POST');
    expect(new Headers(init?.headers).has('Authorization')).toBe(false);
    expect(new Headers(init?.headers).has('X-FC-Browser-Session')).toBe(false);
    expect(view.session_id).toBe(JSON.parse(String(init?.body)).session_id);
    await Api.adoptBrowserSession(undefined);
    expect(String(fetch.mock.calls[1][0])).toBe('https://service.example/api/v1/browser-session/adopt');
  });

  it('reports a missing sign-in, takes the open session, and refuses another login’s', async () => {
    vi.stubGlobal('location', { origin: 'https://service.example' });
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => json({ error: { code: 'unauthorized', message: 'Sign in first.' } }, 401)),
    );
    await expect(Api.adoptBrowserSession('firemud')).rejects.toMatchObject({ status: 401 });
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => json(adopted(JSON.stringify({ session_id: 'b'.repeat(32) })))),
    );
    expect((await Api.adoptBrowserSession('firemud')).session_id).toBe('b'.repeat(32));
    const [mine, other] = ['c'.repeat(32), 'd'.repeat(32)];
    const fetch = vi.fn(async (_input: RequestInfo | URL, init?: RequestInit) => {
      const response = json(adopted(String(init?.body)));
      response.headers.set('X-FC-Browser-Login', mine);
      return response;
    });
    vi.stubGlobal('fetch', fetch);
    expect((await Api.adoptBrowserSession('firemud', mine)).login).toBe(mine);
    expect(new Headers(fetch.mock.calls[0][1]?.headers).get('X-FC-Browser-Login')).toBe(mine);
    await expect(Api.adoptBrowserSession('firemud', other)).rejects.toMatchObject({ code: 'invalid_response' });
  });
});

describe('credential-only sign-in', () => {
  it('opens the first readable project by name with the bearer credential', async () => {
    vi.stubGlobal('location', { origin: 'https://service.example' });
    const items = [
      { id: 'project_a', name: 'opencode-worker' },
      { id: 'project_b', name: 'FireMUD' },
      { id: 'project_c', name: 'FireController' },
    ];
    const fetch = vi.fn(async () => json({ items, has_more: false }));
    vi.stubGlobal('fetch', fetch);
    expect(await Api.firstProject('token')).toBe('project_c');
    const [url, init] = fetch.mock.calls[0] as unknown as [string, RequestInit];
    expect(String(url)).toBe('https://service.example/api/v1/projects?limit=100');
    expect(new Headers(init.headers).get('Authorization')).toBe('Bearer token');
    expect(init.credentials).toBe('omit');
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => json({ items: [], has_more: false })),
    );
    await expect(Api.firstProject('token')).rejects.toBeInstanceOf(ApiError);
  });
});
