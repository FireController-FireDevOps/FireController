import { QueryClient, QueryClientProvider, QueryObserver } from '@tanstack/react-query';
import { renderToStaticMarkup } from 'react-dom/server';
import { expect, it, vi } from 'vitest';
import { Api, ApiError } from './api';
import { BrowserActionMemory, actionErrorText } from './browser-actions';
import { ProjectRolesPanel } from './project-roles';
import type { Worker } from './types';
import { WorkerNameEditor, readCurrentWorkerName, reloadWorkerNameDraft } from './worker-name-editor';

const context = vi.hoisted(() => ({ value: {} as Record<string, unknown> }));
vi.mock('./workspace', () => ({
  useWorkspace: () => context.value,
  ReadState: ({ children }: { children: React.ReactNode }) => children,
  signalFor: (_session: unknown, signal: AbortSignal) => signal,
}));

function workspace(actions = new BrowserActionMemory(() => 'rename-original')) {
  context.value = {
    session: {
      api: { browserCapabilities: { allow_writes: true, can_edit_presentation: true } },
      actions,
      controller: new AbortController(),
      projectController: new AbortController(),
      worker: { id: 'worker_one', name: 'Worker' },
    },
    key: ['test', 'worker_one'],
    fail: vi.fn(),
  };
  return actions;
}
const render = (value: React.ReactNode, client = new QueryClient()) =>
  renderToStaticMarkup(<QueryClientProvider client={client}>{value}</QueryClientProvider>);

it('explains a refused retry of a rename whose first result is unknown', async () => {
  const actions = workspace();
  const slot = JSON.stringify(['rename-worker', 'worker_two']);
  const input = { actor: 'worker_one', expectedName: 'Old', name: 'New' };
  const signal = new AbortController().signal;
  const run = (error: ApiError) => actions.run(slot, input, () => Promise.reject(error), signal);
  await expect(run(new ApiError('connection_failed', 'Private', 0, true))).rejects.toMatchObject({
    outcomeUnknown: true,
  });
  await expect(run(new ApiError('worker_name_changed', 'Private', 409))).rejects.toMatchObject({
    code: 'worker_name_changed',
  });
  const html = render(<WorkerNameEditor worker={{ id: 'worker_two', name: 'Changed' } as Worker} />);
  expect(html).toContain('Retry rename');
  expect(html).toContain('latest retry was refused because the worker name changed');
  expect(html).toContain('earlier rename result is unknown');
  expect(html).toContain('rename-original');
  expect(html).not.toContain('Reload current name');
});

it('gives the role name field a pattern browsers accept', () => {
  workspace();
  const client = new QueryClient();
  client.setQueryData(['test', 'worker_one', 'project-roles'], []);
  const html = render(<ProjectRolesPanel workerId="worker_one" editable />, client);
  const pattern = /pattern="([^"]+)"/u.exec(html)?.[1] ?? '';
  // Browsers compile the attribute with the v flag and ignore an invalid one.
  const compiled = new RegExp(`^(?:${pattern})$`, 'v');
  expect(compiled.test('review-lead')).toBe(true);
  expect(compiled.test('bad\\role')).toBe(false);
  expect(compiled.test('Bad')).toBe(false);
});

it('says that nobody has a role whose holder retired, on that worker’s own page', () => {
  workspace();
  const held = (state: string) => {
    const client = new QueryClient();
    const role = { role: 'design-lead', worker_id: 'worker_one', state, revision: 1, updated_at: '' };
    client.setQueryData(['test', 'worker_one', 'project-roles'], [role]);
    const html = render(<ProjectRolesPanel workerId="worker_one" editable={false} />, client);
    return html.slice(html.indexOf('design lead') + 1, html.indexOf('<details'));
  };
  expect(held('vacant_holder_retired')).toContain('Nobody, its worker was retired');
  expect(held('held')).not.toContain('Nobody');
});

