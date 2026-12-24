import { describe, expect, it } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter, createMemoryRouter, RouterProvider } from 'react-router';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { WorkspaceContext, type Session } from './workspace';
import {
  NoteContent,
  NotesView,
  NoteHistoryRows,
  NoteRevisionContent,
  NoteSummaryRows,
  PauseContent,
  PrimaryContent,
  WorkerCoordinationView,
  noteFilterDraftChanged,
  notesPath,
  parseNoteFilters,
} from './coordination';
import { BrowserActionMemory } from './browser-actions';
import type { Note, NoteRevision } from './types';

const home = '/projects/project_one';
const note: Note = {
  id: 'note_one',
  project_id: 'project_one',
  worker_id: 'worker_one',
  job_id: 'job_one',
  phase: 'Phase <literal>' + '長'.repeat(40),
  kind: 'source',
  status: 'dismissed',
  status_reason: 'Reason <img src=x>\nSecond line\ttab',
  body: 'FULL_PRIVATE_BODY <script>instruction()</script>\nExact\ttext',
  revision: 7,
  created_at: '2026-10-16T01:00:00.000000000Z',
  updated_at: '2026-10-16T00:00:00.000000000Z',
};
const summary = { ...note, body_preview: 'Preview <img src=x>', body_truncated: true };
const recorded: NoteRevision = {
  ...note,
  revision: 2,
  body: 'CAPTURED_BODY <script>earlier()</script>',
  status_reason: 'CAPTURED_REASON',
  actor_id: 'principal_one',
  actor_worker_id: 'worker_actor',
  recorded_at: note.updated_at,
};
const key = ['project_one'];
function render(value: React.ReactNode) {
  const client = new QueryClient();
  client.setQueryData([...key, 'worker', 'worker_one'], { id: 'worker_one', name: 'Builder' });
  client.setQueryData([...key, 'job', 'job_one'], { id: 'job_one', title: 'Ship <literal>' });
  try {
    return renderToStaticMarkup(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <WorkspaceContext.Provider
            value={{ session: {} as Session, key, home, ready: true, fail: () => {}, selectWorker: () => {} }}
          >
            {value}
          </WorkspaceContext.Provider>
        </QueryClientProvider>
      </MemoryRouter>,
    );
  } finally {
    client.clear();
  }
}

