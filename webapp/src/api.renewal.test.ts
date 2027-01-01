import { afterEach, describe, expect, it, vi } from 'vitest';
import { Api } from './api';

const project = { id: 'project_one', name: 'One', github_repository_id: 1, repository: 'owner/repo' };
const selector = 'a'.repeat(32),
  instance = 'instance_one';
const json = (value: unknown, status = 200) =>
  new Response(JSON.stringify(value), { status, headers: { 'content-type': 'application/json' } });
async function connected() {
  vi.stubGlobal('location', { origin: 'https://service.example' });
  const session = {
    session_id: selector,
    instance_id: instance,
    project_id: project.id,
    expires_at: new Date(Date.now() + 3600_000).toISOString(),
    allow_writes: true,
    can_edit_presentation: true,
  };
  const api = Api.resume(project.id, selector, instance);
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input) =>
      String(input).endsWith('/instance')
        ? json({ instance_id: instance })
        : String(input).endsWith('/browser-session')
          ? json(session)
          : json(project),
    ),
  );
  await api.connect();
  return { api, session };
}
afterEach(() => {
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

describe('browser renewal bounds the sliding expiry and current capability readback', () => {
  it('accepts a renewed idle expiry and distinguishes sign-out from selector cleanup', async () => {
    const { api, session } = await connected();
    const renewed = { ...session, expires_at: new Date(Date.now() + 7200_000).toISOString() };
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => json(renewed)),
    );
    await expect(api.renewBrowserSession()).resolves.toEqual(renewed);
    const logout = vi.fn(async (_url: RequestInfo | URL, _init: RequestInit) =>
      json({ session_id: selector, logged_out: true }),
    );
    vi.stubGlobal('fetch', logout);
    await api.signOutBrowser();
    expect(JSON.parse(String(logout.mock.calls[0][1].body))).toEqual({ all_sessions: true });
    api.close();
    const other = Api.resume(project.id, selector, instance);
    await other.endBrowserSession();
    expect(logout.mock.calls[1][1].body).toBe('{}');
    other.close();
  });
  it('coalesces concurrent requests and never sends a bearer or worker credential', async () => {
    const { api, session } = await connected();
    const current = { ...session, allow_writes: false, can_edit_presentation: false };
    const fetcher = vi.fn(async (_input: RequestInfo | URL, _init: RequestInit) => json(current));
    vi.stubGlobal('fetch', fetcher);
    const a = api.renewBrowserSession(),
      b = api.renewBrowserSession();
    expect(a).toBe(b);
    await expect(a).resolves.toEqual(current);
    expect(fetcher).toHaveBeenCalledTimes(1);
    const [url, init] = fetcher.mock.calls[0];
    expect(String(url)).toBe('https://service.example/api/v1/projects/project_one/browser-session/renew');
    expect(init.method).toBe('POST');
    expect(init.credentials).toBe('same-origin');
    const headers = new Headers(init.headers);
    expect(headers.get('X-FC-Browser-Session')).toBe(selector);
    expect(headers.get('X-FC-Instance')).toBe(instance);
    expect(headers.has('Authorization')).toBe(false);
    expect(headers.has('X-FC-Worker')).toBe(false);
    expect(api.browserCapabilities.allow_writes).toBe(false);
    api.close();
  });
  it('refuses shortened or excessive expiry, project, instance or selector before adopting a response', async () => {
    const { api, session } = await connected();
    for (const invalid of [
      { expires_at: new Date(Date.now() + 1800_000).toISOString() },
      { expires_at: new Date(Date.now() + 31 * 86400_000).toISOString() },
      { project_id: 'other' },
      { instance_id: 'other' },
      { session_id: 'b'.repeat(32) },
    ]) {
      vi.stubGlobal(
        'fetch',
        vi.fn(async () => json({ ...session, ...invalid })),
      );
      await expect(api.renewBrowserSession()).rejects.toMatchObject({ code: 'invalid_response' });
      expect(api.browserSession).toEqual(session);
    }
    api.close();
  });
  it('waits for the shared browser-cookie lock before dispatching renewal', async () => {
    const { api, session } = await connected();
    vi.stubGlobal('window', {});
    let acquire!: () => void;
    const held = new Promise<void>((resolve) => {
      acquire = resolve;
    });
    const request = vi.fn(async (_name: string, _options: unknown, callback: () => Promise<unknown>) => {
      await held;
      return callback();
    });
    vi.stubGlobal('navigator', { locks: { request } });
    const fetcher = vi.fn(async () => json(session));
    vi.stubGlobal('fetch', fetcher);
    const pending = api.renewBrowserSession();
    await Promise.resolve();
    expect(request).toHaveBeenCalledTimes(1);
    expect(request.mock.calls[0][0]).toBe('firecontroller:browser-session-cookie');
    expect(fetcher).not.toHaveBeenCalled();
    acquire();
    await expect(pending).resolves.toEqual(session);
    expect(fetcher).toHaveBeenCalledTimes(1);
    api.close();
  });
  it('refuses a selectable project not in the verified connection ceiling', async () => {
    const { api, session } = await connected();
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        json({
          ...session,
          projects: [
            { id: project.id, handle: 'one', name: 'One' },
            { id: 'new_project', handle: 'new', name: 'New' },
          ],
        }),
      ),
    );
    await expect(api.renewBrowserSession()).rejects.toMatchObject({ code: 'invalid_response' });
    expect(api.browserSession).toEqual(session);
    api.close();
  });
  it('does not dispatch renewal beyond the absolute deadline', async () => {
    vi.useFakeTimers();
    const { api, session } = await connected();
    vi.setSystemTime(new Date(session.expires_at));
    const fetcher = vi.fn();
    vi.stubGlobal('fetch', fetcher);
    await expect(api.renewBrowserSession()).rejects.toMatchObject({ code: 'unauthorized' });
    expect(fetcher).not.toHaveBeenCalled();
    api.close();
  });
});
