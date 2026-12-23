import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter } from 'react-router';
import { expect, it } from 'vitest';
import { JobFinish } from './job-finish';
import type { Job, JobFinish as Finish } from './types';

const at = '2026-12-22T01:00:00Z';
const result = { delivered: 'Built it', how_checked: '', worker_id: '', created_at: at };
const check = { matches: false, note: 'A part is missing', worker_id: '', same_worker: false, created_at: at };
function text(status: Job['status'], extra: Partial<Finish> = {}) {
  const finish: Finish = {
    done_when: 'People use it',
    needs_check: false,
    check_off_reason: '',
    done_when_versions: [],
    ...extra,
  };
  const markup = renderToStaticMarkup(
    <MemoryRouter>
      <QueryClientProvider client={new QueryClient()}>
        <JobFinish job={{ status, finish }} />
      </QueryClientProvider>
    </MemoryRouter>,
  );
  return markup.replace(/<[^>]+>/g, ' ').replace(/\s+/g, ' ');
}

it('says what is missing instead of hiding it', () => {
  expect(text('active', { done_when: '' })).toContain('Not agreed yet.');
  expect(text('active')).not.toContain('Result');
  expect(text('completed', { done_when: '' })).not.toContain('Done when');
  const finished = text('completed');
  expect(finished).toContain('No result recorded.');
  expect(finished).toContain('No check recorded.');
});

it('shows where a needed check stands', () => {
  expect(text('active', { needs_check: true })).toContain('before this can finish');
  expect(text('active', { needs_check: true, result })).toContain('Waiting for a check');
  expect(text('completed', { result, check_off_reason: 'Obsolete' })).toMatch(/Check switched off.*Obsolete/u);
  const differs = text('active', { needs_check: true, result, check });
  expect(differs).toContain('doesn’t match “Done when” yet');
  expect(differs).toContain('A part is missing');
  expect(text('completed', { needs_check: true, result, check: { ...check, matches: true } })).toContain(
    'Checked by Someone : it matches “Done when”',
  );
  expect(text('completed', { needs_check: true, result, check: { ...check, same_worker: true } })).toContain(
    'the same agent name that built it',
  );
});

it('keeps earlier versions of Done when readable', () => {
  const version = (value: string, created_at: string) => ({ text: value, worker_id: '', created_at });
  expect(text('active', { done_when_versions: [version('People use it', at)] })).not.toContain('Changed');
  const changed = text('active', {
    done_when_versions: [version('People use it', at), version('Everyone uses it daily', '2026-12-20T01:00:00Z')],
  });
  expect(changed).toContain('Changed');
  expect(changed).toContain('Everyone uses it daily');
});
