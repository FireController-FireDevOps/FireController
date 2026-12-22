// Takes one picture of one FireController page with a view-only sign-in.
// See README.md. Nothing here may print the credential: errors name a fixed
// cause, never a raw library message, because those can quote request headers.
import { constants } from 'node:fs';
import { lstat, mkdir, open, readFile, readdir, realpath, rm, writeFile } from 'node:fs/promises';
import { randomBytes } from 'node:crypto';
import { homedir } from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { parseArgs } from 'node:util';

const SIZES = {
  desktop: { viewport: { width: 1440, height: 900 }, deviceScaleFactor: 2 },
  phone: { viewport: { width: 390, height: 844 }, deviceScaleFactor: 2, isMobile: true, hasTouch: true },
};
const PAGES = ['project', 'jobs', 'changes', 'search', 'health', 'workers', 'notes', 'inbox', 'reviews'];
const MAX_FULL_HEIGHT = 8000;
const KEEP = 100;
const SHOT = /^\d{8}T\d{6}-[a-z0-9-]+-[0-9a-f]{6}\.(?:png|txt)$/u;
const configHome = process.env.XDG_CONFIG_HOME || path.join(homedir(), '.config');
const stateHome = process.env.XDG_STATE_HOME || path.join(homedir(), '.local', 'state');
const USAGE = `Usage: node tools/pageshot/pageshot.mjs PAGE [options]

PAGE is a page name (delivery, ${PAGES.join(', ')}), a page
below one (jobs/JOB_ID, reviews/pulls/12) or a path (/projects/HANDLE/reviews).

  --size desktop|phone   screen size (default desktop)
  --full                 the whole page, up to ${MAX_FULL_HEIGHT}px tall, not one screen
  --project HANDLE       another project that the view-only key can read
  --base-url URL         a local copy on this computer, opened without any key (needs --project
                         unless PAGE is a full path)
  --out DIR              private folder outside Git (default ~/.local/state/firecontroller/page-shots)
  --profiles-file FILE   private profile (default ~/.config/firecontroller/page-shot/profiles.json)
  --profile NAME         profile name (default page-shot)`;

const LOOPBACK = ['127.0.0.1', 'localhost', '[::1]'];

class Stop extends Error {}
const stop = (message) => {
  throw new Stop(message);
};

async function privateFile(file, limit, what) {
  let handle;
  try {
    handle = await open(file, constants.O_RDONLY | constants.O_NOFOLLOW);
    const info = await handle.stat();
    if (!info.isFile() || info.size > limit || (info.mode & 0o077) !== 0) throw new Error();
    return await handle.readFile('utf8');
  } catch {
    return stop(`The ${what} is missing or is not a private regular file (mode 600): ${file}`);
  } finally {
    await handle?.close();
  }
}

async function loadProfile(file, name) {
  let entry;
  try {
    entry = JSON.parse(await privateFile(file, 256 << 10, 'profile file')).profiles[name];
  } catch (error) {
    if (error instanceof Stop) throw error;
  }
  if (
    !entry ||
    !['server_url', 'instance_id', 'project_id', 'credential_file'].every((k) => typeof entry[k] === 'string')
  )
    stop(`Profile ${name} is missing or incomplete in ${file}`);
  let server;
  try {
    server = new URL(entry.server_url);
  } catch {
    stop('The profile server_url is not a valid address.');
  }
  const local = LOOPBACK.includes(server.hostname);
  if (server.protocol !== 'https:' && !(server.protocol === 'http:' && local))
    stop('The profile server_url must use https.');
  const token = await privateFile(path.resolve(path.dirname(file), entry.credential_file), 4096, 'credential file');
  return { origin: server.origin, instance: entry.instance_id, project: entry.project_id, token: token.trim() };
}

// A local copy never involves the key: no profile is read and no sign-in is
// sent. Any address that is not this computer is refused.
function localCopy(value) {
  let url;
  try {
    url = new URL(value);
  } catch {
    stop('--base-url is not a valid address.');
  }
  if (!['http:', 'https:'].includes(url.protocol) || !LOOPBACK.includes(url.hostname) || url.username || url.password)
    stop('--base-url only accepts an address on this computer, such as http://127.0.0.1:4173.');
  if (url.pathname !== '/' || url.search || url.hash) stop('--base-url takes no path. Put the page path in PAGE.');
  return { origin: url.origin };
}

