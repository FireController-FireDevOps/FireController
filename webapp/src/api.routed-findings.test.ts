import { afterEach, describe, expect, it, vi } from 'vitest';
import { Api, responseGuardBytes } from './api';
import { createElement } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { WorkspaceContext, type Session } from './workspace';
import { ReviewRoutedFindingDetails } from './review-routed-findings';
import type {
  ReviewRoutedFindingDetail,
  ReviewRoutedFindingItem,
  ReviewRoutedFindingsPage,
} from './review-routed-findings';

const project = { id: 'project_one', name: 'Routed findings', github_repository_id: 17, repository: 'owner/project' };
const routeID = `review_route_${'a'.repeat(32)}`;
const evidenceID = `review_evidence_${'b'.repeat(32)}`;
const at = '2026-11-01T01:00:00.000000000Z';
const clients: Api[] = [];
function json(value: unknown): Response {
  return new Response(JSON.stringify(value), { headers: { 'content-type': 'application/json' } });
}
async function connected(): Promise<Api> {
  vi.stubGlobal('location', { origin: 'https://service.example' });
  const api = new Api('synthetic-private-token', project.id);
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
});

function detail(): ReviewRoutedFindingDetail {
  return {
    route: {
      id: routeID,
      project_id: project.id,
      repository_id: 17,
      source_evidence_id: evidenceID,
      finding: 0,
      source_pull_number: 27,
      source_head_sha: 'c'.repeat(40),
      target_pull_number: 28,
      state: 'active',
      revision: 1,
      disposition: 'unadjudicated',
      routing_reason: 'Receiving PR owns this correction.',
      routing_actor_id: 'principal_source',
      reason: '',
      actor_id: '',
      decided_at: '',
      fix_sha: '',
      proof_note: '',
      fixed_at: '',
      created_at: at,
      updated_at: at,
    },
    source_anchor: {
      repository_id: 17,
      repository: 'owner/project',
      pull_number: 27,
      candidate_sha: 'c'.repeat(40),
      base_sha: 'd'.repeat(40),
      parent_sha: 'd'.repeat(40),
      parent_pull_number: 0,
      base_ref: 'main',
      merge_base_sha: 'd'.repeat(40),
      patch_sha256: 'e'.repeat(64),
      observed_at: at,
    },
    source_finding: {
      finding: 0,
      title: 'Original <literal> finding',
      detail: 'The original **finding** remains separate from receiving proof.',
      severity: 'high',
      path: 'source/file.go',
      start_line: 10,
      end_line: 12,
    },
  };
}
function item(): ReviewRoutedFindingItem {
  return {
    id: routeID,
    kind: 'native',
    state: 'open',
    source_pull_numbers: [27],
    target_pull_number: 28,
    target_state: 'open',
    title: 'Original finding',
    revision: 1,
    created_at: at,
    source_evidence_id: evidenceID,
  };
}
function page(): ReviewRoutedFindingsPage {
  return {
    project_id: project.id,
    view: 'pull',
    pull_number: 27,
    counts: { open: 4, fixed: 2, rejected: 1, resolved: 0 },
    items: [item()],
    has_more: true,
    cursor: 'signed_next_page',
  };
}

