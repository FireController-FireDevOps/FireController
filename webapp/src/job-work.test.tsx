import { renderToStaticMarkup } from 'react-dom/server';
import { expect, it } from 'vitest';
import { ApprovedWork, JobWorkLine } from './job-work';
import type { JobWork } from './types';

const job = (extra: Partial<JobWork>, worker_id = 'worker_one') => ({
  status: 'active' as const,
  worker_id,
  work: {
    state: 'nobody',
    reason: '',
    approved_work: '',
    approved_by: '',
    last_moved_at: '2026-12-22T01:00:00Z',
    ...extra,
  },
});
const text = (value: Parameters<typeof JobWorkLine>[0]['job']) =>
  renderToStaticMarkup(
    <>
      <JobWorkLine job={value} name="Builder" />
      <ApprovedWork job={value} />
    </>,
  ).replace(/<[^>]+>/g, ' ');

it('only says someone is working when FireController saw it move', () => {
  expect(text(job({ state: 'working' }))).toContain('is working on it');
  expect(text(job({ reason: 'quiet' }))).toContain('gone quiet');
  expect(text(job({ reason: 'unreachable' }))).toContain('couldn’t reach');
  expect(text(job({ reason: 'no_answer' }))).toContain('No answer from');
  expect(text(job({ reason: 'parked' }))).toContain('Nobody is working on it');
  expect(text(job({ reason: 'unassigned' }, ''))).toContain('Nobody has it');
  expect(text(job({ state: 'waiting' }))).toContain('last moved');
  expect(text({ ...job({}), status: 'completed' as const })).toContain('had it');
});

it('calls out approved work that nobody is doing', () => {
  expect(text(job({ reason: 'parked' }))).not.toContain('Approved');
  expect(text(job({ reason: 'parked', approved_work: 'The rest' }))).toContain('Approved, but nobody is working on it');
  expect(text(job({ state: 'working', approved_work: 'The rest' }))).not.toContain('nobody');
});
