import { describe, expect, it } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter } from 'react-router';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { JobDetail, Jobs } from './App';
import { jobFilterSearch, readJobFilters } from './job-navigation';
import type { JobSummary, MyQuestion } from './types';
import { WorkspaceContext, type Session } from './workspace';

const parse = (query: string) => readJobFilters(new URLSearchParams(query));

describe('validated job navigation context', () => {
  it('distinguishes default open from explicit all and retains each supported status', () => {
    expect(parse('')).toEqual({ status: 'open', workerID: '' });
    expect(parse('status=all')).toEqual({ status: '', workerID: '' });
    expect(jobFilterSearch(parse('status=all'))).toBe('?status=all');
    for (const status of ['open', 'active', 'parked', 'blocked', 'completed']) {
      expect(parse(`status=${status}`).status).toBe(status);
      expect(parse(jobFilterSearch(parse(`status=${status}&worker_id=worker_one`)))).toEqual({
        status,
        workerID: 'worker_one',
      });
    }
  });
  it('defaults malformed or repeated selectors independently and drops unrelated return data', () => {
    for (const query of ['status=', 'status=bogus', 'status=completed&status=active', 'status=all&status=all'])
      expect(parse(query).status).toBe('open');
    for (const worker of ['', '../other', 'worker/name', 'worker name', '-worker', 'a'.repeat(129), 'worker\u0000'])
      expect(parse(`worker_id=${encodeURIComponent(worker)}`).workerID).toBe('');
    expect(parse('worker_id=worker_one&worker_id=worker_one').workerID).toBe('');
    expect(parse('status=bogus&worker_id=worker_one')).toEqual({ status: 'open', workerID: 'worker_one' });
    expect(parse(`status=completed&worker_id=${'a'.repeat(128)}`).workerID).toHaveLength(128);
    expect(
      jobFilterSearch(
        parse('status=all&worker_id=worker_one&return_url=https://untrusted.test&cursor=private_cursor&snapshot=other'),
      ),
    ).toBe('?status=all&worker_id=worker_one');
  });
});

const job: JobSummary = {
  id: 'job_one',
  title: 'Focused job',
  status: 'completed',
  worker_id: 'worker_one',
  revision: 1,
  progress_summary: '',
  blocker: '',
  progress_truncated: false,
  blocker_truncated: false,
};

function markup(query: string, detail = false, items = [job], needsAnswer: Partial<MyQuestion>[] = []) {
  const client = new QueryClient();
  const key = ['fc', 'connection_nav'];
  const filters = parse(query);
  client.setQueryData([...key, 'workers', ''], { items: [], has_more: true, cursor: 'next_workers' });
  client.setQueryData([...key, 'workers', 'next_workers'], {
    items: [{ id: 'worker_one', name: 'Real cached worker label', project_id: 'project_nav' }],
    has_more: false,
  });
  client.setQueryData([...key, 'jobs', filters.status, filters.workerID, ''], { items, has_more: false });
  client.setQueryData([...key, 'my-questions'], { needs_answer: needsAnswer });
  const session = {
    project: { id: 'project_nav' },
    worker: { id: 'inbox_other', name: 'Inbox actor' },
  } as Session;
  try {
    return renderToStaticMarkup(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={[`/projects/project_nav/jobs${detail ? '/job_one' : ''}?${query}`]}>
          <WorkspaceContext.Provider
            value={{
              session,
              key,
              home: '/projects/project_nav',
              fail: () => {},
              selectWorker: () => {},
              ready: true,
            }}
          >
            {detail ? <JobDetail /> : <Jobs />}
          </WorkspaceContext.Provider>
        </MemoryRouter>
      </QueryClientProvider>,
    );
  } finally {
    client.clear();
  }
}

