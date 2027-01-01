// Takes one picture of one FireController page with a view-only sign-in.
// See README.md. Nothing here may print the credential: errors name a fixed
// cause, never a raw library message, because those can quote request headers.
import { constants } from 'node:fs';
import { lstat, mkdir, open, realpath, writeFile } from 'node:fs/promises';
import { randomBytes } from 'node:crypto';
import { homedir } from 'node:os';
import path from 'node:path';
import { parseArgs } from 'node:util';
import { fileURLToPath } from 'node:url';
import { capture, launch, SIZES, Stop, stop, MAX_FULL_HEIGHT } from './capture.mjs';
import { prune } from './retention.mjs';

const PAGES = ['settings', 'jobs', 'changes', 'search', 'health', 'workers', 'notes', 'inbox', 'reviews'];
const configHome = process.env.XDG_CONFIG_HOME || path.join(homedir(), '.config');
const stateHome = process.env.XDG_STATE_HOME || path.join(homedir(), '.local', 'state');
const USAGE = `Usage: node tools/pageshot/pageshot.mjs PAGE [options]

PAGE is a page's address after /projects/HANDLE/, such as reviews, jobs/JOB_ID or
"settings?section=reviews". delivery is the first page. A full path works too
(/projects/HANDLE/reviews).

  --size desktop|phone   screen size (default desktop)
  --full                 the whole page, up to ${MAX_FULL_HEIGHT}px tall, not one screen
  --scroll-to PLACE      start further down: a position in pixels, or words from the section to show
  --project HANDLE       another project that the view-only key can read
  --base-url URL         a local copy on this computer, opened without any key (needs --project
                         unless PAGE is a full path)
  --out DIR              private folder outside Git (default ~/.local/state/firecontroller/page-shots)
  --profiles-file FILE   private profile (default ~/.config/firecontroller/page-shot/profiles.json)
  --profile NAME         profile name (default page-shot)`;

const LOOPBACK = ['127.0.0.1', 'localhost', '[::1]'];

async function privateFile(file, limit, what) {
  let handle;
  try {
    // Open nonblocking so a FIFO cannot stall before the descriptor's regular-file check.
    handle = await open(file, constants.O_RDONLY | constants.O_NOFOLLOW | (constants.O_NONBLOCK ?? 0));
    const info = await handle.stat();
    if (!info.isFile() || info.size > limit || (info.mode & 0o077) !== 0) throw new Error();
    return await handle.readFile('utf8');
  } catch {
    return stop(`The ${what} is missing or is not a private regular file (mode 600): ${file}`);
  } finally {
    await handle?.close();
  }
}

