import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import type { ReactNode } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter } from 'react-router';
import { expect, it, vi } from 'vitest';
import { ApiError } from './api';
import { BrowserActionMemory } from './browser-actions';
import { JobQuestions, QuestionCount, UserInbox } from './job-questions';
import type { MyQuestion, MyQuestions } from './types';
import { WorkspaceContext } from './workspace';

const question = (extra: Partial<MyQuestion> = {}): MyQuestion => ({
  id: 'question_one',
  job_id: 'job_one',
  worker_id: 'worker_one',
  worker_name: 'Scout',
  user_name: 'Sam',
  question: 'Which colour?',
  detail: '',
  options: ['Red', 'Blue'],
  recommended: 'Blue',
  held_step: '',
  blocker_id: 'blocker_one',
  state: 'open',
  withdraw_reason: '',
  revision: 1,
  created_at: '2026-12-22T01:00:00Z',
  updated_at: '2026-12-22T01:00:00Z',
  replies: [],
  earlier_replies: 0,
  project_id: 'p',
  project_handle: 'main',
  project_name: 'Main project',
  job_title: 'Paint the shed',
  job_status: 'blocked',
  ...extra,
});
const sam = { id: 'user_sam', name: 'Sam' };
const mine = (extra: Partial<MyQuestions> = {}): MyQuestions => ({
  user: sam,
  project_user: sam,
  needs_answer: [],
  waiting_for_agent: [],
  closed: [],
  elsewhere: 0,
  ...extra,
});
function render(
  node: ReactNode,
  value: MyQuestions | undefined,
  { writes = true, manager = true, actions = new BrowserActionMemory() } = {},
) {
  const client = new QueryClient();
  if (value) client.setQueryData(['k', 'my-questions'], value);
  const session = {
    api: { browserCapabilities: { allow_writes: writes, can_edit_presentation: manager } },
    project: { id: 'p' },
    actions,
    controller: new AbortController(),
  };
  return renderToStaticMarkup(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <WorkspaceContext.Provider value={{ session, key: ['k'], home: '/projects/p', fail: vi.fn() } as never}>
          {node}
        </WorkspaceContext.Provider>
      </QueryClientProvider>
    </MemoryRouter>,
  );
}

it('counts only questions that need the user', () => {
  expect(render(<QuestionCount />, mine({ waiting_for_agent: [question({ state: 'replied' })] }))).toBe('');
  expect(render(<QuestionCount />, mine({ needs_answer: [question()] }))).toContain('1 question needs your answer');
});

it('leads each question with what it holds up and the job it is about', () => {
  const html = render(
    <UserInbox />,
    mine({
      needs_answer: [
        question(),
        question({
          id: 'question_two',
          held_step: 'Order the paint',
          project_id: 'q',
          project_handle: 'other',
          project_name: 'Other project',
        }),
      ],
    }),
  );
  expect(html).toContain('Whole job held up');
  expect(html).toContain('One step held up: Order the paint');
  expect(html).toContain('href="/projects/main/jobs/job_one"');
  expect(html).toContain('href="/projects/other/jobs/job_one"');
  expect(html).toContain('Other project');
  expect(html).not.toContain('Main project');
  expect(html).toContain('<button type="button" class="primary">Blue</button>');
  expect(html).toContain('<button type="button">Red</button>');
  expect(html).toContain('Scout recommends “Blue”');
});

it('says plainly when an answer has reached nobody yet', () => {
  const reply = {
    writer: 'user' as const,
    name: 'Sam',
    body: 'Blue',
    created_at: '2026-12-22T01:05:00Z',
    delivered: false,
  };
  const html = render(<UserInbox />, mine({ waiting_for_agent: [question({ state: 'answered', replies: [reply] })] }));
  expect(html).toContain('Saved for whoever takes this job next');
  expect(html).toContain('<strong>You</strong>');
  expect(html).toContain('Nothing needs your answer.');
  expect(html).not.toContain('<textarea');
});

it('lets only the person asked answer from the job page', () => {
  const job = { id: 'job_one', questions: [question(), question({ id: 'question_old', state: 'answered' })] };
  const own = render(<JobQuestions job={job} />, mine({ needs_answer: [question()] }));
  expect(own).toContain('<textarea');
  expect(own).toContain('1 settled question<');
  const other = render(<JobQuestions job={job} />, mine());
  expect(other).toContain('This question is for Sam.');
  expect(other).not.toContain('<textarea');
  const unknown = render(<JobQuestions job={job} />, undefined);
  expect(unknown).toContain('Which colour?');
  expect(unknown).not.toContain('This question is for Sam.');
  expect(render(<JobQuestions job={job} />, mine({ needs_answer: [question()] }), { writes: false })).not.toContain(
    '<textarea',
  );
  expect(render(<JobQuestions job={{ id: 'job_two' }} />, mine())).toBe('');
});

it('offers set-up that fits who is signed in', () => {
  const nobody = mine({ user: null, project_user: null });
  expect(render(<UserInbox />, nobody)).toContain('Your name, as agents should see it');
  expect(render(<UserInbox />, nobody, { manager: false })).toContain('A manager of this project can set this.');
  expect(render(<UserInbox />, mine({ user: null }))).toContain('I’m Sam');
  expect(render(<UserInbox />, mine({ user: { id: 'user_kim', name: 'Kim' } }))).toContain('Send them to me');
  expect(render(<UserInbox />, mine())).not.toContain('Who answers questions');
});

it('keeps an unconfirmed answer on screen for an exact retry', async () => {
  const actions = new BrowserActionMemory(() => 'key_one');
  await actions
    .run(
      JSON.stringify(['question', 'question_one']),
      { projectId: 'p', questionId: 'question_one', expectedRevision: 1, reply: 'Green, please' },
      () => Promise.reject(new ApiError('connection_failed', 'lost', 0, true)),
      new AbortController().signal,
    )
    .catch(() => {});
  const html = render(<UserInbox />, mine({ needs_answer: [question()] }), { actions });
  expect(html).toContain('Green, please');
  expect(html).toContain('Retry exact send');
  // The answer may have been saved, so the question can show as settled already.
  const settled = question({ state: 'answered' });
  for (const node of [<UserInbox />, <JobQuestions job={{ id: 'job_one', questions: [settled] }} />]) {
    const after = render(node, mine({ closed: [settled] }), { actions });
    expect(after).toContain('Retry exact send');
    expect(after).toContain('<details open="">');
    expect(after).not.toContain('<textarea');
  }
});

it('says when questions wait in projects this sign-in does not list', () => {
  const html = render(<UserInbox />, mine({ elsewhere: 2 }));
  expect(html).toContain('2 more questions need your answer');
  expect(html).not.toContain('Nothing needs your answer.');
});
