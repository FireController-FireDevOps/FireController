import { afterEach, describe, expect, it, vi } from 'vitest';
import { Api } from './api';
const snapshot = {
  project_id: 'project_one',
  revision: 3,
  snapshot_id: `review_snapshot_${'a'.repeat(32)}`,
  source: 'native-executor',
  observed_at: '2026-10-17T12:00:00Z',
  recorded_at: '2026-10-20T03:00:00Z',
};
const pull = (number: number, position: number, state = 'merged') => ({
  number,
  queue_position: position,
  state,
  title: `Change ${number}`,
  head_sha: 'a'.repeat(40),
  base_ref: 'main',
  base_sha: 'b'.repeat(40),
  ci_state: 'success',
  mergeability: 'unknown',
  complete: true,
  run_count: 0,
  run_counts: { hosted: 0, cli: 0, subagent: 0, manual: 0 },
  attempt_count: 0,
  recent_runs: [],
  latest_attempts: [],
});
const page = (items: unknown[], head_position?: number) => ({
  ...snapshot,
  configured: true,
  items,
  has_more: false,
  ...(head_position === undefined ? {} : { head_position }),
});
const response = (value: unknown) =>
  new Response(JSON.stringify(value), { headers: { 'content-type': 'application/json' } });
async function connected() {
  vi.stubGlobal('location', { origin: 'https://service.example' });
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL) =>
      String(input).endsWith('/instance')
        ? response({ instance_id: 'instance_one' })
        : String(input).endsWith('/browser-session')
          ? response({
              session_id: 'a'.repeat(32),
              instance_id: 'instance_one',
              project_id: 'project_one',
              expires_at: new Date(Date.now() + 3600000).toISOString(),
              allow_writes: false,
              can_edit_presentation: false,
            })
          : response({ id: 'project_one', name: 'Project', github_repository_id: 123, repository: 'owner/repository' }),
    ),
  );
  const api = Api.resume('project_one', 'a'.repeat(32), 'instance_one');
  await api.connect();
  return api;
}
afterEach(() => vi.unstubAllGlobals());
describe('bounded recent and merged queue reads', () => {
  it('decodes native GitHub merge state independently of CI and conflict-only facts', async () => {
    const api = await connected();
    const native = [
      ['ready', 'github_clean'],
      ['blocked', 'github_blocked'],
      ['blocked', 'github_behind'],
      ['blocked', 'github_dirty'],
      ['blocked', 'github_draft'],
      ['pending', 'github_unstable'],
      ['pending', 'github_has_hooks'],
      ['unknown', 'merge_state_unknown'],
    ];
    for (const ci_state of ['success', 'failure', 'unknown', 'pending', 'not_required'])
      for (const [state, reason] of native) {
        const value = { ...pull(3, 0, 'open'), ci_state, mergeability: 'unknown', merge_status: { state, reason } };
        vi.stubGlobal(
          'fetch',
          vi.fn(async () => response(page([value], 0))),
        );
        expect((await api.reviewQueue({ view: 'recent' })).items[0].merge_status).toEqual({ state, reason });
      }
    for (const merge_status of [{ state: 'merged', reason: 'github_blocked' }, { state: 'ready' }]) {
      vi.stubGlobal(
        'fetch',
        vi.fn(async () => response(page([{ ...pull(3, 0, 'open'), merge_status }], 0))),
      );
      await expect(api.reviewQueue({ view: 'recent' })).rejects.toMatchObject({ code: 'invalid_response' });
    }
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        response(
          page(
            [{ ...pull(3, 0, 'open'), is_draft: true, merge_status: { state: 'ready', reason: 'github_clean' } }],
            0,
          ),
        ),
      ),
    );
    await expect(api.reviewQueue({ view: 'recent' })).resolves.toBeDefined();
    api.close();
  });
  it('accepts a self-contained parent movement receipt without loading its parent and rejects invalid identity', async () => {
    const api = await connected();
    const child = { ...pull(3, 0, 'open'), parent_pull_number: 2, parent_base_moved: true };
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => response(page([child], 0))),
    );
    expect((await api.reviewQueue({ view: 'recent' })).items[0]).toMatchObject({
      number: 3,
      parent_pull_number: 2,
      parent_base_moved: true,
    });

    const invalid = [
      { ...child, parent_base_moved: false },
      { ...child, parent_base_moved: 'true' },
    ];
    for (const value of invalid) {
      vi.stubGlobal(
        'fetch',
        vi.fn(async () => response(page([value], 0))),
      );
      await expect(api.reviewQueue({ view: 'recent' })).rejects.toMatchObject({ code: 'invalid_response' });
    }
    api.close();
  });
  it('selects local views and preserves original positions and continuation', async () => {
    const api = await connected();
    const recent = page([pull(16, 15), pull(19, 18, 'open')], 18);
    const merged = { ...page([pull(18, 17), pull(16, 15)], 18), has_more: true, cursor: 'signed_history_cursor' };
    const fetch = vi.fn().mockResolvedValueOnce(response(recent)).mockResolvedValueOnce(response(merged));
    vi.stubGlobal('fetch', fetch);
    expect(await api.reviewQueue({ view: 'recent', limit: 2 })).toEqual(recent);
    expect(await api.reviewQueue({ view: 'merged', limit: 2, cursor: 'prior_history_cursor' })).toEqual(merged);
    expect(fetch.mock.calls.map((call) => String(call[0]))).toEqual([
      'https://service.example/api/v1/projects/project_one/reviews/queue?limit=2&view=recent&include_observation=true&include_merge_status=true&include_ci_counts=true',
      'https://service.example/api/v1/projects/project_one/reviews/queue?limit=2&cursor=prior_history_cursor&view=merged&include_observation=true&include_merge_status=true&include_ci_counts=true',
    ]);
    api.close();
  });
  it.each([['recent', { ...page([pull(1, 1)]), head_position: null }]] as const)(
    'refuses mistyped %s view metadata',
    async (view, body) => {
      const api = await connected();
      const fetch = vi.fn().mockResolvedValueOnce(response(body));
      vi.stubGlobal('fetch', fetch);
      await expect(api.reviewQueue({ view })).rejects.toMatchObject({ code: 'invalid_response' });
      expect(fetch).toHaveBeenCalledTimes(1);
      api.close();
    },
  );
  it('reads active and finished view selectors without changing existing paging options', async () => {
    const api = await connected();
    const fetch = vi.fn().mockImplementation(async () => response(page([])));
    vi.stubGlobal('fetch', fetch);
    await api.reviewQueue({ view: 'active', limit: 2 });
    await api.reviewQueue({ view: 'finished', limit: 2, cursor: 'history_cursor' });
    expect(fetch.mock.calls.map((call) => new URL(String(call[0])).searchParams.get('view'))).toEqual([
      'active',
      'finished',
    ]);
    expect(new URL(String(fetch.mock.calls[1][0])).searchParams.get('cursor')).toBe('history_cursor');
    api.close();
  });

  it('refuses an unsupported selector before HTTP', async () => {
    const api = await connected();
    const fetch = vi.fn();
    vi.stubGlobal('fetch', fetch);
    await expect(api.reviewQueue({ view: 'all' as 'recent' })).rejects.toMatchObject({ code: 'invalid_request' });
    expect(fetch).not.toHaveBeenCalled();
    api.close();
  });
});

