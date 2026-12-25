import assert from 'node:assert/strict';
import { EventEmitter } from 'node:events';
import { mkdtemp, mkdir, readdir, rm, utimes, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';
import test from 'node:test';
import { observeFailures } from './capture.mjs';
import { prune } from './retention.mjs';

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

test('failure diagnostics are same-origin bounded labels, without raw browser details', () => {
  const page = new EventEmitter();
  const failures = observeFailures(page, 'https://controller.example');
  const failed = (url) => page.emit('requestfailed', {
    url: () => url,
    failure: () => { throw new Error('must never read raw browser diagnostics'); },
  });
  const response = (url, status) => page.emit('response', { url: () => url, status: () => status });
  failed('https://another.example/PRIVATE_PATH?token=PRIVATE_TOKEN');
  failed('https://user:password@controller.example/private');
  failed('not-a-url');
  failed('data:image/png;base64,SECRET');
  failed('blob:https://controller.example/PRIVATE_BLOB');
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
  response('https://controller.example/api/v1/browser-session?token=PRIVATE_TOKEN', 401);
  assert.equal(failures.refused(), true, 'sign-in denial is retained even after the diagnostic limit');
  assert.equal(failures.requests().length, 10);
});