// Accepts only a page of the selected server.
function pagePath(page, project) {
  if (page.startsWith('/') && !page.startsWith('//')) {
    if (!/^\/projects\/[A-Za-z0-9]/u.test(page)) stop('A page path must start with /projects/.');
    return page;
  }
  if (!project) stop('Name the project with --project, or give the full /projects/... path.');
  const home = `/projects/${encodeURIComponent(project)}`;
  if (page === 'delivery') return home;
  if (!PAGES.includes(page.split(/[/?#]/u)[0])) stop(`Unknown page "${page}".\n\n${USAGE}`);
  return `${home}/${page}`;
}

// Pictures hold private data, so they may never land inside a Git checkout.
async function outputDirectory(selected) {
  const directory = path.resolve(selected);
  await mkdir(directory, { recursive: true, mode: 0o700 });
  const actual = await realpath(directory);
  for (let at = actual; ; at = path.dirname(at)) {
    const git = await lstat(path.join(at, '.git')).catch(() => null);
    if (git) stop('Pictures of private pages must stay out of Git. Choose a folder outside any checkout.');
    if (at === path.dirname(at)) break;
  }
  if (((await lstat(actual)).mode & 0o077) !== 0) stop(`The output folder must be private (mode 700): ${actual}`);
  return actual;
}

async function signIn({ origin, instance, project, token }) {
  const sessionID = randomBytes(16).toString('hex');
  let response, view;
  try {
    response = await fetch(`${origin}/api/v1/projects/${encodeURIComponent(project)}/browser-session`, {
      method: 'POST',
      headers: { Authorization: `Bearer ${token}`, 'X-FC-Instance': instance, 'Content-Type': 'application/json' },
      body: JSON.stringify({ session_id: sessionID, project_switching: true }),
      redirect: 'error',
      signal: AbortSignal.timeout(15000),
    });
    view = await response.json();
  } catch {
    stop('The server could not be reached for sign-in.');
  }
  if (!response.ok) stop(`The server refused the sign-in (HTTP ${response.status}).`);
  // The server enforces view-only. This refusal stops anyone pointing the
  // command at a login that could change something.
  if (view.allow_writes !== false || view.can_edit_presentation !== false)
    stop('This key can make changes. Page pictures only work with a key that has read permission alone.');
  const suffix = `fc-browser-${sessionID}=`;
  const localSuffix = `fc-local-browser-${sessionID}=`;
  const line = response.headers
    .getSetCookie()
    .find((c) => c.startsWith(`__Host-${suffix}`) || c.startsWith(localSuffix));
  if (!line) stop('The server returned no sign-in cookie.');
  const pair = line.split(';', 1)[0];
  const at = pair.indexOf('=');
  return {
    name: pair.slice(0, at),
    value: pair.slice(at + 1),
    url: origin,
    secure: origin.startsWith('https:'),
    httpOnly: true,
    sameSite: 'Strict',
  };
}

// The site asks for Inter and otherwise falls back to the machine's own font.
// Linux fallbacks are wider and lack middle weights, which shows false wraps.
async function installFont(context, webapp) {
  const file = path.join(webapp, 'node_modules/@fontsource-variable/inter/files/inter-latin-wght-normal.woff2');
  const data = (await readFile(file)).toString('base64');
  await context.addInitScript((encoded) => {
    const bytes = Uint8Array.from(atob(encoded), (c) => c.charCodeAt(0));
    for (const family of ['Inter', 'ui-sans-serif']) {
      const face = new FontFace(family, bytes, { weight: '100 900' });
      document.fonts.add(face);
      void face.load();
    }
  }, data);
}

// Live pages keep an event stream open, so "network idle" never comes. Wait
// until nothing on screen says it is loading and the layout stopped moving.
// The sign-in form also flashes up while the site picks up the cookie, so it
// only counts once the server refused the cookie or the form stayed.
async function settle(page, budget, refused) {
  const deadline = Date.now() + budget;
  let previous = '';
  let still = 0;
  let formSince = 0;
  while (Date.now() < deadline) {
    const now = await page.evaluate(() => {
      const visible = (node) => {
        const box = node.getBoundingClientRect();
        return box.width > 0 && box.height > 0 && box.top < innerHeight && box.bottom > 0;
      };
      const waiting = [
        ...document.querySelectorAll(
          '.page-skeleton, .public-project-skeleton, .review-round-placeholder, [aria-busy="true"]',
        ),
      ].some(visible);
      const signedIn = Boolean(document.querySelector('nav.navigation'));
      const signInForm = Boolean(document.querySelector('#project-credential'));
      const root = document.documentElement;
      return { waiting, signedIn, signInForm, shape: `${root.scrollHeight}:${document.body.innerText.length}` };
    });
    formSince = now.signInForm ? formSince || Date.now() : 0;
    if (formSince && (refused() || Date.now() - formSince > 6000)) return 'signed-out';
    still = now.signedIn && !now.waiting && now.shape === previous ? still + 1 : 0;
    previous = now.shape;
    if (still >= 4) return 'ready';
    await page.waitForTimeout(250);
  }
  return 'still-loading';
}

async function prune(directory) {
  const shots = (await readdir(directory)).filter((name) => SHOT.test(name)).sort();
  for (const name of shots.slice(0, Math.max(0, shots.length - KEEP * 2))) await rm(path.join(directory, name));
}

async function main() {
  let parsed;
  try {
    parsed = parseArgs({
      allowPositionals: true,
      options: {
        size: { type: 'string', default: 'desktop' },
        full: { type: 'boolean', default: false },
        project: { type: 'string' },
        'base-url': { type: 'string' },
        out: { type: 'string', default: path.join(stateHome, 'firecontroller', 'page-shots') },
        'profiles-file': {
          type: 'string',
          default: path.join(configHome, 'firecontroller', 'page-shot', 'profiles.json'),
        },
        profile: { type: 'string', default: 'page-shot' },
        help: { type: 'boolean', default: false },
      },
    });
  } catch {
    stop(USAGE);
  }
  const { values, positionals } = parsed;
  if (values.help) {
    console.log(USAGE);
    return;
  }
  if (positionals.length !== 1 || !Object.hasOwn(SIZES, values.size)) stop(USAGE);
  const profile =
    values['base-url'] === undefined
      ? await loadProfile(path.resolve(values['profiles-file']), values.profile)
      : localCopy(values['base-url']);
  const target = pagePath(positionals[0], values.project ?? profile.project);
  const directory = await outputDirectory(values.out);

  const webapp = fileURLToPath(new URL('../../webapp/', import.meta.url));
  let chromium;
  try {
    ({ chromium } = await import(new URL('../../webapp/node_modules/@playwright/test/index.mjs', import.meta.url)));
  } catch {
    stop('The browser tools are missing. Run "npm --prefix webapp ci" in this checkout first.');
  }
  const cookie = profile.token ? await signIn(profile) : null;
  let browser;
  try {
    browser = await chromium.launch({
      args: ['--font-render-hinting=none'],
      executablePath: process.env.FC_BROWSER_EXECUTABLE || undefined,
    });
  } catch {
    stop('The browser could not start. Run "npx --no-install playwright install chromium" in webapp first.');
  }
  try {
    const context = await browser.newContext({
      ...SIZES[values.size],
      reducedMotion: 'reduce',
      serviceWorkers: 'block',
    });
    if (cookie) await context.addCookies([cookie]);
    await installFont(context, webapp);
    const page = await context.newPage();
    const failed = new Set();
    let signInRefused = false;
    page.on('response', (response) => {
      if (response.status() < 400) return;
      const { pathname } = new URL(response.url());
      if (pathname.endsWith('/browser-session/adopt')) signInRefused = true;
      // Asked behind the sign-in form; 404 only means the project is unpublished.
      if (!pathname.startsWith('/api/v1/public/project-locations/')) failed.add(`${response.status()} ${pathname}`);
    });
    const response = await page
      .goto(profile.origin + target, { waitUntil: 'domcontentloaded', timeout: 30000 })
      .catch(() => null);
    if (!response?.ok()) stop(`The page did not open (${response ? `HTTP ${response.status()}` : 'no answer'}).`);
    const state = await settle(page, 25000, () => signInRefused);
    if (state === 'signed-out') stop('The page asked for a sign-in. The view-only key may not cover this project.');
    await page.evaluate(() => document.fonts.ready.then(() => undefined));
    const height = await page.evaluate(() => document.documentElement.scrollHeight);
    const { width } = SIZES[values.size].viewport;
    const image = await page.screenshot(
      values.full ? { fullPage: true, clip: { x: 0, y: 0, width, height: Math.min(height, MAX_FULL_HEIGHT) } } : {},
    );
    const text = await page.evaluate(() => document.body.innerText);
    const stamp = new Date().toISOString().replace(/[-:]|\.\d+Z/gu, '');
    const slug = target
      .replace(/^\/projects\//u, '')
      .replace(/[^a-z0-9]+/giu, '-')
      .replace(/^-|-$/gu, '')
      .toLowerCase()
      .slice(0, 60);
    const base = path.join(directory, `${stamp}-${slug}-${values.size}-${randomBytes(3).toString('hex')}`);
    await writeFile(`${base}.png`, image, { mode: 0o600, flag: 'wx' });
    await writeFile(`${base}.txt`, text, { mode: 0o600, flag: 'wx' });
    await prune(directory);
    console.log(
      JSON.stringify({
        image: `${base}.png`,
        text: `${base}.txt`,
        page: new URL(page.url()).pathname,
        size: values.size,
        state,
        page_height: height,
        cut_off: height > (values.full ? MAX_FULL_HEIGHT : SIZES[values.size].viewport.height),
        failed_requests: [...failed].slice(0, 10),
      }),
    );
  } finally {
    await browser.close();
  }
}

try {
  await main();
} catch (error) {
  console.error(error instanceof Stop ? error.message : 'The page picture failed for an unexpected reason.');
  process.exitCode = 1;
}
