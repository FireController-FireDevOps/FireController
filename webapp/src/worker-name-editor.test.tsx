import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderToStaticMarkup } from 'react-dom/server';
import { expect, it, vi } from 'vitest';
import { Api, ApiError } from './api';
import { BrowserActionMemory, actionErrorText } from './browser-actions';
import { ProjectRolesPanel } from './project-roles';
import type { Worker } from './types';
import { WorkerNameEditor } from './worker-name-editor';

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
