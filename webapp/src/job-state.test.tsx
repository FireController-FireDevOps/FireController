import { afterEach, describe, expect, it, vi } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { createMemoryRouter, RouterProvider } from 'react-router';
import { QueryClient, QueryClientProvider, QueryObserver } from '@tanstack/react-query';
import { Api } from './api';
import { BrowserActionMemory } from './browser-actions';
import { JobBlockersContent, JobDetail, JobProgressContent, jobLogQuery } from './App';
import { contextualNotesQuery } from './contextual-notes';
import { WorkspaceContext, type Session } from './workspace';
import type { Job, JobLogEntry, NoteSummary } from './types';

const project = {
  id: 'project_one',
  name: 'Selected project',
  github_repository_id: 42,
  repository: 'synthetic/progress',
};
const at = '2026-10-20T12:00:00Z';
const progress = {
  summary: 'Completed **proof**.\n\n- Preserved detail',
  next: 'Read the retained result.',
  blocker: 'Awaiting input.',
  evidence: ['**literal reference**'],
};
const note: NoteSummary = {
  id: 'note_one',
  project_id: project.id,
  job_id: 'job_one',
  worker_id: 'worker_other',
  revision: 1,
  phase: '',
  kind: 'reminder',
  status: 'pending',
  created_at: at,
  updated_at: at,
  body_preview: 'Exact attached reminder',
  body_truncated: false,
};
const job: Job = {
  blockers: [],
  quiet_timeout_seconds: 0,
  id: 'job_one',
  project_id: project.id,
  title: 'Current task',
  brief: 'Private **brief**',
  worker_id: 'worker_one',
  status: 'active',
  revision: 4,
  created_at: at,
  updated_at: at,
  progress,
  checklist: {
    revision: 2,
    remaining: [{ id: 'next', text: 'Remaining **step**', done: false }],
    completed: 1,
    total: 2,
  },
  notes: { items: [note], has_more: true, cursor: 'notes_next' },
};
const entry: JobLogEntry = {
  id: '1-8',
  kind: 'update',
  created_at: at,
  worker_id: 'worker_one',
  user_name: '',
  body: 'Half done',
  detail: 'The other half',
  evidence: [],
  truncated: false,
};
const json = (value: unknown) =>
  new Response(JSON.stringify(value), { headers: { 'content-type': 'application/json' } });
async function connected() {
  vi.stubGlobal('location', { origin: 'https://service.example' });
  const api = new Api('synthetic-private-token', project.id);
  vi.stubGlobal(
    'fetch',
    vi
      .fn()
      .mockResolvedValueOnce(json({ instance_id: 'instance_one' }))
      .mockResolvedValueOnce(json(project)),
  );
  await api.connect();
  return api;
}
afterEach(() => vi.unstubAllGlobals());

