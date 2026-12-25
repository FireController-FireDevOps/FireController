import { beforeEach, expect, it, vi } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter, Route, Routes } from 'react-router';
import { WorkerCoordinationView } from './coordination';
import { ApiError } from './api';
import { WorkspaceContext, type WorkspaceValue } from './workspace';

const fixture = vi.hoisted(() => ({
  worker: { id: 'worker_one', project_id: 'project_one', name: 'Exact Worker', retired: false },
  stale: false,
  placeholder: false,
  unauthorized: false,
  error: undefined as ApiError | undefined,
  consoleRead: vi.fn(),
  enrolled: vi.fn(),
}));
vi.mock('@tanstack/react-query', () => ({
  useQuery: (options: { queryKey: string[]; enabled?: boolean; queryFn(input: { signal: AbortSignal }): Promise<unknown> }) => {
    const family = options.queryKey.at(-2);
    const idle = { isPending: false, error: null, isFetching: false, isSuccess: true };
    if (family === 'worker') return fixture.error ? { ...idle, data: fixture.worker, isSuccess: false, error: fixture.error, isStale: true, isPlaceholderData: false } : fixture.unauthorized
      ? { ...idle, isSuccess: false, error: new Error('Unauthorized') }
      : { ...idle, data: fixture.worker, isStale: fixture.stale, isPlaceholderData: fixture.placeholder };
    if (family === 'worker-delivery-console') {
      fixture.enrolled(options.enabled);
      if (!options.enabled) throw new Error('A withheld worker should not mount a delivery query');
      // SSR does not synchronously fetch. Execute only the admitted query via
      // an ordinary fake transport, then render its matching settled snapshot.
      void options.queryFn({ signal: new AbortController().signal });
      return { ...idle, data: firstResult };
    }
    return idle;
  },
}));
const firstResult = {
  project_id: 'project_one', worker_id: 'worker_one', primary_job_id: 'job_one', paused: false,
  jobs: [{ id: 'job_one', title: 'Exact current worker task', status: 'blocked', blocker: 'Pending proof', blocker_truncated: false }],
  jobs_have_more: false, activity: [], activity_has_more: false,
};
beforeEach(() => {
  fixture.worker = { id: 'worker_one', project_id: 'project_one', name: 'Exact Worker', retired: false };
  fixture.stale = false;
  fixture.placeholder = false;
  fixture.unauthorized = false;
  fixture.error = undefined;
  fixture.consoleRead.mockReset().mockResolvedValue(firstResult);
  fixture.enrolled.mockClear();
});
function screen(project = 'project_one', worker = 'worker_one', ready = false, ended: 'session' | 'project' | undefined = undefined) {
  const projectController = new AbortController();
  const controller = new AbortController();
  if (ended === 'project') projectController.abort();
  if (ended === 'session') controller.abort();
  const workspace = {
    session: {
      api: { workerDeliveryConsole: fixture.consoleRead, browserCapabilities: { allow_writes:false, can_edit_presentation:false } },
      project: { id: 'project_one' },
      controller,
      worker: null,
      projectController,
    },
    key: ['instance_one', 'project_one', 'current_session'],
    home: '/projects/project_one',
    ready,
    fail: vi.fn(),
  } as unknown as WorkspaceValue;
  return renderToStaticMarkup(
    <WorkspaceContext.Provider value={workspace}>
      <MemoryRouter initialEntries={['/projects/'+project+'/workers/'+worker]}>
        <Routes><Route path="/projects/:projectId/workers/:workerId" element={<WorkerCoordinationView />} /></Routes>
      </MemoryRouter>
    </WorkspaceContext.Provider>,
  );
}

it('mounts the authorized exact-worker console before any inbox is selected or ready', () => {
  const html = screen();
  expect(html).toContain('Worker details');
  expect(html).toContain('Delivery console');
  expect(html).toContain('Exact current worker task');
  expect(html).toContain('Waiting: Pending proof');
  expect(fixture.enrolled).toHaveBeenCalledExactlyOnceWith(true);
  expect(fixture.consoleRead).toHaveBeenCalledExactlyOnceWith('worker_one', expect.any(AbortSignal));
});

it('does not request or display the console for foreign, stale, retired or superseded identities', () => {
  const withheld = (html: string) => {
    expect(html).not.toContain('Delivery console');
    expect(html).not.toContain('Exact current worker task');
    expect(fixture.enrolled).not.toHaveBeenCalled();
    expect(fixture.consoleRead).not.toHaveBeenCalled();
  };
  withheld(screen('project_two'));
  withheld(screen('project_one', 'worker_two'));
  withheld(screen('project_one', 'worker_one', false, 'project'));
  withheld(screen('project_one', 'worker_one', false, 'session'));
  fixture.unauthorized = true;
  withheld(screen());
  fixture.unauthorized = false;
  fixture.worker.project_id = 'project_two';
  withheld(screen());
  fixture.worker.project_id = 'project_one';
  fixture.stale = true;
  withheld(screen());
  fixture.stale = false;
  fixture.placeholder = true;
  withheld(screen());
  fixture.placeholder = false;
  fixture.unauthorized = false;
  fixture.worker.retired = true;
  withheld(screen());
});

it('retains management across a stale exact read without admitting delivery', () => {
  expect(screen()).toContain('Worker management and contact');
  fixture.stale = true;
  const waiting = screen();
  expect(waiting).toContain('Worker management and contact');
  expect(waiting).not.toContain('Delivery console');
  fixture.stale = false;
  expect(screen()).toContain('Worker management and contact');
  fixture.worker.retired = true;
  expect(screen()).not.toContain('Worker management and contact');
  fixture.worker.retired = false;
  fixture.error = new ApiError('overloaded','Temporary read refusal',503);
  expect(screen()).toContain('Worker management and contact');
  fixture.error = new ApiError('forbidden','Access ended',403);
  expect(screen()).not.toContain('Worker management and contact');
  fixture.error = undefined;
  expect(screen('project_two')).not.toContain('Worker management and contact');
  expect(screen('project_one','worker_two')).not.toContain('Worker management and contact');
  expect(screen('project_one','worker_one',false,'session')).not.toContain('Worker management and contact');
});
