import { afterEach, describe, expect, it, vi } from 'vitest';
import { Api, ApiError, type BrowserPresentationConfig } from './api';

const project = { id: 'project_one', name: 'Project one', github_repository_id: 1, repository: 'owner/project' };
const selector = 'a'.repeat(32);
const config: BrowserPresentationConfig = {
  name: 'Updated project',
  brand_name: 'Project brand',
  tagline: 'Project tagline',
  headings: {},
  theme: {},
};
const clients: Api[] = [];
function json(value: unknown, status = 200) {
  return new Response(JSON.stringify(value), { status, headers: { 'content-type': 'application/json' } });
}
function session(sessionID: string, writes = true, presentation = true) {
  return {
    session_id: sessionID,
    instance_id: 'instance_one',
    project_id: project.id,
    expires_at: new Date(Date.now() + 3600000).toISOString(),
    allow_writes: writes,
    can_edit_presentation: presentation,
  };
}
function refusal(status: number, code = 'forbidden') {
  return json({ error: { code, message: 'PRIVATE_REFUSAL_SENTINEL' }, request_id: 'request_test' }, status);
}
async function connected(writes = true, presentation = true): Promise<Api> {
  vi.stubGlobal('location', { origin: 'https://service.example' });
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      if (String(input).endsWith('/instance')) return json({ instance_id: 'instance_one' });
      if (String(input).endsWith('/browser-session')) {
        const body = JSON.parse(String(init?.body));
        expect(Object.keys(body)).toEqual(['session_id']);
        return json(session(body.session_id, writes, presentation));
      }
      return json(project);
    }),
  );
  const api = new Api('private-test-token', project.id);
  clients.push(api);
  await api.connect();
  await api.startBrowserSession();
  return api;
}
afterEach(() => {
  for (const api of clients.splice(0)) api.close();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

describe('verified browser action capabilities', () => {
  it('reads exact project role history without write permission and preserves numeric server cursors', async () => {
    const api = await connected(false, false);
    const row = {
      revision: 3,
      worker_id: 'worker_one',
      actor_id: 'principal_one',
      actor_worker_id: 'worker_two',
      created_at: '2026-01-01T00:00:00Z',
    };
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init: RequestInit) => {
      const url = new URL(String(input));
      expect(url.pathname).toBe('/api/v1/projects/project_one/roles/builder/history');
      expect(url.searchParams.get('limit')).toBe('1');
      expect(init.method).toBe('GET');
      return url.searchParams.get('cursor') === '3'
        ? json({ role: 'builder', items: [{ ...row, revision: 2, worker_id: '' }], cursor: '', has_more: false })
        : json({ role: 'builder', items: [row], cursor: '3', has_more: true });
    });
    vi.stubGlobal('fetch', fetchMock);
    const first = await api.projectRoleHistory('builder', { limit: 1 });
    expect(first.cursor).toBe('3');
    expect((await api.projectRoleHistory('builder', { limit: 1, cursor: first.cursor })).items[0]).toMatchObject({
      revision: 2,
      worker_id: '',
    });
    await expect(api.projectRoleHistory('builder', { cursor: 'opaque' })).rejects.toMatchObject({
      code: 'invalid_request',
    });
    expect(fetchMock).toHaveBeenCalledTimes(2);
    for (const bad of [
      { role: 'other', items: [row], cursor: '', has_more: false },
      { role: 'builder', items: [row], cursor: '2', has_more: true },
      { role: 'builder', items: [row, row], cursor: '', has_more: false },
      { role: 'builder', items: [{ ...row, actor_id: '' }], cursor: '', has_more: false },
      { role: 'builder', items: [{ ...row, created_at: 'bad' }], cursor: '', has_more: false },
    ]) {
      vi.stubGlobal(
        'fetch',
        vi.fn(async () => json(bad)),
      );
      await expect(api.projectRoleHistory('builder', { limit: 1, cursor: '4' })).rejects.toMatchObject({
        code: 'invalid_response',
      });
    }
  });

  it('preserves the role brief revision conflict as a known safe refusal', async () => {
    const api = await connected();
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init: RequestInit) => {
      expect(new URL(String(input)).pathname).toBe('/api/v1/projects/project_one/workers/worker_one/role-brief');
      expect(init.method).toBe('PUT');
      expect(JSON.parse(String(init.body))).toEqual({ expected_revision: 3, body: 'Current edit' });
      return refusal(409, 'role_brief_revision_conflict');
    });
    vi.stubGlobal('fetch', fetchMock);
    await expect(
      api.replaceWorkerRoleBrief('worker_one', 'worker_two', 3, 'Current edit', 'role-brief-key'),
    ).rejects.toMatchObject({
      code: 'role_brief_revision_conflict',
      status: 409,
      outcomeUnknown: false,
      message: 'The service request failed (role_brief_revision_conflict).',
    });
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });

  it('sends role and role brief changes for a sign-in that can write but not manage', async () => {
    const change = (api: Api) => [
      () => api.replaceWorkerRoleBrief('worker_one', 'worker_two', 0, 'Owns releases.', 'brief-key'),
      () => api.setProjectRole('release-owner', 'worker_two', 0, 'worker_one', 'role-key'),
    ];
    const writer = change(await connected(true, false));
    const reader = change(await connected(false, false));
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init: RequestInit) => {
      expect(init.method).toBe('PUT');
      return String(input).endsWith('/role-brief')
        ? json({ id: 'worker_one', revision: 1, outcome: 'updated' })
        : json({ role: 'release-owner', worker_id: 'worker_one', state: 'held', revision: 1 });
    });
    vi.stubGlobal('fetch', fetchMock);
    for (const send of reader) await expect(send()).rejects.toMatchObject({ code: 'forbidden' });
    expect(fetchMock).not.toHaveBeenCalled();
    for (const send of writer) await expect(send()).resolves.toMatchObject({ revision: 1 });
    expect(fetchMock.mock.calls.map(([input]) => new URL(String(input)).pathname)).toEqual([
      '/api/v1/projects/project_one/workers/worker_one/role-brief',
      '/api/v1/projects/project_one/roles/release-owner',
    ]);
  });

  it.each([
    [false, false],
    [true, false],
    [true, true],
  ])('uses the service-authorized capabilities without a login mode (%s, %s)', async (writes, presentation) => {
    const api = await connected(writes, presentation);
    expect(api.browserCapabilities).toEqual({ allow_writes: writes, can_edit_presentation: presentation });
  });
  it('resumes with three current cookie reads and no saved permission flags', async () => {
    vi.stubGlobal('location', { origin: 'https://service.example' });
    const api = Api.resume(project.id, selector, 'instance_one');
    clients.push(api);
    expect(api.browserCapabilities).toEqual({ allow_writes: false, can_edit_presentation: false });
    const paths: string[] = [];
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init: RequestInit) => {
        paths.push(new URL(String(input)).pathname);
        expect(init.method).toBe('GET');
        expect(init.credentials).toBe('same-origin');
        expect(new Headers(init.headers).has('authorization')).toBe(false);
        return String(input).endsWith('/instance')
          ? json({ instance_id: 'instance_one' })
          : String(input).endsWith('/browser-session')
            ? json(session(selector, true, false))
            : json(project);
      }),
    );
    await api.connect();
    expect(paths).toEqual([
      '/api/v1/instance',
      `/api/v1/projects/${project.id}`,
      `/api/v1/projects/${project.id}/browser-session`,
    ]);
    expect(api.browserCapabilities).toEqual({ allow_writes: true, can_edit_presentation: false });
    const copied = api.browserCapabilities;
    copied.can_edit_presentation = true;
    expect(api.browserCapabilities.can_edit_presentation).toBe(false);
    api.close();
    expect(api.browserCapabilities.allow_writes).toBe(false);
  });
  it('keeps a read-only connection attenuated and rejects malformed capability responses', async () => {
    const api = await connected(false, false);
    const fetchMock = vi.fn();
    vi.stubGlobal('fetch', fetchMock);
    await expect(api.sendMessage('worker_one', 'worker_two', 'Message', '', 'send-key')).rejects.toMatchObject({
      code: 'forbidden',
      outcomeUnknown: false,
    });
    expect(fetchMock).not.toHaveBeenCalled();
    expect(api.instanceId).toBe('instance_one');
    for (const value of [
      { ...session(selector), allow_writes: null },
      { ...session(selector, false, true) },
      { ...session(selector), project_id: 'foreign' },
      { ...session(selector), can_edit_presentation: undefined },
    ]) {
      const restored = Api.resume(project.id, selector, 'instance_one');
      clients.push(restored);
      vi.stubGlobal(
        'fetch',
        vi.fn(async (input: RequestInfo | URL) =>
          String(input).endsWith('/instance')
            ? json({ instance_id: 'instance_one' })
            : String(input).endsWith('/browser-session')
              ? json(value)
              : json(project),
        ),
      );
      await expect(restored.connect()).rejects.toMatchObject({ code: 'invalid_response' });
      expect(restored.instanceId).toBeUndefined();
      expect(restored.browserCapabilities.allow_writes).toBe(false);
    }
  });
});

