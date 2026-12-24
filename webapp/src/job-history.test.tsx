import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter } from 'react-router';
import { expect, it } from 'vitest';
import { JobHistoryEntry } from './job-history';
import type { JobLogEntry } from './types';

function text(kind: string, extra: Partial<JobLogEntry> = {}) {
  const entry = {
    id: '1-1',
    kind,
    created_at: '2026-12-22T01:00:00Z',
    worker_id: '',
    user_name: '',
    body: '',
    detail: '',
    evidence: [],
    truncated: false,
    ...extra,
  };
  return renderToStaticMarkup(
    <MemoryRouter>
      <QueryClientProvider client={new QueryClient()}>
        <JobHistoryEntry entry={entry} />
      </QueryClientProvider>
    </MemoryRouter>,
  )
    .replace(/<[^>]+>/g, ' ')
    .replace(/\s+/g, ' ');
}

it('says what happened and who did it', () => {
  expect(text('update', { body: 'Half done', detail: 'The rest' })).toMatch(
    /wrote an update.*Half done.*Next.*The rest/u,
  );
  expect(text('answer', { user_name: 'Sam', body: 'Blue', detail: 'Which colour?' })).toMatch(/Sam replied.*Blue/u);
  expect(text('status', { body: 'parked' })).toContain('parked it');
  expect(text('dropped', { detail: 'replaced', body: 'Replaced by job job_two.' })).toMatch(
    /dropped it: Replaced by another job.*Replaced by job job_two/u,
  );
  expect(text('no_answer')).toContain('No answer from');
  expect(text('check_matches', { detail: 'same_worker', body: 'Compared' })).toMatch(
    /Checked by Someone, the same agent name that built it: it matches/u,
  );
  expect(text('created')).not.toContain('Earlier');
  expect(text('created', { detail: '2026-12-23T01:00:00Z' })).toContain('Earlier status changes aren’t shown');
  expect(text('approved')).toContain('No approved work left');
});

it('still shows a kind it does not know', () => {
  expect(text('something_new', { body: 'Its words' })).toContain('Its words');
});
