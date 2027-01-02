import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter } from 'react-router';
import { expect, it, vi } from 'vitest';
import { expectEnabledRetry } from './retry-button.test-support';
import { ApiError } from './api';
import { BrowserActionMemory } from './browser-actions';
import { AskAboutThis } from './page-questions';
import type { PageQuestion, PageQuestions } from './types';
import { WorkspaceContext } from './workspace';

const question = (id: string, state: PageQuestion['state'], extra: Partial<PageQuestion> = {}): PageQuestion => ({
  id,
  question: `Question ${id}?`,
  state,
  created_at: '2026-12-22T01:00:00Z',
  replies: [],
  ...extra,
});
const holder: PageQuestions['to'] = { kind: 'holder', worker_name: 'Scout' };
function render(
  items: PageQuestions['items'],
  { writes = true, actions = new BrowserActionMemory(), page = 'job' as 'job' | 'pull', to = holder } = {},
) {
  const client = new QueryClient();
  client.setQueryData(['k', 'page-questions', page, '12'], { project_id: 'p', to, items, truncated: false });
  const session = {
    api: { browserCapabilities: { allow_writes: writes } },
    project: { id: 'p' },
    actions,
    controller: new AbortController(),
  };
  return renderToStaticMarkup(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <WorkspaceContext.Provider value={{ session, key: ['k'], home: '/projects/p', fail: vi.fn() } as never}>
          <AskAboutThis page={page} pageId="12" />
        </WorkspaceContext.Provider>
      </QueryClientProvider>
    </MemoryRouter>,
  );
}
const reply = (extra = {}) => ({
  id: 'm2',
  worker_id: 'w',
  worker_name: 'Scout',
  body: 'It **waits** for <img src=x> CI.',
  created_at: '2026-12-22T01:05:00Z',
  ...extra,
});

it('shows only the button until somebody writes', () => {
  const html = render([]);
  expect(html).toContain('Message the agent');
  expect(html).not.toContain('<textarea');
  expect(render([], { page: 'pull' })).toContain('Ask about this');
  expect(render([], { writes: false })).not.toContain('<button');
});

it('goes on with your own conversation and says who gets the message', () => {
  const items = [
    {
      conversation_id: 'c',
      user_name: 'Sam',
      mine: true,
      questions: [question('one', 'answered', { replies: [reply()] })],
    },
  ];
  const html = render(items);
  expect(html).toContain('<strong>You</strong>');
  expect(html).toContain('Scout');
  expect(html).toContain('<strong>waits</strong>');
  expect(html).not.toContain('<img');
  expect(html).toContain('<textarea');
  expect(html).toContain('Goes to Scout, who has this job. Visible to everyone who can read this project.');
  expect(html).not.toContain('Mark as read');
  expect(html).not.toContain('Message the agent');
  expect(render(items, { to: { kind: 'next_holder' } })).toContain('Whoever takes it next gets your message.');
  expect(render(items, { to: { kind: 'coordinator', worker_name: 'Overseer' } })).toContain(
    'This job is finished, so it goes to Overseer, the project’s coordinator.',
  );
  expect(render(items, { to: { kind: 'nobody' } })).toContain('This project has no coordinator to answer.');
});

it('marks what is new, what waits and what was closed', () => {
  const own = (...questions: PageQuestion[]) => [{ conversation_id: 'c', user_name: 'Sam', mine: true, questions }];
  const unread = render(own(question('one', 'answered', { replies: [reply({ unread: true })] })));
  expect(unread).toContain('New reply');
  expect(unread).toContain('Mark as read');
  expect(render(own(question('one', 'open')))).toContain('Waiting for the agent');
  expect(render(own(question('one', 'open', { waiting: true })))).toContain('Saved for whoever takes this job next');
  expect(render(own(question('one', 'closed', { close_reason: 'CI has passed.' })))).toContain('CI has passed.');
});

it('says when a reply came from an agent that no longer has the job', () => {
  const card = (late: boolean) =>
    render([
      {
        conversation_id: 'c',
        user_name: 'Sam',
        mine: true,
        questions: [question('one', 'open', { replies: [reply({ late })] })],
      },
    ]);
  expect(card(true)).toContain('Scout no longer has this job');
  expect(card(false)).not.toContain('no longer has this job');
});

it('shows someone else’s conversation without a way to write in it', () => {
  const html = render([{ conversation_id: 'c', user_name: 'Kim', questions: [question('one', 'answered')] }]);
  expect(html).toContain('Messages from Kim');
  expect(html).toContain('<strong>Kim</strong>');
  expect(html).toContain('Message the agent');
  expect(html).not.toContain('<textarea');
});

it('keeps an unconfirmed message on screen for an exact retry', async () => {
  const actions = new BrowserActionMemory(() => 'key_one');
  const input = { page: 'job', pageId: '12', question: 'Did this arrive?', conversationId: '' };
  await actions
    .run(
      JSON.stringify(['ask', 'job', '12', '']),
      input,
      () => Promise.reject(new ApiError('connection_failed', 'lost', 0, true)),
      new AbortController().signal,
    )
    .catch(() => {});
  const html = render([], { actions });
  expect(html).toContain('Did this arrive?');
  expectEnabledRetry(html);
});

it('keeps an unconfirmed first message on screen once its conversation shows up', async () => {
  const actions = new BrowserActionMemory(() => 'key_one');
  await actions
    .run(
      JSON.stringify(['ask', 'job', '12', '']),
      { page: 'job', pageId: '12', question: 'Did this arrive?', conversationId: '' },
      () => Promise.reject(new ApiError('connection_failed', 'lost', 0, true)),
      new AbortController().signal,
    )
    .catch(() => {});
  const items = [{ conversation_id: 'c', user_name: 'Sam', mine: true, questions: [question('one', 'open')] }];
  const html = render(items, { actions });
  expect(html).toContain('Question one?');
  expect(html).toContain('Did this arrive?');
  expectEnabledRetry(html);
  // With nothing left to confirm, writing goes on in the conversation.
  expect(render(items)).not.toContain('Did this arrive?');
});
