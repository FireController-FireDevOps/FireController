// Turns the ordinary website into the demo. This must run before the website's
// own code: it stops the clock and answers every request in the page itself.
import { demoNow, repositoryOwner } from './data/build';
import { Api } from '../src/api';
import { respond } from './respond';
import { showNotice } from './notice';

const frozen = Date.parse(demoNow);
const RealDate = Date;
globalThis.Date = new Proxy(RealDate, {
  construct: (target, given, newTarget) =>
    Reflect.construct(target, given.length ? given : [frozen], newTarget) as object,
  apply: () => new RealDate(frozen).toString(),
  get: (target, key) => (key === 'now' ? () => frozen : Reflect.get(target, key)),
});

// An open event stream that never has news. The website drops a silent stream
// after 45 seconds, so an empty comment keeps it open.
function quietStream(signal: AbortSignal | null | undefined): Response {
  const beat = new TextEncoder().encode(':\n\n');
  let timer: ReturnType<typeof setInterval> | undefined;
  const body = new ReadableStream<Uint8Array>({
    start(controller) {
      controller.enqueue(beat);
      timer = setInterval(() => controller.enqueue(beat), 20_000);
      signal?.addEventListener(
        'abort',
        () => {
          clearInterval(timer);
          try {
            controller.error(new DOMException('Aborted', 'AbortError'));
          } catch {
            // Already closed by the reader.
          }
        },
        { once: true },
      );
    },
    cancel: () => clearInterval(timer),
  });
  return new Response(body, { headers: { 'Content-Type': 'text/event-stream' } });
}

globalThis.fetch = async (input, init) => {
  const request = input instanceof Request ? input : undefined;
  const url = new URL(request?.url ?? String(input), location.href);
  const signal = init?.signal ?? request?.signal;
  if (signal?.aborted) throw new DOMException('Aborted', 'AbortError');
  if (url.origin !== location.origin || !url.pathname.startsWith('/api/')) return new Response(null, { status: 404 });
  const method = init?.method ?? request?.method ?? 'GET';
  const body = typeof init?.body === 'string' ? init.body : '';
  const answer = respond({ method, url: url.href, headers: new Headers(init?.headers ?? request?.headers), body });
  if (answer.stream) return quietStream(signal);
  if (answer.readOnly) showNotice('This is a demo, so nothing is saved.');
  return new Response(JSON.stringify(answer.body), {
    status: answer.status,
    headers: { 'Content-Type': 'application/json' },
  });
};

// Pictures and frames load files, not requests, so point them at the demo's own.
Api.prototype.jobFileUrl = (_project, file) => `/demo-files/${file.id}`;

// Made-up repositories have no page on GitHub, so say so instead of opening an error.
addEventListener(
  'click',
  (event) => {
    const link = event.target instanceof Element ? event.target.closest('a') : null;
    if (!link?.href.startsWith(`https://github.com/${repositoryOwner}/`)) return;
    event.preventDefault();
    event.stopPropagation();
    showNotice('This repository is made up, so it has no page on GitHub.');
  },
  true,
);