describe('unified default job context', () => {
  it('reads one exact job with full progress, unfinished checklist and only directly attached pending notes', async () => {
    const api = await connected();
    const fetch = vi.fn().mockResolvedValue(json(job));
    vi.stubGlobal('fetch', fetch);
    expect(await api.job(job.id)).toEqual(job);
    expect(fetch).toHaveBeenCalledTimes(1);
    expect(String(fetch.mock.calls[0][0])).toBe('https://service.example/api/v1/projects/project_one/jobs/job_one');
    expect(fetch.mock.calls[0][1]).toMatchObject({ method: 'GET', cache: 'no-store' });
    api.close();
  });
  it('reads bounded list progress without loading full working context', async () => {
    const api = await connected();
    const compact = {
      id: job.id,
      title: job.title,
      worker_id: job.worker_id,
      status: job.status,
      revision: job.revision,
      progress_summary: 'A short **result**',
      blocker: 'Waiting',
      progress_truncated: true,
      blocker_truncated: false,
    };
    const fetch = vi.fn().mockResolvedValue(json({ items: [compact], has_more: false }));
    vi.stubGlobal('fetch', fetch);
    expect((await api.jobs()).items).toEqual([compact]);
    expect(fetch).toHaveBeenCalledTimes(1);
    for (const change of [{ progress_truncated: null }, { blocker_truncated: 'false' }]) {
      vi.stubGlobal('fetch', vi.fn().mockResolvedValue(json({ items: [{ ...compact, ...change }], has_more: false })));
      await expect(api.jobs()).rejects.toMatchObject({ code: 'invalid_response' });
    }
    api.close();
  });
  it('accepts deliberately empty current progress and absent optional checklist content', async () => {
    const api = await connected();
    const empty = {
      ...job,
      progress: { summary: '', next: '', blocker: '', evidence: [] },
      checklist: { revision: 0, remaining: [], completed: 0, total: 0 },
      notes: { items: [], has_more: false },
    };
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(json(empty)));
    expect(await api.job(job.id)).toEqual(empty);
    api.close();
  });
  it('rejects malformed progress and foreign or unrelated notes before exposing context', async () => {
    const api = await connected();
    const cases = [
      { ...job, progress: null },
      { ...job, progress: { ...progress, evidence: null } },
      { ...job, notes: { items: [{ ...note, project_id: 'foreign' }], has_more: false } },
      { ...job, notes: { items: [{ ...note, job_id: 'unrelated_job' }], has_more: false } },
      { ...job, notes: { items: [note], has_more: true } },
    ];
    for (const value of cases) {
      vi.stubGlobal('fetch', vi.fn().mockResolvedValue(json(value)));
      await expect(api.job(job.id)).rejects.toMatchObject({ code: 'invalid_response' });
    }
    api.close();
  });
  it.each([
    { status: 'blocked', blocker: progress.blocker, label: 'Blocker:', rendered: progress.blocker },
    {
      status: 'parked',
      blocker: 'Waiting for **input** <literal>.',
      label: 'Parked reason:',
      rendered: 'Waiting for <strong>input</strong> &lt;literal&gt;.',
    },
    { status: 'parked', blocker: '', label: '', rendered: '' },
  ] as const)(
    'renders the current $status context with reason "$label" and no eager history or note reads',
    ({ status, blocker, label, rendered }) => {
      const client = new QueryClient();
      const key = ['fc', 'connection_one', 'instance_one', project.id, 'inbox_actor'];
      const current: Job = { ...job, status, progress: { ...progress, blocker } };
      client.setQueryData([...key, 'job', job.id], current);
      client.setQueryData([...key, 'job-summary', job.id], {
        job_id: job.id,
        job_revision: 4,
        revision: 0,
        title: '',
        body: '',
      });
      client.setQueryData([...key, 'job-workstream', job.id], {
        job_id: job.id,
        workstream_id: '',
        workstream_title: '',
        revision: 0,
      });
      const notesKey = [...key, 'notes', { job_id: job.id, status: 'pending', limit: 5 }, ''];
      client.setQueryData(notesKey, { items: [], has_more: false });
      client
        .getQueryCache()
        .find({ queryKey: notesKey })!
        .setState({ status: 'error', error: new Error('OLD_NOTE_READ_FAILURE') });
      const read = vi.fn();
      const session = {
        project,
        controller: new AbortController(),
        actions: new BrowserActionMemory(),
        api: {
          browserCapabilities: { allow_writes: false, can_edit_presentation: false },
          notes: read,
          job: read,
          checkpointLatest: read,
          jobUpdates: read,
          jobChecklist: read,
          jobLog: read,
        },
      } as unknown as Session;
      const router = createMemoryRouter([{ path: '/projects/project_one/jobs/:jobId', element: <JobDetail /> }], {
        initialEntries: ['/projects/project_one/jobs/job_one'],
      });
      try {
        const html = renderToStaticMarkup(
          <QueryClientProvider client={client}>
            <WorkspaceContext.Provider
              value={{
                session,
                key,
                home: '/projects/project_one',
                fail: () => {},
              }}
            >
              <RouterProvider router={router} />
            </WorkspaceContext.Provider>
          </QueryClientProvider>,
        );
        expect(html).toContain('<h3>Progress</h3>');
        expect(html).toContain('Completed <strong>proof</strong>');
        expect(html).toContain('**literal reference**');
        expect([...html.matchAll(/<strong>(Blocker:|Parked reason:)<\/strong>/gu)].map((match) => match[1])).toEqual(
          label ? [label] : [],
        );
        if (rendered) expect(html).toContain(rendered);
        expect(html).not.toContain('<literal>');
        if (!label) expect(html).not.toContain('>None</p>');
        expect(html).toContain('Remaining <strong>step</strong>');
        expect(html).toContain('1/2 completed');
        expect(html).toContain('Exact attached reminder');
        expect(html).not.toContain('role="alert"');
        expect(html).toContain('Show history');
        expect(html).toContain('Show full checklist and history');
        expect(html).not.toMatch(/Latest checkpoint|Narrative updates|inbox_actor|worker_other/u);
        const domains = client
          .getQueryCache()
          .getAll()
          .map((q) => q.queryKey[key.length]);
        for (const domain of ['checkpoint-latest', 'job-updates', 'checklist-current', 'job-log', 'inbox'])
          expect(domains).not.toContain(domain);
        const notesQuery = client
          .getQueryCache()
          .find({ queryKey: [...key, 'notes', { job_id: job.id, status: 'pending', limit: 5 }, ''] });
        expect(notesQuery?.isActive()).toBe(false);
        expect(read).not.toHaveBeenCalled();
      } finally {
        router.dispose();
        client.clear();
      }
    },
  );
  it('requests only an explicit note continuation using the exact job selector', async () => {
    const read = vi.fn().mockResolvedValue({ items: [], has_more: false });
    const session = { controller: new AbortController(), api: { notes: read } } as unknown as Session;
    const query = contextualNotesQuery(session, ['fc', 'connection', project.id], { job_id: job.id });
    await query.read('notes_next', new AbortController().signal);
    expect(read.mock.calls[0][0]).toEqual({ job_id: job.id, status: 'pending', limit: 5, cursor: 'notes_next' });
    expect(read).toHaveBeenCalledTimes(1);
  });
});