it('reuses only the exact private response confirmed by a fresh read', async () => {
  const api = await connected();
  const tag = 'W/"fc-view-' + 'a'.repeat(64) + '"';
  const value = page([pull(3, 0, 'open')], 0);
  const first = response(value);
  first.headers.set('etag', tag);
  const unchanged = () => new Response(null, { status: 304, headers: { etag: tag } });
  const fetch = vi
    .fn()
    .mockResolvedValueOnce(first)
    .mockResolvedValueOnce(unchanged())
    .mockResolvedValueOnce(unchanged())
    .mockResolvedValueOnce(
      new Response(JSON.stringify({ error: { code: 'forbidden' } }), {
        status: 403,
        headers: { 'content-type': 'application/json' },
      }),
    );
  vi.stubGlobal('fetch', fetch);
  const read = () => api.reviewQueue({ view: 'recent', preview: 'head' });
  const initial = await read();
  initial.items[0].title = 'local edit';
  await expect(read()).resolves.toEqual(value);
  await expect(api.reviewQueue({ view: 'recent' })).rejects.toMatchObject({ code: 'invalid_response' });
  await expect(read()).rejects.toMatchObject({ status: 403 });
  expect(fetch.mock.calls.map(([, init]) => init.headers.get('if-none-match'))).toEqual([null, tag, null, tag]);
  expect(fetch.mock.calls.every(([, init]) => init.cache === 'no-store')).toBe(true);
  api.close();
});

it('keeps round facts on a 304 but requires the new evaluation time and current access', async () => {
  const api = await connected();
  const etag = 'W/"fc-view-' + 'b'.repeat(64) + '"';
  const stamp = 'X-FC-Evaluated-At';
  const first = response({
    project_id: 'project_one',
    evaluated_at: '',
    items: [{ pull_number: 3, channels: [], unreadable: true }],
  });
  first.headers.set('etag', etag);
  first.headers.set(stamp, '2026-10-25T05:00:00Z');
  const fetch = vi
    .fn()
    .mockResolvedValueOnce(first)
    .mockResolvedValueOnce(new Response(null, { status: 304, headers: { etag, [stamp]: '2026-10-25T06:00:00Z' } }))
    .mockResolvedValueOnce(new Response(null, { status: 304, headers: { etag } }))
    .mockResolvedValueOnce(
      new Response(JSON.stringify({ error: { code: 'forbidden' } }), {
        status: 403,
        headers: { 'content-type': 'application/json' },
      }),
    );
  vi.stubGlobal('fetch', fetch);
  const read = () => api.reviewProgress([3]);
  const initial = await read();
  expect(initial.evaluated_at).toBe('2026-10-25T05:00:00Z');
  expect(new URL(fetch.mock.calls[0][0]).search).toBe('?pull_numbers=3&view=browser-v1');
  await expect(read()).resolves.toEqual({ ...initial, evaluated_at: '2026-10-25T06:00:00Z' });
  expect(fetch.mock.calls[1][1].headers.get('if-none-match')).toBe(etag);
  await expect(read()).rejects.toMatchObject({ code: 'invalid_response' });
  await expect(read()).rejects.toMatchObject({ status: 403 });
  api.close();
});