describe('finite explicit cookie actions', () => {
  it('binds worker, project, session, instance and original key without bearer or spoofed Origin', async () => {
    const api = await connected();
    const appearance = {
      ...config,
      name: 'Renamed',
      review_groups: [{ title: 'Checkpoint', pull_numbers: [135] }],
      worker_order: ['worker_two', 'worker_one'],
      suggested_max_pr_files: 75,
    };
    let writes = 0;
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init: RequestInit) => {
        writes++;
        const url = new URL(String(input)),
          headers = new Headers(init.headers);
        expect(url.origin).toBe('https://service.example');
        expect(url.pathname.startsWith(`/api/v1/projects/${project.id}/`)).toBe(true);
        expect(init.credentials).toBe('same-origin');
        expect(init.redirect).toBe('error');
        expect(init.cache).toBe('no-store');
        // Settings are saved as the user, who has no worker.
        expect(headers.get('x-fc-worker')).toBe(url.pathname.endsWith('/messages') ? 'worker_one' : null);
        expect(headers.get('x-fc-instance')).toBe('instance_one');
        expect(headers.get('x-fc-browser-session')).toMatch(/^[a-f0-9]{32}$/u);
        expect(headers.has('authorization')).toBe(false);
        expect(headers.has('origin')).toBe(false);
        expect(headers.get('idempotency-key')).toBe(`key-${writes}`);
        const body = JSON.parse(String(init.body));
        if (url.pathname.endsWith('/presentation')) {
          expect(init.method).toBe('PUT');
          expect(body).toEqual({ expected_revision: 3, presentation: appearance });
          return json({ project_id: project.id, revision: 4, outcome: 'updated' });
        }
        expect(init.method).toBe('POST');
        if (url.pathname.endsWith('/messages')) {
          expect(body).toEqual({
            recipient_worker_id: 'worker_two',
            body: 'Exact\nmessage',
            reply_to_message_id: 'msg_parent',
          });
          return json({ id: 'msg_new', conversation_id: 'conv_one', outcome: 'sent' }, 201);
        }
        throw new Error(url.pathname);
      }),
    );
    expect((await api.sendMessage('worker_one', 'worker_two', 'Exact\nmessage', 'msg_parent', 'key-1')).outcome).toBe(
      'sent',
    );
    await api.replacePresentation(appearance, 3, 'key-2');
    expect(writes).toBe(2);
  });
  it('rejects invalid action arguments before connecting or fetching', async () => {
    const api = new Api('private-test-token', project.id);
    clients.push(api);
    const fetchMock = vi.fn();
    vi.stubGlobal('fetch', fetchMock);
    for (const invoke of [
      () => api.sendMessage('../worker', 'worker_two', 'body', '', 'key'),
      () => api.sendMessage('worker_one', 'worker_two', ' '.repeat(2), '', 'key'),
      () => api.sendMessage('worker_one', 'worker_two', 'x'.repeat((16 << 10) + 1), '', 'key'),
      () => api.sendMessage('worker_one', 'worker_two', 'body', '', ' key'),
      () => api.sendMessage('worker_one', 'worker_two', 'body', '../message', 'key'),
      () => api.replacePresentation({ ...config, theme: { surface_text: '#f7f6f3' } }, 1, 'key'),
      () => api.replacePresentation(config, -1, 'key'),
    ])
      await expect(invoke()).rejects.toMatchObject({ code: 'invalid_request', outcomeUnknown: false });
    expect(fetchMock).not.toHaveBeenCalled();
  });
  it('preserves readable sessions after permission refusal and revision conflict', async () => {
    const api = await connected();
    let count = 0;
    vi.stubGlobal(
      'fetch',
      vi.fn(async (_input: RequestInfo | URL, init: RequestInit) => {
        count++;
        if (init.method === 'GET') return json({ items: [], has_more: false });
        return refusal(count === 1 ? 403 : 409, count === 1 ? 'forbidden' : 'project_presentation_revision_conflict');
      }),
    );
    await expect(api.sendMessage('worker_one', 'worker_two', 'Body', '', 'send-key')).rejects.toMatchObject({
      code: 'forbidden',
      status: 403,
      outcomeUnknown: false,
    });
    await expect(api.replacePresentation(config, 1, 'presentation-key')).rejects.toMatchObject({
      code: 'project_presentation_revision_conflict',
      status: 409,
      outcomeUnknown: false,
    });
    expect((await api.workers()).items).toEqual([]);
    expect(api.instanceId).toBe('instance_one');
    expect(api.browserCapabilities.allow_writes).toBe(true);
  });
  it('returns unknown after a lost result and only retries when the caller repeats the same key/body', async () => {
    const api = await connected();
    const requests: RequestInit[] = [];
    vi.stubGlobal(
      'fetch',
      vi.fn(async (_input: RequestInfo | URL, init: RequestInit) => {
        requests.push(init);
        if (requests.length === 1) throw new TypeError('lost committed response');
        const worker_notice = { worker_id: 'worker_two', state: 'paused', reason: 'away', message: 'It is paused.' };
        return json({ id: 'msg_new', conversation_id: 'conv_one', outcome: 'sent', worker_notice }, 201);
      }),
    );
    await expect(
      api.sendMessage('worker_one', 'worker_two', 'Original body', '', 'original-key'),
    ).rejects.toMatchObject({ code: 'connection_failed', outcomeUnknown: true });
    expect(requests).toHaveLength(1);
    const sent = await api.sendMessage('worker_one', 'worker_two', 'Original body', '', 'original-key');
    expect(sent.worker_notice?.message).toBe('It is paused.');
    expect(new Headers(requests[1].headers).get('x-fc-worker-notice')).toBe('1');
    expect(requests).toHaveLength(2);
    expect(requests[0].body).toBe(requests[1].body);
    expect(new Headers(requests[0].headers).get('idempotency-key')).toBe(
      new Headers(requests[1].headers).get('idempotency-key'),
    );
    const question = { page: 'job' as const, pageId: 'job_one', question: 'Why?', conversationId: '' };
    expect((await api.askPageQuestion(question, 'ask-key')).worker_notice?.message).toBe('It is paused.');
  });
  it('distinguishes pre-dispatch cancellation from a received action', async () => {
    for (const received of [false, true]) {
      const api = await connected(),
        controller = new AbortController();
      let calls = 0,
        arrived!: () => void;
      const started = new Promise<void>((resolve) => {
        arrived = resolve;
      });
      vi.stubGlobal(
        'fetch',
        vi.fn(
          (_input: RequestInfo | URL, init: RequestInit) =>
            new Promise<Response>((_resolve, reject) => {
              calls++;
              arrived();
              init.signal!.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError')), {
                once: true,
              });
            }),
        ),
      );
      if (!received) controller.abort();
      const pending = api
        .sendMessage('worker_one', 'worker_two', 'Original body', '', 'original-key', controller.signal)
        .catch((error) => error);
      if (received) {
        await started;
        controller.abort();
      }
      const error = await pending;
      expect(error).toBeInstanceOf(ApiError);
      expect(error).toMatchObject({ code: 'cancelled', outcomeUnknown: received });
      expect(calls).toBe(received ? 1 : 0);
    }
  });
  it('refuses wrong, duplicate or oversized accepted receipts without claiming an unsent action', async () => {
    const api = await connected();
    for (const body of [
      JSON.stringify({ id: 'msg_one', conversation_id: 'conv_one', outcome: 'seen' }),
      '{"id":"msg_one","id":"msg_one","conversation_id":"conv_one","outcome":"sent"}',
      'x'.repeat(4097),
    ]) {
      vi.stubGlobal(
        'fetch',
        vi.fn(async () => new Response(body, { headers: { 'content-type': 'application/json' } })),
      );
      await expect(api.sendMessage('worker_one', 'worker_two', 'Body', '', 'same-key')).rejects.toMatchObject({
        outcomeUnknown: true,
      });
    }
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => json({ project_id: 'foreign', revision: 2, outcome: 'updated' })),
    );
    await expect(api.replacePresentation(config, 1, 'same-key')).rejects.toMatchObject({
      code: 'invalid_response',
      outcomeUnknown: true,
    });
  });
  it('keeps the five-second action budget and classifies a server failure as uncertain', async () => {
    const api = await connected();
    vi.useFakeTimers();
    vi.stubGlobal(
      'fetch',
      vi.fn(
        (_input: RequestInfo | URL, init: RequestInit) =>
          new Promise<Response>((_resolve, reject) => {
            init.signal!.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError')), {
              once: true,
            });
          }),
      ),
    );
    const pending = api.sendMessage('worker_one', 'worker_two', 'Body', '', 'send-key').catch((error) => error);
    await vi.advanceTimersByTimeAsync(5000);
    expect(await pending).toMatchObject({ code: 'deadline_exceeded', outcomeUnknown: true });
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => refusal(503, 'overloaded')),
    );
    await expect(api.sendMessage('worker_one', 'worker_two', 'Body', '', 'send-key')).rejects.toMatchObject({
      status: 503,
      outcomeUnknown: true,
    });
  });
});

