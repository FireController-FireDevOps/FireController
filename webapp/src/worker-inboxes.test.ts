import { expect, it } from 'vitest';
import { findWorkers, inOrder, rolesLine } from './worker-inboxes';
import type { WorkerInbox } from './types';
const base: WorkerInbox = {
  name: 'Review owner',
  worker_id: 'worker_one',
  roles: ['review-owner', 'queue-lead'],
  active_jobs: 1,
  notices: 0,
  messages: 1,
  questions: 0,
};
const second = { ...base, worker_id: 'worker_two', name: 'New Review' };
const third = { ...base, worker_id: 'worker_three', name: 'Sam' };
it('matches every word across name and roles with name prefixes first', () => {
  expect(rolesLine(base)).toBe('queue lead');
  expect(findWorkers([third, second, base], '  REV queue ')).toEqual([base, second, third]);
  expect(findWorkers([third, second, base], 'new lead')).toEqual([second]);
});
it('keeps the first known positions and appends newcomers without changing the reply', () => {
  const rows = [third, second, base];
  expect(inOrder(rows, ['worker_one', 'worker_two', 'worker_one'])).toEqual([base, second, third]);
  expect(rows).toEqual([third, second, base]);
});