export async function loadProfile(file = path.join(configHome, 'firecontroller', 'page-shot', 'profiles.json'), name = 'page-shot') {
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
  const token = (await privateFile(path.resolve(path.dirname(file), entry.credential_file), 4096, 'credential file')).trim();
  if (!token) stop('The credential file is empty. A profile requires a nonempty view-only key.');
  return { origin: server.origin, instance: entry.instance_id, project: entry.project_id, token };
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

// Match the safe retained project segment used for browser identities. The
// named and full-path forms are equivalent, including local demo identities.
function validProjectSegment(project) {
  return typeof project === 'string' && project.length > 0 && Buffer.byteLength(project, 'utf8') <= 128 &&
    project !== '.' && project !== '..' && !/[\/\\%?#\p{White_Space}\p{Control}\p{Surrogate}]/u.test(project);
}

function checkedProjectPath(page) {
  const invalid = () => stop('A page path must start with /projects/ and contain one safe project segment.');
  if (!page.startsWith('/projects/')) return invalid();
  const parts = page.split(/[?#]/u, 1)[0].slice('/projects/'.length).split('/');
  try {
    if (!validProjectSegment(decodeURIComponent(parts[0]))) return invalid();
    // Check the original segments, before URL can normalize traversal or
    // interpret a backslash as a separator. Queries/fragments retain their
    // existing semantics; only the navigated path needs this boundary.
    for (const part of parts.slice(1)) {
      const decoded = decodeURIComponent(part);
      if (decoded === '.' || decoded === '..' || /[\/\\%\p{White_Space}\p{Control}\p{Surrogate}]/u.test(decoded))
        return invalid();
    }
  } catch {
    return invalid();
  }
  return page;
}

// Accepts only a page of the selected server.
export function pagePath(page, project) {
  if (page.startsWith('//')) stop(`Unknown page "${page}".\n\n${USAGE}`);
  if (page.startsWith('/')) return checkedProjectPath(page);
  if (!project) stop('Name the project with --project, or give the full /projects/... path.');
  if (!validProjectSegment(project)) stop('The project must be one safe path segment.');
  const home = `/projects/${encodeURIComponent(project)}`;
  if (page === 'delivery' || page === 'jobs') return home;
  if (!PAGES.includes(page.split(/[/?#]/u)[0])) stop(`Unknown page "${page}".\n\n${USAGE}`);
  return checkedProjectPath(`${home}/${page}`);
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

export async function signIn({ origin, instance, project, token }) {
  const sessionID = randomBytes(16).toString('hex');
  let response, view;
  try {
    response = await fetch(`${origin}/api/v1/projects/${encodeURIComponent(project)}/browser-session`, {
      method: 'POST',
      headers: { Authorization: `Bearer ${token}`, 'X-FC-Instance': instance, 'Content-Type': 'application/json' },
      body: JSON.stringify({ session_id: sessionID, allow_writes: false, project_switching:false }),
      redirect: 'error',
      signal: AbortSignal.timeout(15000),
    });
  } catch {
    stop('The server could not be reached for sign-in.');
  }
  if (!response.ok) {
    // A proxy can return HTML or an incomplete body. The HTTP refusal is
    // already known; do not parse or print its contents.
    void response.body?.cancel().catch(() => undefined);
    stop(`The server refused the sign-in (HTTP ${response.status}).`);
  }
  try {
    view = await response.json();
    if (!view || typeof view !== 'object' || Array.isArray(view)) throw new Error();
  } catch {
    stop('The server returned an invalid sign-in response.');
  }
  // The server explicitly attenuates the session to read-only, even for a writable key.
  if (view.allow_writes !== false || view.can_edit_presentation !== false)
    stop('The server returned a session that permits changes. No picture was taken.');
  const suffix = `fc-browser-${sessionID}=`;
  const localSuffix = `fc-local-browser-${sessionID}=`;
  const line = response.headers
    .getSetCookie()
    .find((c) => c.startsWith(`__Host-${suffix}`) || c.startsWith(localSuffix));
  if (!line) stop('The server returned no sign-in cookie.');
  const pair = line.split(';', 1)[0];
  const at = pair.indexOf('=');
  return { cookie: {name:pair.slice(0,at), value:pair.slice(at+1)}, binding:{version:1, projectID:view.project_id, instanceID:view.instance_id, sessionID:view.session_id, expiresAt:view.expires_at, selectedworkerID:""} };
}

async function main() {
  let parsed;
  try {
    parsed = parseArgs({
      allowPositionals: true,
      options: {
        size: { type: 'string', default: 'desktop' },
        full: { type: 'boolean', default: false },
        'scroll-to': { type: 'string', default: '' },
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
  if (values.full && values['scroll-to']) stop('Use --full or --scroll-to, not both.');
  const profile =
    values['base-url'] === undefined
      ? await loadProfile(path.resolve(values['profiles-file']), values.profile)
      : localCopy(values['base-url']);
  let target = pagePath(positionals[0], values.project ?? profile.project);
  const directory = await outputDirectory(values.out);

  const project = decodeURIComponent(new URL(target,profile.origin).pathname.split('/')[2]);
  const signed = profile.token ? await signIn({...profile,project}) : null;
  if (signed) target = target.replace(/^\/projects\/[^/?#]+/u, "/projects/" + encodeURIComponent(signed.binding.projectID));
  const browser = await launch();
  try {
    const { image, text, ...shot } = await capture(browser, {
      origin: profile.origin,
      target,
      size: values.size,
      full: values.full,
      scrollTo: values['scroll-to'].trim(),
      ...(signed ?? {}),
    });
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
    await prune(directory, path.basename(base));
    console.log(
      JSON.stringify({
        image: `${base}.png`,
        text: `${base}.txt`,
        size: values.size,
        ...shot,
      }),
    );
  } finally {
    await browser.close();
  }
}

// Node releases before 24.2 do not expose import.meta.main. Compare the
// actual entry file on those releases, including direct symlink invocations.
// An eval/print argument is not a script even if it happens to name this file.
export async function isEntryPoint(meta, entry, execArgs) {
  if (typeof meta.main === 'boolean') return meta.main;
  if (!entry || entry === '-' || execArgs.some(arg =>
    /^-(?:e|p)/u.test(arg) || /^--(?:eval|print)(?:=|$)/u.test(arg))) return false;
  try {
    const [script, module] = await Promise.all([realpath(entry), realpath(fileURLToPath(meta.url))]);
    return script === module;
  } catch {
    return false;
  }
}

if (await isEntryPoint(import.meta, process.argv[1], process.execArgv)) {
  try {
    await main();
  } catch (error) {
    console.error(error instanceof Stop ? error.message : 'The page picture failed for an unexpected reason.');
    process.exitCode = 1;
  }
}
