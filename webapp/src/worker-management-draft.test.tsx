import { expect, it, vi } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { BrowserActionMemory } from './browser-actions';
import { WorkspaceContext, type WorkspaceValue } from './workspace';
import { WorkerNameEditor } from './worker-name-editor';
import { WorkerRoleBriefPanel } from './worker-role-brief';
import { ProjectRolesPanel } from './project-roles';

const draft = vi.hoisted(() => ({ next: [] as [unknown, unknown][] }));
vi.mock('react', async (original) => {
  const react = await original<typeof import('react')>();
  return {
    ...react,
    useState: <T,>(initial?: T) => {
      const next = draft.next[0];
      const value = next && Object.is(initial, next[0]) ? (draft.next.shift()?.[1] as T) : initial;
      return react.useState(value);
    },
  };
});
const worker = { id: 'worker_one', project_id: 'project_one', name: 'Current' };
function render(element: React.ReactNode, showHistory = false) {
  const client = new QueryClient();
  const key = ['session', 'project_one'];
  client.setQueryData([...key, 'worker-role-brief', worker.id], { worker_id: worker.id, revision: 1, body: 'Stored' });
  client.setQueryData(
    [...key, 'project-roles'],
    showHistory ? [{ role: 'builder', worker_id: worker.id, state: 'held', revision: 3 }] : [],
  );
  if (showHistory)
    client.setQueryData([...key, 'project-role-history', 'builder', ''], {
      items: [
        {
          revision: 3,
          worker_id: '',
          actor_id: 'principal_one',
          actor_worker_id: 'worker_two',
          created_at: '2026-01-01T00:00:00Z',
        },
      ],
      cursor: '',
      has_more: false,
    });
  const value = {
    session: {
      api: { browserCapabilities: { allow_writes: true, can_edit_presentation: true } },
      worker: null,
      actions: new BrowserActionMemory(),
      controller: new AbortController(),
      projectController: new AbortController(),
    },
    key,
  } as unknown as WorkspaceValue;
  try {
    return renderToStaticMarkup(
      <QueryClientProvider client={client}>
        <WorkspaceContext.Provider value={value}>{element}</WorkspaceContext.Provider>
      </QueryClientProvider>,
    );
  } finally {
    client.clear();
  }
}
it('retains a local rename draft without permitting stale submission', () => {
  draft.next.push([undefined, { expectedName: 'Current', name: 'Unsent rename' }]);
  const html = render(<WorkerNameEditor worker={worker} editable={false} />);
  expect(html).toContain('value="Unsent rename"');
  expect(html).toContain('data-browser-dirty="true"');
  expect(html).toContain('disabled="">Save name');
});
it('retains local role brief and name drafts without permitting stale submission', () => {
  draft.next.push([undefined, { expectedRevision: 1, body: 'Unsent brief' }]);
  const brief = render(<WorkerRoleBriefPanel workerId={worker.id} editable={false} />);
  expect(brief).toContain('Unsent brief');
  expect(brief).toContain('disabled="">Save role brief');
  draft.next.push(['', 'review-lead']);
  const role = render(<ProjectRolesPanel workerId={worker.id} editable={false} />);
  expect(role).toContain('value="review-lead"');
  expect(role).toContain('data-browser-dirty="true"');
  expect(role).toContain('disabled="">Assign role');
});

it('exposes retained role history to read-only workers without offering role mutation', () => {
  draft.next.push(['', ''], ['', 'builder']);
  const html = render(<ProjectRolesPanel workerId={worker.id} editable={false} />, true);
  expect(html).toContain('Hide history');
  expect(html).toContain('builder role history');
  expect(html).toContain('Revision 3');
  expect(html).toContain('Vacant');
  expect(html).toContain('Changed by worker_two');
  expect(html).not.toContain('Move to this worker');
});
