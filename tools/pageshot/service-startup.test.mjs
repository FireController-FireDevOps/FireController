import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { copyFile, mkdtemp, rm, writeFile } from 'node:fs/promises';
import { createServer } from 'node:net';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { once } from 'node:events';
import { setTimeout as delay } from 'node:timers/promises';
import test from 'node:test';

async function fixture(t, stuck, quick = false, probeTimers = false, wantedOrigin = "http://127.0.0.1", connectTo = "", retirement = {}) {
  const directory = await mkdtemp(join(tmpdir(), 'pageshot-service-'));
  await copyFile(new URL('./service.mjs', import.meta.url), join(directory, 'service.mjs'));
  await writeFile(join(directory, 'capture.mjs'), `
export const SIZES = { desktop: {} };
const pendingIdle = new Set();
if (${probeTimers}) {
  const schedule = globalThis.setTimeout;
  const cancel = globalThis.clearTimeout;
  let scheduled = 0;
  globalThis.setTimeout = (callback, ms, ...args) => {
    // The late startup is controlled by IPC. Shorten only the cleanup grace
    // so the test can drive refusal and release before the actual watchdog.
    const timer = schedule(callback, ms === 3000 ? 0 : ms, ...args);
    if (ms === 60000) {
      pendingIdle.add(timer);
      console.log('idle scheduled', ++scheduled, 'pending', pendingIdle.size);
    }
    return timer;
  };
  globalThis.clearTimeout = timer => {
    pendingIdle.delete(timer);
    return cancel(timer);
  };
}
let launches = 0;
let launchStarted;
export async function launch(args) {
  console.log("resolver", args[0]);
  const n = ++launches;
  console.log('launch', n);
  launchStarted = Date.now();
  if (n === 1) await ${probeTimers ? 'new Promise(resolve => process.once("message", resolve))' : stuck ? 'new Promise(() => {})' : quick ? 'new Promise(resolve => setTimeout(resolve, 300))' : 'new Promise(resolve => setTimeout(resolve, 3700))'};
  return {
    number: n,
    isConnected: () => !${Boolean(retirement.disconnected)} || n !== 1,
    async close() {
      if (n === 1 && ${JSON.stringify(retirement.close ?? '')}) {
        console.log('closing', n);
        if (${retirement.close === 'held'}) await new Promise(resolve => process.once("message", resolve));
        if (${retirement.close === 'stuck'}) await new Promise(() => {});
      }
      console.log('closed', n);
    },
  };
}
export async function capture(browser, options) {
  if (${Boolean(retirement.failFirst)} && browser.number === 1) throw new Error('fixture capture refused');
  if (${probeTimers}) console.log('capture idle pending', pendingIdle.size);
  if (${quick} && (!(options.captureDeadline > Date.now()) || options.captureDeadline > launchStarted + 1500)) {
    throw new Error('capture budget restarted after browser startup');
  }
  return { scrolled_to: options.scrollTo === 'section' ? 120 : 0, section_found: Boolean(options.scrollTo), image: Buffer.from('image'), text: 'text', state: 'ready', page_height: 1, cut_off: false, failed_requests: [] };
}
`);
  const probe = createServer();
  probe.listen(0, '127.0.0.1');
  await once(probe, 'listening');
  const port = probe.address().port;
  await new Promise(resolve => probe.close(resolve));
  const origin = 'http://127.0.0.1';
  const child = spawn(process.execPath, [join(directory, 'service.mjs')], {
    env: { ...process.env, FC_PAGE_PICTURE_ORIGIN: wantedOrigin, FC_PAGE_PICTURE_CONNECT_TO:connectTo, FC_PAGE_PICTURE_PORT: String(port), FC_PAGE_PICTURE_LIMIT_MS: quick ? '1500' : '500', FC_PAGE_PICTURE_IDLE_MS: String(retirement.idle ?? 60000) },
    stdio: ['ignore', 'pipe', 'pipe', ...(probeTimers || retirement.close === 'held' ? ['ipc'] : [])],
  });
  let log = '';
  child.stdout.on('data', data => { log += data; });
  child.stderr.on('data', data => { log += data; });
  const exiting = once(child, 'exit');
  t.after(async () => {
    child.kill();
    await exiting;
    await rm(directory, { recursive: true, force: true });
  });
  const waitFor = async expected => {
    const deadline = Date.now() + 6000;
    while (!log.includes(expected) && Date.now() < deadline) await delay(20);
    assert.ok(log.includes(expected), log);
  };
  await waitFor('Page picture service ready');
  const request = (overrides = {}) => fetch(origin + ':' + port + '/capture', {
    method: 'POST',
    body: JSON.stringify({
      origin:wantedOrigin, path: '/projects/project_one', size: 'desktop', cookie_name: 'fc-local-browser-' + 'a'.repeat(32),
      cookie_value: 'valid', session_id: 'a'.repeat(32), project_id: 'project_one', instance_id: 'instance_one',
      expires_at: new Date(Date.now() + 60000).toISOString(), worker_id: 'worker_one',
      ...overrides,
    }),
  });
  return { request, waitFor, exiting, log: () => log, release: () => child.send('release') };
}

