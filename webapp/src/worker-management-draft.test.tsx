import { expect, it, vi } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { BrowserActionMemory } from './browser-actions';
import { ApiError } from './api';
import { WorkspaceContext, type WorkspaceValue } from './workspace';
import { WorkerNameEditor } from './worker-name-editor';
import { WorkerRoleBriefPanel } from './worker-role-brief';
import { ProjectRolesPanel } from './project-roles';

const draft = vi.hoisted(() => ({
  next: [] as [unknown, unknown][],
  effects: [] as { run: () => unknown; deps?: readonly unknown[] }[],
}));
vi.mock('react', async (original) => {
  const react = await original<typeof import('react')>();
  return {
    ...react,
    useEffect: (run: () => unknown, deps?: readonly unknown[]) => void draft.effects.push({ run, deps }),
    useState: <T,>(initial?: T) => {
      const next = draft.next[0];
      const value = next && Object.is(initial, next[0]) ? (draft.next.shift()?.[1] as T) : initial;
      return react.useState(value);
    },
  };
});
const worker = { id: 'worker_one', project_id: 'project_one', name: 'Current' };
function render(element: React.ReactNode, showHistory = false, actions = new BrowserActionMemory()) {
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
      actions,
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
  expect(brief).toContain('disabled="">Save instructions');
  draft.next.push(['', 'review-lead']);
  const role = render(<ProjectRolesPanel workerId={worker.id} editable={false} />);
  expect(role).toContain('value="review-lead"');
  expect(role).toContain('data-browser-dirty="true"');
  expect(role).toContain('disabled="">Add role');
});

it('exposes retained role history to read-only workers without offering role mutation', () => {
  draft.next.push(['', ''], ['', 'builder']);
  const html = render(<ProjectRolesPanel workerId={worker.id} editable={false} />, true);
  expect(html).toContain('Hide history');
  expect(html).toContain('History of builder');
  expect(html).toContain('<strong>Nobody</strong>');
  expect(html).toContain('by worker_two');
  expect(html).not.toMatch(/Remove|Move here|Revision/u);
});

it('preserves the unknown role brief outcome and exact recovery details when a retry conflicts', async () => {
  const actions = new BrowserActionMemory(() => 'brief-original');
  const slot = JSON.stringify(['worker-role-brief', worker.id]);
  const input = { actor: 'worker_one', expectedRevision: 1, body: 'Original role brief' };
  const signal = new AbortController().signal;
  await expect(
    actions.run(
      slot,
      input,
      async () => {
        throw new ApiError('connection_failed', 'Private', 0, true);
      },
      signal,
    ),
  ).rejects.toMatchObject({ outcomeUnknown: true });
  await expect(
    actions.run(
      slot,
      input,
      async () => {
        throw new ApiError('role_brief_revision_conflict', 'Private', 409);
      },
      signal,
    ),
  ).rejects.toMatchObject({ code: 'role_brief_revision_conflict' });
  const html = render(<WorkerRoleBriefPanel workerId={worker.id} editable />, false, actions);
  expect(html).toContain('disabled="">Save instructions');
  expect(html.match(/>Try again<\/button>/g)).toHaveLength(1);
  expect(html).toContain('We can’t tell if this saved.');
  expect(html).toContain('brief-original');
  expect(html).toContain('Original role brief');
  expect(html).toContain('latest retry was refused because the instructions changed.');
  expect(html).not.toContain('Keep your draft');
  expect(html).not.toContain('Keep my draft instead');
  expect(html).not.toContain('>Cancel</button>');
  expect(actions.get(slot)).toMatchObject({ input, key: 'brief-original', uncertain: true });
});

