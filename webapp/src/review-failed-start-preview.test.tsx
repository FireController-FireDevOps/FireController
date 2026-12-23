import { afterEach, describe, expect, it, vi } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter } from 'react-router';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { Api } from './api';
import { ReviewHistoryGroups, readCompletedRunPreview } from './review-workspace';
import { WorkspaceContext, type Session } from './workspace';
import type { ReviewRunSummary } from './types';

const archive = vi.hoisted(() => ({ items: [] as ReviewRunSummary[], hasMore: false, busy: false, error: undefined }));
vi.mock('./review-archive', async (importOriginal) => {
  const actual = await importOriginal<typeof import('./review-archive')>();
  return {
    ...actual,
    ReviewArchive: class {
      snapshot = () => archive;
      subscribe = () => () => {};
    },
  };
});
const head = 'a'.repeat(40),
  snapshot = 'review_snapshot_' + 'b'.repeat(32);
const project = { id: 'project_one', name: 'Project', github_repository_id: 1, repository: 'owner/repo' };
const stamp = '2026-11-01T00:00:00Z';
const metadata = {
  project_id: project.id,
  snapshot_id: snapshot,
  revision: 1,
  source: 'fixture',
  observed_at: stamp,
  recorded_at: stamp,
};
const totals = { cli: 6, hosted: 0, subagent: 0, manual: 0 };
function run(index: number, changes: Partial<ReviewRunSummary> = {}): ReviewRunSummary {
  return {
    id: 'review_run_' + index.toString(16).padStart(32, '0'),
    source: 'fixture',
    source_run_id: `completed_${index}`,
    pull_number: 3038,
    channel: 'cli',
    head_sha: head,
    reviewer: 'Reviewer',
    scope: 'Comparison',
    coverage_limits: [],
    outcome: 'completed',
    complete: true,
    attributable: true,
    finalized: true,
    current_accepted: 0,
    current_pending_fixes: 0,
    found: 0,
    accepted: 0,
    routed: 0,
    fixed: 0,
    started_at: stamp,
    finished_at: stamp,
    ...changes,
  };
}
const failed = (index: number) =>
  run(index, { source_run_id: `failed_${index}`, outcome: 'failed', complete: false, finalized: false });
const mixed = [run(6), failed(8), run(5, { finalized: false }), failed(7), run(4), run(3), run(2), run(1)];
const json = (value: unknown) =>
  new Response(JSON.stringify(value), { headers: { 'content-type': 'application/json' } });
