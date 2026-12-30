// The questions agents ask the user, across the made-up projects.
import type { JobFile, JobQuestion, MyQuestion, MyQuestions } from '../../src/types';
import { ago, days, hours, id, workerID, type DemoProject } from './build';
import { askedOnPull, gallery } from './gallery';
import { lantern } from './lantern';

const user = { id: id('user', 'reader'), name: 'Robin' };

function ask(
  at: DemoProject,
  key: string,
  minutesAgo: number,
  question: string,
  extra: Partial<JobQuestion>,
): MyQuestion {
  const job = at.jobs.find((item) => item.key === key)!;
  const handle = at.project.handle!;
  return {
    id: id('question', `${handle}/${key}`),
    job_id: id('job', `${handle}/${key}`),
    worker_id: workerID(handle, job.worker!),
    worker_name: at.workers.find((item) => item.key === job.worker)!.name,
    user_name: user.name,
    question,
    detail: '',
    options: [],
    recommended: '',
    held_step: '',
    blocker_id: '',
    state: 'open',
    withdraw_reason: '',
    revision: 1,
    created_at: ago(minutesAgo),
    updated_at: ago(minutesAgo),
    replies: [],
    earlier_replies: 0,
    project_id: at.project.id,
    project_handle: handle,
    project_name: at.project.name,
    job_title: job.title,
    job_status: job.status,
    ...extra,
  };
}

// Agents' pictures and pages. Their contents are in ../files.
export const files: JobFile[] = [];
const attach = (at: DemoProject, key: string, name: string, asked: boolean, rest: Pick<JobFile, 'kind' | 'caption'>) =>
  files.push({
    id: name,
    job_id: id('job', `${at.project.handle!}/${key}`),
    question_id: asked ? id('question', `${at.project.handle!}/${key}`) : '',
    width: rest.kind === 'page' ? 0 : 390,
    height: rest.kind === 'page' ? 0 : 700,
    size: 4096,
    created_at: ago(40),
    ...rest,
  });
attach(lantern, 'offline', 'saved-list.svg', true, { kind: 'picture', caption: 'Saved articles on a phone' });
attach(lantern, 'offline', 'choices.html', true, { kind: 'page', caption: 'The three choices side by side' });
attach(lantern, 'offline', 'storage.svg', false, { kind: 'picture', caption: 'Storage settings, first version' });

const all: MyQuestion[] = [
  ask(lantern, 'offline', 35, 'How long should saved articles stay on the phone?', {
    detail: 'Longer is handier on trips, but each article takes about 2 MB.',
    options: ['30 days', 'Until they are read', 'Forever'],
    recommended: 'Until they are read',
    held_step: 'Clearing out old articles',
  }),
  ask(gallery, 'blocked', 3 * hours, 'A question that holds the whole job', {
    blocker_id: 'job_blocker_1',
    user_name: '',
  }),
  ask(gallery, 'parked', 5 * hours, 'A question with a typed answer', {
    state: 'replied',
    revision: 4,
    held_step: 'One step',
    updated_at: ago(2 * hours),
    replies: [
      {
        writer: 'user',
        user_id: user.id,
        name: user.name,
        body: 'Which one is cheaper?',
        created_at: ago(4 * hours),
        delivered: true,
      },
      { writer: 'worker', name: 'Keeper', body: 'The first one.', created_at: ago(3 * hours), delivered: true },
      {
        writer: 'user',
        user_id: user.id,
        name: user.name,
        body: 'Use that one.',
        created_at: ago(2 * hours),
        delivered: false,
      },
    ],
  }),
  ask(lantern, 'search', 3 * days, 'Where should the search box go?', {
    options: ['At the top of every page', 'Only on the home page'],
    recommended: 'Only on the home page',
    held_step: 'Placing the search box',
    state: 'answered',
    revision: 2,
    updated_at: ago(2 * days),
    replies: [
      {
        writer: 'user',
        user_id: user.id,
        name: user.name,
        body: 'At the top of every page',
        created_at: ago(2 * days),
        delivered: true,
      },
    ],
  }),
  ask(gallery, 'completed', 2 * days, 'An answered question', {
    options: ['Yes', 'No'],
    recommended: 'Yes',
    held_step: 'One step',
    state: 'answered',
    revision: 2,
    replies: [
      { writer: 'user', user_id: user.id, name: user.name, body: 'Yes', created_at: ago(days), delivered: true },
    ],
  }),
  ask(gallery, 'active', 2 * days, 'A withdrawn question', {
    held_step: 'One step',
    state: 'withdrawn',
    withdraw_reason: 'No longer needed.',
    revision: 2,
  }),
];

