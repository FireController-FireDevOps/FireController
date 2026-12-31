import { afterEach, it, expect, vi } from 'vitest';
import { Api } from './api';
const project = { id: 'project_one', name: 'Contact', github_repository_id: 1, repository: 'owner/project' };
const json = (v: unknown) => new Response(JSON.stringify(v), { headers: { 'content-type': 'application/json' } });
let api: Api | undefined;
async function connected() {
  vi.stubGlobal('location', { origin: 'https://service.example' });
  api = new Api('synthetic-private-token', project.id);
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
  api?.close();
  api = undefined;
  vi.unstubAllGlobals();
  vi.useRealTimers();
});
const worker = 'worker_one';
const row = { worker_id: worker, name: 'First', roles: [], questions: 1, messages: 2, notices: 0, active_jobs: 3 };
function reply(value: unknown) {
  const get = vi.fn(async (_input: RequestInfo | URL) => json(value));
  vi.stubGlobal('fetch', get);
  return get;
}
it('checks the worker inbox route, project, unique workers and counts', async () => {
  const api = await connected();
  const list = { project_id: project.id, people_id: 'worker_people', items: [row] };
  const get = reply(list);
  expect(await api.workerInboxes()).toEqual(list);
  expect(String(get.mock.calls[0][0])).toMatch(/\/projects\/project_one\/worker-inboxes$/);
  for (const bad of [{ project_id: 'other' }, { items: [row, row] }, { items: [{ ...row, messages: -1 }] }]) {
    reply({ ...list, ...bad });
    await expect(api.workerInboxes()).rejects.toMatchObject({ code: 'invalid_response' });
  }
});
it('checks wake locations against the requested worker and permits an unclaimed location', async () => {
  const api = await connected();
  const empty = { worker_id: worker, revision: 0 };
  const get = reply(empty);
  expect(await api.workerWakeLocation(worker)).toEqual(empty);
  expect(String(get.mock.calls[0][0])).toMatch(/\/workers\/worker_one\/wake-location$/);
  for (const change of [{ worker_id: 'worker_two' }, { kind: 'other' }, { revision: -1 }]) {
    reply({ ...empty, ...change });
    await expect(api.workerWakeLocation(worker)).rejects.toMatchObject({ code: 'invalid_response' });
  }
});
it('keeps computer readings project scoped and requires a list of phone alerts', async () => {
  const api = await connected();
  reply({ project_id: 'other', items: [] });
  await expect(api.computers()).rejects.toMatchObject({ code: 'invalid_response' });
  reply({ items: null });
  await expect(api.phoneAlerts()).rejects.toMatchObject({ code: 'invalid_response' });
  reply({ items: [] });
  expect(await api.phoneAlerts()).toEqual({ items: [] });
});
