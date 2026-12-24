import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { copyFile, lstat, mkdtemp, readFile, rm, symlink, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import test from 'node:test';
import { createServer } from 'node:http';
import { once } from 'node:events';
import { pagePath, signIn } from './pageshot.mjs';

test('isolation initialization requires each successful route and address inspection',
  { skip: process.platform !== 'linux' }, async t => {
    const directory = await mkdtemp(path.join(tmpdir(), 'pageshot-isolation-'));
    try {
      // Only inert ip/awk commands may be resolved. No host network query or mutation
      // is possible, even when the script fails or invokes an unexpected command.
      const trace = path.join(directory, 'trace');
      await writeFile(path.join(directory, 'ip'), `#!/bin/sh
printf '%s\n' "$*" >> "$TRACE"
case "$*" in
  '-4 route show default dev eth0')
    case "$SCENARIO" in
      initial-fail) exit 7;;
      initial-partial) printf '%s\n' 'default via 192.0.2.1 dev eth0'; exit 7;;
      default-present) printf '%s\n' 'default via 192.0.2.1 dev eth0';;
    esac;;
  '-4 route show default')
    case "$SCENARIO" in
      final-ipv4-fail) exit 8;;
      final-ipv4-present) printf '%s\n' 'default via 192.0.2.2 dev eth1';;
    esac;;
  '-6 addr show dev eth0')
    case "$SCENARIO" in
      final-ipv6-fail) exit 9;;
      final-ipv6-present) printf '%s\n' 'inet6 2001:db8::1/64';;
    esac;;
  '-6 route show table all type unicast')
    case "$SCENARIO" in
      final-ipv6-route-fail) exit 11;;
      final-ipv6-route-present) printf '%s\n' 'default via fe80::1 dev eth0 proto ra';;
    esac;;
  '-4 route replace 192.0.2.10/32 via 192.0.2.1 dev eth0' | '-4 route del default dev eth0' | 'link set dev eth0 addrgenmode none' | '-6 addr flush dev eth0' | '-6 route flush table local dev eth0') ;;
  *) exit 99;;
esac
`, { mode: 0o700 });
      await writeFile(path.join(directory, 'awk'), `#!/bin/sh
printf '%s\n' 'awk' >> "$TRACE"
[ "$SCENARIO" != awk-fail ] || exit 10
read -r first second gateway rest || exit 0
printf '%s\n' "$gateway"
`, { mode: 0o700 });
      const script = fileURLToPath(new URL('./only-firecontroller.sh', import.meta.url));
      for (const scenario of [
        'initial-fail', 'initial-partial', 'awk-fail', 'final-ipv4-fail', 'final-ipv6-fail',
        'final-ipv4-present', 'final-ipv6-present', 'final-ipv6-route-fail',
        'final-ipv6-route-present', 'already-isolated', 'default-present',
      ]) {
        await t.test(scenario, async () => {
          await writeFile(trace, '');
          const run = spawnSync('/bin/sh', [script], {
            env: { PATH: directory, TRACE: trace, SCENARIO: scenario, FIRECONTROLLER_SERVICE_HOST: '192.0.2.10' },
            encoding: 'utf8', timeout: 3000,
          });
          assert.equal(run.error, undefined, scenario);
          const commands = (await readFile(trace, 'utf8')).trim().split('\n');
          const expected = {
            'initial-fail': 7, 'initial-partial': 7, 'awk-fail': 10, 'final-ipv4-fail': 8, 'final-ipv6-fail': 9,
            'final-ipv4-present': 1, 'final-ipv6-present': 1, 'final-ipv6-route-fail': 11,
            'final-ipv6-route-present': 1, 'already-isolated': 0, 'default-present': 0,
          }[scenario];
          assert.equal(run.status, expected, scenario);
          if (scenario.startsWith('initial-')) {
            assert.deepEqual(commands, ['-4 route show default dev eth0'], scenario);
          } else if (scenario === 'awk-fail') {
            assert.deepEqual(commands, ['-4 route show default dev eth0', 'awk'], scenario);
          } else if (expected === 0) {
            assert.equal(commands.includes('-4 route del default dev eth0'), scenario === 'default-present');
            assert.equal(commands.includes('-4 route replace 192.0.2.10/32 via 192.0.2.1 dev eth0'), scenario === 'default-present');
            assert.deepEqual(commands.slice(-3), ['-4 route show default', '-6 addr show dev eth0', '-6 route show table all type unicast']);
          }
        });
      }
    } finally {
      await rm(directory, { recursive: true, force: true });
    }
  });

test('empty profile credentials refuse before creating output or opening a browser', async () => {
  const directory = await mkdtemp(path.join(tmpdir(), 'pageshot-profile-'));
  try {
    const profiles = path.join(directory, 'profiles.json');
    const credential = path.join(directory, 'viewer.token');
    const output = path.join(directory, 'pictures');
    const script = fileURLToPath(new URL('./pageshot.mjs', import.meta.url));
    await writeFile(profiles, JSON.stringify({ profiles: {
      'page-shot': {
        server_url: 'https://controller.invalid', instance_id: 'synthetic-instance',
        project_id: 'synthetic-project', credential_file: 'viewer.token',
      },
    } }), { mode: 0o600 });
    for (const contents of ['', ' \t\r\n']) {
      await writeFile(credential, contents, { mode: 0o600 });
      const result = spawnSync(process.execPath, [script, 'reviews', '--profiles-file', profiles, '--out', output],
        { encoding: 'utf8', timeout: 5000 });
      assert.equal(result.error, undefined);
      assert.equal(result.status, 1);
      assert.equal(result.stdout, '');
      await assert.rejects(lstat(output), { code: 'ENOENT' });
      assert.equal(result.stderr.trim(), 'The credential file is empty. A profile requires a nonempty view-only key.');
    }
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test('private profile and credential FIFOs refuse without waiting for a writer',
  { skip: process.platform !== 'linux' }, async () => {
    const directory = await mkdtemp(path.join(tmpdir(), 'pageshot-fifo-'));
    try {
      const profiles = path.join(directory, 'profiles.json');
      const fifo = path.join(directory, 'unopened.fifo');
      const output = path.join(directory, 'pictures');
      const script = fileURLToPath(new URL('./pageshot.mjs', import.meta.url));
      const made = spawnSync('mkfifo', ['-m', '600', fifo], { encoding: 'utf8', timeout: 5000 });
      assert.equal(made.error, undefined);
      assert.equal(made.status, 0);
      assert.ok((await lstat(fifo)).isFIFO());
      await writeFile(profiles, JSON.stringify({ profiles: {
        'page-shot': {
          server_url: 'https://controller.invalid', instance_id: 'synthetic-instance',
          project_id: 'synthetic-project', credential_file: path.basename(fifo),
        },
      } }), { mode: 0o600 });
      for (const [file, what] of [[fifo, 'profile file'], [profiles, 'credential file']]) {
        const result = spawnSync(process.execPath, [script, 'reviews', '--profiles-file', file, '--out', output],
          { encoding: 'utf8', timeout: 3000, killSignal: 'SIGKILL' });
        assert.equal(result.error, undefined, `${what} must refuse without blocking`);
        assert.equal(result.status, 1);
        assert.equal(result.stdout, '');
        assert.equal(result.stderr.trim(), `The ${what} is missing or is not a private regular file (mode 600): ${fifo}`);
        await assert.rejects(lstat(output), { code: 'ENOENT' });
      }
    } finally {
      await rm(directory, { recursive: true, force: true });
    }
  });

test('sign-in reports an HTTP refusal before parsing a non-JSON body', async () => {
  let status = 502;
  const requests = [];
  const server = createServer((request, response) => {
    requests.push({method:request.method, path:request.url});
    response.writeHead(status, {'Content-Type':'text/html'});
    response.end('<html>private diagnostic that must not be printed</html>');
  });
  server.listen(0,'127.0.0.1');
  await once(server,'listening');
  try {
    const profile = {
      origin:'http://127.0.0.1:'+server.address().port,
      instance:'synthetic-instance', project:'synthetic-project', token:'synthetic-private-key',
    };
    for (const [code, message] of [
      [502,'The server refused the sign-in (HTTP 502).'],
      [200,'The server returned an invalid sign-in response.'],
    ]) {
      status=code;
      await assert.rejects(signIn(profile), error => error.message===message);
    }
    assert.deepEqual(requests, Array.from({length:2},()=>({method:'POST',path:'/api/v1/projects/synthetic-project/browser-session'})));
  } finally {
    await new Promise(resolve=>server.close(resolve));
  }
});

test('named and full project paths accept the same safe project segment', () => {
  for (const project of ['_demo', 'legacy.project', '-demo', '世界', 'é', 'legacy,one:old', 'é'.repeat(64)]) {
    const root = '/projects/' + encodeURIComponent(project);
    assert.equal(pagePath('delivery', project), root);
    assert.equal(pagePath(root), root);
    assert.equal(pagePath('reviews/pulls/12', project), root + '/reviews/pulls/12');
    assert.equal(pagePath(root + '/reviews/pulls/12'), root + '/reviews/pulls/12');
    assert.equal(pagePath(root + '/settings?section=reviews#panel'), root + '/settings?section=reviews#panel');
  }
  assert.equal(pagePath('/projects/legacy,one:old/reviews'), '/projects/legacy,one:old/reviews');
  assert.equal(pagePath('/projects/_demo/jobs?filter=a%2Fb#panel'), '/projects/_demo/jobs?filter=a%2Fb#panel');
});

test('project paths reject unsafe decoded segments before URL normalization', () => {
  for (const path of [
    '/projects/', '/projects//reviews', '/projects/?query', '/projects/#hash',
    '/projects/.', '/projects/..', '/projects/%2e%2e/reviews',
    '/projects/demo%2Fother/reviews', '/projects/demo%5Cother/reviews',
    '/projects/demo%25other/reviews', '/projects/demo%3Fother/reviews',
    '/projects/demo%23other/reviews', '/projects/demo%00/reviews',
    '/projects/demo%20/reviews', '/projects/%ED%A0%80/reviews',
    '/projects/%E9/reviews', '/projects/%ZZ/reviews', '/projects/' + '世'.repeat(43),
    '/projects/demo/../other/reviews', '/projects/demo/%2e%2e/other/reviews',
    '/projects/demo/reviews%2Fother', '/projects/demo/reviews%5Cother',
    '/projects/demo/reviews\\other', '/projects/de\nmo/reviews',
    '//example.net/projects/demo', 'https://example.net/projects/demo', '/elsewhere/demo',
  ]) assert.throws(() => pagePath(path, 'demo'), { name: 'Error' });
  for (const project of ['.', '..', 'demo/other', 'demo\\other', 'demo%other', 'demo?other',
    'demo#other', 'demo other', 'demo\u0000', 'demo\ud800', '世'.repeat(43)]) {
    assert.throws(() => pagePath('delivery', project), { name: 'Error' });
  }
  assert.throws(() => pagePath('reviews/../other', 'demo'), { name: 'Error' });
});

test('portable entry check handles Node without import.meta.main and preserves imports', async () => {
  const scriptURL = new URL('./pageshot.mjs', import.meta.url);
  const script = fileURLToPath(scriptURL);
  const directory = await mkdtemp(path.join(tmpdir(), 'pageshot-entry-'));
  try {
    const { isEntryPoint } = await import('./pageshot.mjs');
    const previousNode = { url: scriptURL.href };
    assert.equal(await isEntryPoint(previousNode, script, []), true);
    assert.equal(await isEntryPoint(previousNode, fileURLToPath(import.meta.url), []), false);
    assert.equal(await isEntryPoint(previousNode, undefined, []), false);
    assert.equal(await isEntryPoint(previousNode, '-', []), false);
    assert.equal(await isEntryPoint(previousNode, path.join(directory, 'missing.mjs'), []), false);
    assert.equal(await isEntryPoint(previousNode, script, ['-e', 'import(...)']), false);
    assert.equal(await isEntryPoint({ ...previousNode, main: false }, script, []), false);
    assert.equal(await isEntryPoint({ ...previousNode, main: true }, undefined, []), true);

    const invoke = (...args) => spawnSync(process.execPath, args, { encoding: 'utf8', timeout: 5000 });
    const help = invoke(script, '--help');
    assert.equal(help.error, undefined);
    assert.equal(help.status, 0);
    assert.match(help.stdout, /^Usage: node tools\/pageshot\/pageshot.mjs PAGE/mu);
    assert.equal(help.stderr, '');

    // Simulate an older Node in the real executable body, not just the helper.
    // The temporary copies never reach browser launch or load a profile.
    const olderScript = path.join(directory, 'pageshot.mjs');
    await writeFile(olderScript, 'import.meta.main = undefined;\n' + await readFile(script, 'utf8'));
    for (const name of ['capture.mjs', 'retention.mjs'])
      await copyFile(path.join(path.dirname(script), name), path.join(directory, name));
    const olderHelp = invoke(olderScript, '--help');
    assert.equal(olderHelp.error, undefined);
    assert.equal(olderHelp.status, 0);
    assert.equal(olderHelp.stdout, help.stdout);
    assert.equal(olderHelp.stderr, '');
    const imported = invoke('--input-type=module', '--eval',
      `await import(${JSON.stringify(scriptURL.href)}); console.log('imported');`, script);
    assert.equal(imported.error, undefined);
    assert.equal(imported.status, 0);
    assert.equal(imported.stdout.trim(), 'imported');
    assert.equal(imported.stderr, '');

    if (process.platform !== 'win32') {
      const alias = path.join(directory, 'link.mjs');
      await symlink(script, alias);
      assert.equal(await isEntryPoint(previousNode, alias, []), true);
      const linked = invoke(alias, '--help');
      assert.equal(linked.error, undefined);
      assert.equal(linked.status, 0);
      assert.equal(linked.stdout, help.stdout);
      assert.equal(linked.stderr, '');
    }
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test('foreign protocol-relative page refuses with the existing CLI diagnostic', async () => {
  const directory = await mkdtemp(path.join(tmpdir(), 'pageshot-foreign-'));
  try {
    const profiles = path.join(directory, 'profiles.json');
    const credential = path.join(directory, 'viewer.token');
    const output = path.join(directory, 'pictures');
    const script = fileURLToPath(new URL('./pageshot.mjs', import.meta.url));
    await writeFile(credential, 'synthetic-private-key', { mode: 0o600 });
    await writeFile(profiles, JSON.stringify({ profiles: {
      'page-shot': {
        server_url: 'https://controller.invalid', instance_id: 'synthetic-instance',
        project_id: 'synthetic-project', credential_file: 'viewer.token',
      },
    } }), { mode: 0o600 });
    const result = spawnSync(process.execPath, [script, '//example.invalid/',
      '--profiles-file', profiles, '--out', output], { encoding: 'utf8', timeout: 5000 });
    assert.equal(result.error, undefined);
    assert.equal(result.status, 1);
    assert.equal(result.stdout, '');
    assert.match(result.stderr, /^Unknown page "\/\/example\.invalid\/"/u);
    assert.ok(!result.stderr.includes('synthetic-private-key'));
    await assert.rejects(lstat(output), { code: 'ENOENT' });
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});