test('malformed scalar capture inputs refuse before launching a browser', async t => {
  const f = await fixture(t, false, true);
  for (const overrides of [
    { scroll_to: ['section'] },
    { scroll_to: '🦉'.repeat(51) },
    { cookie_value: undefined },
    { cookie_value: null },
    { cookie_value: 123 },
    { cookie_value: ['valid'] },
    { size: ['desktop'] },
    { cookie_name: ['fc-local-browser-' + 'a'.repeat(32)] },
    { path: ['/projects/project_one'] },
    { instance_id: undefined, cookie_value: undefined },
    { instance_id: undefined },
    { instance_id: ['instance_one'] },
    { project_id: ['project_one'] },
    { session_id: ['a'.repeat(32)] },
    { expires_at: ['2026-12-24T00:00:00Z'] },
    { worker_id: ['worker_one'] },
  ]) {
    const result = await f.request(overrides);
    assert.equal(result.status, 400, JSON.stringify(overrides));
    assert.deepEqual(await result.json(), { error: 'invalid_request' });
    assert.ok(!f.log().includes('launch '), f.log());
  }
  const valid = await f.request();
  assert.equal(valid.status, 200);
  await f.waitFor('launch 1');
});

test('optional scroll target stays inside the bound page', async t => {
  for (const scroll_to of ['section', '  section  ', '   ']) {
    await t.test(JSON.stringify(scroll_to), async sub => {
      const f = await fixture(sub, false, true);
      const response = await f.request({ scroll_to });
      assert.equal(response.status, 200);
      const body = await response.json();
      if (scroll_to.trim()) {
        assert.equal(body.scrolled_to, 120);
        assert.equal(body.section_found, true);
      } else {
        assert.equal(Object.hasOwn(body, 'scrolled_to'), false);
        assert.equal(Object.hasOwn(body, 'section_found'), false);
      }
    });
  }
});

test('retained project identity binds the exact escaped path without broadening item paths', async t => {
  const f = await fixture(t, false, true);
  for (const overrides of [
    { project_id: 'p/x', path: '/projects/p%2Fx' },
    { project_id: '..', path: '/projects/..' },
    { project_id: '%2e%2e', path: '/projects/%252e%252e' },
    { project_id: 'p?x', path: '/projects/p%3Fx' },
    { project_id: 'a\u0085b', path: '/projects/a%C2%85b' },
    { project_id: '\ud800', path: '/projects/%EF%BF%BD' },
    { project_id: '🦉'.repeat(33), path: '/projects/'+'%F0%9F%A6%89'.repeat(33) },
    { project_id: 'legacy.project,one:old', path: '/projects/legacy.project%2Cone:old-other' },
    { project_id: 'legacy.project,one:old', path: '/projects/legacy.project%2Cone:old/jobs/..' },
    { project_id: 'legacy.project,one:old', path: '/projects/legacy.project%2Cone:old/jobs/job%2Fother' },
    { project_id: 'legacy.project,one:old', path: '/projects/legacy.project%2Cone:old/jobs/job_1?x=2' },
    { project_id: 'legacy.project,one:old', path: '/projects/legacy.project%2Cone:old/jobs/job_1\n' },
    { project_id: 'legacy.project,one:old', path: '/projects/legacy.project,one:old' },
  ]) {
    const result = await f.request(overrides);
    assert.equal(result.status, 400, JSON.stringify(overrides));
    assert.deepEqual(await result.json(), { error: 'invalid_request' });
    assert.ok(!f.log().includes('launch '), f.log());
  }
  let first = true;
  for (const [project_id, path] of [
    ['legacy.project,one:old', '/projects/legacy.project%2Cone:old'],
    ['release.β', '/projects/release.%CE%B2/jobs/job_1'],
    ["a!$&'()*+,;:=@[]^{}|<>`\"", '/projects/a%21$&%27%28%29%2A+%2C%3B:=@%5B%5D%5E%7B%7D%7C%3C%3E%60%22'],
    ['🦉'.repeat(32), '/projects/'+'%F0%9F%A6%89'.repeat(32)],
  ]) {
    // Each fixture's controlled startup clock intentionally covers only its first capture.
    const service = first ? f : await fixture(t, false, true);
    first = false;
    assert.equal((await service.request({ project_id, path })).status, 200, path);
    await service.waitFor('launch 1');
  }
});

