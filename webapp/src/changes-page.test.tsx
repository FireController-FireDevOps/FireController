import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter } from 'react-router';
import { expect, it, vi } from 'vitest';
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
      <WorkspaceContext.Provider value={{ session: {}, key: [], home: '/projects/one', fail: vi.fn() } as never}>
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
});
