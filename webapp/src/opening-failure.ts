import { ApiError, type OpeningStep } from './api';

const steps = {
  instance: 'Checking the service',
  project: 'Opening the project',
  session: 'Checking your saved sign-in',
  presentation: 'Loading the project layout',
  worker: 'Loading the selected worker',
  storage: 'Saving this tab’s connection',
};

// Never send a response, project address, selector, cookie or free-form text.
// The service checks the vocabulary again before counting reports.
export function openingFailure(step: OpeningStep, failure: unknown) {
  const error = failure instanceof ApiError ? failure : undefined;
  step = error?.openingStep ?? step;
  const code =
    error &&
    [
      'connection_failed',
      'deadline_exceeded',
      'invalid_response',
      'overloaded',
      'service_restarting',
      'browser_storage_unavailable',
      'storage_unavailable',
      'storage_error',
    ].includes(error.code)
      ? error.code
      : error?.status === 503
        ? 'unavailable'
        : 'unexpected';
  void report(step, code).catch(() => {});
  const action =
    code === 'browser_storage_unavailable'
      ? 'Allow session storage for this site and retry.'
      : 'Retry the connection or sign in again.';
  return steps[step] + ' failed (' + code + '). ' + action;
}

async function report(step: OpeningStep, code: string) {
  await fetch('/healthz', {
    method: 'HEAD',
    mode: 'same-origin',
    credentials: 'omit',
    referrerPolicy: 'no-referrer',
    redirect: 'error',
    cache: 'no-store',
    headers: { 'X-FC-Opening': step + '/' + code },
    signal: AbortSignal.timeout(3000),
  });
}