it.each([
  ['worker_name_changed', 'The record changed'],
  ['role_revision_conflict', 'The record changed'],
  ['role_brief_revision_conflict', 'The record changed'],
  ['no_role_holder', 'no active holder'],
  ['job_unassigned', 'no assigned worker'],
  ['role_limit', 'most role names'],
  ['worker_already_configured', 'already uses this name'],
])('passes the %s refusal through to the page', async (code, message) => {
  vi.stubGlobal('location', { origin: 'https://service.example' });
  vi.stubGlobal(
    'fetch',
    vi.fn(
      async () =>
        new Response(JSON.stringify({ error: { code, message: 'PRIVATE' } }), {
          status: 409,
          headers: { 'content-type': 'application/json' },
        }),
    ),
  );
  const error: unknown = await new Api('private-test-token', 'project_one')
    .connect()
    .then(() => undefined)
    .catch((failure: unknown) => failure);
  vi.unstubAllGlobals();
  expect(error).toMatchObject({ code });
  expect(actionErrorText(error)).toContain(message);
  expect(actionErrorText(error)).not.toContain('PRIVATE');
});

it('applies a pending name reload only to the identical current draft', async () => {
  const old = { expectedName: 'Old', name: 'Unsent name' };
  let current: typeof old | undefined = old;
  const apply = vi.fn((draft: typeof old) => {
    current = draft;
  });
  let resolve!: (name: string) => void;
  const reload = () =>
    reloadWorkerNameDraft(
      old,
      () =>
        new Promise<string>((done) => {
          resolve = done;
        }),
      () => current,
      apply,
    );

  const cancelled = reload();
  current = undefined;
  resolve('Now');
  await cancelled;
  expect(current).toBeUndefined();
  expect(apply).not.toHaveBeenCalled();

  current = old;
  const edited = reload();
  const newer = { ...old, name: 'New edit' };
  current = newer;
  resolve('Now');
  await edited;
  expect(current).toBe(newer);
  expect(apply).not.toHaveBeenCalled();

  current = old;
  const reopened = reload();
  current = { ...old };
  resolve('Now');
  await reopened;
  expect(current).not.toBe(old);
  expect(apply).not.toHaveBeenCalled();

  current = old;
  const unchanged = reload();
  resolve('Now');
  await unchanged;
  expect(current).toEqual({ expectedName: 'Now', name: 'Unsent name' });
  expect(apply).toHaveBeenCalledTimes(1);
});

it('keeps the rename conflict and draft when the exact worker detail reload fails or never runs', async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  const detailKey = ['test', 'worker_one', 'worker', 'worker_two'];
  const detail = { id: 'worker_two', project_id: 'project_one', name: 'Old' } as Worker;
  client.setQueryData(detailKey, detail);
  const queryFn = vi
    .fn<() => Promise<Worker>>()
    .mockRejectedValueOnce(new Error('offline'))
    .mockResolvedValueOnce({ ...detail, name: 'Fresh' });
  const observer = new QueryObserver(client, { queryKey: detailKey, queryFn });
  const unsubscribe = observer.subscribe(() => {});
  const draft = { expectedName: 'Old', name: 'Unsent name' };
  let current = draft;
  const clearNotice = vi.fn();
  const apply = vi.fn((next: typeof draft) => {
    current = next;
    clearNotice();
  });
  const reload = () =>
    reloadWorkerNameDraft(
      current,
      () => readCurrentWorkerName(client, detailKey),
      () => current,
      apply,
    );
  try {
    await reload();
    expect(queryFn).toHaveBeenCalledTimes(1);
    expect(client.getQueryState(detailKey)?.status).toBe('error');
    expect(client.getQueryData(detailKey)).toEqual(detail);
    expect(current).toBe(draft);
    expect(apply).not.toHaveBeenCalled();
    expect(clearNotice).not.toHaveBeenCalled();

    await reload();
    expect(queryFn).toHaveBeenCalledTimes(2);
    expect(current).toEqual({ expectedName: 'Fresh', name: 'Unsent name' });
    expect(clearNotice).toHaveBeenCalledTimes(1);

    unsubscribe();
    const retained = current;
    await reload();
    expect(queryFn).toHaveBeenCalledTimes(2);
    expect(current).toBe(retained);
    expect(clearNotice).toHaveBeenCalledTimes(1);
  } finally {
    unsubscribe();
    client.clear();
  }
});
