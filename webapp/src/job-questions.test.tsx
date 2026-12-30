import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import type { ReactNode } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter } from 'react-router';
import { expect, it, vi } from 'vitest';
import { AnswerSent, withAnswered } from './answered-questions';
import { ApiError } from './api';
import { BrowserActionMemory } from './browser-actions';
import { JobFiles } from './job-files';
import { JobQuestions, QuestionCount, UserInbox } from './job-questions';
import type { JobFile, MyQuestion, MyQuestions } from './types';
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
  needs_name: false,
  needs_answer: [],
  waiting_for_agent: [],
  closed: [],
  agent_problems: [],
  replies: [],
  replies_more: false,
  needs_answer_count: extra.needs_answer?.length ?? 0,
  ...extra,
});
function render(
  node: ReactNode,
  value: MyQuestions | undefined,
  { writes = true, actions = new BrowserActionMemory() } = {},
) {
  const client = new QueryClient();
  if (value) client.setQueryData(['k', 'my-questions'], value);
  const session = {
    api: {
      browserCapabilities: { allow_writes: writes },
      jobFileUrl: (project: string, file: JobFile) => `/view/${project}/${file.id}`,
    },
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
  expect(html).toContain('The whole job is waiting for this');
  expect(html).toContain('Needed before: Order the paint');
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
    user_id: 'user_sam',
    name: 'Sam',
    body: 'Blue',
    created_at: '2026-12-22T01:05:00Z',
    delivered: false,
  };
  const html = render(<UserInbox />, mine({ waiting_for_agent: [question({ state: 'answered', replies: [reply] })] }));
  expect(html).toContain('Saved for whoever takes this job next');
  expect(html).toContain('<strong>You</strong>');
  expect(html).toContain('>Nothing needs your answer<');
  expect(html).not.toContain('<textarea');
});

it('names who really answered, also after the question went to someone else', () => {
  const said = (user_id: string, name: string, body: string) => ({
    writer: 'user' as const,
    user_id,
    name,
    body,
    created_at: '2026-12-22T01:05:00Z',
    delivered: true,
  });
  const moved = question({
    user_name: 'Sam',
    replies: [said('user_kim', 'Kim', 'Green'), said('user_sam', 'Sam', 'Blue')],
  });
  const inbox = render(<UserInbox />, mine({ needs_answer: [moved] }));
  const page = render(
    <JobQuestions job={{ id: 'job_one', questions: [moved] }} />,
    mine({ user: { id: 'user_kim', name: 'Kim' } }),
  );
  expect(inbox).toMatch(/<strong>Kim<.*Green.*<strong>You<.*Blue/s);
  expect(page).toMatch(/<strong>You<.*Green.*<strong>Sam<.*Blue/s);
  // Kim's old name went to Sam, before this page read it again.
  const renamed = mine({ needs_answer: [question({ replies: [said('user_kim', 'Sam', 'Green')] })] });
  expect(render(<UserInbox />, renamed)).not.toContain('<strong>You</strong>');
});

it('says where a reply from the inbox goes before it is sent', () => {
  const value = {
    project_id: 'q',
    project_handle: 'other',
    project_name: 'Other project',
    page: 'job' as const,
    page_id: 'job_one',
    job_title: 'Paint the shed',
    conversation_id: 'c',
    to: { kind: 'holder' as const, worker_name: 'Painter' },
    questions: [
      {
        id: 'm1',
        question: 'Green?',
        state: 'answered' as const,
        created_at: '2026-12-22T01:00:00Z',
        replies: [
          {
            id: 'm2',
            worker_id: 'w',
            worker_name: 'Scout',
            body: 'Yes.',
            created_at: '2026-12-22T01:05:00Z',
            unread: true,
          },
        ],
      },
    ],
  };
  const actions = new BrowserActionMemory(() => 'key_one');
  void actions
    .run(
      JSON.stringify(['ask', 'job', 'job_one', 'c']),
      { page: 'job', pageId: 'job_one', question: 'Go on', conversationId: 'c' },
      () => Promise.reject(new ApiError('connection_failed', 'lost', 0, true)),
      new AbortController().signal,
    )
    .catch(() => {});
  const html = render(<UserInbox />, mine({ replies: [value] }), { actions });
  expect(html).toContain('Goes to Painter, who has this job. Visible to everyone who can read this project.');
  expect(html).toContain('Mark as read');
});

