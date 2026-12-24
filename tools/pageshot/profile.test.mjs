import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { lstat, mkdtemp, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import test from 'node:test';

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
