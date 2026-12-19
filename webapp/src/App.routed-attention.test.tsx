import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter } from 'react-router';
import { describe, expect, it, vi } from 'vitest';
import { ReviewQueueView } from './review-workspace';
import type { ReviewRoutedFindingsPage } from './review-routed-findings';
import { WorkspaceContext, type Session } from './workspace';

const key = ['fc', 'session', 'instance', 'project_one', 'worker_one'];
const initiated = '2026-12-16T00:00:00Z';

function render(finished: boolean, cacheRouteFor: readonly string[] = key) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const queueKey = [...key, 'reviews', 'current', 'queue', finished ? 'merged' : 'recent', ''];
  const reasons: ReviewRoutedFindingsPage = {
    project_id: 'project_one',
    view: 'attention',
    pull_number: 0,
    has_more: false,
    counts: { open: 1, fixed: 0, rejected: 0, deferred: 0, resolved: 0 },
    items: [
      {
        id: 'review_route_' + 'a'.repeat(32),
        kind: 'native',
        state: 'open',
        source_pull_numbers: [10],
        target_state: 'unassigned',
        title: 'Retained work before first observation',
        revision: 1,
        created_at: initiated,
        source_evidence_id: 'review_evidence_' + 'b'.repeat(32),
      },
    ],
  };
  client.setQueryData(queueKey, { configured: false, items: [], has_more: false });
  client.setQueryData([...cacheRouteFor, 'reviews', 'current', 'routed-findings', 'attention', ''], reasons);
  const api = { reviewQueue: vi.fn(), reviewRoutedFindings: vi.fn(), reviewRoute: vi.fn() };
  const session = { api, project: { id: 'project_one' }, controller: new AbortController() } as unknown as Session;
  try {
    const html = renderToStaticMarkup(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <WorkspaceContext.Provider
            value={{
              session,
              key,
              home: '/projects/project_one',
              ready: true,
              fail: () => {},
              selectWorker: () => {},
            }}
          >
            <ReviewQueueView history={finished} />
          </WorkspaceContext.Provider>
        </QueryClientProvider>
      </MemoryRouter>,
    );
    return { html, api };
  } finally {
    client.clear();
  }
}

describe('route attention without browser review observations', () => {
  it('shows retained route attention alongside unconfigured active queue with no eager detail', () => {
    const { html, api } = render(false);
    expect(html).toContain('No review queue yet');
    expect(html).toContain('Routed findings requiring attention');
    expect(html).toContain('Retained work before first observation');
    expect(html).toContain('Unassigned work remains unresolved');
    expect(api.reviewRoute).not.toHaveBeenCalled();
  });

  it('hides retained attention in finished history and never uses a foreign project cache', () => {
    const finished = render(true);
    expect(finished.html).toContain('No review queue yet');
    expect(finished.html).not.toContain('Retained work before first observation');
    const foreign = render(false, [...key.slice(0, 3), 'project_other', key[4]]);
    expect(foreign.html).not.toContain('Retained work before first observation');
  });
});
