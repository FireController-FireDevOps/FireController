import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter } from 'react-router';
import { expect, it, vi } from 'vitest';
import { JobWriters } from './job-writers';
import type { Job, WorkerWakeLocation } from './types';
import { WorkerWakeContent } from './worker-wake';

vi.mock('./workspace', () => ({ useWorkspace: () => ({ home: '/projects/one' }) }));
vi.mock('./record-names', () => ({ WorkerName: ({ id }: { id: string }) => <>{`Name of ${id}`}</> }));

const text = (markup: string) => markup.replace(/<[^>]+>/gu, ' ').replace(/\s+/gu, ' ');
const writers = (job: Partial<Job>) =>
  renderToStaticMarkup(
    <MemoryRouter>
      <JobWriters job={job as Job} />
    </MemoryRouter>,
  );

it('names who created a job, and who changed its brief when that was someone else', () => {
  const creator = { writer: 'coordinator', worker_id: 'worker_one' } as const;
  const html = writers({ created_by: creator, instructions_by: { writer: 'other_worker', worker_id: 'worker_two' } });
  expect(text(html)).toMatch(/Created by Name of worker_one.*Brief last changed by Name of worker_two/u);
  expect(html).toContain('href="/projects/one/workers/worker_two"');
  // The same worker, even if it wasn't the coordinator yet when it made the job.
  const own = text(writers({ created_by: { ...creator, writer: 'other_worker' }, instructions_by: creator }));
  expect(own).toContain('Created by Name of worker_one');
  expect(own).not.toContain('Brief');
});

it('says nothing about an unknown writer', () => {
  expect(writers({ created_by: { writer: 'unknown' } })).toBe('');
});

it('says whether messages can wake a worker', () => {
  const wake = (value: Partial<WorkerWakeLocation>) =>
    text(renderToStaticMarkup(<WorkerWakeContent value={{ worker_id: 'worker_one', revision: 1, ...value }} />));
  expect(wake({ revision: 0 })).toContain('No chat to wake.');
  const saved = { kind: 'codex', host: 'workstation', target: 'chat', claimed_at: '2026-12-22T01:00:00Z' } as const;
  for (const claim of [saved, { ...saved, host_wake: false }]) {
    expect(wake(claim)).not.toContain('Messages wake');
    expect(wake(claim)).toContain('Messages wait until this worker looks.');
    expect(wake(claim)).toMatch(/Codex chat on workstation.*Set/u);
  }
  expect(wake({ ...saved, host_wake: true })).toMatch(/Messages wake its Codex chat on workstation.*Set/u);
  expect(wake({ kind: 'routine', target: 'trig_one' })).toContain('Messages wake its Claude.ai routine');
});
