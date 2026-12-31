import { expect, it, vi } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter } from 'react-router';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import type { WorkerManagement } from './types';
import type { ManagedWorker as Worker } from './managed-workers';
import { WorkerChooser } from './worker-list';
import { WorkersList } from './worker-groups';
import { WorkspaceContext, type Session } from './workspace';

const home = '/projects/project_one';
const key = ['fc', 'member', 'project_one'];
function render(visitor: boolean) {
  const client = new QueryClient();
  const management: WorkerManagement = {
    group: 'blocked',
    active: 0,
    blocked: 0,
    parked: 0,
    quiet: 0,
    paused: false,
    connection: 'unknown',
    pending_notes: 3,
    messages_to_forward: 0,
    can_retire: false,
    retirement_blockers: ['notes'],
    chat_archive: 'wake_helper',
    last_contact: '2026-12-12T14:00:00Z',
    last_job_change: '2026-12-12T13:00:00Z',
  };
  const items: Worker[] = [
    {
      id: 'worker_four',
      project_id: 'project_one',
      name: 'Active helper',
      management: {
        ...management,
        group: 'working',
        active: 1,
        job_ids: ['job_one'],
        pending_notes: 0,
        retirement_blockers: ['jobs'],
      },
    },
    {
      id: 'worker_one',
      project_id: 'project_one',
      name: 'Job helper',
      management: { ...management, note_ids: ['note_one', 'note_two', 'note_three'] },
    },
    {
      id: 'worker_two',
      project_id: 'project_one',
      name: 'Standing worker',
      management: { ...management, group: 'free', can_retire: true, pending_notes: 0, retirement_blockers: [] },
    },
    {
      id: 'worker_three',
      project_id: 'project_one',
      name: 'Done helper',
      management: { ...management, group: 'finished', can_retire: true, pending_notes: 0, retirement_blockers: [] },
    },
  ];
  client.setQueryData([...key, 'workers', 'management', 'management', ''], { items, has_more: false });
  client.setQueryData([...key, 'worker-inboxes'], {
    items: [{ worker_id: 'worker_one', name: 'Public name', active_jobs: 2, roles: [] }],
  });
  const session = { visitor: visitor ? {} : undefined } as unknown as Session;
  try {
    return renderToStaticMarkup(
      <MemoryRouter initialEntries={[home + '/workers?view=management']}>
        <QueryClientProvider client={client}>
          <WorkspaceContext.Provider value={{ home, key, session, fail: vi.fn(), ready: true, selectWorker: vi.fn() }}>
            <WorkersList>
              <WorkerChooser className="worker-chooser-page" />
            </WorkersList>
          </WorkspaceContext.Provider>
        </QueryClientProvider>
      </MemoryRouter>,
    );
  } finally {
    client.clear();
  }
}
it('links every pending note including notes on assigned jobs, and only offers a check for a finished helper', () => {
  const html = render(false);
  expect(html).toContain('3 notes');
  expect(html).toContain('/notes?worker_id=worker_one&amp;include_assigned_jobs=true');
  expect(html).toContain('worker_three?section=about');
  expect(html).not.toContain('worker_two?section=about');
  expect(html).not.toContain('worker_one?section=about');
});
it('shows contact, job activity, follow-up links and who handles the chat in private details', () => {
  const html = render(false);
  expect(html).toContain('Details for Job helper');
  expect(html).toContain('Last contact');
  expect(html).toContain('Last job change');
  expect(html).toContain('/jobs/job_one');
  expect(html).toContain('/notes/note_three');
  expect(html).toContain('wake helper checks');
});
it('keeps the existing visitor list even for a private view link', () => {
  const html = render(true);
  expect(html).toContain('Public name');
  expect(html).not.toContain('Job helper');
  expect(html).not.toContain('Finished');
  expect(html).not.toContain('notes');
  expect(html).not.toContain('Last contact');
  expect(html).not.toContain('/jobs/job_one');
});
