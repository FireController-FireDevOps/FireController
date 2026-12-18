import { describe, expect, it, vi } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter, Routes, Route } from 'react-router';
import { ApiError } from './api';
import { ReviewPullView, ReviewQueuePage, archiveReadErrors } from './App';
import { ReviewArchive, attemptArchiveIdentity } from './review-archive';
import { forwardTerminalArchiveFailure } from './review-archive-view';

const queueError = vi.hoisted(() => ({ terminal: false }));
vi.mock('@tanstack/react-query', async load => ({
  ...await load<object>(),
  useQuery: () => ({ error: queueError.terminal ? new ApiError('unauthorized', 'Ended', 401) : new ApiError('not_found', 'No stored observation', 404), isPending: false }),
}));
vi.mock('./workspace', async load => ({
  ...await load<object>(),
  useWorkspace: () => ({ session: { api: {}, controller: new AbortController() }, key: [], home: '/project' }),
  ReadState: ({ error }: { error: unknown }) => error ? <p>No stored observation</p> : null,
}));
vi.mock('./review-routed-findings', () => ({ ReviewRoutedFindings: () => <p>Current routed findings</p> }));
vi.mock('./review-deferred-findings', () => ({ ReviewDeferredFindings: () => <p>Current deferred findings</p> }));
vi.mock('./review-obligations', () => ({ ReviewObligations: () => <p>Current carried obligations</p> }));

describe('retained archive and current obligations', () => {
  it('renders routed attention during an unrelated active queue failure only', () => {
    for (const [finished, ended, expected] of [[false, false, true], [true, false, false], [false, true, false]]) {
      queueError.terminal = ended;
      try {
        const html = renderToStaticMarkup(<MemoryRouter>
          <ReviewQueuePage entry="test" finished={finished} />
        </MemoryRouter>);
        expect(html).toContain('No stored observation');
        expect(html.includes('Current routed findings')).toBe(expected);
      } finally {
        queueError.terminal = false;
      }
    }
  });

  it.each([[2147483647, true], [2147483648, false]])('checks the API number ceiling (%s)', (number, valid) => {
    const html = renderToStaticMarkup(<MemoryRouter initialEntries={['/pull/' + number]}>
      <Routes><Route path="/pull/:number" element={<ReviewPullView />} /></Routes>
    </MemoryRouter>);
    expect(html.includes('Current routed findings')).toBe(valid);
    expect(html.includes('Invalid pull request number.')).toBe(!valid);
  });

  it('keeps cached history visible only on a nonterminal refresh error', () => {
    const temporary = new ApiError('store_unavailable', 'Later', 503);
    const ended = new ApiError('unauthorized', 'Ended', 401);
    expect(archiveReadErrors(temporary, true)).toEqual({ blocking: undefined, refresh: temporary });
    expect(archiveReadErrors(temporary, false)).toEqual({ blocking: temporary, refresh: undefined });
    expect(archiveReadErrors(ended, true)).toEqual({ blocking: ended, refresh: undefined });
  });

  it('appends distinct producer/attempt pairs across pages despite colon boundaries', async () => {
    const snapshot = { project_id: 'project', snapshot_id: 'snapshot', revision: 1, source: 'source',
      observed_at: '2026-12-01T00:00:00Z', recorded_at: '2026-12-01T00:00:00Z' };
    const first = { source: 'a:b', source_attempt_id: 'c' };
    const next = { source: 'a', source_attempt_id: 'b:c' };
    const archive = new ReviewArchive(async () => ({ ...snapshot, items: [next], has_more: false }), attemptArchiveIdentity);
    archive.reset({ ...snapshot, items: [first], has_more: true, cursor: 'next' });
    await archive.more();
    expect(archive.snapshot().items).toEqual([first, next]);
    expect(archive.snapshot().error).toBeUndefined();
  });

  it('forwards only terminal continuation failures from the active workspace', () => {
    const fail = vi.fn();
    const workspace = new AbortController();
    const errors = [new ApiError('unauthorized', 'ended', 401),
      new ApiError('forbidden', 'ended', 403), new ApiError('instance_mismatch', 'changed', 409)];
    for (const error of errors) forwardTerminalArchiveFailure(error, workspace.signal, fail);
    forwardTerminalArchiveFailure(new ApiError('store_unavailable', 'later', 503), workspace.signal, fail);
    workspace.abort();
    forwardTerminalArchiveFailure(errors[0], workspace.signal, fail);
    expect(fail.mock.calls).toEqual(errors.map(error => [error]));
  });

  it.each([['', true], ['?snapshot=archived', false]])(
    'keeps historical refusal separate from current panels (%s)', (suffix, current) => {
      const html = renderToStaticMarkup(<MemoryRouter initialEntries={['/pull/3251' + suffix]}>
        <Routes><Route path="/pull/:number" element={<ReviewPullView />} /></Routes>
      </MemoryRouter>);
      expect(html).toContain('No stored observation');
      for (const panel of ['Current routed findings', 'Current deferred findings', 'Current carried obligations']) {
        if (current) expect(html).toContain(panel);
        else expect(html).not.toContain(panel);
      }
    });
});
