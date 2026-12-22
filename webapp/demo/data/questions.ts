// The questions agents ask the user, across the made-up projects.
import type { JobQuestion, MyQuestion, MyQuestions } from '../../src/types';
import { ago, days, hours, id, workerID, type DemoProject } from './build';
import { gallery } from './gallery';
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

const all: MyQuestion[] = [
  ask(lantern, 'offline', 35, 'How long should saved articles stay on the phone?', {
    detail: 'Longer is handier on trips, but each article takes about 2 MB.',
    options: ['30 days', 'Until they are read', 'Forever'],
    recommended: 'Until they are read',
    held_step: 'Clearing out old articles',
  }),
  ask(gallery, 'blocked', 3 * hours, 'A question that holds the whole job', { blocker_id: 'job_blocker_1' }),
  ask(gallery, 'parked', 5 * hours, 'A question with a typed answer', {
    state: 'replied',
    revision: 4,
    held_step: 'One step',
    updated_at: ago(2 * hours),
    replies: [
      { writer: 'user', name: user.name, body: 'Which one is cheaper?', created_at: ago(4 * hours), delivered: true },
      { writer: 'worker', name: 'Keeper', body: 'The first one.', created_at: ago(3 * hours), delivered: true },
      { writer: 'user', name: user.name, body: 'Use that one.', created_at: ago(2 * hours), delivered: false },
    ],
  }),
  ask(gallery, 'completed', 2 * days, 'An answered question', {
    options: ['Yes', 'No'],
    held_step: 'One step',
    state: 'answered',
    revision: 2,
    replies: [{ writer: 'user', name: user.name, body: 'Yes', created_at: ago(days), delivered: true }],
  }),
  ask(gallery, 'active', 2 * days, 'A withdrawn question', {
    held_step: 'One step',
    state: 'withdrawn',
    withdraw_reason: 'No longer needed.',
    revision: 2,
  }),
];

export const myQuestions: MyQuestions = {
  user,
  project_user: user,
  needs_answer: all.filter((item) => item.state === 'open'),
  waiting_for_agent: all.filter((item) => item.state === 'replied'),
  closed: all.filter((item) => item.state === 'answered' || item.state === 'withdrawn'),
  elsewhere: 0,
};

export const questionsOn = (job: string): JobQuestion[] =>
  all
    .filter((item) => item.job_id === job)
    .map(({ project_id: _p, project_handle: _h, project_name: _n, job_title: _t, job_status: _s, ...item }) => item);
