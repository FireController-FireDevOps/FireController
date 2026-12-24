import { readdir, rm } from 'node:fs/promises';
import path from 'node:path';

const KEEP = 100;
const SHOT = /^\d{8}T\d{6}-[a-z0-9-]+-[0-9a-f]{6}\.(?:png|txt)$/u;

export async function prune(directory, readDirectory = readdir) {
  const shots = (await readDirectory(directory)).filter((name) => SHOT.test(name)).sort();
  for (const name of shots.slice(0, Math.max(0, shots.length - KEEP * 2))) await rm(path.join(directory, name), { force: true });
}
