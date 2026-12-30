import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter, Route, Routes, useParams } from 'react-router';
import { afterEach, expect, it, vi } from 'vitest';
import { Api } from './api';
import { changeDays, ChangesPage } from './changes-page';
import type { JobChange, JobChanges } from './types';
import { WorkspaceContext } from './workspace';

const fixture = vi.hoisted(() => ({ query: { data: undefined as unknown, error: null, isPending: false } }));
vi.mock('@tanstack/react-query', async (load) => ({
  ...(await load<typeof import('@tanstack/react-query')>()),
  useQuery: () => fixture.query,
}));

const change = (job_id: string, at: Date): JobChange => ({
  job_id,
  title: `Title <${job_id}>`,
  body: 'What is different.',
  at: at.toISOString(),
});
const page = (items: JobChange[]) => {
  fixture.query.data = { project_id: 'project_one', days: 14, items } satisfies JobChanges;
  return renderToStaticMarkup(
    <MemoryRouter>
      <WorkspaceContext.Provider
        value={{ session: { project: { id: 'project_one' } }, key: [], home: '/projects/one', fail: vi.fn() } as never}
      >
        <ChangesPage />
      </WorkspaceContext.Provider>
    </MemoryRouter>,
  );
};

it("splits changes by the reader's own calendar day", () => {
  const now = new Date(2026, 11, 22, 0, 30);
  const days = changeDays(
    [
      change('a', new Date(2026, 11, 22, 0, 5)),
      change('b', new Date(2026, 11, 21, 23, 55)),
      change('c', new Date(2026, 11, 21, 1, 0)),
      change('d', new Date(2026, 11, 20, 23, 0)),
    ],
    now,
  );
  expect(days.map((day) => [day.label, day.items.map((item) => item.job_id)])).toEqual([
    ['Today', ['a']],
    ['Yesterday', ['b', 'c']],
    ['Sunday 20 December', ['d']],
  ]);
});

it('shows each change with its job', () => {
  const html = page([change('job_one', new Date())]);
  expect(html).toContain('Title &lt;job_one&gt;');
  expect(html).toContain('href="/projects/one/jobs/job_one"');
  expect(page([])).toContain('Nothing in the last 14 days.');
  expect(page([{ ...change('job_one', new Date()), at_is_latest_possible_start: true }])).toContain('by ');
});

it('folds the small changes of a day away', () => {
  const small = { ...change('job_two', new Date()), size: 'small' as const };
  const html = page([change('job_one', new Date()), small]);
  expect(html).toMatch(/<h4>Title &lt;job_one&gt;<\/h4>.*<details.*Smaller changes \(1\).*Title &lt;job_two&gt;/su);
  expect(html.match(/<h4>/gu)).toHaveLength(1);
  // A day with only small ones says so without an empty list.
  expect(page([small])).not.toContain('class="job-list"');
  expect(page([{ ...small, at_is_latest_possible_start: true }])).toContain('by ');
  expect(page([change('job_one', new Date())])).not.toContain('Smaller changes');
});

afterEach(() => vi.unstubAllGlobals());

async function readChanges(value: unknown) {
  vi.stubGlobal('location', { origin: 'https://service.example' });
  const json = (body: unknown) =>
    new Response(JSON.stringify(body), { headers: { 'content-type': 'application/json' } });
  const fetch = vi
    .fn()
    .mockResolvedValueOnce(json({ instance_id: 'instance_one' }))
    .mockResolvedValueOnce(
      json({ id: 'project_one', name: 'One', github_repository_id: 1, repository: 'owner/repository' }),
    )
    .mockResolvedValueOnce(json(value));
  vi.stubGlobal('fetch', fetch);
  const api = new Api('synthetic-private-token', 'project_one');
  await api.connect();
  return api.changes();
}
it('accepts exact newest-first changes but refuses invalid dates, order, scope or truncation', async () => {
  const newest = change('job_one', new Date('2026-12-22T00:00:00Z'));
  const older = change('job_two', new Date('2026-12-21T00:00:00Z'));
  const response = { project_id: 'project_one', days: 14, items: [newest, older] };
  await expect(readChanges(response)).resolves.toEqual(response);
  const uncertain = { ...response, items: [{ ...newest, at_is_latest_possible_start: true }, older] };
  await expect(readChanges(uncertain)).resolves.toEqual(uncertain);
  const unusualTitle = { ...response, items: [{ ...newest, title: '\uFEFF' }] };
  await expect(readChanges(unusualTitle)).resolves.toEqual(unusualTitle);
  for (const invalid of [
    { ...response, items: [{ ...newest, title: ' ' }] },
    { ...response, items: [{ ...newest, title: '\u0085' }] },
    { ...response, project_id: 'other' },
    { ...response, days: 30 },
    { ...response, truncated: true },
    { ...response, items: [older, newest] },
    { ...response, items: [{ ...newest, at: 'unknown' }] },
  ])
    await expect(readChanges(invalid)).rejects.toMatchObject({ code: 'invalid_response' });
});

it.each(['legacy.job', '工作', 'retained:job'])(
  'links the retained job identity to the single Job detail route: %s',
  (jobId) => {
    const html = page([change(jobId, new Date())]);
    const href = '/projects/one/jobs/' + encodeURIComponent(jobId);
    expect(html).toContain('href="' + href + '"');
    function Detail() {
      return <div>{useParams().jobId}</div>;
    }
    expect(
      renderToStaticMarkup(
        <MemoryRouter initialEntries={[href]}>
          <Routes>
            <Route path="/projects/:projectId/jobs/:jobId" element={<Detail />} />
          </Routes>
        </MemoryRouter>,
      ),
    ).toContain('<div>' + jobId + '</div>');
  },
);
