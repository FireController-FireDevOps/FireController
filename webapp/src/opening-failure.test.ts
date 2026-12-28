import { createElement } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { OpeningProject } from './App';
import { afterEach, expect, it, vi } from 'vitest';
import { ApiError } from './api';
import { openingFailure } from './opening-failure';

afterEach(() => vi.unstubAllGlobals());
it('reports only a fixed opening step and code, even when the service returns arbitrary text', () => {
  const send = vi.fn().mockRejectedValue(new Error('offline'));
  vi.stubGlobal('fetch', send);
  const failure = new ApiError('PRIVATE_ID', 'PRIVATE_TEXT', 500);
  failure.openingStep = 'project';
  const notice = openingFailure('session', failure);
  expect(notice).toContain('Opening the project failed (unexpected)');
  expect(notice).not.toContain('PRIVATE');
  expect(send).toHaveBeenCalledWith(
    '/healthz',
    expect.objectContaining({
      method: 'HEAD',
      credentials: 'omit',
      referrerPolicy: 'no-referrer',
      redirect: 'error',
      headers: { 'X-FC-Opening': 'project/unexpected' },
    }),
  );
  expect(JSON.stringify(send.mock.calls)).not.toContain('PRIVATE');
  expect(openingFailure('worker', new ApiError('deadline_exceeded', ''))).toContain(
    'Loading the selected worker failed (deadline_exceeded)',
  );
});

it('offers direct sign-in without opening the credential form until requested', () => {
  const html = renderToStaticMarkup(
    createElement(OpeningProject, {
      notice: 'Checking your saved sign-in failed.',
      retry: vi.fn(),
      cancel: vi.fn(),
      signIn: vi.fn(),
    }),
  );
  expect(html).toContain('Sign in again');
  expect(html).not.toContain('<form');
});