it('lets only the person asked answer from the job page', () => {
  const job = { id: 'job_one', questions: [question(), question({ id: 'question_old', state: 'answered' })] };
  const own = render(<JobQuestions job={job} />, mine({ needs_answer: [question()] }));
  expect(own).toContain('<textarea');
  expect(own).toContain('For you');
  expect(own).toContain('1 settled question<');
  const other = render(<JobQuestions job={job} />, mine());
  expect(other).toContain('For Sam');
  expect(other).not.toContain('<textarea');
  const unknown = render(<JobQuestions job={job} />, undefined);
  expect(unknown).toContain('Which colour?');
  expect(unknown).not.toContain('For Sam');
  expect(render(<JobQuestions job={job} />, mine({ needs_answer: [question()] }), { writes: false })).not.toContain(
    '<textarea',
  );
  expect(render(<JobQuestions job={{ id: 'job_two' }} />, mine())).toBe('');
});

it('shows the name agents see, with nothing to set up first', () => {
  const html = render(<UserInbox />, mine());
  expect(html).toContain('Signed in as <strong>Sam</strong>');
  expect(html).toContain('Change name');
  expect(html).not.toContain('<input');
  expect(render(<UserInbox />, mine(), { writes: false })).not.toContain('Change name');
});

it('asks once what to call someone, and never shows the name they started with', () => {
  for (const value of [
    mine({ user: null, needs_name: true }),
    mine({ user: { ...sam, name: 'User 1' }, needs_name: true }),
  ]) {
    const html = render(<UserInbox />, { ...value, needs_answer: [question({ user_name: '' })] });
    expect(html).toContain('What should agents call you?');
    expect(html).toMatch(/<input[^>]* value=""/);
    expect(html).not.toContain('User 1');
    expect(html).not.toContain('Cancel');
    // Someone new can still answer what is for everyone.
    expect(html).toContain('<textarea');
  }
  const reader = render(<UserInbox />, mine({ user: null, needs_name: true }), { writes: false });
  expect(reader).not.toContain('<input');
  expect(reader).toContain('This login can only look');
});

it('says when a question is for everyone, until someone answers it', () => {
  const shared = question({ user_name: '' });
  expect(render(<UserInbox />, mine({ needs_answer: [shared] }))).toContain('For everyone on the project');
  const taken = question({ state: 'replied' });
  const html = render(<JobQuestions job={{ id: 'job_one', questions: [taken] }} />, mine());
  expect(html).toContain('For Sam');
  expect(html).not.toContain('For everyone on the project');
});

it('confirms an answer where the question was, until the agent asks again', () => {
  const [first, second, third] = ['question_1', 'question_2', 'question_3'].map((id) => question({ id }));
  const receipt = {
    id: 'question_2',
    job_id: 'job_one',
    revision: 2,
    state: 'answered',
    outcome: 'delivered',
  } as const;
  const sent = {
    question: second!,
    receipt: { ...receipt, sent_to: 'Builder' },
    answer: 'Red',
    at: '2026-12-24T01:00:00Z',
    index: 1,
  };
  // The list can be read again before or after the answer is in it.
  for (const waiting of [
    [first!, second!, third!],
    [first!, third!],
  ])
    expect(withAnswered(waiting, [sent])).toEqual([first, sent, third]);
  const again = { ...second!, revision: 3 };
  expect(withAnswered([first!, again], [sent])).toEqual([first, again]);

  const html = render(<AnswerSent item={sent} later="Earlier questions" />, mine());
  for (const text of ['Sent to Builder', 'Which colour?', 'You answered', 'Red', 'Earlier questions'])
    expect(html).toContain(text);
  const nobody = { ...sent, receipt: { ...receipt, outcome: 'waiting_for_assignee' as const } };
  expect(render(<AnswerSent item={nobody} later="Earlier questions" />, mine())).toContain(
    'Saved for whoever takes this job next',
  );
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
  expect(html).toContain('Try again');
  // The answer may have been saved, so the question can show as settled already.
  const settled = question({ state: 'answered' });
  for (const node of [<UserInbox />, <JobQuestions job={{ id: 'job_one', questions: [settled] }} />]) {
    const after = render(node, mine({ closed: [settled] }), { actions });
    expect(after).toContain('Try again');
    expect(after).toContain('<details open="">');
    expect(after).not.toContain('<textarea');
  }
});