test('late startup holds exclusive custody until late browser close, then accepts a new capture', async t => {
  const f = await fixture(t, false);
  assert.equal((await f.request()).status, 502);
  // During the existing 3s cleanup grace, startup remains unresolved.
  // The subsequent request must not launch another browser while it owns custody.
  const second = f.request();
  await f.waitFor('closed 1');
  const reply = await second;
  // It may run after the late close, but not before.
  if (reply.status === 502) assert.equal((await f.request()).status, 200);
  else assert.equal(reply.status, 200);
  await f.waitFor('launch 2');
  assert.ok(f.log().indexOf('closed 1') < f.log().indexOf('launch 2'), f.log());
});

test('an unresolved startup exits the isolated service with no second launch', { timeout: 10000 }, async t => {
  const f = await fixture(t, true);
  assert.equal((await f.request()).status, 502);
  const second = f.request().catch(() => null);
  const [code] = await f.exiting;
  assert.equal(code, 1);
  await second;
  assert.ok(!f.log().includes('launch 2'), f.log());
});

test('idle browser retirement holds custody until the actual close completes', async t => {
  const f = await fixture(t, false, true, false, 'http://127.0.0.1', '', {close:'held', idle:20});
  assert.equal((await f.request()).status, 200);
  await f.waitFor('closing 1');
  const refused = await f.request();
  assert.equal(refused.status, 502);
  assert.deepEqual(await refused.json(), {error:'capture_failed'});
  assert.ok(!f.log().includes('launch 2'), f.log());
  f.release();
  await f.waitFor('closed 1');
  assert.equal((await f.request()).status, 200);
  await f.waitFor('launch 2');
  assert.ok(f.log().indexOf('closed 1') < f.log().indexOf('launch 2'), f.log());
});

test('a disconnected browser owner must close before its replacement launches', async t => {
  const f = await fixture(t, false, true, false, 'http://127.0.0.1', '', {close:'held', disconnected:true});
  assert.equal((await f.request()).status, 200);
  const next = f.request();
  await f.waitFor('closing 1');
  assert.ok(!f.log().includes('launch 2'), f.log());
  f.release();
  await f.waitFor('closed 1');
  assert.equal((await next).status, 200);
  await f.waitFor('launch 2');
  assert.ok(f.log().indexOf('closed 1') < f.log().indexOf('launch 2'), f.log());
});

test('unresolved close after capture failure refuses queued replacement and exits isolated service', {timeout:10000}, async t => {
  const f = await fixture(t, false, true, false, 'http://127.0.0.1', '', {close:'stuck', failFirst:true});
  assert.equal((await f.request()).status, 502);
  await f.waitFor('closing 1');
  const second = await f.request();
  assert.equal(second.status, 502);
  assert.deepEqual(await second.json(), {error:'capture_failed'});
  assert.ok(!f.log().includes('launch 2'), f.log());
  const [code] = await f.exiting;
  assert.equal(code, 1);
  assert.ok(!f.log().includes('launch 2'), f.log());
});

test('browser startup consumes the same absolute request capture budget', async t => {
  const f = await fixture(t, false, true);
  assert.equal((await f.request()).status, 200);
});

test('refused capture during late startup retains only one owned idle timer', async t => {
  const f = await fixture(t, false, false, true);
  assert.equal((await f.request()).status, 502);
  await f.waitFor('idle scheduled 1 pending 1');
  assert.equal((await f.request()).status, 502);
  await f.waitFor('idle scheduled 2');
  // The second refusal must replace or cancel the prior timer, never orphan it.
  assert.match(f.log(), /idle scheduled 2 pending 1/u);
  f.release();
  await f.waitFor('closed 1');
  assert.equal((await f.request()).status, 200);
  await f.waitFor('capture idle pending');
  assert.match(f.log(), /capture idle pending 0/u);
  await f.waitFor('idle scheduled 3 pending 1');
});

test('resolver excludes only the configured host; IPv6 EXCLUDE is bracketless but MAP retains its port syntax', async t => {
  for (const [origin, target, rule] of [
    ['http://[::1]:1234','','MAP * ~NOTFOUND, EXCLUDE ::1'],
    ['http://127.0.0.1:1234','','MAP * ~NOTFOUND, EXCLUDE 127.0.0.1'],
    ['http://localhost:1234','','MAP * ~NOTFOUND, EXCLUDE localhost'],
    ['https://controller.example','','MAP * ~NOTFOUND, EXCLUDE controller.example'],
    ['http://[::1]:1234','controller.internal:8080','MAP [::1]:1234 controller.internal:8080, MAP * ~NOTFOUND'],
  ]) {
    const f=await fixture(t,false,true,false,origin,target);
    assert.equal((await f.request()).status,200);
    await f.waitFor('resolver --host-resolver-rules=' + rule + '\n');
  }
});
