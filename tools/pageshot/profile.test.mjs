import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { lstat, mkdtemp, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import test from 'node:test';
import { createServer } from 'node:http';
import { once } from 'node:events';
import { signIn } from './pageshot.mjs';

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
