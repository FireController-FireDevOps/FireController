import { expect, it } from 'vitest';
import { managementView, validManagement } from './managed-workers';
import type { WorkerManagement } from './types';

const idle: WorkerManagement = {
  group: 'finished',
  active: 0,
  blocked: 0,
  parked: 0,
  quiet: 0,
  paused: false,
  connection: 'unknown',
  pending_notes: 0,
  messages_to_forward: 0,
  can_retire: true,
  chat_archive: 'none',
};
it('checks the requested group and rejects conflicting retirement information', () => {
  expect(managementView('management')).toBe(true);
  expect(managementView('retired')).toBe(false);
  expect(validManagement(idle, 'finished')).toBe(true);
  expect(validManagement(idle, 'working')).toBe(false);
  for (const change of [
    { paused: true },
    { roles: ['owner'] },
    { active: 1, job_ids: ['a'] },
    { can_retire: false },
    { retirement_blockers: ['jobs'] },
    { quiet: 1 },
    { connection: 'lost' },
  ]) {
    expect(validManagement({ ...idle, ...change }, 'management')).toBe(false);
  }
});
it('previews at most five jobs and five notes without reducing their counts', () => {
  const ids = ['a', 'b', 'c', 'd', 'e'];
  const busy = {
    ...idle,
    group: 'blocked',
    active: 3,
    blocked: 2,
    parked: 4,
    pending_notes: 10,
    job_ids: ids,
    note_ids: ids,
    can_retire: false,
    retirement_blockers: ['jobs', 'notes'],
  };
  expect(validManagement(busy, 'management')).toBe(true);
  expect(validManagement({ ...busy, note_ids: ids.slice(1) }, 'blocked')).toBe(false);
  expect(validManagement({ ...busy, job_ids: [...ids, 'f'] }, 'blocked')).toBe(false);
});