it('keeps ordinary role brief conflict guidance unlocked', () => {
  const actions = new BrowserActionMemory();
  draft.next.push(
    [undefined, { expectedRevision: 1, body: 'Unsent role brief' }],
    [
      undefined,
      {
        slot: JSON.stringify(['worker-role-brief', worker.id]),
        actions,
        error: new ApiError('role_brief_revision_conflict', 'Private', 409),
      },
    ],
  );
  try {
    const html = render(<WorkerRoleBriefPanel workerId={worker.id} editable />, false, actions);
    expect(html).toContain('Loading the current text…');
    expect(html).toContain('>Cancel</button>');
    expect(html).toContain('disabled="">Save instructions');
    // Offered only once the newer text is on screen.
    expect(html).not.toContain('Keep my draft instead');
    expect(html).not.toContain('We can’t tell if this saved.');
  } finally {
    draft.next = [];
  }
});

it('reads the current role brief after a refused save and keeps the draft', async () => {
  const conflict = new ApiError('role_brief_revision_conflict', 'Private', 409);
  const latest = { worker_id: worker.id, revision: 2, body: 'Latest text' };
  const read = vi.fn(async () => latest);
  const client = new QueryClient();
  const key = ['session', 'project_one'];
  const briefKey = [...key, 'worker-role-brief', worker.id];
  client.setQueryData(briefKey, { worker_id: worker.id, revision: 1, body: 'Stored' });
  const value = {
    session: {
      api: { workerRoleBrief: read },
      worker: null,
      actions: new BrowserActionMemory(),
      controller: new AbortController(),
      projectController: new AbortController(),
    },
    key,
  } as unknown as WorkspaceValue;
  const view = () => {
    draft.next = [
      [undefined, { expectedRevision: 1, body: 'Unsent role brief' }],
      [
        undefined,
        { slot: JSON.stringify(['worker-role-brief', worker.id]), actions: value.session.actions, error: conflict },
      ],
    ];
    draft.effects = [];
    try {
      return renderToStaticMarkup(
        <QueryClientProvider client={client}>
          <WorkspaceContext.Provider value={value}>
            <WorkerRoleBriefPanel workerId={worker.id} editable />
          </WorkspaceContext.Provider>
        </QueryClientProvider>,
      );
    } finally {
      draft.next = [];
    }
  };
  try {
    expect(view()).not.toContain('Current text');
    draft.effects.find((effect) => effect.deps?.includes(conflict))?.run();
    await vi.waitFor(() => expect(client.getQueryData(briefKey)).toEqual(latest));
    expect(read).toHaveBeenCalledTimes(1);
    const html = view();
    expect(html).toContain('Current text (revision 2)');
    expect(html).toContain('Latest text');
    expect(html).toContain('Keep my draft instead');
    expect(html).toContain('Keep your draft to save it over the current text below, or cancel to drop it.');
    expect(html).toContain('Unsent role brief');
  } finally {
    client.clear();
  }
});

it('reads the current roles after a refused role change', async () => {
  const conflict = new ApiError('role_revision_conflict', 'Private', 409);
  const latest = [{ role: 'builder', worker_id: 'worker_two', state: 'held', revision: 4 }];
  const read = vi.fn(async () => latest);
  const client = new QueryClient();
  const key = ['session', 'project_one'];
  client.setQueryData([...key, 'project-roles'], []);
  const value = {
    session: {
      api: { projectRoles: read },
      worker: null,
      actions: new BrowserActionMemory(),
      controller: new AbortController(),
      projectController: new AbortController(),
    },
    key,
  } as unknown as WorkspaceValue;
  draft.effects = [];
  draft.next = [
    ['', ''],
    ['', ''],
    [
      undefined,
      { slot: JSON.stringify(['project-roles', worker.id]), actions: value.session.actions, error: conflict },
    ],
  ];
  try {
    renderToStaticMarkup(
      <QueryClientProvider client={client}>
        <WorkspaceContext.Provider value={value}>
          <ProjectRolesPanel workerId={worker.id} editable />
        </WorkspaceContext.Provider>
      </QueryClientProvider>,
    );
    draft.effects.find((effect) => effect.deps?.includes(conflict))?.run();
    await vi.waitFor(() => expect(client.getQueryData([...key, 'project-roles'])).toEqual(latest));
    expect(read).toHaveBeenCalledTimes(1);
  } finally {
    draft.next = [];
    client.clear();
  }
});
