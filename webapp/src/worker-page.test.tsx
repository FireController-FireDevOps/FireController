import { afterEach, describe, expect, it, vi } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter, Route, Routes } from 'react-router';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { Inbox, inboxWorkerSelector } from './App';
import { BrowserActionMemory } from './browser-actions';
import type { InboxItem, Message, WorkerInbox } from './types';
import { findWorkers, inOrder } from './worker-inboxes';
import { WorkerChooser } from './worker-list';
import { WorkerPage } from './worker-page';
import { WorkspaceContext, type Session } from './workspace';

const at = '2026-12-24T00:00:00Z';
const home = '/projects/project_one';
const key = ['fc', 'session', 'instance_one', 'project_one', ''];
const person = (worker_id: string, name: string, extra: Partial<WorkerInbox> = {}): WorkerInbox => ({
  worker_id,
  name,
  roles: [],
  questions: 0,
  messages: 0,
  notices: 0,
  active_jobs: 0,
  ...extra,
});
const workers = [
  person('worker_builder', 'Builder <one>', {
    questions: 1,
    messages: 1,
    notices: 12,
    active_jobs: 2,
    jobs_moved_at: at,
  }),
  person('worker_lead', 'Night Coordinator', { roles: ['coordinator'] }),
  person('worker_painter', 'Painter', { roles: ['design-lead'], notices: 3 }),
  person('worker_old', 'Old hand', { retired: true }),
];
const message = (id: string, extra: Partial<Message> = {}): Message => ({
  kind: 'report',
  id: `message_${id}`,
  conversation_id: `conversation_${id}`,
  sender_worker_id: 'worker_painter',
  recipient_worker_id: 'worker_builder',
  body: 'Words',
  created_at: at,
  ...extra,
});
const listed = (preview: string, value: Message, flags = { seen: false, acknowledged: false }): InboxItem => {
  const { body: _, ...rest } = value;
  return { ...rest, preview, preview_truncated: false, ...flags };
};
type Lists = { questions?: InboxItem[]; messages?: InboxItem[]; handled?: InboxItem[]; thread?: Message[] };

function render(path: string, lists: Lists = {}, writes = true) {
  const client = new QueryClient();
  const page = (items: InboxItem[] = []) => ({ items, has_more: false });
  client.setQueryData([...key, 'worker-inboxes'], {
    project_id: 'project_one',
    people_id: 'worker_people',
    items: workers,
  });
  const inbox = [...key, 'inbox', 'worker_builder'];
  client.setQueryData(
    [...inbox, { from: 'workers', kind: 'question', unacknowledged: true }, ''],
    page(lists.questions),
  );
  client.setQueryData([...inbox, { from: 'workers', kind: 'report', unacknowledged: true }, ''], page(lists.messages));
  client.setQueryData([...inbox, { from: 'workers', handled: true }, ''], page(lists.handled));
  if (lists.thread)
    client.setQueryData([...key, 'thread', lists.thread[0].conversation_id, ''], {
      conversation_id: lists.thread[0].conversation_id,
      root_message_id: lists.thread[0].id,
      items: lists.thread,
      has_more: false,
    });
  const session = {
    project: { id: 'project_one' },
    controller: new AbortController(),
    projectController: new AbortController(),
    api: { browserCapabilities: { allow_writes: writes, can_edit_presentation: false } },
    actions: new BrowserActionMemory(),
  } as unknown as Session;
  try {
    return renderToStaticMarkup(
      <MemoryRouter initialEntries={[home + path]}>
        <QueryClientProvider client={client}>
          <WorkspaceContext.Provider value={{ session, key, home, fail: vi.fn() }}>
            <Routes>
              <Route path="/projects/:projectId/workers" element={<WorkerChooser />} />
              <Route path="/projects/:projectId/workers/:workerId" element={<WorkerPage />} />
              <Route path="/projects/:projectId/inbox" element={<Inbox />} />
            </Routes>
          </WorkspaceContext.Provider>
        </QueryClientProvider>
      </MemoryRouter>,
    );
  } finally {
    client.clear();
  }
}
afterEach(() => vi.useRealTimers());

describe('finding a worker', () => {
  const names = (typed: string) => findWorkers(workers, typed).map((worker) => worker.name);
  it('matches any part of a name or role, the best match first', () => {
    expect(names('')).toHaveLength(4);
    expect(names('COORD')).toEqual(['Night Coordinator']);
    expect(names('design lead')).toEqual(['Painter']);
    expect(names('ight coord')).toEqual(['Night Coordinator']);
    // A name that starts with it comes before one that only holds it.
    expect(names('o')).toEqual(['Old hand', 'Builder <one>', 'Night Coordinator']);
    expect(names('zebra')).toEqual([]);
  });
  it('keeps the order it opened with while counts change, with new workers last', () => {
    const opened = workers.map((worker) => worker.worker_id);
    const later = [person('worker_new', 'New'), ...[...workers].reverse()];
    expect(inOrder(later, opened).map((worker) => worker.worker_id)).toEqual([...opened, 'worker_new']);
    const arrivals = [later[0], person('worker_another', 'Another')];
    expect(inOrder([...arrivals, workers[1], workers[0]], [...opened, opened[0]])).toEqual([
      workers[0],
      workers[1],
      ...arrivals,
    ]);
  });
  it('lists every worker with what waits, notices quietest, retired ones folded', () => {
    const html = render('/workers');
    expect(html).toContain(`href="${home}/workers/worker_builder"`);
    expect(html).toContain('Builder &lt;one&gt;');
    expect(html).toContain('<span class="worker-count-question">1 question</span>');
    expect(html).toContain('<span class="worker-count-notice">12 notices</span>');
    expect(html).toContain('design lead');
    expect(html).not.toMatch(/>0 /u);
    expect(html.indexOf('Retired workers')).toBeLessThan(html.indexOf('Old hand'));
  });
});