it('lists agents that could not be reached or did not answer, without counting them', () => {
  const problem = {
    project_id: 'q',
    project_handle: 'other',
    project_name: 'Other project',
    job_id: 'job_two',
    job_title: 'Mend the gate',
    worker_id: 'worker_scout',
    worker_name: 'Scout',
    reason: 'unreachable' as const,
    last_moved_at: '2026-12-22T01:00:00Z',
  };
  const value = mine({ agent_problems: [problem, { ...problem, job_id: 'job_three', reason: 'no_answer' }] });
  const html = render(<UserInbox />, value);
  expect(html).toContain('Agents not answering');
  expect(html).not.toContain('Replies to you');
  expect(html).toContain('FireController couldn’t reach Scout');
  expect(html).toContain('No answer from Scout');
  expect(html).toContain('href="/projects/other/jobs/job_two"');
  expect(render(<QuestionCount />, value)).toBe('');
});

it('counts every question, also past the ones it lists', () => {
  const value = mine({ needs_answer: [question()], needs_answer_count: 140 });
  expect(render(<QuestionCount />, value)).toContain('140 questions need your answer');
  expect(render(<UserInbox />, value)).toContain('Showing the oldest 1.');
});

it('lists a new reply under its job, with a way to answer and a way to clear it', () => {
  const replies: MyQuestions['replies'] = [
    {
      project_id: 'q',
      project_handle: 'other',
      project_name: 'Other project',
      page: 'job',
      page_id: 'job_two',
      job_title: 'Order the paint',
      conversation_id: 'conversation_one',
      to: { kind: 'holder', worker_name: 'Scout' },
      questions: [
        {
          id: 'message_one',
          question: 'How much is left?',
          state: 'answered',
          created_at: '2026-12-22T01:00:00Z',
          replies: [
            {
              id: 'message_two',
              worker_id: 'worker_one',
              worker_name: 'Scout',
              body: 'Two **tins**.',
              created_at: '2026-12-22T01:05:00Z',
              unread: true,
            },
          ],
        },
      ],
    },
  ];
  const html = render(<UserInbox />, mine({ replies }));
  expect(html).toContain('Replies to you');
  expect(html).toContain('New reply');
  expect(html).toContain('href="/projects/other/jobs/job_two"');
  expect(html).toContain('Other project');
  expect(html).toContain('<strong>You</strong>');
  expect(html).toContain('Two <strong>tins</strong>.');
  expect(html).toContain('>Reply</button>');
  expect(html).toContain('>Mark as read</button>');
  // The number on the tab means only questions.
  expect(render(<QuestionCount />, mine({ replies }))).toBe('');
  const readOnly = render(<UserInbox />, mine({ replies }), { writes: false });
  expect(readOnly).toContain('New reply');
  expect(readOnly).not.toContain('>Mark as read</button>');
});

it('shows what an agent made with its question, and the rest on the job', () => {
  const file = (id: string, extra: Partial<JobFile> = {}): JobFile => ({
    id,
    job_id: 'job_one',
    question_id: '',
    kind: 'picture',
    caption: `Caption of ${id}`,
    width: 390,
    height: 844,
    size: 9,
    created_at: '2026-12-22T01:00:00Z',
    ...extra,
  });
  const files = [
    file('asked', { question_id: 'question_one' }),
    file('page', { question_id: 'question_one', kind: 'page' }),
    file('loose'),
    file('older', { question_id: 'question_gone' }),
  ];
  const inbox = render(<UserInbox />, mine({ needs_answer: [question({ project_id: 'q' })], files }));
  expect(inbox).toContain('src="/view/q/asked"');
  expect(inbox).toMatch(/<iframe src="\/view\/q\/page"[^>]* sandbox=""/u);
  expect(inbox.indexOf('Caption of page')).toBeLessThan(inbox.indexOf('>Blue</button>'));
  expect(inbox).not.toContain('loose');
  const job = { id: 'job_one', questions: [question()], files };
  expect(render(<JobQuestions job={job} />, mine())).toContain('Caption of asked');
  const rest = render(<JobFiles job={job} />, mine());
  expect(rest).toContain('Caption of loose');
  expect(rest).toContain('Caption of older');
  expect(rest).not.toContain('Caption of asked');
  // They open in the one popup the scheduling editors use.
  expect(rest).toContain('<div class="review-scheduling-editor job-file-popup" popover="manual" role="dialog"');
  expect(render(<JobFiles job={{ ...job, files: [] }} />, mine())).toBe('');
});

