import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter } from 'react-router';
import { expect, it, vi } from 'vitest';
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
function render(items: PageQuestions['items'], allow_writes = true, actions = new BrowserActionMemory()) {
  const client = new QueryClient();
  client.setQueryData(['k', 'page-questions', 'pull', '12'], { project_id: 'p', items, truncated: false });
  const session = {
    api: { browserCapabilities: { allow_writes } },
    actions,
    controller: new AbortController(),
  };
  return renderToStaticMarkup(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <WorkspaceContext.Provider value={{ session, key: ['k'], home: '/projects/p', fail: vi.fn() } as never}>
          <AskAboutThis page="pull" pageId="12" />
        </WorkspaceContext.Provider>
      </QueryClientProvider>
    </MemoryRouter>,
  );
}

it('shows only the button until somebody asks', () => {
  const html = render([]);
  expect(html).toContain('Ask about this');
  expect(html).not.toContain('<textarea');
  expect(html).not.toContain('Questions');
  expect(render([], false)).toBe('');
});

it('shows replies and offers a follow-up only after the last question is settled', () => {
  const reply = {
    id: 'm2',
    worker_id: 'w',
    worker_name: 'Coordinator',
    body: 'It **waits** for <img src=x> CI.',
    created_at: '2026-12-22T01:05:00Z',
  };
  const answered = render([{ conversation_id: 'c', questions: [question('one', 'answered', { replies: [reply] })] }]);
  expect(answered).toContain('Question one?');
  expect(answered).toContain('Coordinator');
  expect(answered).toContain('<strong>waits</strong>');
  expect(answered).not.toContain('<img');
  expect(answered).toContain('>Reply</button>');
  const open = render([
    { conversation_id: 'c', questions: [question('one', 'answered', { replies: [reply] }), question('two', 'open')] },
  ]);
  expect(open).toContain('>Open</span>');
  expect(open).not.toContain('>Reply</button>');
  expect(
    render([{ conversation_id: 'c', questions: [question('one', 'closed', { close_reason: 'CI has passed.' })] }]),
  ).toContain('CI has passed.');
});

it('keeps an unconfirmed question on screen for an exact retry', async () => {
  const actions = new BrowserActionMemory(() => 'key_one');
  const input = { page: 'pull', pageId: '12', question: 'Did this arrive?', conversationId: '' };
  await actions
    .run(
      JSON.stringify(['ask', 'pull', '12', '']),
      input,
      () => Promise.reject(new ApiError('connection_failed', 'lost', 0, true)),
      new AbortController().signal,
    )
    .catch(() => {});
  const html = render([], true, actions);
  expect(html).toContain('Did this arrive?');
  expect(html).toContain('Retry exact send');
});
