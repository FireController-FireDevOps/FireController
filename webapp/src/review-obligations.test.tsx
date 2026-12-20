import type { ReactNode } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { QueryClient, QueryClientProvider, QueryObserver } from '@tanstack/react-query';
import { describe, expect, it, vi } from 'vitest';
import { Api, ApiError } from './api';
import * as workspace from './workspace';
import { WorkspaceContext, type Session } from './workspace';
import * as reviewProviderText from './review-provider-text';
import {
  CarriedObligationContent,
  CarriedObligationDetail,
  ReviewObligations,
  type AdoptionObligationDetail,
  type AdoptionObligationPage,
} from './review-obligations';

const key = ['test', 'connection_one', 'instance_one', 'project_one'];
const listKey = [...key, 'reviews', 'current', 'adoption-obligations', 3251, ''];
const item = {
  id: 'obligation_one',
  namespace: 'sealed-source',
  source_key: 'finding-1',
  kind: 'finding',
  status: 'open',
  revision: 1,
  affected_pull_numbers: [3251],
} as const;
const detail: AdoptionObligationDetail = {
  id: item.id,
  project_id: 'project_one',
  source: { namespace: item.namespace, repository_id: 17, snapshot_sha256: 'a'.repeat(64) },
  source_revision: 1,
  affected_pull_numbers: [3251],
  original: {
    source_key: item.source_key,
    kind: 'finding',
    affected_pull_numbers: [3251],
    summary: '**Original correction**\n\n<script>doNotExecute()</script>\n\n[Unsafe](javascript:alert(1))',
    evidence: ['source:run-1/finding-1', '<img src=x onerror=alert(1)>'],
    original_status: 'pending',
  },
  status: 'open',
  revision: 1,
  actor_id: 'principal_one',
  worker_id: 'worker_one',
  created_at: '2026-10-16T01:00:00Z',
  resolution: null,
};

function fixture(page?: AdoptionObligationPage, selectedApi?: Api) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  if (page) client.setQueryData(listKey, page);
  const api = { reviewObligations: vi.fn(), reviewObligation: vi.fn() };
  const session = { api: selectedApi ?? api, controller: new AbortController() } as unknown as Session;
  const render = (content: ReactNode = <ReviewObligations number={3251} />) =>
    renderToStaticMarkup(
      <QueryClientProvider client={client}>
        <WorkspaceContext.Provider
          value={{ session, key, home: '/projects/project_one', selectWorker: () => {}, fail: () => {}, ready: true }}
        >
          {content}
        </WorkspaceContext.Provider>
      </QueryClientProvider>,
    );
  return { client, api, render };
}

