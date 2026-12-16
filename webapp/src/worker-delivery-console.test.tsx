import { afterEach, expect, it, vi } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter } from 'react-router';
import { Api } from './api';
import { WorkerDeliveryContent } from './worker-delivery-console';
import { validWorkerDeliverySnapshot, type WorkerDeliverySnapshot } from './worker-delivery-wire';

const first: WorkerDeliverySnapshot = {
  project_id: 'project_one', worker_id: 'worker_one', primary_job_id: 'job_one', paused: true,
  jobs: [{ id: 'job_one', title: 'Apply fixture', status: 'blocked', blocker: 'Review gate pending', blocker_truncated: false }],
  jobs_have_more: false,
  activity: [{ kind: 'focus_selected', revision: 1, recorded_at: '2026-12-16T00:00:00.000000001Z' }],
  activity_has_more: false,
};
const json = (value: unknown) => new Response(JSON.stringify(value), { headers: { 'content-type': 'application/json' } });
afterEach(() => vi.unstubAllGlobals());

it('reads only one exact worker/project snapshot using the existing GET transport', async () => {
  let response: unknown = first;
  vi.stubGlobal('location', { origin: 'https://service.example' });
  const fetcher = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const path = new URL(String(input)).pathname;
    if (path.endsWith('/instance')) return json({ instance_id: 'instance_one' });
    if (path.endsWith('/project_one')) return json({ id: 'project_one', name: 'One', github_repository_id: 1, repository: 'owner/repo' });
    expect(path).toBe('/api/v1/projects/project_one/workers/worker_one/delivery');
    expect(init?.method).toBe('GET');
    expect(new Headers(init?.headers).get('x-fc-instance')).toBe('instance_one');
    return json(response);
  });
  vi.stubGlobal('fetch', fetcher);
  const api = new Api('synthetic-finite-read', 'project_one');
  await api.connect();
  const before = fetcher.mock.calls.length;
  await expect(api.workerDeliveryConsole('worker_one')).resolves.toEqual(first);
  expect(fetcher.mock.calls.length).toBe(before + 1);
  response = { ...first, project_id: 'project_two' };
  await expect(api.workerDeliveryConsole('worker_one')).rejects.toMatchObject({ code: 'invalid_response' });
  api.close();
});

it('rejects unsupported source states and receipt or actor expansion', () => {
  const invalid = [
    { ...first, worker_id: 'worker_two' },
    { ...first, jobs: [{ ...first.jobs[0], status: 'running' }] },
    { ...first, jobs: [{ ...first.jobs[0], status: 'active', blocker: 'a'.repeat(241) }] },
    { ...first, jobs: [{ ...first.jobs[0], status: 'parked', blocker_truncated: 'yes' }] },
    { ...first, activity: [{ ...first.activity[0], kind: 'host_wake_delivered' }] },
    { ...first, activity: [{ ...first.activity[0], actor_id: 'private_fixture' }] },
  ];
  expect(validWorkerDeliverySnapshot(first, first.project_id, first.worker_id)).toBe(true);
  for (const item of invalid) expect(validWorkerDeliverySnapshot(item, first.project_id, first.worker_id)).toBe(false);
});

it('shows more markers for full bounded lists and rejects overlong or short flagged lists', () => {
  const jobs = Array.from({ length: 12 }, (_, index) => ({
    ...first.jobs[0], id: 'job_' + (index + 1),
  }));
  const activity = Array.from({ length: 12 }, (_, index) => ({
    ...first.activity[0], revision: index + 1,
  }));
  const value = { ...first, primary_job_id: jobs[0].id, jobs, activity, jobs_have_more: true, activity_has_more: true };
  const validate = (snapshot: WorkerDeliverySnapshot) => validWorkerDeliverySnapshot(snapshot, first.project_id, first.worker_id);
  expect(validate(value)).toBe(true);
  const render = (snapshot: WorkerDeliverySnapshot) => renderToStaticMarkup(
    <MemoryRouter><WorkerDeliveryContent home="/project/example" value={snapshot} /></MemoryRouter>,
  );
  const markup = render(value);
  expect(markup).toContain('More assigned jobs are not shown.');
  expect(markup).toContain('Older changes are not shown.');
  const unflagged = render({ ...value, jobs_have_more: false, activity_has_more: false });
  expect(unflagged).not.toContain('More assigned jobs are not shown.');
  expect(unflagged).not.toContain('Older changes are not shown.');

  expect(validate({ ...value, jobs: [...jobs, { ...jobs[0], id: 'job_13' }] })).toBe(false);
  expect(validate({ ...value, activity: [...activity, { ...activity[0], revision: 13 }] })).toBe(false);
  expect(validate({ ...value, jobs: jobs.slice(1) })).toBe(false);
  expect(validate({ ...value, activity: activity.slice(1) })).toBe(false);
});

it('requires well-formed Unicode in assigned and primary job identifiers', () => {
  const validate = (value: unknown) => validWorkerDeliverySnapshot(value, first.project_id, first.worker_id);
  for (const id of ['job_\uD800', 'job_\uDC00']) {
    expect(validate({ ...first, primary_job_id: id })).toBe(false);
    expect(validate({ ...first, jobs: [{ ...first.jobs[0], id }] })).toBe(false);
  }
  const id = 'job_\u{1F680}';
  expect(validate({ ...first, primary_job_id: id, jobs: [{ ...first.jobs[0], id }] })).toBe(true);
  expect(validate({ ...first, primary_job_id: '' })).toBe(true);
});

it('renders literal recorded wait and focus evidence without claiming wake delivery', () => {
  const value = { ...first, jobs: [{ ...first.jobs[0], blocker: '<script>plain text</script>' }] };
  const markup = renderToStaticMarkup(<MemoryRouter><WorkerDeliveryContent home="/project/example" value={value} /></MemoryRouter>);
  expect(markup).toContain('Worker is paused.');
  expect(markup).toContain('Primary focus');
  expect(markup).toContain('Primary job selected');
  expect(markup).toContain('Waiting: &lt;script&gt;plain text&lt;/script&gt;');
  expect(markup).toContain('not wake delivery or online status');
  expect(markup).toContain('/project/example/jobs/job_one');
  expect(markup).not.toContain('<script>');
});

it('accepts and shows recorded waits for active and parked jobs without inventing waits', () => {
  const value: WorkerDeliverySnapshot = {
    ...first,
    jobs: [
      first.jobs[0],
      { id: 'job_active', title: 'Active fixture', status: 'active', blocker: 'Dependency pending', blocker_truncated: false },
      { id: 'job_parked', title: 'Parked fixture', status: 'parked', blocker: 'Waiting on input', blocker_truncated: true },
      { id: 'job_clear', title: 'No wait fixture', status: 'active', blocker: '', blocker_truncated: false },
    ],
  };
  expect(validWorkerDeliverySnapshot(value, first.project_id, first.worker_id)).toBe(true);
  const markup = renderToStaticMarkup(<MemoryRouter><WorkerDeliveryContent home="/project/example" value={value} /></MemoryRouter>);
  expect(markup).toContain('Waiting: Dependency pending');
  expect(markup).toContain('Waiting: Waiting on input…');
  expect(markup).not.toContain('No wait reason recorded.');
});
