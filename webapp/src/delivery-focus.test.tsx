import { QuestionCount } from './job-questions';
import { expect, it } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter } from 'react-router';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { Delivery, deliveryQuery } from './delivery';
import { WorkspaceContext, type Session } from './workspace';

function draw(write = true, count = 4, empty = false) {
  const session = {
    project: { id: 'project_one' },
    controller: new AbortController(),
    api: { browserCapabilities: { allow_writes: write } },
  } as unknown as Session;
  const key = ['one'];
  const client = new QueryClient();
  const wait = { kind: 'job', target: 'job_release', label: 'Release' };
  const jobs = [
    { id: 'a', title: 'Publish', status: 'blocked', waits: [wait, { kind: 'person', target: 'w', label: 'Jo' }] },
    { id: 'b', title: 'Proof', status: 'blocked', waits: [wait] },
    { id: 'c', title: 'More', status: 'blocked' },
    { id: 'd', title: 'Create', status: 'active' },
  ];
  client.setQueryData(deliveryQuery(session, key).queryKey, {
    workers: { items: [], has_more: false },
    jobs: {
      items: empty
        ? []
        : jobs.map((j) => ({
            ...j,
            worker_id: '',
            updated_at: '2026-12-28T01:00:00Z',
            progress: { summary: '', next: '', blocker: '' },
          })),
      has_more: false,
    },
  });
  client.setQueryData([...key, 'my-questions', 'delivery'], {
    needs_answer_count: count + 1,
    project_count: count,
    items: Array.from({ length: Math.min(count, 3) }, (_, i) => ({
      id: 'question_' + i,
      question: 'Proceed ' + i + '?',
      title: 'Notes ' + i,
    })),
  });
  try {
    return renderToStaticMarkup(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <WorkspaceContext.Provider value={{ session, key, home: '/projects/one', fail() {} }}>
            <Delivery />
          </WorkspaceContext.Provider>
        </QueryClientProvider>
      </MemoryRouter>,
    );
  } finally {
    client.clear();
  }
}
it('shows only the first three answer links and the project count before grouped waits and active jobs', () => {
  const html = draw();
  expect(html).toContain('For you');
  expect(html).toContain('Show all (4)');
  expect(html).toContain('href="/projects/one/inbox#question_2"');
  expect(html).toContain('Notes 2');
  expect(html.indexOf('Notes 2')).toBeLessThan(html.indexOf('Release'));
  expect(html.match(/>Release</g)).toHaveLength(1);
  expect(html.indexOf('Publish')).toBeLessThan(html.indexOf('Jo<'));
  expect(html.indexOf('Proof')).toBeLessThan(html.indexOf('Other waits'));
  expect(html.indexOf('Other waits')).toBeLessThan(html.indexOf('Create'));
  expect(html.split('Create')[0].match(/>Publish</g)).toHaveLength(2);
});
it('collapses empty and read-only questions, and keeps management reachable on a quiet board', () => {
  expect(draw(false)).not.toContain('Proceed 0?');
  expect(draw(true, 3)).not.toContain('Show all');
  const html = draw(true, 0, true);
  expect(html).not.toContain('For you');
  expect(html).toContain('Manage jobs');
  expect(html).not.toContain('Other waits');
  expect(html).toContain('No questions or jobs in progress.');
  expect(draw(true, 1)).toContain('View question');
});

it('keeps the latest inbox total from Delivery while a fresh inbox loads', () => {
  const client = new QueryClient();
  client.setQueryData(
    ['one', 'my-questions', 'delivery'],
    { needs_answer_count: 7, project_count: 1 },
    { updatedAt: 20 },
  );
  client.setQueryData(['one', 'my-questions', 'count'], { needs_answer_count: 4 }, { updatedAt: 10 });
  try {
    const html = renderToStaticMarkup(
      <QueryClientProvider client={client}>
        <WorkspaceContext.Provider value={{ session: { api: {} }, key: ['one'] } as never}>
          <QuestionCount />
        </WorkspaceContext.Provider>
      </QueryClientProvider>,
    );
    expect(html).toContain('7 questions');
    expect(client.getQueryData(['one', 'my-questions'])).toBeUndefined();
  } finally {
    client.clear();
  }
});