describe('private carried review work', () => {
  it('shows the current receiver while keeping imported evidence and original scope intact', () => {
    const f = fixture();
    try {
      const value: AdoptionObligationDetail = {
        ...detail,
        revision: 2,
        affected_pull_numbers: [3310],
        original: { ...detail.original, kind: 'route' },
        retarget: {
          revision: 2,
          target_pull_number: 3310,
          reason: 'Continue the fix in its [replacement PR](https://example.invalid/receiving).',
          actor_id: 'principal_two',
          worker_id: 'worker_two',
          changed_at: '2026-11-02T00:00:00Z',
        },
      };
      const html = f.render(<CarriedObligationContent value={value} />);
      expect(html).toContain('Current receiver');
      expect(html).toContain('PR #3310');
      expect(html).toContain('Affected PRs: #3310');
      expect(html).toContain('Original affected PRs');
      expect(html).toContain('#3251');
      expect(html).toContain('Continue the fix');
      expect(html).toContain('href="https://example.invalid/receiving"');
      const retained = f.render(<CarriedObligationContent value={value} receiverSnapshot />);
      expect(retained).toContain('Receiver in this snapshot');
      expect(retained).toContain('PR #3310');
      expect(retained).not.toContain('Current receiver');
      expect(retained).not.toContain('href="https://example.invalid/receiving"');
      expect(
        f.render(
          <CarriedObligationContent
            value={{ ...value, affected_pull_numbers: [], retarget: { ...value.retarget!, target_pull_number: 0 } }}
          />,
        ),
      ).toContain('Unassigned');
    } finally {
      f.client.clear();
    }
  });

  it('keeps Previous on a recoverable later-page error but no actions on terminal refusal', () => {
    const paging = vi.spyOn(workspace, 'usePaging').mockReturnValue({
      cursor: 'cursor_next',
      number: 2,
      reloadRetained: false,
      previous: vi.fn(),
      next: vi.fn(),
    });
    const f = fixture();
    try {
      const laterKey = [...listKey.slice(0, -1), 'cursor_next'];
      f.client.setQueryData(laterKey, { items: [] } satisfies AdoptionObligationPage);
      const query = f.client.getQueryCache().find({ queryKey: laterKey })!;
      query.setState({ status: 'error', error: new ApiError('connection_failed', 'upstream unavailable', 0) });
      const recoverable = f.render();
      expect(recoverable).toContain('Retry carried work');
      expect(recoverable).toContain('aria-label="Previous carried obligations"');
      expect(recoverable).not.toContain('aria-label="Previous carried obligations" disabled');
      expect(recoverable).toContain('aria-label="Next carried obligations" disabled');
      query.setState({ status: 'error', error: new ApiError('forbidden', 'access denied', 403) });
      const terminal = f.render();
      expect(terminal).toContain('Carried review work could not be checked.');
      expect(terminal).not.toMatch(/Retry carried work|Previous carried obligations|Next carried obligations/u);
    } finally {
      paging.mockRestore();
      f.client.clear();
    }
  });

  it('leaves routes to the unified routed section while retaining other carried obligations', () => {
    const onlyRoutes = fixture({ items: [{ ...item, kind: 'route', affected_pull_numbers: [3251] }] });
    const mixed = fixture({
      items: [
        { ...item, kind: 'route', affected_pull_numbers: [3251] },
        { ...item, id: 'other_finding', affected_pull_numbers: [3251] },
      ],
    });
    try {
      expect(onlyRoutes.render(<ReviewObligations number={3251} excludeRoutes />)).toBe('');
      const html = mixed.render(<ReviewObligations number={3251} excludeRoutes />);
      expect(html).toContain('1 open item');
      expect(html).toContain('Read carried finding');
      expect(html).not.toContain('Read carried routed finding');
    } finally {
      onlyRoutes.client.clear();
      mixed.client.clear();
    }
  });

  it('keeps a route-only page with a continuation distinct from an empty PR', () => {
    const f = fixture({
      items: [{ ...item, kind: 'route', affected_pull_numbers: [3251] }],
      next_cursor: 'cursor_next',
    });
    try {
      const html = f.render(<ReviewObligations number={3251} excludeRoutes />);
      expect(html).toContain('No open carried items on this page. Use Next to continue.');
      expect(html).toContain('aria-label="Next carried obligations"');
      expect(html).not.toContain('aria-label="Next carried obligations" disabled');
      expect(html).not.toContain('No open carried review work for this PR.');
      expect(f.api.reviewObligations).not.toHaveBeenCalled();
    } finally {
      f.client.clear();
    }
  });

  it('loads the initial component page through the real API without an empty cursor or detail fanout', async () => {
    vi.stubGlobal('location', { origin: 'https://service.example' });
    const api = new Api('private-obligations-token', 'project_one');
    const project = { id: 'project_one', name: 'Project', github_repository_id: 17, repository: 'owner/project' };
    const json = (value: unknown) =>
      new Response(JSON.stringify(value), { headers: { 'content-type': 'application/json' } });
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) =>
        String(input).endsWith('/instance') ? json({ instance_id: 'instance_one' }) : json(project),
      ),
    );
    let f: ReturnType<typeof fixture> | undefined;
    try {
      await api.connect();
      const page: AdoptionObligationPage = {
        items: [{ ...item, id: 'adoption_obligation_' + 'a'.repeat(32), affected_pull_numbers: [3251] }],
      };
      const fetch = vi.fn(async (_input: RequestInfo | URL, _init?: RequestInit) => json(page));
      vi.stubGlobal('fetch', fetch);
      f = fixture(undefined, api);
      f.render();
      const query = f.client.getQueryCache().find({ queryKey: listKey })!;
      expect(await f.client.fetchQuery({ ...query.options, queryKey: listKey })).toEqual(page);
      expect(fetch).toHaveBeenCalledTimes(1);
      const url = new URL(String(fetch.mock.calls[0][0]));
      expect(url.pathname).toBe('/api/v1/projects/project_one/reviews/adoption-obligations');
      expect(url.searchParams.get('pull_number')).toBe('3251');
      expect(url.searchParams.get('status')).toBe('open');
      expect(url.searchParams.get('limit')).toBe('20');
      expect(url.searchParams.has('cursor')).toBe(false);
      expect(fetch.mock.calls[0][1]?.method ?? 'GET').toBe('GET');
    } finally {
      f?.client.clear();
      api.close();
      vi.unstubAllGlobals();
    }
  });

  it('rejects non-string obligation source keys before rendering list or detail', async () => {
    vi.stubGlobal('location', { origin: 'https://service.example' });
    const api = new Api('private-obligations-token', 'project_one');
    const json = (value: unknown) =>
      new Response(JSON.stringify(value), { headers: { 'content-type': 'application/json' } });
    const project = { id: 'project_one', name: 'Project', github_repository_id: 17, repository: 'owner/project' };
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) =>
        String(input).endsWith('/instance') ? json({ instance_id: 'instance_one' }) : json(project),
      ),
    );
    const id = 'adoption_obligation_' + 'a'.repeat(32);
    try {
      await api.connect();
      const keyObject = { label: 'ordinary fixture' };
      const list = { items: [{ ...item, id }] };
      const exact = { ...detail, id };
      vi.stubGlobal(
        'fetch',
        vi.fn(async () => json(list)),
      );
      await expect(api.reviewObligations(3251, { limit: 20, status: 'open' })).resolves.toEqual(list);
      vi.stubGlobal(
        'fetch',
        vi.fn(async () => json(exact)),
      );
      await expect(api.reviewObligation(id)).resolves.toEqual(exact);
      vi.stubGlobal(
        'fetch',
        vi.fn(async () => json({ items: [{ ...list.items[0], source_key: keyObject }] })),
      );
      await expect(api.reviewObligations(3251, { limit: 20, status: 'open' })).rejects.toMatchObject({
        code: 'invalid_response',
      });
      vi.stubGlobal(
        'fetch',
        vi.fn(async () => json({ ...exact, original: { ...exact.original, source_key: keyObject } })),
      );
      await expect(api.reviewObligation(id)).rejects.toMatchObject({ code: 'invalid_response' });
    } finally {
      api.close();
      vi.unstubAllGlobals();
    }
  });

  it('retires the resolved row from all matching current workspace pages', async () => {
    const selected = { ...item, affected_pull_numbers: [3251] };
    const sibling = { ...selected, id: 'obligation_two', source_key: 'finding-2' };
    const page = { items: [selected, sibling], next_cursor: 'old-next' };
    const refreshed = { items: [sibling], next_cursor: 'new-next' };
    const resolved: AdoptionObligationDetail = {
      ...detail,
      status: 'resolved',
      revision: 2,
      resolution: {
        revision: 2,
        reason: 'Confirmed in the active comparison.',
        evidence: [],
        actor_id: 'principal_one',
        worker_id: 'worker_one',
        resolved_at: '2026-10-16T01:05:00Z',
      },
    };
    const otherPageKey = [...key, 'reviews', 'current', 'adoption-obligations', 3251, 'other'];
    const otherPullKey = [...key, 'reviews', 'current', 'adoption-obligations', 3252, ''];
    const newerKey = [...key, 'reviews', 'current', 'adoption-obligations', 3253, ''];
    const absentKey = [...key, 'reviews', 'current', 'adoption-obligations', 3254, ''];
    const pinnedKey = [...key, 'reviews', ['snapshot', 'current'], 'adoption-obligations', 3251, ''];
    const foreignKey = [...key, 'other-workspace', 'reviews', 'current', 'adoption-obligations', 3251, ''];
    const detailKey = [...key, 'reviews', 'current', 'adoption-obligation', item.id, item.revision];
    const f = fixture(page);
    let finishRefresh!: (value: AdoptionObligationPage) => void;
    const pendingRefresh = new Promise<AdoptionObligationPage>((resolve) => {
      finishRefresh = resolve;
    });
    f.api.reviewObligations.mockReturnValue(pendingRefresh);
    f.api.reviewObligation.mockResolvedValue(resolved);
    f.client.setQueryData(otherPageKey, page);
    const atResolvedRevision = { ...page, items: [{ ...selected, revision: 2 }, sibling] };
    f.client.setQueryData(otherPullKey, atResolvedRevision);
    const newer = { ...page, items: [{ ...selected, revision: 3 }, sibling] };
    const absent = { ...page, items: [sibling] };
    f.client.setQueryData(newerKey, newer);
    f.client.setQueryData(absentKey, absent);
    f.client.setQueryData(pinnedKey, page);
    f.client.setQueryData(foreignKey, page);
    const invalidate = vi.spyOn(f.client, 'invalidateQueries');
    f.render();
    f.render(<CarriedObligationDetail item={selected} />);
    const pageQuery = f.client.getQueryCache().find({ queryKey: listKey })!;
    const detailQuery = f.client.getQueryCache().find({ queryKey: detailKey })!;
    const observer = new QueryObserver(f.client, { ...pageQuery.options, queryKey: listKey });
    const unsubscribe = observer.subscribe(() => {});
    try {
      await f.client.fetchQuery({ ...detailQuery.options, queryKey: detailKey });
      expect(f.api.reviewObligation).toHaveBeenCalledTimes(1);
      expect(f.api.reviewObligations).toHaveBeenCalledTimes(1);
      expect(f.api.reviewObligations.mock.calls[0].slice(0, 2)).toEqual([3251, { status: 'open', limit: 20 }]);
      expect(f.client.getQueryData(listKey)).toEqual({ items: [sibling], next_cursor: 'old-next' });
      expect(f.client.getQueryData(otherPageKey)).toEqual(absent);
      expect(f.client.getQueryData(otherPullKey)).toEqual(absent);
      expect(f.client.getQueryData(newerKey)).toBe(newer);
      expect(f.client.getQueryData(absentKey)).toBe(absent);
      expect(f.client.getQueryData(pinnedKey)).toBe(page);
      expect(f.client.getQueryData(foreignKey)).toBe(page);
      expect(invalidate).toHaveBeenCalledTimes(3);
      for (const queryKey of [listKey, otherPageKey, otherPullKey]) {
        expect(invalidate).toHaveBeenCalledWith({ queryKey, exact: true });
      }
      expect(f.render()).not.toContain('finding-1');
      expect(f.render()).toContain('finding-2');
      finishRefresh(refreshed);
      await expect.poll(() => f.client.getQueryData(listKey)).toEqual(refreshed);
    } finally {
      finishRefresh(refreshed);
      unsubscribe();
      f.client.clear();
    }
  });

  it.each([true, false])('refreshes receiver pages after an open retarget (removed: %s)', async (removed) => {
    const selected = { ...item, affected_pull_numbers: [3251] };
    const page = { items: [selected], next_cursor: 'old-next' };
    const empty = { items: [], next_cursor: 'new-next' };
    const nextKey = [...listKey.slice(0, -1), 'old-next'];
    const receiverKey = [...listKey.slice(0, -2), 3310, ''];
    const inactiveKey = [...listKey.slice(0, -2), 3310, 'new-next'];
    const unrelatedKey = [...listKey.slice(0, -2), 4000, ''];
    const staleReceiverKey = [...listKey.slice(0, -2), 4100, ''];
    const snapshotKey = [...key, 'reviews', ['snapshot', 'current'], 'adoption-obligations', 3310, ''];
    const detailKey = [...key, 'reviews', 'current', 'adoption-obligation', item.id, item.revision];
    const f = fixture(page);
    const onRetire = vi.fn();
    const retargeted = { ...detail, revision: 2, affected_pull_numbers: removed ? [3310] : [3251, 3310] };
    f.api.reviewObligation.mockResolvedValue(retargeted);
    f.client.setQueryData(nextKey, empty);
    f.client.setQueryData(receiverKey, empty);
    f.client.setQueryData(inactiveKey, empty);
    f.client.setQueryData(unrelatedKey, empty);
    f.client.setQueryData(staleReceiverKey, page);
    f.client.setQueryData(snapshotKey, empty);
    let resolveOld!: (page: AdoptionObligationPage) => void;
    let resolveNew!: (page: AdoptionObligationPage) => void;
    const oldResponse = new Promise<AdoptionObligationPage>((resolve) => {
      resolveOld = resolve;
    });
    const newResponse = new Promise<AdoptionObligationPage>((resolve) => {
      resolveNew = resolve;
    });
    f.api.reviewObligations.mockImplementation((pull) => (pull === 3251 ? oldResponse : newResponse));
    f.render();
    f.render(<ReviewObligations number={3310} />);
    f.render(<CarriedObligationDetail item={selected} receiver={3251} onRetireFocus={onRetire} />);
    const observer = (queryKey: typeof listKey) => {
      const query = f.client.getQueryCache().find({ queryKey })!;
      return new QueryObserver(f.client, { ...query.options, queryKey }).subscribe(() => {});
    };
    const unsubOld = observer(listKey);
    const unsubNew = observer(receiverKey);
    const invalidate = vi.spyOn(f.client, 'invalidateQueries');
    const moved = { items: [{ ...selected, revision: 2, affected_pull_numbers: retargeted.affected_pull_numbers }] };
    const oldRefreshed = removed ? { items: [] } : moved;
    try {
      const query = f.client.getQueryCache().find({ queryKey: detailKey })!;
      await f.client.fetchQuery({ ...query.options, queryKey: detailKey });
      expect(invalidate).toHaveBeenCalledTimes(5);
      for (const queryKey of [listKey, nextKey, receiverKey, inactiveKey, staleReceiverKey]) {
        expect(invalidate).toHaveBeenCalledWith({ queryKey, exact: true });
      }
      expect(f.api.reviewObligations.mock.calls.map(([pull]) => pull).sort()).toEqual([3251, 3310]);
      expect(f.client.getQueryData(receiverKey)).toEqual(empty);
      expect(f.client.getQueryData(listKey)).toEqual(page);
      expect(f.client.getQueryState(snapshotKey)?.isInvalidated).toBe(false);
      expect(f.client.getQueryState(unrelatedKey)?.isInvalidated).toBe(false);
      expect(f.client.getQueryState(inactiveKey)?.isInvalidated).toBe(true);
      expect(onRetire).toHaveBeenCalledTimes(removed ? 1 : 0);
      if (removed) expect(onRetire.mock.invocationCallOrder[0]).toBeLessThan(invalidate.mock.invocationCallOrder[0]);
      resolveOld(oldRefreshed);
      resolveNew(moved);
      await expect.poll(() => f.client.getQueryData(listKey)).toEqual(oldRefreshed);
      await expect.poll(() => f.client.getQueryData(receiverKey)).toEqual(moved);
    } finally {
      resolveOld({ items: [] });
      resolveNew(moved);
      unsubOld();
      unsubNew();
      f.client.clear();
    }
  });

  it('keeps the open page unchanged while selecting an open detail', async () => {
    const selected = { ...item, affected_pull_numbers: [3251] };
    const page = { items: [selected] };
    const detailKey = [...key, 'reviews', 'current', 'adoption-obligation', item.id, item.revision];
    const f = fixture(page);
    f.api.reviewObligation.mockResolvedValue(detail);
    try {
      f.render(<CarriedObligationDetail item={selected} />);
      const query = f.client.getQueryCache().find({ queryKey: detailKey })!;
      await f.client.fetchQuery({ ...query.options, queryKey: detailKey });
      expect(f.client.getQueryData(listKey)).toEqual(page);
      expect(f.api.reviewObligations).not.toHaveBeenCalled();
      expect(f.render(<CarriedObligationDetail item={selected} />)).toContain('Open carried work');
    } finally {
      f.client.clear();
    }
  });

  it('shows carried findings and unsettled results separately without eagerly expanding private evidence', () => {
    const f = fixture({
      items: [
        { ...item, affected_pull_numbers: [3251] },
        { ...item, id: 'obligation_result', source_key: 'result-1', kind: 'result', affected_pull_numbers: [3251] },
      ],
    });
    try {
      const html = f.render();
      expect(html).toContain('2 open items');
      expect(html).toContain('Carried review work');
      expect(html).toContain('hold new reviews until resolved');
      expect(html).toContain('Check the original evidence against current code');
      expect(html).toContain('Read carried finding finding-1');
      expect(html).toContain('Read carried unsettled result result-1');
      expect(html).toContain('<details><summary');
      expect(html).not.toMatch(/Original correction|doNotExecute|source:run-1/);
      expect(f.api.reviewObligation).not.toHaveBeenCalled();
    } finally {
      f.client.clear();
    }
  });

  it('uses page count honestly and exposes bounded pagination when more items remain', () => {
    const f = fixture({ items: [{ ...item, affected_pull_numbers: [3251] }], next_cursor: 'cursor_next' });
    try {
      const html = f.render();
      expect(html).toContain('1 open item shown');
      expect(html).toContain('aria-label="Previous carried obligations" disabled=""');
      expect(html).toContain('aria-label="Next carried obligations"');
      expect(html).not.toContain('aria-label="Next carried obligations" disabled');
    } finally {
      f.client.clear();
    }
  });

  it('distinguishes checked-empty from loading and failed reads, even with cached rows', () => {
    const empty = fixture({ items: [] });
    const loading = fixture();
    const failed = fixture({ items: [{ ...item, affected_pull_numbers: [3251] }] });
    try {
      expect(empty.render()).toBe('');
      const pending = loading.render();
      expect(pending).toContain('Loading carried review work');
      expect(pending).not.toContain('No open carried');
      failed.client
        .getQueryCache()
        .find({ queryKey: listKey })!
        .setState({ status: 'error', error: new ApiError('connection_failed', 'PRIVATE_REMOTE_FAILURE', 0) });
      const error = failed.render();
      expect(error).toContain('role="alert"');
      expect(error).toContain('Carried review work could not be checked.');
      expect(error).toContain('Retry carried work');
      expect(error).not.toMatch(/No open carried|0 open|finding-1|PRIVATE_REMOTE_FAILURE/);
    } finally {
      empty.client.clear();
      loading.client.clear();
      failed.client.clear();
    }
  });

  it('renders selected original Markdown and evidence safely without inventing native review credit', () => {
    const f = fixture();
    try {
      const html = f.render(<CarriedObligationContent value={detail} />);
      expect(html).toContain('<strong>Original correction</strong>');
      expect(html).toContain('Open carried work');
      expect(html).toContain('originally pending');
      expect(html).toContain('source:run-1/finding-1');
      expect(html).toContain('&lt;img src=x onerror=alert(1)&gt;');
      expect(html).toContain('sealed-source');
      expect(html).toContain('#3251');
      expect(html).not.toMatch(
        /<script|<img|href="javascript:|Captured comparison|Coverage confirmed|Resolved after cutover/,
      );
    } finally {
      f.client.clear();
    }
  });

  it('renders ordinary summaries as Markdown but shows over-budget summaries as literal text', () => {
    const f = fixture();
    const guard = vi
      .spyOn(reviewProviderText, 'reviewMarkdownNeedsLiteral')
      .mockImplementation((value) => value.length > 32);
    const small = '**Ordinary**';
    const overBudget = '**A longer fixture summary**\n\nSecond line with <brackets>';
    const renderSummary = (summary: string) =>
      f.render(<CarriedObligationContent value={{ ...detail, original: { ...detail.original, summary } }} />);
    try {
      expect(renderSummary(small)).toContain('<strong>Ordinary</strong>');
      const html = renderSummary(overBudget);
      expect(html).toContain('<pre class="full-text"');
      expect(html).toContain('**A longer fixture summary**\n\nSecond line with &lt;brackets&gt;');
      expect(html).not.toContain('<strong>A longer fixture summary</strong>');
      expect(guard).toHaveBeenNthCalledWith(1, small);
      expect(guard).toHaveBeenNthCalledWith(2, overBudget);
    } finally {
      guard.mockRestore();
      f.client.clear();
    }
  });

  it('keeps normal retarget and resolution reason Markdown and falls back to literal text over budget', () => {
    const f = fixture();
    const large = '**A fixture reason which uses the literal fallback**';
    const guard = vi
      .spyOn(reviewProviderText, 'reviewMarkdownNeedsLiteral')
      .mockImplementation((value) => value === large);
    const value: AdoptionObligationDetail = {
      ...detail,
      original: { ...detail.original, kind: 'route' },
      revision: 3,
      status: 'resolved',
      retarget: {
        revision: 2,
        target_pull_number: 3310,
        reason: '**Retargeted**',
        actor_id: 'principal_one',
        worker_id: 'worker_one',
        changed_at: '2026-10-16T01:06:00Z',
      },
      resolution: {
        revision: 3,
        reason: '**Fixed**',
        evidence: [],
        actor_id: 'principal_one',
        worker_id: 'worker_one',
        resolved_at: '2026-10-16T01:07:00Z',
      },
    };
    try {
      const normal = f.render(<CarriedObligationContent value={value} />);
      expect(normal).toContain('<strong>Retargeted</strong>');
      expect(normal).toContain('<strong>Fixed</strong>');
      const literal = f.render(
        <CarriedObligationContent
          value={{
            ...value,
            retarget: { ...value.retarget!, reason: large },
            resolution: { ...value.resolution!, reason: large },
          }}
        />,
      );
      expect(literal.split(large)).toHaveLength(3);
      expect(literal.match(/<pre class="full-text"/g)).toHaveLength(2);
    } finally {
      guard.mockRestore();
      f.client.clear();
    }
  });

  it('describes missing original and resolution evidence independently', () => {
    const f = fixture();
    try {
      const resolved: AdoptionObligationDetail = {
        ...detail,
        status: 'resolved',
        revision: 2,
        resolution: {
          revision: 2,
          reason: 'Verified after cutover',
          evidence: [],
          actor_id: 'principal_two',
          worker_id: 'worker_two',
          resolved_at: '2026-10-23T01:00:00Z',
        },
      };
      const missingResolution = f.render(<CarriedObligationContent value={resolved} />);
      expect(missingResolution).toContain('source:run-1/finding-1');
      expect(missingResolution).toContain('No evidence pointers were recorded for this resolution.');
      expect(missingResolution).not.toContain('No original evidence pointers were retained.');

      const missingOriginal = f.render(
        <CarriedObligationContent
          value={{
            ...resolved,
            original: { ...resolved.original, evidence: [] },
            resolution: { ...resolved.resolution!, evidence: ['commit:verified-current-head'] },
          }}
        />,
      );
      expect(missingOriginal).toContain('No original evidence pointers were retained.');
      expect(missingOriginal).toContain('commit:verified-current-head');
      expect(missingOriginal).not.toContain('No evidence pointers were recorded for this resolution.');
    } finally {
      f.client.clear();
    }
  });

  it('keeps original pending evidence distinct from later native resolution', () => {
    const f = fixture();
    try {
      const html = f.render(
        <CarriedObligationContent
          value={{
            ...detail,
            status: 'resolved',
            revision: 2,
            resolution: {
              revision: 2,
              reason: '**Verified after cutover**',
              evidence: ['commit:verified-current-head'],
              actor_id: 'principal_two',
              worker_id: 'worker_two',
              resolved_at: '2026-10-23T01:00:00Z',
            },
          }}
        />,
      );
      expect(html).toContain('Resolved after cutover');
      expect(html).toContain('originally pending');
      expect(html).toContain('<strong>Original correction</strong>');
      expect(html).toContain('<strong>Verified after cutover</strong>');
      expect(html).toContain('source:run-1/finding-1');
      expect(html).toContain('commit:verified-current-head');
    } finally {
      f.client.clear();
    }
  });
});