describe("a worker's page", () => {
  const question = message('question', { kind: 'question', question_state: 'open' });
  it('shows questions, then messages, then what was handled, and nothing that clears them', () => {
    const html = render('/workers/worker_builder', {
      questions: [listed('Which colour? <b>', question)],
      messages: [listed('All painted', message('report'))],
      handled: [listed('Long ago', message('old'), { seen: true, acknowledged: true })],
    });
    const place = [
      'Waiting</h3>',
      'Which colour? &lt;b&gt;',
      'All painted',
      '12 automatic notices',
      'Handled, newest first',
      'Long ago',
    ].map((text) => html.indexOf(text));
    expect(place.every((position) => position >= 0)).toBe(true);
    expect([...place].sort((a, b) => a - b)).toEqual(place);
    expect(html).toContain(`href="${home}/workers/worker_painter"`);
    expect(html).toContain(`href="${home}/workers/worker_builder?conversation=conversation_question"`);
    expect(html).toContain('2 active jobs</a>, last moved');
    expect(html).not.toMatch(/Mark seen|>Acknowledge</u);
  });
  it('keeps the section when switching, and says when a worker is unknown', () => {
    expect(render('/workers/worker_nobody')).toContain('This worker isn’t in this project');
    const html = render('/workers/worker_builder?section=jobs');
    expect(html).toContain(`aria-current="page" href="${home}/workers/worker_builder?section=jobs"`);
  });
  it('names who a person’s message is from, and shows when it was sent', () => {
    vi.useFakeTimers({ now: Date.parse(at) + 3 * 3600000 });
    const html = render('/workers/worker_builder', {
      messages: [listed('Hello', message('person', { sender_worker_id: 'worker_people' }))],
    });
    expect(html).toContain('Someone on the website');
    expect(html).not.toContain('worker_people');
    expect(html).toContain('3h 0m ago</time>');
  });
  it('shows a conversation with safe text, whose inbox it is and the way back', () => {
    const thread = [
      { ...question, body: '**Which** colour? <script>x()</script>' },
      message('reply', {
        conversation_id: question.conversation_id,
        sender_worker_id: 'worker_builder',
        recipient_worker_id: 'worker_people',
      }),
    ];
    const html = render('/workers/worker_builder?conversation=conversation_question', { thread });
    expect(html).toContain('← Builder &lt;one&gt;’s inbox');
    expect(html).toContain('<strong>Which</strong>');
    expect(html).not.toContain('<script');
    expect(html).toContain('to Someone on the website');
    expect(html).toContain('Reply as Builder &lt;one&gt;');
    expect(render('/workers/worker_builder?conversation=conversation_question', { thread }, false)).not.toContain(
      'Reply as',
    );
  });
  it('explains closed questions, imported history and messages passed on at retirement', () => {
    const html = render('/workers/worker_builder', {
      handled: [
        listed(
          'Closed',
          message('closed', { kind: 'question', question_state: 'closed', close_reason: 'Superseded by <later work>' }),
        ),
        listed('Imported', message('imported', { historical_import: true })),
        listed(
          'Passed',
          message('passed', {
            forwarded_on_retirement: {
              from_worker_id: 'worker_old',
              actor_worker_id: 'worker_lead',
              actor_id: 'principal_one',
            },
          }),
        ),
      ],
    });
    expect(html).toContain('Question, closed: Superseded by &lt;later work&gt;');
    expect(html).toContain('Imported history');
    expect(html).toMatch(/Passed on when <a href="[^"]+worker_old"[^>]*>Old hand<\/a> was retired/u);
  });
});

describe("the person's own inbox", () => {
  it('points to the workers’ inboxes and takes older worker links to their page', () => {
    expect(render('/inbox')).toContain(`<a href="${home}/workers" data-discover="true">Workers’ inboxes</a>`);
    expect(render('/inbox?worker_id=../other')).toContain('This link doesn’t name a worker');
    expect(render('/inbox?worker_id=worker_builder')).not.toContain('Workers’ inboxes');
    expect(inboxWorkerSelector(new URLSearchParams())).toBe('');
    expect(inboxWorkerSelector(new URLSearchParams('worker_id=worker_target'))).toBe('worker_target');
    for (const query of ['worker_id=', 'worker_id=../other', 'worker_id=one&worker_id=two'])
      expect(inboxWorkerSelector(new URLSearchParams(query))).toBeUndefined();
  });
});