describe('job history, read only when opened', () => {
  it('shows the end of a parked wait and distinguishes an idea', () => {
    const until = new Date(Date.now() + 90 * 60_000).toISOString();
    const date = renderToStaticMarkup(<JobBlockersContent blockers={[{ id: 'date', kind: 'date', until }]} />);
    expect(date).toContain(until);
    expect(date.replaceAll(/<[^>]+>/gu, '')).toContain('Wait ends in 1h 30m');
    expect(renderToStaticMarkup(<JobBlockersContent blockers={[{ id: 'idea', kind: 'idea' }]} />)).toContain('Idea');
  });

  it('says a worker sleeps until a command ends, on which machine and for how long', () => {
    const until = new Date(Date.now() + 90 * 60_000).toISOString();
    const html = renderToStaticMarkup(
      <JobBlockersContent
        blockers={[
          {
            id: 'job_blocker_one',
            kind: 'command',
            command_id: 'run-7',
            host: 'workshop',
            until,
            text: 'Full test run',
          },
        ]}
      />,
    );
    expect(html.replaceAll(/<[^>]+>/gu, '')).toContain(
      'Asleep until command run-7 on workshop ends, in 1h 30m at the latest',
    );
    expect(html).toContain('Full test run');
  });

  it('retains the blocker label when rendering progress without a job status', () => {
    const html = renderToStaticMarkup(<JobProgressContent progress={progress} />);
    expect(html).toContain('<strong>Blocker:</strong>');
    expect(html).toContain(progress.blocker);
    expect(html).not.toContain('Parked reason');
  });
  it('retains exact content through the bound history route and refuses a malformed page', async () => {
    const api = await connected();
    const page = { items: [entry], cursor: 'older', has_more: true };
    const fetch = vi.fn().mockResolvedValue(json(page));
    vi.stubGlobal('fetch', fetch);
    expect(await api.jobLog(job.id, { limit: 1, cursor: 'selected' })).toEqual(page);
    expect(String(fetch.mock.calls[0][0])).toBe(
      'https://service.example/api/v1/projects/project_one/jobs/job_one/log?limit=1&cursor=selected',
    );
    for (const value of [
      { items: [{ ...entry, kind: 1 }], has_more: false },
      { items: [entry], has_more: true },
    ]) {
      vi.stubGlobal('fetch', vi.fn().mockResolvedValue(json(value)));
      await expect(api.jobLog(job.id)).rejects.toMatchObject({ code: 'invalid_response' });
    }
    api.close();
  });
  it('opens one cancellable scoped page only when its history query is subscribed', async () => {
    const read = vi.fn().mockResolvedValue({ items: [entry], has_more: false });
    const session = { controller: new AbortController(), api: { jobLog: read } } as unknown as Session;
    const key = ['fc', 'selected_connection', 'instance_one', project.id, 'worker_one'];
    const query = jobLogQuery(session, key, job.id);
    expect(read).not.toHaveBeenCalled();
    expect(query.queryKey).toEqual([...key, 'job-log', job.id]);
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const observer = new QueryObserver(client, {
      ...query,
      queryFn: ({ signal }) => query.read('', signal),
    });
    const stop = observer.subscribe(() => {});
    try {
      await vi.waitFor(() => expect(observer.getCurrentResult().isSuccess).toBe(true));
      expect(read).toHaveBeenCalledTimes(1);
      expect(read.mock.calls[0][0]).toBe(job.id);
      expect(read.mock.calls[0][1]).toEqual({ limit: 20 });
      expect(read.mock.calls[0][2]).toBeInstanceOf(AbortSignal);
    } finally {
      stop();
      client.clear();
    }
  });
});