describe('job list and return links', () => {
  it('renders matching URL filters, cached server worker labels and the scoped detail link', () => {
    const html = markup('status=completed&worker_id=worker_one&return_url=https://untrusted.test');
    expect(html).toContain('<option value="completed" selected="">Closed</option>');
    expect(html).toContain('<option value="worker_one" selected="">Real cached worker label</option>');
    expect(
      html.match(/href="\/projects\/project_nav\/jobs\/job_one\?status=completed&amp;worker_id=worker_one"/g),
    ).toHaveLength(1);
    expect(html).not.toContain('untrusted.test');
    expect(html).toContain('aria-label="Completed"');
    const closed = markup('status=completed', false, [
      job,
      { ...job, id: 'job_two', closed_as: 'done' },
      { ...job, id: 'job_three', closed_as: 'dropped', drop_reason: 'not_worth_it' },
    ]);
    for (const group of ['Completed', 'Done', 'Dropped']) expect(closed).toContain(`aria-label="${group}"`);
    expect(closed).toContain('<strong>Why</strong> Not worth it');
    expect(html).not.toContain('inbox_other');
  });
  it('leads with jobs that wait for the user and flags questions on the rest', () => {
    const ask = { project_id: 'project_nav', worker_name: 'Scout', held_step: '' };
    const questions = [
      { ...ask, id: 'whole', job_id: 'job_two', job_title: 'Held job', question: 'Which way?' },
      {
        ...ask,
        id: 'second',
        job_id: 'job_two',
        job_title: 'Held job',
        question: 'And how fast?',
        worker_name: 'Runner',
        worker_id: 'worker_runner',
      },
      {
        ...ask,
        id: 'extra',
        job_id: 'job_two',
        job_title: 'Held job',
        held_step: 'Publish',
        question: 'May I publish?',
      },
      { ...ask, id: 'step', job_id: 'job_one', job_title: 'Focused job', held_step: 'One step' },
      { ...ask, id: 'elsewhere', job_id: 'job_far', job_title: 'Far job', project_id: 'project_other' },
    ];
    const items = [
      { ...job, status: 'active' as const },
      { ...job, id: 'job_two', title: 'Held job', status: 'blocked' as const },
    ];
    const html = markup('', false, items, questions);
    expect(html.indexOf('>Needs you<')).toBeLessThan(html.indexOf('>Active</h3>'));
    expect(html.match(/Held job/g)).toHaveLength(1);
    expect(html).not.toContain('>Blocked</h3>');
    expect(html).toContain('Which way?');
    expect(html).toMatch(/And how fast\?.*?>Runner<.*?May I publish\?.*?>Scout</su);
    expect(html).toContain('1 question for you, the rest carries on');
    expect(html).not.toContain('Far job');
    // A chosen filter shows exactly what it says.
    expect(markup('status=blocked', false, [items[1]], questions)).toContain('>Blocked</h3>');
  });
  it.each([
    { status: 'parked', label: 'Parked reason' },
    { status: 'blocked', label: 'Blocker' },
  ] as const)(
    'labels the $status preview from the job status and retains escaping and truncation',
    ({ status, label }) => {
      const html = markup('status=all', false, [
        { ...job, status, blocker: 'Waiting for <input>', blocker_truncated: true },
      ]);
      expect(html).toContain(
        `<p class="job-reason status-${status}"><strong>${label}</strong> Waiting for &lt;input&gt;<span aria-label="${label} preview truncated">…</span></p>`,
      );
      expect(html).not.toContain('<input>');
    },
  );
  it('omits an empty parked reason from the list', () => {
    const html = markup('status=parked', false, [{ ...job, status: 'parked' }]);
    expect(html).toContain('Focused job');
    expect(html).not.toMatch(/Parked reason|Blocker|class="full-text"/u);
  });
  it('returns to the exact validated list context, or the default list for direct entry', () => {
    expect(markup('status=all&worker_id=worker_one&return_url=https://untrusted.test', true)).toContain(
      'href="/projects/project_nav/jobs?status=all&amp;worker_id=worker_one"',
    );
    expect(markup('', true)).toContain('href="/projects/project_nav/jobs"');
    expect(markup('status=completed&status=parked&worker_id=../other', true)).toContain(
      'href="/projects/project_nav/jobs"',
    );
  });
});