describe('routed findings API boundary', () => {
  it.each([at, '2026-11-01T1:00:00Z', '2026-11-01T01:00:00,1Z'])(
    'decodes retained current route detail without rewriting source or receiving proof and makes one scoped GET (%s)',
    async (retainedAt) => {
      const api = await connected();
      for (const state of ['unadjudicated', 'accepted', 'rejected', 'fixed'] as const) {
        const value = detail();
        value.source_anchor.observed_at = retainedAt;
        if (state !== 'unadjudicated')
          Object.assign(value.route, {
            disposition: state === 'fixed' ? 'accepted' : state,
            revision: 2,
            reason: 'Explicit receiving decision',
            actor_id: 'principal_receiver',
            decided_at: at,
          });
        if (state === 'fixed')
          Object.assign(value.route, {
            revision: 3,
            fix_sha: 'f'.repeat(40),
            proof_note: 'Focused **proof** preserved.',
            fixed_at: retainedAt,
          });
        const fetch = vi.fn(async () => json(value));
        vi.stubGlobal('fetch', fetch);
        expect(await api.reviewRoute(routeID)).toEqual(value);
        expect(fetch).toHaveBeenCalledTimes(1);
        const [url, init] = fetch.mock.calls[0] as unknown as [string, RequestInit];
        expect(new URL(url).pathname).toBe(`/api/v1/projects/project_one/reviews/routes/${routeID}`);
        expect(new URL(url).search).toBe('');
        expect(init).toMatchObject({ method: 'GET', cache: 'no-store', redirect: 'error' });
        expect(new Headers(init.headers).get('x-fc-instance')).toBe('instance_one');
        expect(new Headers(init.headers).has('idempotency-key')).toBe(false);
        expect(url).not.toContain('synthetic-private-token');
      }
    },
  );

  it('refuses impossible and zero dates in a retained route anchor', async () => {
    const api = await connected();
    for (const observed_at of ['2026-02-29T1:00:00Z', '0001-01-01T0:00:00,0Z']) {
      const value = detail();
      value.source_anchor.observed_at = observed_at;
      vi.stubGlobal(
        'fetch',
        vi.fn(async () => json(value)),
      );
      await expect(api.reviewRoute(routeID)).rejects.toMatchObject({ code: 'invalid_response' });
    }
  });

  it('rejects arrays and objects in routed and carried obligation enums', async () => {
    const api = await connected();
    const id = `adoption_obligation_${'f'.repeat(32)}`;
    const carried = {
      id,
      kind: 'carried',
      state: 'open',
      source_pull_numbers: [],
      target_state: 'unknown',
      title: 'Carried finding',
      revision: 1,
      created_at: at,
    };
    const entry = {
      ...carried,
      id: 'review_entry_' + 'c'.repeat(32),
      kind: 'entry',
      title: 'Manually added work',
    };
    const routedPage = { ...page(), items: [carried, entry] };
    const obligation = {
      id,
      namespace: 'fixture',
      source_key: 'fixture-source',
      kind: 'finding',
      status: 'open',
      revision: 1,
      affected_pull_numbers: [27],
    };
    const original = {
      source_key: 'fixture-source',
      kind: 'finding',
      original_status: 'pending',
      affected_pull_numbers: [27],
      summary: 'Carried finding',
      evidence: [],
    };
    const obligationDetail = {
      id,
      project_id: project.id,
      source: { namespace: 'fixture', repository_id: 17, snapshot_sha256: 'b'.repeat(64) },
      source_revision: 1,
      original,
      affected_pull_numbers: [27],
      status: 'open',
      revision: 1,
      actor_id: 'principal_fixture',
      worker_id: 'worker_fixture',
      created_at: at,
      resolution: null,
    };
    const routed = () => api.reviewRoutedFindings({ pullNumber: 27 });
    const obligations = () => api.reviewObligations(27, { status: 'open' });
    const detailRead = () => api.reviewObligation(id);
    const response = (value: unknown) =>
      vi.stubGlobal(
        'fetch',
        vi.fn(async () => json(value)),
      );

    const validCases = [
      [routed, routedPage],
      [obligations, { items: [obligation] }],
      [detailRead, obligationDetail],
    ] as const;
    for (const [read, valid] of validCases) {
      response(valid);
      await expect(read()).resolves.toEqual(valid);
    }
    const fields = [
      [routed, 'carried', (value: unknown) => ({ ...routedPage, items: [{ ...carried, kind: value }] })],
      [routed, 'open', (value: unknown) => ({ ...routedPage, items: [{ ...carried, state: value }] })],
      [routed, 'unknown', (value: unknown) => ({ ...routedPage, items: [{ ...carried, target_state: value }] })],
      [obligations, 'finding', (value: unknown) => ({ items: [{ ...obligation, kind: value }] })],
      [detailRead, 'finding', (value: unknown) => ({ ...obligationDetail, original: { ...original, kind: value } })],
      [
        detailRead,
        'pending',
        (value: unknown) => ({ ...obligationDetail, original: { ...original, original_status: value } }),
      ],
    ] as const;
    for (const [read, value, invalid] of fields) {
      for (const wrapped of [[value], { value }]) {
        response(invalid(wrapped));
        await expect(read()).rejects.toMatchObject({ code: 'invalid_response' });
      }
    }
  });

  it('keeps the canonical body guard for escaped native detail and routed lists', async () => {
    const api = await connected();
    const value = detail();
    value.source_finding.detail = '<'.repeat(1 << 20);
    const escaped = JSON.stringify(value).replaceAll('<', '\\u003c');
    expect(new TextEncoder().encode(escaped).byteLength).toBeGreaterThan(6 << 20);
    const large = (body: string, size: number) =>
      new Response(body, {
        headers: { 'content-type': 'application/json', 'content-length': String(size) },
      });
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => large(escaped, new TextEncoder().encode(escaped).byteLength)),
    );
    expect(await api.reviewRoute(routeID)).toEqual(value);
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => large('null', responseGuardBytes + 1)),
    );
    await expect(api.reviewRoute(routeID)).rejects.toMatchObject({ code: 'response_too_large' });
    await expect(api.reviewRoutedFindings({ pullNumber: 27 })).rejects.toMatchObject({ code: 'response_too_large' });
  });

  it('does not treat manual route entries or mixed detail envelopes as native evidence', async () => {
    const api = await connected();
    const entry = { id: routeID, project_id: project.id, title: 'Manual correction' };
    for (const value of [{ entry }, { ...detail(), entry }]) {
      const fetch = vi.fn(async () => json(value));
      vi.stubGlobal('fetch', fetch);
      await expect(api.reviewRoute(routeID)).rejects.toMatchObject({ code: 'invalid_response' });
      expect(fetch).toHaveBeenCalledTimes(1);
    }
  });

  it('refuses wrong project and selected route without retrying', async () => {
    const api = await connected();
    const changes: Array<(value: ReviewRoutedFindingDetail) => void> = [
      (value) => {
        value.route.project_id = 'project_other';
      },
      (value) => {
        value.route.id = `review_route_${'f'.repeat(32)}`;
      },
      (value) => {
        value.source_anchor.repository_id += 1;
      },
      (value) => {
        value.source_anchor.pull_number += 1;
      },
      (value) => {
        value.source_anchor.candidate_sha = 'd'.repeat(40);
      },
      (value) => {
        value.source_finding.finding += 1;
      },
    ];
    for (const change of changes) {
      const value = detail();
      change(value);
      const fetch = vi.fn(async () => json(value));
      vi.stubGlobal('fetch', fetch);
      await expect(api.reviewRoute(routeID)).rejects.toMatchObject({ code: 'invalid_response' });
      expect(fetch).toHaveBeenCalledTimes(1);
    }
    const fetch = vi.fn();
    vi.stubGlobal('fetch', fetch);
    await expect(api.reviewRoute('../other-route')).rejects.toMatchObject({ code: 'invalid_request' });
    expect(fetch).not.toHaveBeenCalled();
  });

  it('accepts retained source titles at and beyond the old browser byte boundary', async () => {
    const api = await connected();
    const value = detail();
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => json(value)),
    );

    value.source_finding.title = 'x'.repeat(631);
    expect(await api.reviewRoute(routeID)).toEqual(value);

    value.source_finding.title = 'é'.repeat(2048);
    expect(await api.reviewRoute(routeID)).toEqual(value);

    value.source_finding.title += 'x';
    expect(await api.reviewRoute(routeID)).toEqual(value);
  });

  it('retains full counts and an explicit selected page without draining its continuation or fetching details', async () => {
    const api = await connected();
    const value = page();
    const fetch = vi.fn(async () => json(value));
    vi.stubGlobal('fetch', fetch);
    expect(await api.reviewRoutedFindings({ pullNumber: 27, limit: 1, cursor: 'signed_previous_page' })).toEqual(value);
    expect(fetch).toHaveBeenCalledTimes(1);
    const [input, init] = fetch.mock.calls[0] as unknown as [string, RequestInit];
    const url = new URL(input);
    expect(url.pathname).toBe('/api/v1/projects/project_one/reviews/routed-findings');
    expect([...url.searchParams.entries()].sort()).toEqual([
      ['cursor', 'signed_previous_page'],
      ['limit', '1'],
      ['pull_number', '27'],
    ]);
    expect(init.method).toBe('GET');
  });

  it('refuses cross-project, wrong-selector and discontinuous pages', async () => {
    const api = await connected();
    const changes: Array<(value: ReviewRoutedFindingsPage) => void> = [
      (value) => {
        value.project_id = 'project_other';
      },
      (value) => {
        value.pull_number = 28;
      },
      (value) => {
        value.items[0].source_pull_numbers = [29];
      },
      (value) => {
        value.has_more = true;
        delete value.cursor;
      },
    ];
    for (const change of changes) {
      const value = page();
      change(value);
      const fetch = vi.fn(async () => json(value));
      vi.stubGlobal('fetch', fetch);
      await expect(api.reviewRoutedFindings({ pullNumber: 27 })).rejects.toMatchObject({ code: 'invalid_response' });
      expect(fetch).toHaveBeenCalledTimes(1);
    }
  });

  it('accepts native rows on either endpoint of the selected PR', async () => {
    const api = await connected();
    const value = { ...page(), pull_number: 28 };
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => json(value)),
    );
    await expect(api.reviewRoutedFindings({ pullNumber: 28 })).resolves.toEqual(value);
  });

  it('reads the attention view and does not invent closed state for an unknown carried target', async () => {
    const api = await connected();
    const value: ReviewRoutedFindingsPage = {
      project_id: project.id,
      view: 'attention',
      pull_number: 0,
      counts: { open: 2, fixed: 0, rejected: 0, resolved: 0 },
      has_more: false,
      items: [
        { ...item(), target_state: 'closed' },
        {
          id: `adoption_obligation_${'f'.repeat(32)}`,
          kind: 'carried',
          state: 'open',
          source_pull_numbers: [],
          target_state: 'unknown',
          title: 'Original carried route',
          revision: 1,
          created_at: at,
        },
      ],
    };
    const fetch = vi.fn(async () => json(value));
    vi.stubGlobal('fetch', fetch);
    expect(await api.reviewRoutedFindings()).toEqual(value);
    expect(fetch).toHaveBeenCalledTimes(1);
    expect(new URL(String((fetch.mock.calls[0] as unknown as [string])[0])).searchParams.get('view')).toBe('attention');
  });
});

