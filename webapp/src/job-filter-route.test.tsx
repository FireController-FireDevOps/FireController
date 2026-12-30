import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter, Route, Routes } from 'react-router';
import { expect, it } from 'vitest';
import { Jobs } from './App';
import { jobFilterSearch, readJobFilters } from './job-navigation';
import { WorkspaceContext, type WorkspaceValue } from './workspace';

const home = '/projects/project_one';
function screen(search: string, worker: { id: string; name: string } | null) {
  const key = ['project_one'];
  const client = new QueryClient();
  if (worker) {
    client.setQueryData([...key, 'workers', 'cached_page'], { items: [worker], has_more: false });
  }
  const workspace = { home, key, session: { worker } } as unknown as WorkspaceValue;
  return renderToStaticMarkup(
    <QueryClientProvider client={client}>
      <WorkspaceContext.Provider value={workspace}>
        <MemoryRouter initialEntries={[home + '/jobs' + search]}>
          <Routes>
            <Route path="/projects/:projectId/jobs" element={<Jobs />} />
          </Routes>
        </MemoryRouter>
      </WorkspaceContext.Provider>
    </QueryClientProvider>,
  );
}

it.each([null, { id: 'worker_selected', name: 'Selected Worker' }])(
  'exposes and clears another worker filter with selection %j',
  (worker) => {
    const html = screen('?status=blocked&worker_id=worker_saved', worker);
    expect(html).toContain('aria-label="Job worker"');
    expect(html).toContain('<option value="worker_saved" selected="">worker_saved</option>');
    expect(html).toContain('aria-label="Show jobs for all workers"');
    expect(html).not.toContain('<option value="worker_selected" selected="">');
    const cleared = screen('?status=blocked', worker);
    expect(cleared).toContain('<option value="blocked" selected="">Blocked</option>');
    expect(cleared).toContain('<option value="" selected="">All workers</option>');
    expect(cleared).not.toContain('aria-label="Show jobs for all workers"');
  },
);

it('shows a named matching worker and clears only the worker selector for any status', () => {
  const matching = screen('?status=all&worker_id=worker_selected', { id: 'worker_selected', name: 'Selected Worker' });
  expect(matching).toContain('<option value="worker_selected" selected="">Selected Worker</option>');
  expect(matching).toContain('<option value="" selected="">All statuses</option>');
  expect(matching).toContain('aria-label="Show jobs for all workers"');
  for (const [status, expected] of [
    ['all', '?status=all'],
    ['blocked', '?status=blocked'],
    ['open', ''],
  ]) {
    const filters = readJobFilters(new URLSearchParams({ status, worker_id: 'worker_selected' }));
    expect(jobFilterSearch({ ...filters, workerID: '' })).toBe(expected);
  }
});