it('shows a fresh Codex wait for the answering worker even in another project and clears it on expiry', () => {
  const now = Math.floor(Date.now() / 1000);
  const page = (until: number) =>
    render(
      <UserInbox />,
      mine({
        needs_answer: [question({ project_id: 'q', project_handle: 'other', hold_until: until, expected: now + 7200 })],
      }),
    );
  expect(page(now + 120)).toContain('Expected back');
  expect(page(now + 120)).toContain('Your message waits in the inbox');
  expect(page(now - 1)).not.toContain('out of usage');
});

it('reads a follow-up in order and names the next speaker on both pages', () => {
  const common = { created_at: '2026-12-22T01:05:00Z', delivered: true };
  const q = question({
    replies: [
      { ...common, writer: 'user', user_id: sam.id, name: sam.name, body: 'How dark?' },
      { ...common, writer: 'worker', name: 'Scout', body: 'Navy. Which one?' },
    ],
  });
  for (const node of [<UserInbox />, <JobQuestions job={{ id: q.job_id, questions: [q] }} />]) {
    const html = render(node, mine({ needs_answer: [q] }));
    expect(html).toMatch(/Your turn.*Agent asked.*Which colour.*You.*wrote.*How dark.*Agent replied.*Navy/s);
  }
  expect(render(<JobQuestions job={{ id: q.job_id, questions: [q] }} />, mine())).not.toContain('Your turn');
});

it('keeps the original pictures and options on a receipt, without offering a second send', () => {
  const q = question();
  const files: JobFile[] = ['question_one', 'other'].map((id) => ({
    id,
    job_id: q.job_id,
    question_id: id,
    kind: 'picture',
    caption: 'Picture ' + id,
    width: 80,
    height: 60,
    size: 100,
    created_at: q.created_at,
  }));
  for (const state of ['answered', 'replied'] as const) {
    const item = {
      question: q,
      answer: 'Blue',
      at: q.created_at,
      index: 0,
      receipt: { id: q.id, job_id: q.job_id, state, revision: 2, outcome: 'delivered', sent_to: 'Builder' },
    };
    const html = render(<AnswerSent item={item} files={files} later="Earlier questions" />, mine());
    expect(html).toMatch(
      state === 'answered'
        ? /Answered.*Agent asked.*Which colour.*You chose.*Blue.*Sent to/s
        : /Waiting for the agent.*Agent asked.*Which colour.*You wrote.*Blue.*Sent to/s,
    );
    expect(html).toContain('Picture question_one');
    expect(html).not.toContain('Picture other');
    expect(html).toContain('Red');
    expect(html.includes('Selected')).toBe(state === 'answered');
    expect(html).not.toContain('<textarea');
  }
});

it('shows each earlier question with what was recommended and what was answered', () => {
  const said = (user_id: string, name: string, body: string) => ({
    writer: 'user' as const,
    user_id,
    name,
    body,
    created_at: '2026-12-22T01:05:00Z',
    delivered: true,
  });
  const html = render(
    <UserInbox />,
    mine({
      closed: [
        question({ state: 'answered', replies: [said('user_sam', 'Sam', 'Blue')] }),
        question({
          id: 'question_two',
          question: 'Which brush?',
          recommended: '',
          state: 'answered',
          replies: [said('user_sam', 'Sam', 'Any'), said('user_kim', 'Kim', 'Wide'), said('user_kim', 'Kim', 'Blue')],
        }),
        question({ id: 'question_three', state: 'withdrawn', withdraw_reason: 'Painted already.' }),
      ],
    }),
  );
  const [, first, second, third] = html.slice(html.indexOf('<summary>Earlier questions')).split('<article');
  expect(first).toMatch(/Which colour\?.*Agent recommended.*Blue.*You answered.*Blue.*As recommended/s);
  expect(first).toContain('href="/projects/main/jobs/job_one"');
  expect(second).toMatch(/You answered.*Any.*Kim answered.*Blue/s);
  // Kim's first answer stays in the conversation, and nothing was recommended.
  for (const text of ['Wide', 'recommended']) expect(second).not.toContain(text);
  expect(third).toMatch(/Withdrawn.*Agent recommended.*Why it was withdrawn.*Painted already\./s);
  expect(third).not.toContain('answered');
});
