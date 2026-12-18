import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter, Route, Routes } from 'react-router';
import { expect, it } from 'vitest';
import { Jobs } from './App';
import { WorkspaceContext, type WorkspaceValue } from './workspace';

const home = '/projects/project_one';
function screen(search: string, worker: { id: string; name: string } | null) {
  const workspace = { home, key: ['project_one'], session: { worker } } as unknown as WorkspaceValue;
  return renderToStaticMarkup(<QueryClientProvider client={new QueryClient()}>
    <WorkspaceContext.Provider value={workspace}>
      <MemoryRouter initialEntries={[home + '/jobs' + search]}>
        <Routes><Route path="/projects/:projectId/jobs" element={<Jobs />} /></Routes>
      </MemoryRouter>
    </WorkspaceContext.Provider>
  </QueryClientProvider>);
}

it.each([null, { id: 'worker_selected', name: 'Selected Worker' }])('exposes and clears another worker filter with selection %j', worker => {
  const html = screen('?status=blocked&worker_id=worker_saved', worker);
  expect(html).toContain('Assigned to worker_saved');
  expect(html).toContain('>Clear worker filter</a>');
  expect(html).toContain('href="/projects/project_one/jobs?status=blocked"');
  expect(html.includes('Assigned to Selected Worker')).toBe(Boolean(worker));
  if (worker) expect(html).not.toContain('checked=""');
  const cleared = screen('?status=blocked', worker);
  expect(cleared).toContain('<option value="blocked" selected="">Blocked</option>');
  expect(cleared).not.toContain('Clear worker filter');
});

it('keeps the checked control for a matching selected worker and all statuses when clearing another', () => {
  const matching = screen('?status=all&worker_id=worker_selected', { id: 'worker_selected', name: 'Selected Worker' });
  expect(matching).toContain('checked=""');
  expect(matching).toContain('Assigned to Selected Worker');
  expect(matching).not.toContain('Clear worker filter');
  expect(screen('?status=all&worker_id=worker_saved', null)).toContain('href="/projects/project_one/jobs?status=all"');
  expect(screen('?worker_id=worker_saved', null)).toContain('href="/projects/project_one/jobs"');
});