const clients: Api[] = [];
afterEach(() => {
  clients.splice(0).forEach((api) => api.close());
  vi.unstubAllGlobals();
  archive.items = [];
});
function render(compact: boolean, history = false, limited = false) {
  archive.items = limited ? [] : mixed;
  const client = new QueryClient();
  if (limited)
    client.setQueryData(['fixture', 'reviews', snapshot, 'pull', 3038, 'runs', 'cli', 'timeline', 'archive-first', 6], {
      ...metadata,
      items: [],
      has_more: true,
      cursor: 'next',
      previewLimited: true,
    });
  const session = { api: { reviewRuns: vi.fn() }, controller: new AbortController() } as unknown as Session;
  try {
    return renderToStaticMarkup(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <WorkspaceContext.Provider
            value={{
              session,
              key: ['fixture'],
              home: '/projects/project_one',
              ready: true,
              fail: () => {},
              selectWorker: () => {},
            }}
          >
            {history ? (
              <ReviewHistoryGroups
                number={3038}
                runs={mixed}
                snapshot={snapshot}
                head={head}
                partial={false}
                loading={false}
                failed={false}
                channelTotals={totals}
              />
            ) : null}
          </WorkspaceContext.Provider>
        </QueryClientProvider>
      </MemoryRouter>,
    );
  } finally {
    client.clear();
  }
}
function pills(html: string) {
  return [...html.matchAll(/aria-label="Open cli run ([^:]+):/gu)].map((match) => match[1]);
}

describe('completed round previews retain failed-start history separately', () => {
  it('retains failed capture diagnostics in full history without consuming completed-round ordinals', () => {
    const html = render(false, true);
    const failedRow = html.split(`data-run-id="${failed(8).id}"`)[1].split('</li>')[0];
    const completedRow = html.split(`data-run-id="${run(5).id}"`)[1].split('</li>')[0];
    expect(failedRow).toContain('failed');
    expect(failedRow).not.toContain('CLI #');
    expect(completedRow).toContain('CLI #5');
    expect(html.match(/class="review-history-row /gu)).toHaveLength(8);
  });
  it('refills from raw channel pages until six completed rounds, preserving pinned inputs', async () => {
    const before = JSON.stringify(mixed),
      calls: (string | undefined)[] = [];
    const page = await readCompletedRunPreview(async (cursor) => {
      calls.push(cursor);
      return {
        ...metadata,
        items: cursor ? mixed.slice(6) : mixed.slice(0, 6),
        has_more: !cursor,
        ...(!cursor ? { cursor: 'next_six' } : {}),
      };
    }, new AbortController().signal);
    expect(calls).toEqual([undefined, 'next_six']);
    expect(page.items.map((item) => item.source_run_id)).toEqual([
      'completed_6',
      'completed_5',
      'completed_4',
      'completed_3',
      'completed_2',
      'completed_1',
    ]);
    expect(page.has_more).toBe(false);
    expect(page.previewLimited).toBeUndefined();
    expect(JSON.stringify(mixed)).toBe(before);
  });
  it('fills a width-sized preview beyond six and retains bounded failed-start refills', async () => {
    let reads = 0;
    const page = await readCompletedRunPreview(
      async () => {
        const start = reads++ * 8;
        return {
          ...metadata,
          items: Array.from({ length: 8 }, (_, i) => (i === 0 ? failed(100 + start) : run(100 - start - i))),
          has_more: true,
          cursor: `page_${reads}`,
        };
      },
      new AbortController().signal,
      8,
    );
    expect(reads).toBe(2);
    expect(page.items).toHaveLength(8);
    expect(page.items.every((item) => item.outcome === 'completed')).toBe(true);
    expect(page.previewLimited).toBe(true);
    expect(page.cursor).toBeUndefined();
  });
  it('marks dropped completed runs as limited without returning a cursor that skips them', async () => {
    for (const hasMore of [true, false]) {
      const page = await readCompletedRunPreview(
        async () => ({
          ...metadata,
          items: [run(3), run(2), run(1)],
          has_more: hasMore,
          ...(hasMore ? { cursor: 'past_hidden_round' } : {}),
        }),
        new AbortController().signal,
        2,
      );
      expect(page.items.map((item) => item.id)).toEqual([run(3).id, run(2).id]);
      expect(page.previewLimited).toBe(true);
      expect(page.has_more).toBe(true);
      expect(page.cursor).toBeUndefined();
    }
  });
  it('stops after eighteen raw records and marks the preview limited instead of walking growing history', async () => {
    let reads = 0;
    const page = await readCompletedRunPreview(async () => {
      const start = reads++ * 6;
      return {
        ...metadata,
        items: Array.from({ length: 6 }, (_, index) => failed(100 + start + index)),
        has_more: true,
        cursor: `page_${reads}`,
      };
    }, new AbortController().signal);
    expect(reads).toBe(3);
    expect(page.items).toEqual([]);
    expect(page.previewLimited).toBe(true);
    expect(page.has_more).toBe(true);
  });
  it('does not refill a complete first preview or true history end, and rejects inconsistent continuations', async () => {
    for (const items of [Array.from({ length: 6 }, (_, index) => run(6 - index)), [failed(7), run(1)]]) {
      const read = vi.fn(async () => ({
        ...metadata,
        items,
        has_more: items.length === 6,
        ...(items.length === 6 ? { cursor: 'unused' } : {}),
      }));
      const page = await readCompletedRunPreview(read, new AbortController().signal);
      expect(read).toHaveBeenCalledTimes(1);
      expect(page.previewLimited).toBeUndefined();
    }
    for (const change of [
      { source: 'foreign' },
      { snapshot_id: 'different_snapshot' },
      { cursor: 'first_cursor' },
      { items: [failed(10)] },
    ]) {
      let calls = 0;
      await expect(
        readCompletedRunPreview(
          async () =>
            ++calls === 1
              ? { ...metadata, items: [failed(10)], has_more: true, cursor: 'first_cursor' }
              : { ...metadata, items: [run(1)], has_more: true, cursor: 'second_cursor', ...change },
          new AbortController().signal,
        ),
      ).rejects.toMatchObject({ code: 'invalid_response' });
      expect(calls).toBe(2);
    }
    const controller = new AbortController();
    const read = vi.fn(async () => {
      controller.abort();
      return { ...metadata, items: [failed(10)], has_more: true, cursor: 'unused' };
    });
    await expect(readCompletedRunPreview(read, controller.signal)).rejects.toMatchObject({ name: 'AbortError' });
    expect(read).toHaveBeenCalledTimes(1);
  });

});
