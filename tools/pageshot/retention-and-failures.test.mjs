import assert from 'node:assert/strict';
import { EventEmitter } from 'node:events';
import { mkdtemp, mkdir, readdir, rm, utimes, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';
import test from 'node:test';
import { observeFailures } from './capture.mjs';
import { prune } from './retention.mjs';
import { streamMeter, transferredBody, replayClockTick, trafficTransportFailures } from './traffic.mjs';
import { slowPhone } from './first-visit.mjs';
import { openStream } from './traffic-events.mjs';

test('the stream sampler uses the project and session issued at sign-in', async (t) => {
  const origin = 'https://controller.example';
  let seen = 0, session;
  t.mock.method(globalThis, 'fetch', async (url, options) => {
    seen++;
    if (seen === 1) {
      session = JSON.parse(options.body).session_id;
      return Response.json({ project_id: 'project_1', instance_id: 'test', session_id: session,
        allow_writes: false, can_edit_presentation: false }, {
        headers: { 'Set-Cookie': '__Host-fc-browser-' + session + '=sample; Path=/; Secure' },
      });
    }
    assert.equal(options.headers.Cookie, '__Host-fc-browser-' + session + '=sample');
    assert.equal(options.headers['X-FC-Browser-Session'], session);
    const base = origin + '/api/v1/projects/project_1';
    if (url === base + '/presentation') return Response.json({ event_cursor: 'start' });
    assert.equal(url, base + '/project-events/stream?cursor=start&limit=25');
    return new Response('', { headers: { 'Content-Type': 'text/event-stream' } });
  });
  await openStream({ origin, project: 'handle', token: 'test', instance: 'test' });
  assert.equal(seen, 3);
});

test('the stream sampler cancels rejected response bodies', async (t) => {
  for (const phase of ['snapshot', 'stream']) {
    await t.test(phase, async (sub) => {
      let seen = 0, cancelled = 0;
      sub.mock.method(globalThis, 'fetch', async (_url, options) => {
        seen++;
        if (seen === 1) {
          const session = JSON.parse(options.body).session_id;
          return Response.json({ project_id: 'project_1', instance_id: 'test', session_id: session,
            allow_writes: false, can_edit_presentation: false }, {
            headers: { 'Set-Cookie': '__Host-fc-browser-' + session + '=sample; Path=/; Secure' },
          });
        }
        if (seen === 2 && phase === 'stream') return Response.json({ event_cursor: 'start' });
        const body = new ReadableStream({ cancel() { cancelled++; } });
        return new Response(body, { status: phase === 'snapshot' ? 503 : 200, headers: { 'Content-Type': 'text/plain' } });
      });
      await assert.rejects(openStream({ origin: 'https://controller.example', project: 'handle', token: 'test', instance: 'test' }));
      assert.equal(cancelled, 1);
      assert.equal(seen, phase === 'snapshot' ? 2 : 3);
    });
  }
});

test('the inbox useful-content selector includes the no-worker chooser', async () => {
  let selector;
  await slowPhone({ addInitScript: async (_fn, value) => { selector = value; } }, { send: async () => {} }, 'inbox');
  assert.match(selector, /data-reading-ready="true"/);
  assert.match(selector, /section\.panel\.empty > h3/);
});

test('a replay tick drains pending finite reads before the next clock jump', async () => {
  const pending = new Set(), advances = [];
  let waits = 0;
  const page = {
    clock: { async fastForward(ms) {
      assert.equal(pending.size, 0, 'clock jumped while a finite read was still pending');
      advances.push(ms);
      pending.add('finite');
      waits = 0;
    }},
    async waitForTimeout() {
      if (++waits >= 3) pending.clear();
    },
  };
  await replayClockTick(page, pending);
  assert.deepEqual(advances, [500, 29500]);
  assert.equal(pending.size, 0);
});

const old = new Date(Date.now() - 3600e3);
const writeOld = async (file) => {
  await writeFile(file, '');
  await utimes(file, old, old);
};

test('concurrent pruners tolerate missing files but do not swallow real removal errors', async () => {
  const directory = await mkdtemp(path.join(tmpdir(), 'pageshot-prune-'));
  try {
    const names = Array.from({ length: 202 }, (_, i) =>
      `20260101T000000-page-${i.toString(16).padStart(6, '0')}.png`);
    await Promise.all(names.map((name) => writeOld(path.join(directory, name))));
    await writeFile(path.join(directory, 'unrelated'), '');
    // Both pruners snapshot the same files; the second starts removing
    // its stale snapshot only after the first has finished.
    let secondRead, firstDone;
    const secondSnapshot = new Promise((resolve) => { secondRead = resolve; });
    const firstFinished = new Promise((resolve) => { firstDone = resolve; });
    await Promise.all([
      prune(directory, undefined, async (dir) => {
        const entries = await readdir(dir);
        await secondSnapshot;
        return entries;
      }).finally(firstDone),
      prune(directory, undefined, async (dir) => {
        const entries = await readdir(dir);
        secondRead();
        await firstFinished;
        return entries;
      }),
    ]);
    assert.deepEqual((await readdir(directory)).sort(), [...names.slice(2), 'unrelated']);
    // A matching but non-file entry is a genuine non-ENOENT failure.
    await mkdir(path.join(directory, names[0]));
    await utimes(path.join(directory, names[0]), old, old);
    await writeOld(path.join(directory, names[1]));
    await assert.rejects(prune(directory), (error) => error.code !== 'ENOENT');
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test('a capture survives its own retention pass after the clock moves backwards', async () => {
  const directory = await mkdtemp(path.join(tmpdir(), 'pageshot-clock-'));
  try {
    const future = Array.from({ length: 100 }, (_, i) =>
      `20990101T000000-page-${i.toString(16).padStart(6, '0')}`);
    const current = '20260101T000000-page-aabbcc';
    const names = [...future, current].flatMap((base) => [`${base}.png`, `${base}.txt`]);
    await Promise.all(names.map((name) => writeOld(path.join(directory, name))));
    await writeFile(path.join(directory, 'unrelated'), '');

    await prune(directory, current);

    await assert.rejects(prune(directory, '../' + current), /Invalid picture basename/);
    const retained = (await readdir(directory)).sort();
    assert.deepEqual(retained, [...names.filter((name) => !name.startsWith(future[0] + '.')), 'unrelated'].sort());
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test('concurrent fresh pairs survive grace; a larger clock rollback can expire another pair', async () => {
  const directory = await mkdtemp(path.join(tmpdir(), 'pageshot-grace-'));
  try {
    const pair = (base) => ['png', 'txt'].map((kind) => `${base}.${kind}`);
    const older = Array.from({ length: 100 }, (_, i) =>
      pair(`20990101T000000-page-${i.toString(16).padStart(6, '0')}`)).flat();
    const a = '20260101T000000-page-aabbcc';
    const b = '20260101T000000-page-bbccdd';
    const fresh = [...pair(a), ...pair(b)];
    await Promise.all(older.map((name) => writeOld(path.join(directory, name))));
    await Promise.all(fresh.map((name) => writeFile(path.join(directory, name), '')));

    // Simulate a small backwards clock correction via future mtimes.
    const withinGrace = new Date(Date.now() + 5 * 60 * 1000);
    for (const name of fresh) await utimes(path.join(directory, name), withinGrace, withinGrace);
    await Promise.all([prune(directory, a), prune(directory, b)]);
    assert.deepEqual((await readdir(directory)).sort(), [...older.slice(2), ...fresh].sort());

    // The other command's pair may expire across a larger rollback.
    const outsideGrace = new Date(Date.now() + 15 * 60 * 1000);
    for (const name of fresh) await utimes(path.join(directory, name), outsideGrace, outsideGrace);
    await prune(directory, a);
    assert.deepEqual((await readdir(directory)).sort(), [...older.slice(2), ...pair(a)].sort());
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test('pictures with fresh file times survive concurrent pruning and the limit returns afterwards', async () => {
  const directory = await mkdtemp(path.join(tmpdir(), 'pageshot-fresh-'));
  try {
    const pair = (day, i) => ['png', 'txt'].map((kind) => `${day}T000000-page-${i.toString(16).padStart(6, '0')}.${kind}`);
    // The clock went back since these were saved, so new names sort first.
    const older = Array.from({ length: 100 }, (_, i) => pair('20990101', i)).flat();
    const saved = [0, 1, 2].flatMap((i) => pair('20260101', i));
    await Promise.all(older.map((name) => writeOld(path.join(directory, name))));
    await Promise.all(saved.map((name) => writeFile(path.join(directory, name), '')));
    await Promise.all([prune(directory), prune(directory), prune(directory)]);
    assert.deepEqual((await readdir(directory)).sort(), [...saved, ...older].sort());
    for (const name of saved) await utimes(path.join(directory, name), old, old);
    await prune(directory);
    assert.deepEqual((await readdir(directory)).sort(), older.sort());
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test('retention grace includes both ten-minute boundaries but not larger clock changes', async (t) => {
  const directory = await mkdtemp(path.join(tmpdir(), 'pageshot-clock-grace-'));
  try {
    const now = Date.UTC(2026, 0, 1, 0, 0, 0);
    t.mock.method(Date, 'now', () => now);
    const names = (stamp, i) => ['png', 'txt'].map((kind) => `${stamp}T000000-page-${i.toString(16).padStart(6, '0')}.${kind}`);
    const newer = Array.from({ length: 100 }, (_, i) => names('20990101', i)).flat();
    const boundary = [...names('20260101', 0), ...names('20260101', 1)];
    const outside = [...names('20260101', 2), ...names('20260101', 3)];
    for (const [files, offset] of [
      [newer, -3600e3],
      [names('20260101', 0), -600e3],
      [names('20260101', 1), 600e3],
      [names('20260101', 2), -601e3],
      [names('20260101', 3), 601e3],
    ]) {
      const timestamp = new Date(now + offset);
      for (const name of files) {
        const file = path.join(directory, name);
        await writeFile(file, '');
        await utimes(file, timestamp, timestamp);
      }
    }

    await Promise.all([prune(directory), prune(directory)]);
    const remaining = await readdir(directory);
    assert.deepEqual(remaining.sort(), [...boundary, ...newer].sort());
    assert.ok(outside.every((name) => !remaining.includes(name)));
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test('traffic transport diagnostics report only per-row counts of failed API reads', () => {
  const page = new EventEmitter();
  const origin = 'https://controller.example';
  const take = trafficTransportFailures(page, origin);
  const fail = (url, method = 'GET', errorText = 'net::ERR_FAILED') => page.emit('requestfailed', {
    url: () => url,
    method: () => method,
    failure: () => ({ errorText }),
  });
  fail(origin + '/api/v1/reviews/queue?view=count');
  fail(origin + '/api/v1/projects');
  fail(origin + '/api/v1/jobs', 'GET', 'net::ERR_ABORTED');
  fail(origin + '/api/v1/events/stream');
  fail(origin + '/api/v1/jobs', 'POST');
  fail(origin + '/logo.png');
  fail('https://another.example/api/jobs');
  assert.equal(take(), 2);
  assert.equal(take(), 0);
  fail(origin + '/api/v1/health');
  assert.equal(take(), 1);
});

test('failure diagnostics are same-origin bounded labels, without raw browser details', () => {
  const page = new EventEmitter();
  const failures = observeFailures(page, 'https://controller.example');
  const failed = (url, errorText = 'net::ERR_FAILED PRIVATE_DETAIL') => page.emit('requestfailed', {
    url: () => url,
    failure: () => ({ errorText }),
  });
  const response = (url, status) => page.emit('response', { url: () => url, status: () => status });
  failed('https://another.example/PRIVATE_PATH?token=PRIVATE_TOKEN');
  failed('https://user:password@controller.example/private');
  failed('not-a-url');
  failed('data:image/png;base64,SECRET');
  failed('blob:https://controller.example/PRIVATE_BLOB');
  failed('https://controller.example/api/v1/project-events/stream', 'net::ERR_ABORTED');
  response('https://another.example/api/v1/browser-session', 401);
  assert.equal(failures.refused(), false);
  failed('https://controller.example/images/logo.png?token=PRIVATE_TOKEN#PRIVATE_FRAGMENT');
  failed('https://controller.example/images/logo.png?token=OTHER_TOKEN');
  response('https://controller.example/api/v1/jobs?token=PRIVATE_TOKEN', 503);
  response('https://controller.example/api/v1/public/project-locations/example', 404);
  response('https://controller.example/api/v1/public/project-locations/example', 503);
  response('https://controller.example/images/good.png', 200);
  assert.deepEqual(failures.requests(), ['transport_failure /images/logo.png', '503 /api/v1/jobs', '503 /api/v1/public/project-locations/example']);
  failed('https://controller.example/' + 'x'.repeat(2000));
  assert.equal(failures.requests()[3].length, 'transport_failure '.length + 512);
  for (let i = 0; i < 20; i++) failed(`https://controller.example/image-${i}`);
  assert.equal(failures.requests().length, 10);
  response('https://controller.example/api/v1/browser-session/adopt?token=PRIVATE_TOKEN', 401);
  assert.equal(failures.refused(), true, 'sign-in denial is retained even after the diagnostic limit');
  assert.equal(failures.requests().length, 10);
});

test('slow aborted API reads stay visible without counting short cancellations or streams', () => {
  const page = new EventEmitter();
  const failures = observeFailures(page, 'https://controller.example');
  for (const [path, duration] of [['jobs', 5000], ['workers', 250], ['events/stream', 9000]])
    page.emit('requestfailed', {
      url: () => 'https://controller.example/api/' + path + '?private',
      method: () => 'GET',
      failure: () => ({errorText: 'net::ERR_ABORTED'}),
      timing: () => ({responseEnd: duration}),
    });
  assert.deepEqual(failures.requests(), ['long_abort /api/jobs']);
});

test('cancellation before response headers uses the observed request lifetime', (t) => {
  const page = new EventEmitter();
  let now = 0;
  t.mock.method(performance, 'now', () => now);
  const failures = observeFailures(page, 'https://controller.example');
  const read = (name) => ({
    url: () => 'https://controller.example/api/' + name + '?private',
    method: () => 'GET',
    failure: () => ({ errorText: 'net::ERR_ABORTED' }),
    timing: () => ({ startTime: 0, responseEnd: -1 }),
  });
  const slow = read('jobs');
  const short = read('workers');
  page.emit('request', slow);
  now = 4900;
  page.emit('request', short);
  now = 5000;
  page.emit('requestfailed', short);
  page.emit('requestfailed', slow);
  assert.deepEqual(failures.requests(), ['long_abort /api/jobs']);
});

test('the stream keeps encoded and decoded bytes distinct across visits', () => {
  const cdp = new EventEmitter();
  const take = streamMeter(cdp);
  cdp.emit('Network.responseReceived', {requestId: 7, response: {mimeType: 'text/event-stream'}});
  cdp.emit('Network.dataReceived', {requestId: 7, dataLength: 150, encodedDataLength: 42});
  cdp.emit('Network.dataReceived', {requestId: 9, dataLength: 60, encodedDataLength: 25});
  assert.deepEqual(take(), [1, 42, 150]);
  cdp.emit('Network.dataReceived', {requestId: 7, dataLength: 80, encodedDataLength: 0});
  assert.deepEqual(take(), [0, 0, 80]);
});

test('a revalidation transfers no cached body', () => {
  assert.deepEqual(transferredBody(304, 320, 1000, 2400), [0, 0]);
  assert.deepEqual(transferredBody(200, 300, 1000, 2400), [0, 0]);
  assert.deepEqual(transferredBody(200, 1300, 1000, 2400), [1000, 2400]);
});
