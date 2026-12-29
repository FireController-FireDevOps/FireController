import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter, Route, Routes, useParams } from 'react-router';
import { afterEach, expect, it, vi } from 'vitest';
import { Api } from './api';
import { changeDays, ChangesPage, ChangeAge } from './changes-page';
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
  expect(page([{ ...change('uncertain', new Date()), at_is_latest_possible_start: true }])).toContain('by ');
  expect(page([])).toContain('Nothing in the last 14 days.');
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

afterEach(() => vi.unstubAllGlobals());
it('rejects changes with inconsistent truncation, content or newest-first ordering', async () => {
  vi.stubGlobal('location', { origin: 'https://service.example' });
  const json = (v: unknown) => new Response(JSON.stringify(v), { headers: { 'content-type': 'application/json' } });
  const api = new Api('synthetic-private-token', 'project_one');
  vi.stubGlobal(
    'fetch',
    vi
      .fn()
      .mockResolvedValueOnce(json({ instance_id: 'instance_one' }))
      .mockResolvedValueOnce(
        json({ id: 'project_one', name: 'One', github_repository_id: 1, repository: 'owner/repo' }),
      ),
  );
  await api.connect();
  const newer = change('new', new Date('2026-12-21T00:00:00Z')),
    older = change('old', new Date('2026-12-20T00:00:00Z'));
  const value = {
    project_id: 'project_one',
    days: 14,
    items: [{ ...newer, at_is_latest_possible_start: true }, older],
  };
  for (const invalid of [
    { ...value, truncated: true },
    { ...value, items: [older, newer] },
    { ...value, items: [{ ...newer, title: ' ' }] },
    { ...value, items: [{ ...newer, title: '\u0085' }] },
  ]) {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => json(invalid)),
    );
    await expect(api.changes()).rejects.toMatchObject({ code: 'invalid_response' });
  }
  vi.stubGlobal(
    'fetch',
    vi.fn(async () => json(value)),
  );
  await expect(api.changes()).resolves.toEqual(value);
  const retained = { ...value, items: [{ ...newer, title: '\uFEFF' }] };
  vi.stubGlobal(
    'fetch',
    vi.fn(async () => json(retained)),
  );
  await expect(api.changes()).resolves.toEqual(retained);

  api.close();
});

it('shows only the date for a latest possible start, without an exact-time tooltip', () => {
  const item = { ...change('uncertain', new Date(2026, 9, 18, 12)), at_is_latest_possible_start: true };
  const html = renderToStaticMarkup(<ChangeAge item={item} />);
  expect(html).toContain('by 18 Oct 2026');
  expect(html).not.toMatch(/title=|ago|<time/u);
});