it('preserves explicit unassigned native detail and summary without manufacturing a target PR', async () => {
  const api = await connected();
  const value = detail();
  value.route.target_pull_number = 0;
  vi.stubGlobal(
    'fetch',
    vi.fn(async () => json(value)),
  );
  expect(await api.reviewRoute(routeID)).toEqual(value);
  const listing = page();
  delete listing.items[0].target_pull_number;
  listing.items[0].target_state = 'unassigned';
  vi.stubGlobal(
    'fetch',
    vi.fn(async () => json(listing)),
  );
  expect(await api.reviewRoutedFindings({ pullNumber: 27 })).toEqual(listing);
});
describe('current review row reconciliation', () => {
  it.each([
    [2, 29, 27, evidenceID, routeID, project.id, true],
    [2, 0, 27, evidenceID, routeID, project.id, true],
    [1, 28, 27, evidenceID, routeID, project.id, true],
    [1, 29, 27, evidenceID, routeID, project.id, false],
    [0, 28, 27, evidenceID, routeID, project.id, false],
    [2, 29, 30, evidenceID, routeID, project.id, false],
    [2, 29, 27, 'other_evidence', routeID, project.id, false],
    [2, 29, 27, evidenceID, 'other_route', project.id, false],
    [2, 29, 27, evidenceID, routeID, 'other_project', false],
  ] as const)(
    'binds detail revision %s, target %s and source %s to the listed route',
    async (revision, target, source, evidence, id, projectID, accepted) => {
      const value = detail();
      Object.assign(value.route, {
        revision,
        target_pull_number: target,
        source_pull_number: source,
        source_evidence_id: evidence,
        id,
        project_id: projectID,
      });
      const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      const key = ['route-fixture', project.id];
      const session = {
        api: { reviewRoute: vi.fn(async () => value) },
        controller: new AbortController(),
        project,
      } as unknown as Session;
      const workspace = {
        session,
        key,
        home: '/projects/project_one',
        selectWorker: () => {},
        fail: () => {},
        ready: true,
      };
      try {
        renderToStaticMarkup(
          createElement(
            QueryClientProvider,
            { client },
            createElement(
              WorkspaceContext.Provider,
              { value: workspace },
              createElement(ReviewRoutedFindingDetails, { item: item() }),
            ),
          ),
        );
        const queryKey = [...key, 'reviews', 'current', 'routed-findings', 'detail', 'native', routeID, 1];
        const query = client.getQueryCache().find({ queryKey })!;
        const read = client.fetchQuery({ ...query.options, queryKey });
        if (accepted) await expect(read).resolves.toEqual({ kind: 'native', value });
        else await expect(read).rejects.toMatchObject({ code: 'invalid_response' });
      } finally {
        client.clear();
      }
    },
  );

  it('accepts deferred decisions by source or receiving PR and preserves optional legacy values', async () => {
    const api = await connected();
    const source = {
      pull_number: 27,
      run_id: `review_run_${'a'.repeat(32)}`,
      title: 'Deferred',
      reason: '',
      finding: 0,
      actor: '',
      decided_at: '',
    };
    const receiver = { ...source, actor: 'principal_one', decided_at: at, target_pull_number: 28 };
    for (const [pull, row] of [
      [27, source],
      [28, receiver],
    ] as const) {
      const body = { project_id: project.id, pull_number: pull, total: 1, items: [row], has_more: false };
      vi.stubGlobal(
        'fetch',
        vi.fn(async () => json(body)),
      );
      await expect(api.reviewDeferredFindings({ pullNumber: pull })).resolves.toEqual(body);
    }
  });

  it.each([
    { finding: '0' },
    { finding: -1 },
    { actor: 3 },
    { decided_at: [] },
    { decided_at: 'not a timestamp' },
    { target_pull_number: '28' },
    { target_pull_number: 0 },
  ])('rejects a malformed deferred row: %o', async (bad) => {
    const api = await connected();
    const row = {
      pull_number: 27,
      run_id: `review_run_${'a'.repeat(32)}`,
      title: 'Deferred',
      reason: 'Reason',
      finding: 0,
      actor: 'principal_one',
      decided_at: at,
      ...bad,
    };
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        json({
          project_id: project.id,
          pull_number: 27,
          total: 1,
          items: [row],
          has_more: false,
        }),
      ),
    );
    await expect(api.reviewDeferredFindings({ pullNumber: 27 })).rejects.toMatchObject({ code: 'invalid_response' });
  });
});

