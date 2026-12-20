import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderToStaticMarkup } from 'react-dom/server';
import { expect, it, vi } from 'vitest';
import { JobAuthoredSummaryPanel } from './job-authored-summary';
import type { Job } from './types';

it('keeps audience summaries separate and never loads or includes the private brief by default', () => {
  const job: Job = {
    id: 'job-1', project_id: 'project-1', title: 'Private title', brief: 'Private working content', worker_id: 'worker-1',
    revision: 12, status: 'active', created_at: '2026-12-17T00:00:00Z', updated_at: '2026-12-17T00:00:00Z',
  };
  const load = vi.fn();
  const html = renderToStaticMarkup(<QueryClientProvider client={new QueryClient()}><JobAuthoredSummaryPanel job={job} scopeKey={['session-1']} load={load} /></QueryClientProvider>);
  expect(html).toContain('Authored summary');
  expect(html).toContain('aria-expanded="false"');
  expect(html).not.toContain(job.brief);
  expect(load).not.toHaveBeenCalled();
});
