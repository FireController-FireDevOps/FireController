import { readdir, rm, stat } from 'node:fs/promises';
import path from 'node:path';

const KEEP = 100;
// Other commands may still be reporting a fresh pair. Use a bounded grace
// rather than a lock that can survive a crash. If the PC clock is set back by
// more than ten minutes, another fresh scratch capture may be pruned before
// reporting; its caller can take another picture.
const FRESH = 10 * 60 * 1000;
const SHOT = /^\d{8}T\d{6}-[a-z0-9-]+-[0-9a-f]{6}\.(?:png|txt)$/u;

export async function prune(directory, currentBase, readDirectory = readdir) {
  const current = currentBase === undefined ? [] : [`${currentBase}.png`, `${currentBase}.txt`];
  if (!current.every((name) => SHOT.test(name))) throw new Error('Invalid picture basename');
  const shots = (await readDirectory(directory)).filter((name) => SHOT.test(name)).sort();
  // A clock adjustment must not make this invocation delete the files it will report.
  // The current pair counts towards the target of 200 files. Fresh overflow
  // is retained until a later pruning pass, subject to the clock bound above.
  const overflow = Math.max(0, shots.length - KEEP * 2);
  const older = shots.filter((name) => !current.includes(name));
  for (const name of older.slice(0, overflow)) {
    const file = path.join(directory, name);
    const info = await stat(file).catch((error) => {
      if (error.code !== 'ENOENT') throw error; // another command removed it
    });
    if (info && Math.abs(Date.now() - info.mtimeMs) > FRESH) await rm(file, { force: true });
  }
}