describe('project queue sorting actions', () => {
  it('accepts only the precise read-only unconfigured shape', async () => {
    const api = await connected();
    const unconfigured = {
      project_id: project.id,
      revision: 0,
      mode: 'auto',
      writable: false,
      reason: 'reviews_unconfigured',
    };
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => json(unconfigured)),
    );
    expect(await api.queueSorting()).toEqual(unconfigured);
    for (const invalid of [
      { ...unconfigured, writable: true },
      { ...unconfigured, revision: 1 },
      { ...unconfigured, mode: 'manual' },
      { ...unconfigured, reason: 'compatible_backup_and_rollback_readers_required' },
    ]) {
      vi.stubGlobal(
        'fetch',
        vi.fn(async () => json(invalid)),
      );
      await expect(api.queueSorting()).rejects.toMatchObject({ code: 'invalid_response' });
    }
  });

  it('reads Auto and writes the queue sort setting with exact revision and retained action key', async () => {
    const api = await connected(true, false);
    const fetch = vi.fn(async (_input: RequestInfo | URL, init?: RequestInit) => {
      if (init?.method === 'PUT') {
        expect(String(_input)).toContain('/settings/settings.review.queue_sort');
        expect(JSON.parse(String(init.body))).toEqual({ scope: 'project', value: 'manual', expected_revision: 7 });
        expect(new Headers(init.headers).get('idempotency-key')).toBe('sort-key');
        return json({ key: 'settings.review.queue_sort', scope: 'project', revision: 8, outcome: 'updated' });
      }
      return json({ project_id: project.id, revision: 7, mode: 'auto', writable: true });
    });
    vi.stubGlobal('fetch', fetch);
    expect((await api.queueSorting()).mode).toBe('auto');
    expect((await api.setQueueSorting(7, 'manual', 'sort-key')).revision).toBe(8);
  });
  it('refuses sorting changes from a read-only session', async () => {
    const api = await connected(false, false);
    const fetch = vi.fn();
    vi.stubGlobal('fetch', fetch);
    await expect(api.setQueueSorting(1, 'manual', 'sort-key')).rejects.toMatchObject({
      code: 'forbidden',
    });
    expect(fetch).not.toHaveBeenCalled();
  });
  it.each(['bogus', null, true])('rejects malformed sorting mode %s', async (mode) => {
    const api = await connected();
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => json({ project_id: project.id, revision: 1, mode, writable: true })),
    );
    await expect(api.queueSorting()).rejects.toMatchObject({ code: 'invalid_response' });
  });
});
