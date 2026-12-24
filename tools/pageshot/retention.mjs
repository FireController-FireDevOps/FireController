import { readdir, rm } from 'node:fs/promises';
import path from 'node:path';

const KEEP = 100;
const SHOT = /^\d{8}T\d{6}-[a-z0-9-]+-[0-9a-f]{6}\.(?:png|txt)$/u;

export async function prune(directory, currentBase, readDirectory = readdir) {
  const current = currentBase === undefined ? [] : [`${currentBase}.png`, `${currentBase}.txt`];
  if (!current.every((name) => SHOT.test(name))) throw new Error('Invalid picture basename');
  const shots = (await readDirectory(directory)).filter((name) => SHOT.test(name)).sort();
  // A clock adjustment must not make this invocation delete the files it will report.
  // The current pair still counts towards the same 200-file limit.
  const overflow = Math.max(0, shots.length - KEEP * 2);
  const older = shots.filter((name) => !current.includes(name));
  for (const name of older.slice(0, overflow)) await rm(path.join(directory, name), { force: true });
}
