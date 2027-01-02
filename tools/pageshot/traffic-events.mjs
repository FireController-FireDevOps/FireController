// A single passive sample shared by all page models. Record only elapsed
// times, byte counts and event types. Never write cookies, cursors or IDs.
import { isEntryPoint, loadProfile, signInWithSession } from './pageshot.mjs';
export async function openStream(profile) {
  const { cookie, binding } = await signInWithSession(profile);
  const prefix = profile.origin + '/api/v1/projects/' + encodeURIComponent(binding.projectID);
  const headers = {
    Cookie: cookie.name + '=' + cookie.value,
    'X-FC-Browser-Session': binding.sessionID,
    'X-FC-Instance': profile.instance,
    Origin: profile.origin,
  };
  const snapshot = await fetch(prefix + '/presentation', {
    headers,
    redirect: 'error',
    signal: AbortSignal.timeout(10000),
  });
  if (!snapshot.ok) {
    await snapshot.body?.cancel().catch(() => {});
    throw new Error();
  }
  const cursor = (await snapshot.json()).event_cursor;
  const url = prefix + '/project-events/stream?' + new URLSearchParams({ cursor, limit: '25' });
  const signal = AbortSignal.timeout(620000);
  const response = await fetch(url, { headers, redirect: 'error', signal });
  if (!response.ok || !response.headers.get('content-type')?.startsWith('text/event-stream')) {
    await response.body?.cancel().catch(() => {});
    throw new Error();
  }
  return response;
}

async function sample() {
  if (process.argv[2] !== '--live') throw new Error();
  const response = await openStream(await loadProfile());
  const start = performance.now();
  const reader = response.body.pipeThrough(new TextDecoderStream()).getReader();
  let finished = false;
  const stop = setTimeout(() => {
    finished = true;
    void reader.cancel().catch(() => {});
  }, 600000);
  let buffer = '',
    total = 0;
  try {
    while (!finished) {
      const { done, value: chunk } = await reader.read();
      if (done) break;
      if (performance.now() - start >= 600000) {
        finished = true;
        break;
      }
      total += Buffer.byteLength(chunk);
      buffer += chunk;
      if (buffer.length > 2 * 1024 * 1024) throw new Error();
      const frames = buffer.split('\n\n');
      buffer = frames.pop();
      for (const frame of frames) {
        const ms = Math.round(performance.now() - start);
        const data = frame.split('\n').find((line) => line.startsWith('data:'));
        const types = data ? JSON.parse(data.slice(5)).items.map((x) => x.event_type) : [];
        if (types.some((type) => !/^[a-z_.]+$/.test(type))) throw new Error();
        console.log(JSON.stringify({ ms, bytes: Buffer.byteLength(frame) + 2, types }));
      }
    }
  } finally {
    clearTimeout(stop);
    await reader.cancel().catch(() => {});
  }
  if (!finished) throw new Error();
  console.log(JSON.stringify({ duration: 600000, total }));
}
if (await isEntryPoint(import.meta, process.argv[1], process.execArgv)) await sample().catch(() => {
  console.error('Live stream sample incomplete.');
  process.exitCode = 1;
});
