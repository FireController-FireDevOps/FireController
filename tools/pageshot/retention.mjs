import { readdir, rm, stat } from 'node:fs/promises';
import path from 'node:path';

const KEEP = 100;
// Another command, or whoever asked for the picture, may not have read a new
// file yet. Several commands can prune at once, so its age decides, not its
// place in the order; there is no lock to be left behind by a crash.
const FRESH = 10 * 60 * 1000;
const SHOT = /^\d{8}T\d{6}-[a-z0-9-]+-[0-9a-f]{6}\.(?:png|txt)$/u;

// Keeps the newest 100 pictures, and more only while the extra ones are fresh.
export async function prune(directory, readDirectory = readdir) {
  const shots = (await readDirectory(directory)).filter((name) => SHOT.test(name)).sort();
  for (const name of shots.slice(0, Math.max(0, shots.length - KEEP * 2))) {
    const file = path.join(directory, name);
    const info = await stat(file).catch((error) => {
      if (error.code !== 'ENOENT') throw error; // another command removed it
    });
    // Grace uses absolute wall-clock distance. A clock correction exceeding
    // FRESH can expose even a newly written file, including another command's.
    if (info && Math.abs(Date.now() - info.mtimeMs) > FRESH) await rm(file, { force: true });
  }
}