describe('deferred findings page binding', () => {
  it.each([{ target_pull_number: 29 }, { pull_number: '27' }])(
    'rejects inconsistent deferred row fields: %j',
    async (changes) => {
      const api = await connected();
      const row = {
        pull_number: 27,
        run_id: 'review_run_' + 'd'.repeat(32),
        title: 'Retained finding',
        finding: 0,
        reason: 'Not applicable yet',
        actor: 'reviewer',
        decided_at: at,
        target_pull_number: 28,
        ...changes,
      };
      vi.stubGlobal(
        'fetch',
        vi.fn(async () =>
          json({
            project_id: project.id,
            pull_number: 28,
            total: 1,
            items: [row],
            has_more: false,
          }),
        ),
      );
      await expect(api.reviewDeferredFindings({ pullNumber: 28 })).rejects.toMatchObject({ code: 'invalid_response' });
    },
  );

  it.each([{ total: 0 }, { pull_number: 29 }, { has_more: true }, { cursor: 'unexpected' }])(
    'rejects inconsistent deferred page fields: %j',
    async (changes) => {
      const api = await connected();
      const row = {
        pull_number: 28,
        run_id: 'review_run_' + 'd'.repeat(32),
        title: 'Retained finding',
        finding: 0,
        reason: 'Not applicable yet',
        actor: 'reviewer',
        decided_at: at,
      };
      vi.stubGlobal(
        'fetch',
        vi.fn(async () =>
          json({
            project_id: project.id,
            pull_number: 28,
            total: 1,
            items: [row],
            has_more: false,
            ...changes,
          }),
        ),
      );
      await expect(api.reviewDeferredFindings({ pullNumber: 28 })).rejects.toMatchObject({ code: 'invalid_response' });
    },
  );
});
