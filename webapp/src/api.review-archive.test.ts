import { afterEach, describe, expect, it, vi } from 'vitest';
import { Api } from './api';

const project = { id: 'project_one', name: 'Archive project', github_repository_id: 1, repository: 'owner/project' };
const snapshot = `review_snapshot_${'a'.repeat(32)}`;
const metadata = {
  project_id: project.id,
  revision: 1,
  snapshot_id: snapshot,
  source: 'archive-publisher',
  observed_at: '2026-10-18T00:00:00Z',
  recorded_at: '2026-10-18T00:00:01Z',
};
const attempt = {
  source: 'original-producer-a',
  source_attempt_id: 'local-attempt',
  channel: 'hosted',
  head_sha: 'a'.repeat(40),
  state: 'completed',
  started_at: '2026-10-17T23:00:00Z',
  finished_at: '2026-10-17T23:01:00Z',
  duration_seconds: 60,
  source_run_id: 'source-run',
  trigger_id: '',
  provider_review_id: '',
};
const { source: _source, ...compactAttempt } = attempt;
const run = {
  source: attempt.source,
  id: `review_run_${'b'.repeat(32)}`,
  pull_number: 123,
  source_run_id: 'source-run',
  channel: 'hosted',
  head_sha: attempt.head_sha,
  reviewer: 'Reviewer',
  scope: 'selected patch',
  coverage_limits: [],
  outcome: 'completed',
  attributable: true,
  complete: true,
  started_at: attempt.started_at,
  finished_at: attempt.finished_at,
  found: 0,
  accepted: 0,
  routed: 0,
  finalized: true,
  fixed: 0,
};
const pull = {
  number: 123,
  title: 'Large retained history',
  state: 'merged',
  head_sha: attempt.head_sha,
  base_ref: 'main',
  base_sha: 'c'.repeat(40),
  ci_state: 'unknown',
  mergeability: 'unknown',
  complete: true,
  run_count: 137,
  run_counts: { hosted: 137, cli: 0, subagent: 0, manual: 0 },
  attempt_count: 137,
  recent_runs: [run],
  latest_attempts: [compactAttempt],
};
const clients: Api[] = [];
function json(value: unknown, status = 200) {
  return new Response(JSON.stringify(value), { status, headers: { 'content-type': 'application/json' } });
}
async function connected() {
  vi.stubGlobal('location', { origin: 'https://service.example' });
  const api = new Api('private-archive-token', project.id);
  clients.push(api);
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL) =>
      String(input).endsWith('/instance') ? json({ instance_id: 'instance_one' }) : json(project),
    ),
  );
  await api.connect();
  return api;
}
afterEach(() => {
  for (const api of clients.splice(0)) api.close();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

// PR #226 as the live service sent it on 24 Dec 2026, when its page showed no rounds.
const levelledOffPull = {
  levelled_off: { cli: { rounds: 3, average_score: 4.666666666666667 } },
  merge_status: { state: 'blocked', reason: 'github_blocked', auto_merge: { method: 'merge', enabled_by: 'operator' } },
  diff: { files: 50, additions: 737, deletions: 340 },
  is_draft: false,
  number: 226,
  title: 'Refresh the operator and review workflow handbook',
  state: 'open',
  head_sha: '5122adb8e38796862b94c40caf7a68d8c0c6809c',
  base_ref: 'main',
  base_sha: '200be49f663ea3081630e149a78b7e10a64058f9',
  ci_state: 'failure',
  mergeability: 'mergeable',
  complete: false,
  run_count: 25,
  run_counts: { hosted: 7, cli: 17, subagent: 1, manual: 0 },
  attempt_count: 45,
  recent_runs: [
    {
      source: 'native-executor',
      id: 'review_run_742e91580ba3fbe76d5b850e53618c53',
      pull_number: 226,
      source_run_id: 'review_evidence_94ee98f7b05195aebb9d7d9c82c0d2e3',
      channel: 'cli',
      head_sha: '5122adb8e38796862b94c40caf7a68d8c0c6809c',
      reviewer: 'coderabbit',
      scope: 'admitted comparison',
      outcome: 'completed',
      attributable: true,
      complete: true,
      started_at: '2026-12-23T11:54:34.371464064Z',
      finished_at: '2026-12-23T11:57:24.522131451Z',
      found: 0,
      accepted: 0,
      routed: 0,
      finalized: true,
      fixed: 0,
      coverage_limits: [],
    },
    {
      source: 'native-executor',
      id: 'review_run_91e3805f25ccd4a9068f8b7d427bf5ad',
      pull_number: 226,
      source_run_id: 'review_evidence_de69b70f3331f284063d8456ba88d727',
      channel: 'cli',
      head_sha: '4f4be1b55bd718d0f0d8bec2ba1f922725bb3fb1',
      reviewer: 'coderabbit',
      scope: 'admitted comparison',
      outcome: 'completed',
      attributable: true,
      complete: true,
      started_at: '2026-12-23T11:39:52.667507805Z',
      finished_at: '2026-12-23T11:50:08.330802704Z',
      found: 2,
      accepted: 2,
      routed: 0,
      finalized: true,
      fixed: 2,
      coverage_limits: [],
    },
    {
      source: 'native-executor',
      id: 'review_run_63303ebd5be2fda2b19b1c236e69229f',
      pull_number: 226,
      source_run_id: 'review_evidence_903c6c2cbf38413235c37b9b1448a3e8',
      channel: 'hosted',
      head_sha: 'b11623627dd3cc32ef7efdb1ee03f6954a8c7f25',
      reviewer: 'coderabbit',
      scope: 'admitted comparison',
      outcome: 'completed',
      attributable: true,
      complete: true,
      started_at: '2026-12-23T11:26:46Z',
      finished_at: '2026-12-23T11:34:18Z',
      found: 5,
      accepted: 5,
      routed: 0,
      finalized: true,
      fixed: 5,
      coverage_limits: [],
    },
  ],
  latest_attempts: [
    {
      source_attempt_id: 'review_attempt_d3e2823498e660e423fe2ad006c85b8e',
      channel: 'hosted',
      head_sha: 'b11623627dd3cc32ef7efdb1ee03f6954a8c7f25',
      state: 'completed',
      started_at: '2026-12-23T11:26:08.46909197Z',
      finished_at: '2026-12-23T11:34:34.952824671Z',
      duration_seconds: 506,
      source_run_id: 'review_evidence_903c6c2cbf38413235c37b9b1448a3e8',
      trigger_id: '7990753463',
      provider_review_id: '',
    },
    {
      source_attempt_id: 'review_attempt_3f4a7c2a32812afaf14dbb5bd38197f4',
      channel: 'cli',
      head_sha: '5122adb8e38796862b94c40caf7a68d8c0c6809c',
      state: 'completed',
      started_at: '2026-12-23T11:54:25.400117201Z',
      finished_at: '2026-12-23T11:57:25.459247172Z',
      duration_seconds: 180,
      source_run_id: 'review_evidence_94ee98f7b05195aebb9d7d9c82c0d2e3',
      trigger_id: '',
      provider_review_id: '',
    },
  ],
};

describe('bounded review archive API', () => {
  it('reads a PR and a queue whose levelled-off average is a decimal, but not a decimal count', async () => {
    const api = await connected();
    const answer = (value: unknown) =>
      vi.stubGlobal(
        'fetch',
        vi.fn(async () => json(value)),
      );
    answer({ ...metadata, pull: levelledOffPull });
    expect((await api.reviewPull(226, snapshot)).pull.levelled_off?.cli?.average_score).toBe(4.666666666666667);
    answer({ ...metadata, configured: true, items: [levelledOffPull], has_more: false });
    expect((await api.reviewQueue()).items[0].levelled_off?.cli?.average_score).toBe(4.666666666666667);
    answer({ ...metadata, pull: { ...levelledOffPull, run_count: 25.5 } });
    await expect(api.reviewPull(226, snapshot)).rejects.toMatchObject({ code: 'invalid_response' });
  });
  it('retains optional safe attempt reasons in compact and archive reads without adding requests', async () => {
    const api = await connected();
    for (const reason of [
      undefined,
      'hosted_finished_inventory_unproven',
      'hosted_allowance_cooldown',
      'allowance_exhausted',
      'another_safe_code_2',
      'a'.repeat(128),
    ]) {
      const item = { ...attempt, state: 'uncertain', ...(reason === undefined ? {} : { reason }) };
      const { source: _producer, ...compact } = item;
      const fetchMock = vi
        .fn()
        .mockResolvedValueOnce(json({ ...metadata, items: [item], has_more: false }))
        .mockResolvedValueOnce(json({ ...metadata, pull: { ...pull, latest_attempts: [compact] } }));
      vi.stubGlobal('fetch', fetchMock);
      const archived = (await api.reviewAttempts(123, { snapshot })).items[0];
      const latest = (await api.reviewPull(123, snapshot)).pull.latest_attempts[0];
      expect(archived).toEqual(item);
      expect(latest).toEqual(compact);
      expect(Object.hasOwn(archived, 'reason')).toBe(reason !== undefined);
      expect(fetchMock).toHaveBeenCalledTimes(2);
      expect(fetchMock.mock.calls.map(([url]) => new URL(String(url)).pathname)).toEqual([
        '/api/v1/projects/project_one/reviews/pulls/123/attempts',
        '/api/v1/projects/project_one/reviews/pulls/123',
      ]);
      for (const [url, options] of fetchMock.mock.calls) {
        expect(new URL(String(url)).searchParams.get('snapshot')).toBe(snapshot);
        expect(options.method).toBe('GET');
      }
    }
  });
  it('rejects mistyped attempt reasons in both compact and archive responses', async () => {
    const api = await connected();
    for (const reason of [null, 1, false, [], {}]) {
      const item = { ...attempt, state: 'held', reason };
      const { source: _producer, ...compact } = item;
      vi.stubGlobal(
        'fetch',
        vi.fn(async () => json({ ...metadata, items: [item], has_more: false })),
      );
      await expect(api.reviewAttempts(123, { snapshot })).rejects.toMatchObject({ code: 'invalid_response' });
      vi.stubGlobal(
        'fetch',
        vi.fn(async () => json({ ...metadata, pull: { ...pull, latest_attempts: [compact] } })),
      );
      await expect(api.reviewPull(123, snapshot)).rejects.toMatchObject({ code: 'invalid_response' });
    }
  });
  it('permits omitted reasons in every state', async () => {
    const api = await connected();
    for (const state of ['active', 'preparing', 'prepared', 'posting', 'completed', 'cancelled', 'unknown']) {
      const item = { ...attempt, state };
      vi.stubGlobal(
        'fetch',
        vi.fn(async () => json({ ...metadata, items: [item], has_more: false })),
      );
      expect((await api.reviewAttempts(123, { snapshot })).items[0]).toEqual(item);
    }
  });
  it('accepts safe lifetime totals beyond100 but requires compact PR detail without its old attempts field', async () => {
    const api = await connected();
    for (const count of [137, Number.MAX_SAFE_INTEGER]) {
      vi.stubGlobal(
        'fetch',
        vi.fn(async () =>
          json({
            ...metadata,
            pull: {
              ...pull,
              run_count: count,
              run_counts: { hosted: count, cli: 0, subagent: 0, manual: 0 },
              attempt_count: count,
            },
          }),
        ),
      );
      expect((await api.reviewPull(123, snapshot)).pull.attempt_count).toBe(count);
    }
    for (const value of [
      ...[1.5, Number.MAX_SAFE_INTEGER + 1].map((count) => ({
        ...metadata,
        pull: { ...pull, attempt_count: count },
      })),
    ]) {
      vi.stubGlobal(
        'fetch',
        vi.fn(async () => json(value)),
      );
      await expect(api.reviewPull(123, snapshot)).rejects.toMatchObject({ code: 'invalid_response' });
    }
  });

  it('reads exactly one bounded source-qualified page per invocation, with explicit snapshot continuation', async () => {
    const api = await connected();
    const first = {
      ...metadata,
      items: [attempt, { ...attempt, source: 'original-producer-b' }],
      has_more: true,
      cursor: 'signed_attempts_2',
    };
    const last = { ...metadata, items: [{ ...attempt, source_attempt_id: 'tail' }], has_more: false };
    const fetchMock = vi.fn().mockResolvedValueOnce(json(first)).mockResolvedValueOnce(json(last));
    vi.stubGlobal('fetch', fetchMock);
    expect((await api.reviewAttempts(123, { snapshot, limit: 2 })).items.map((item) => item.source)).toEqual([
      'original-producer-a',
      'original-producer-b',
    ]);
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(
      (await api.reviewAttempts(123, { snapshot, limit: 2, cursor: first.cursor })).items[0].source_attempt_id,
    ).toBe('tail');
    expect(fetchMock).toHaveBeenCalledTimes(2);
    for (const [index, call] of fetchMock.mock.calls.entries()) {
      const url = new URL(String(call[0]));
      expect(url.pathname).toBe('/api/v1/projects/project_one/reviews/pulls/123/attempts');
      expect(url.searchParams.get('snapshot')).toBe(snapshot);
      expect(url.searchParams.get('limit')).toBe('2');
      expect(url.searchParams.get('cursor')).toBe(index === 0 ? null : first.cursor);
      expect(call[1].method).toBe('GET');
    }
  });

  it('sends an explicit page limit of up to100', async () => {
    const api = await connected();
    const items = Array.from({ length: 21 }, (_, index) => ({ ...attempt, source_attempt_id: `attempt_${index}` }));
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => json({ ...metadata, items, has_more: false })),
    );
    expect((await api.reviewAttempts(123, { limit: 100 })).items).toHaveLength(21);
  });

  it('rejects invalid local archive selectors before any network access', async () => {
    const api = await connected();
    const fetchMock = vi.fn();
    vi.stubGlobal('fetch', fetchMock);
    for (const invoke of [
      () => api.reviewAttempts(0),
      () => api.reviewAttempts(2147483648),
      () => api.reviewAttempts(123, { limit: 0 }),
      () => api.reviewAttempts(123, { limit: 101 }),
      () => api.reviewAttempts(123, { snapshot: 'other_snapshot' }),
      () => api.reviewAttempts(123, { cursor: ' padded ' }),
    ])
      await expect(invoke()).rejects.toMatchObject({ code: 'invalid_request' });
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it('rejects missing source, unknown states, foreign snapshots and missing continuation', async () => {
    const api = await connected();
    const page = { ...metadata, items: [attempt], has_more: false };
    const { source: _missing, ...missingSource } = attempt;
    const badItems = [missingSource, { ...attempt, state: 'made_up' }];
    for (const value of [
      ...badItems.map((item) => ({ ...page, items: [item] })),
      { ...page, project_id: 'project_other' },
      { ...page, snapshot_id: `review_snapshot_${'f'.repeat(32)}` },
      { ...page, has_more: true },
    ]) {
      vi.stubGlobal(
        'fetch',
        vi.fn(async () => json(value)),
      );
      await expect(api.reviewAttempts(123, { snapshot })).rejects.toMatchObject({ code: 'invalid_response' });
    }
  });

  it('keeps the shared five-second read bound and cancellation without an extra request', async () => {
    const api = await connected();
    vi.useFakeTimers();
    const fetchMock = vi.fn(
      (_input: RequestInfo | URL, init: RequestInit) =>
        new Promise<Response>((_resolve, reject) => {
          init.signal!.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError')), {
            once: true,
          });
        }),
    );
    vi.stubGlobal('fetch', fetchMock);
    const pending = api.reviewAttempts(123, { snapshot }).catch((error) => error);
    await vi.advanceTimersByTimeAsync(5000);
    expect(await pending).toMatchObject({ code: 'deadline_exceeded' });
    expect(fetchMock).toHaveBeenCalledTimes(1);
    const selected = new AbortController();
    const cancelled = api.reviewAttempts(123, { snapshot }, selected.signal).catch((error) => error);
    selected.abort();
    expect(await cancelled).toMatchObject({ code: 'cancelled' });
    expect(fetchMock).toHaveBeenCalledTimes(2);
  });
});