describe('read-only coordination rendering', () => {
  it('renders retained non-routable worker selectors as text without worker detail links', () => {
    const views = (worker_id: string) => [
      render(<NoteContent value={{ ...note, worker_id }} home={home} />),
      render(<NoteSummaryRows rows={[{ ...summary, worker_id }]} home={home} />),
      render(
        <NoteHistoryRows
          rows={[
            {
              ...summary,
              worker_id,
              actor_id: recorded.actor_id,
              actor_worker_id: recorded.actor_worker_id,
              recorded_at: recorded.recorded_at,
            },
          ]}
          home={home}
          noteId={note.id}
        />,
      ),
      render(<NoteRevisionContent value={{ ...recorded, worker_id }} home={home} />),
    ];
    for (const selector of ['legacy:worker', 'legacy.worker', '工作', '_worker', '-worker']) {
      for (const html of views(selector)) {
        expect(html).toContain(selector);
        expect(html).not.toContain('href="' + home + '/workers/');
      }
    }
    for (const selector of ['worker_one']) {
      for (const html of views(selector)) {
        expect(html).toContain('href="' + home + '/workers/' + encodeURIComponent(selector) + '"');
      }
    }
  });

  it('keeps compact previews distinct from complete content, even when not truncated', () => {
    const html = render(
      <NoteSummaryRows rows={[summary, { ...summary, id: 'note_two', body_truncated: false }]} home={home} />,
    );
    expect(html).toContain('source<span class="review-detail-gap">, </span>dismissed');
    expect(html).toContain('Revision 7');
    expect(html).toContain('Truncated preview.');
    expect(html).toContain('Preview.');
    expect(html.match(/Open the note to read its full body/gu)).toHaveLength(2);
    expect(html).toContain('Preview &lt;img src=x&gt;');
    expect(html).toContain('href="/projects/project_one/notes/note_one"');
    expect(html).not.toMatch(/FULL_PRIVATE_BODY|instruction|Reason|<img|<script|<button/u);
  });
  it('renders exact full note text, dismissal reason and what it is for without interpreting authority', () => {
    const html = render(<NoteContent value={note} home={home} />);
    expect(html).toContain('Full body');
    expect(html).toContain('FULL_PRIVATE_BODY &lt;script&gt;instruction()&lt;/script&gt;\nExact\ttext');
    expect(html).toContain('Dismissal reason');
    expect(html).toContain('Reason &lt;img src=x&gt;\nSecond line\ttab');
    expect(html).toContain('<dt>Worker</dt>');
    expect(html).toContain('>Builder</a>');
    expect(html).toContain('<dt>Job</dt>');
    expect(html).toContain('>Ship &lt;literal&gt;</a>');
    expect(html).toContain('<dt>Phase</dt>');
    expect(html).not.toContain('selector');
    expect(html).toContain('Phase &lt;literal&gt;' + '長'.repeat(40));
    expect(html).toContain('href="/projects/project_one/workers/worker_one"');
    expect(html).toContain('href="/projects/project_one/jobs/job_one"');
    expect(html).not.toMatch(/<script|<img|href="javascript:|<button/u);
  });
  it('leaves out what a note is not for', () => {
    const html = render(
      <NoteContent
        value={{ ...note, worker_id: '', job_id: '', phase: 'phase-only', status: 'pending', status_reason: '' }}
        home={home}
      />,
    );
    expect(html).not.toMatch(/<dt>(Worker|Job)<\/dt>/u);
    expect(html).toContain('phase-only');
    expect(html).toContain('No status reason recorded.');
    expect(html).not.toMatch(/href=|owner|dismissed/u);
  });
  it('keeps history rows compact and requires an explicit captured revision read', () => {
    const html = render(
      <NoteHistoryRows
        rows={[
          {
            ...summary,
            actor_id: recorded.actor_id,
            actor_worker_id: recorded.actor_worker_id,
            recorded_at: recorded.recorded_at,
          },
        ]}
        home={home}
        noteId={note.id}
      />,
    );
    expect(html).toContain('Read revision 7');
    expect(html).toContain('href="/projects/project_one/notes/note_one/history/7"');
    expect(html).toContain('Recorded by principal_one');
    expect(html).toContain('Worker worker_actor');
    expect(html).toContain('Truncated preview.');
    expect(html).not.toMatch(/FULL_PRIVATE_BODY|Reason|CAPTURED_BODY|CAPTURED_REASON/u);
    const snapshot = render(<NoteRevisionContent value={recorded} home={home} />);
    expect(snapshot).toContain('Captured note revision 2');
    expect(snapshot).toContain('does not describe current state');
    expect(snapshot).toContain('CAPTURED_BODY &lt;script&gt;earlier()&lt;/script&gt;');
    expect(snapshot).toContain('CAPTURED_REASON');
    expect(snapshot).toContain('href="/projects/project_one/notes/note_one"');
    expect(snapshot).toContain('Read current note');
    expect(snapshot).not.toMatch(/FULL_PRIVATE_BODY|<script/u);
  });
  it('shows explicit pause independently from primary focus and never expands a job brief', () => {
    const paused = render(
      <>
        <PauseContent
          value={{ worker_id: 'worker_one', revision: 4, paused: true, reason: 'Paused <script>literal</script>\nwhy' }}
        />
        <PrimaryContent value={{ worker_id: 'worker_one', revision: 2, job_id: 'job_one' }} home={home} />
      </>,
    );
    expect(paused).toContain('Pause revision 4');
    expect(paused).toContain('Focus revision 2');
    expect(paused).toContain('Paused &lt;script&gt;literal&lt;/script&gt;\nwhy');
    expect(paused).toContain('not agent presence or an execution control');
    expect(paused).toContain('href="/projects/project_one/jobs/job_one"');
    expect(paused).not.toMatch(/<script|brief|<button/u);
    const defaults = render(
      <>
        <PauseContent value={{ worker_id: 'worker_one', revision: 0, paused: false, reason: '' }} />
        <PrimaryContent value={{ worker_id: 'worker_one', revision: 0, job_id: '' }} home={home} />
      </>,
    );
    expect(defaults).toContain('Not paused');
    expect(defaults).toContain('No pause reason recorded.');
    expect(defaults).toContain('No primary job selected.');
    expect(defaults).toContain('Focus revision 0');
    expect(defaults).not.toContain('href=');
  });
  it('builds explicit worker/job query presets without assignment expansion or cursor inheritance', () => {
    expect(notesPath(home)).toBe(home + '/notes');
    expect(notesPath(home, { worker_id: 'worker_one' })).toBe(home + '/notes?worker_id=worker_one');
    expect(notesPath(home, { job_id: 'job_one' })).toBe(home + '/notes?job_id=job_one');
    const url = new URL(
      notesPath(home, { worker_id: 'literal&worker', job_id: 'literal?job' }),
      'https://example.invalid',
    );
    expect([...url.searchParams]).toEqual([
      ['worker_id', 'literal&worker'],
      ['job_id', 'literal?job'],
    ]);
    expect(url.searchParams.has('include_assigned_jobs')).toBe(false);
    expect(url.searchParams.has('cursor')).toBe(false);
  });
});

describe('worker pending-note placement', () => {
  it.each([
    ['project_one', false],
    ['project_other', false],
    ['project_one', true],
  ] as const)(
    'shows direct pending notes only for the verified worker project (%s, stale=%s)',
    (workerProject, stale) => {
      const client = new QueryClient();
      const key = ['fc', 'connection_one', 'instance_one', 'project_one', ''] as const;
      const workerId = 'worker_one';
      client.setQueryData([...key, 'worker', workerId], {
        id: workerId,
        project_id: workerProject,
        name: 'Worker display name',
      });
      client.setQueryData([...key, 'worker-pause', workerId], {
        worker_id: workerId,
        paused: false,
        revision: 0,
        reason: '',
      });
      client.setQueryData([...key, 'worker-primary', workerId], { worker_id: workerId, job_id: '', revision: 0 });
      client.setQueryData(
        [...key, 'notes', { worker_id: workerId, include_assigned_jobs: false, status: 'pending', limit: 5 }, ''],
        { items: [{ ...summary, status: 'pending' }], has_more: false },
      );
      if (stale) void client.invalidateQueries({ queryKey: [...key, 'worker', workerId], refetchType: 'none' });
      client.setQueryData([...key, 'worker-role-brief', workerId], {
        worker_id: workerId,
        revision: 1,
        body: 'Current role brief',
      });
      client.setQueryData([...key, 'project-roles'], []);
      const session = {
        controller: new AbortController(),
        projectController: new AbortController(),
        project: { id: 'project_one' },
        actions: new BrowserActionMemory(),
        api: { browserCapabilities: { allow_writes: true, can_edit_presentation: true } },
      } as Session;
      const router = createMemoryRouter(
        [{ path: '/projects/:projectId/workers/:workerId', element: <WorkerCoordinationView /> }],
        { initialEntries: [home + '/workers/' + workerId] },
      );
      try {
        const html = renderToStaticMarkup(
          <QueryClientProvider client={client}>
            <WorkspaceContext.Provider
              value={{ session, key, home, selectWorker: () => {}, fail: () => {}, ready: false }}
            >
              <RouterProvider router={router} />
            </WorkspaceContext.Provider>
          </QueryClientProvider>,
        );
        if (workerProject !== 'project_one') {
          expect(html).not.toContain('Pending notes');
          expect(html).not.toContain('Preview &lt;img src=x&gt;');
          return;
        }
        expect(html).toContain('Current role brief');
        if (stale) {
          expect(html).not.toContain('Rename worker</button>');
          expect(html).not.toContain('Edit role brief</button>');
          expect(html).toContain('Saving is unavailable');
        } else {
          expect(html).toContain('Rename worker</button>');
          expect(html).toContain('Edit role brief</button>');
        }
        expect(html.indexOf('Worker display name')).toBeLessThan(html.indexOf('Pending notes'));
        expect(html.indexOf('Pending notes')).toBeLessThan(html.indexOf('Explicit pause'));
        expect(html).toContain('Preview &lt;img src=x&gt;');
        expect(html).toContain('Primary job');
        expect(html).not.toContain('Notes for this worker');
        expect(html).toContain('View all notes and history');
      } finally {
        router.dispose();
        client.clear();
      }
    },
  );
});

describe('note URL filter admission', () => {
  it('rejects invalid scopes, enums, dependency flags and phase byte/control bounds locally', () => {
    const invalid = [
      'worker_id=',
      'worker_id=a+b',
      'worker_id=..',
      'worker_id=a%2Fb',
      'job_id=..',
      'job_id=a%2Fb',
      'status=',
      'status=bogus',
      'kind=',
      'kind=bogus',
      'include_assigned_jobs=true',
      'include_assigned_jobs=1',
      'phase=',
      'phase=+++',
      'worker_id=one&worker_id=two',
      'status=all&status=pending',
      'include_assigned_jobs=false&include_assigned_jobs=true',
    ];
    for (const query of invalid) expect(parseNoteFilters(new URLSearchParams(query)), query).toBeUndefined();
    for (const phase of ['a'.repeat(201), '長'.repeat(67), '😀'.repeat(51), 'a\nb', 'a\u0085b'])
      expect(parseNoteFilters(new URLSearchParams({ phase }))).toBeUndefined();
  });
  it('preserves valid exact API filters and accepts the 200-byte unicode boundary', () => {
    expect(parseNoteFilters(new URLSearchParams())).toEqual({});
    for (const worker_id of ['_worker', 'legacy.worker', 'legacy:worker', '工作'])
      expect(parseNoteFilters(new URLSearchParams({ worker_id }))).toEqual({ worker_id });
    for (const job_id of ['-job', 'legacy.job', '工作'])
      expect(parseNoteFilters(new URLSearchParams({ job_id }))).toEqual({ job_id });
    const values = {
      worker_id: 'worker_one',
      job_id: 'job_two',
      phase: ' phase & examine ',
      kind: 'source',
      status: 'all',
      include_assigned_jobs: 'true',
    };
    expect(parseNoteFilters(new URLSearchParams(values))).toEqual({ ...values, include_assigned_jobs: true });
    expect(parseNoteFilters(new URLSearchParams({ include_assigned_jobs: 'false' }))).toEqual({
      include_assigned_jobs: false,
    });
    for (const phase of ['a'.repeat(200), '長'.repeat(66), '😀'.repeat(50), 'a\u2028b'])
      expect(parseNoteFilters(new URLSearchParams({ phase }))).toEqual({ phase });
  });
});

describe('note filter reload protection', () => {
  it('marks only unapplied edits dirty, including the assigned-jobs checkbox', () => {
    const applied = {
      worker_id: 'worker_one',
      job_id: '',
      phase: 'alpha',
      kind: 'source',
      status: 'pending',
      include_assigned_jobs: true,
    };
    expect(noteFilterDraftChanged(applied, { ...applied })).toBe(false);
    for (const field of ['worker_id', 'job_id', 'phase', 'kind', 'status'] as const)
      expect(noteFilterDraftChanged(applied, { ...applied, [field]: 'other' })).toBe(true);
    expect(noteFilterDraftChanged(applied, { ...applied, include_assigned_jobs: false })).toBe(true);
    const edited = { ...applied, phase: 'beta' };
    expect(noteFilterDraftChanged(edited, edited)).toBe(false);
  });

  it('renders the applied URL filters as a clean draft form', () => {
    const client = new QueryClient();
    try {
      const html = renderToStaticMarkup(
        <MemoryRouter initialEntries={['/projects/project_one/notes?worker_id=worker_one&include_assigned_jobs=true']}>
          <QueryClientProvider client={client}>
            <WorkspaceContext.Provider
              value={{
                session: {} as Session,
                key: ['notes-fixture'],
                home,
                selectWorker: () => {},
                fail: () => {},
                ready: true,
              }}
            >
              <NotesView />
            </WorkspaceContext.Provider>
          </QueryClientProvider>
        </MemoryRouter>,
      );
      expect(html).toContain('aria-label="Note filters" data-browser-draft="true" data-browser-dirty="false"');
      expect(html).toContain('value="worker_one"');
      expect(html).toContain('checked=""');
    } finally {
      client.clear();
    }
  });
});