export const myQuestions: MyQuestions = {
  files: files.filter((file) => file.question_id),
  user,
  needs_name: false,
  needs_answer: all.filter((item) => item.state === 'open'),
  waiting_for_agent: all.filter((item) => item.state === 'replied'),
  closed: all.filter((item) => item.state === 'answered' || item.state === 'withdrawn'),
  agent_problems: [
    {
      project_id: gallery.project.id,
      project_handle: gallery.project.handle!,
      project_name: gallery.project.name,
      job_id: id('job', `${gallery.project.handle!}/active`),
      job_title: gallery.jobs.find((item) => item.key === 'active')!.title,
      worker_id: workerID(gallery.project.handle!, 'keeper'),
      worker_name: 'Keeper',
      reason: 'unreachable',
      last_moved_at: ago(6 * hours),
    },
    {
      project_id: lantern.project.id,
      project_handle: lantern.project.handle!,
      project_name: lantern.project.name,
      job_id: id('job', `${lantern.project.handle!}/search`),
      job_title: lantern.jobs.find((item) => item.key === 'search')!.title,
      worker_id: workerID(lantern.project.handle!, 'designer'),
      worker_name: 'Designer',
      reason: 'no_answer',
      last_moved_at: ago(9 * hours),
    },
  ],
  replies: [
    {
      project_id: lantern.project.id,
      project_handle: lantern.project.handle!,
      project_name: lantern.project.name,
      page: 'job',
      page_id: id('job', `${lantern.project.handle!}/offline`),
      job_title: lantern.jobs.find((item) => item.key === 'offline')!.title,
      conversation_id: id('conversation', 'page/offline'),
      to: { kind: 'holder', worker_name: 'Builder' },
      questions: [
        {
          id: id('message', 'page/offline/1'),
          question: 'Will saved articles include comments?',
          state: 'answered',
          created_at: ago(5 * hours),
          replies: [
            {
              id: id('message', 'page/offline/1/reply'),
              worker_id: workerID(lantern.project.handle!, 'builder'),
              worker_name: 'Builder',
              body: 'No. Only the article and its images.',
              created_at: ago(4 * hours),
              unread: true,
            },
          ],
        },
      ],
    },
    {
      project_id: gallery.project.id,
      project_handle: gallery.project.handle!,
      project_name: gallery.project.name,
      page: 'pull',
      page_id: '101',
      conversation_id: id('conversation', 'page/pull'),
      to: { kind: 'coordinator', worker_name: 'Keeper' },
      questions: askedOnPull,
    },
    {
      project_id: gallery.project.id,
      project_handle: gallery.project.handle!,
      project_name: gallery.project.name,
      page: 'worker',
      page_id: workerID(gallery.project.handle!, 'keeper'),
      conversation_id: id('conversation', 'page/worker'),
      to: { kind: 'holder', worker_name: 'Keeper' },
      questions: [
        {
          id: id('message', 'page/worker/1'),
          question: 'A message to one worker',
          state: 'answered',
          created_at: ago(6 * hours),
          replies: [
            {
              id: id('message', 'page/worker/1/reply'),
              worker_id: workerID(gallery.project.handle!, 'keeper'),
              worker_name: 'Keeper',
              body: 'Its answer.',
              created_at: ago(5 * hours),
              unread: false,
            },
          ],
        },
      ],
    },
  ],
  replies_more: false,
  needs_answer_count: all.filter((item) => item.state === 'open').length,
};

export const questionsOn = (job: string): JobQuestion[] =>
  all
    .filter((item) => item.job_id === job)
    .map(({ project_id: _p, project_handle: _h, project_name: _n, job_title: _t, job_status: _s, ...item }) => item);

export const filesOn = (job: string): JobFile[] => files.filter((file) => file.job_id === job);
