// Pictures of every demo page, from one to three versions of the website, as one
// web page that lists what differs first. See "Compare the whole site" in docs/demo.md.
// Usage: node scripts/site-pack.mjs [NAME=]VERSION ... [--only TEXT] [--title TEXT] [--out FOLDER]
import { execFileSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { copyFile, mkdir, readdir, readFile, rename, rm, stat, symlink, utimes, writeFile } from 'node:fs/promises';
import { createServer } from 'node:http';
import { homedir } from 'node:os';
import path from 'node:path';
import { parseArgs } from 'node:util';
import { chromium } from '@playwright/test';
import { compareVersions } from './site-pack/compare.mjs';
import { areaOf, signedOutPages, refuseSignIn } from './site-pack/pages.mjs';

const SIZES = {
  phone: { viewport: { width: 390, height: 844 }, deviceScaleFactor: 2, isMobile: true, hasTouch: true },
  computer: { viewport: { width: 1440, height: 900 }, deviceScaleFactor: 1 },
};
const TALLEST = 6000; // CSS pixels: a longer page is cut here and says so.
const PAGES_AT_ONCE = 20;
const PART_BYTES = 4_000_000;
const KEEP_PACKS = 5;
const KEEP_BUILDS = 4;

const webapp = path.resolve(import.meta.dirname, '..');
const repository = path.dirname(webapp);
const store = path.join(
  process.env.XDG_STATE_HOME || path.join(homedir(), '.local/state'),
  'firecontroller/site-packs',
);
const { values: options, positionals } = parseArgs({
  allowPositionals: true,
  options: { only: { type: 'string' }, title: { type: 'string' }, out: { type: 'string' } },
});
if (!positionals.length || positionals.length > 3) {
  console.error('Usage: site-pack [NAME=]VERSION ... (one to three: a commit, a branch or a built demo folder)');
  process.exit(2);
}

const exists = (file) =>
  stat(file).then(
    () => true,
    () => false,
  );
const git = (...args) => execFileSync('git', ['-C', repository, ...args], { encoding: 'utf8' }).trim();

// Keeps the newest few folders. Only folders this command made are in there.
async function keepNewest(folder, count) {
  const found = [];
  for (const entry of await readdir(folder, { withFileTypes: true }).catch(() => []))
    if (entry.isDirectory()) {
      const at = path.join(folder, entry.name);
      found.push({ at, time: (await stat(at)).mtimeMs });
    }
  for (const { at } of found.sort((a, b) => b.time - a.time).slice(count)) await rm(at, { recursive: true });
}

// Builds a version's own demo once and keeps it by commit.
async function buildOf(version) {
  if (await exists(path.join(version, 'demo.html'))) return { folder: path.resolve(version), commit: '' };
  const commit = git('rev-parse', '--verify', `${version}^{commit}`);
  const folder = path.join(store, 'builds', commit);
  if (await exists(folder)) {
    await utimes(folder, new Date(), new Date());
    return { folder, commit };
  }
  console.log(`Building ${version} (${commit.slice(0, 9)})`);
  const work = path.join(store, 'work', commit);
  await rm(work, { recursive: true, force: true });
  await mkdir(work, { recursive: true });
  try {
    const archive = path.join(work, 'source.tar');
    git('archive', '--output', archive, commit, 'webapp', 'internal/presentationmodel');
    execFileSync('tar', ['-xf', archive, '-C', work]);
    const lock = (root) => readFile(path.join(root, 'package-lock.json'), 'utf8');
    const modules = path.join(webapp, 'node_modules');
    if ((await lock(webapp)) === (await lock(path.join(work, 'webapp'))) && (await exists(modules)))
      await symlink(modules, path.join(work, 'webapp/node_modules'));
    else
      execFileSync('npm', ['--prefix', 'webapp', 'ci', '--ignore-scripts', '--no-audit', '--no-fund'], {
        cwd: work,
        stdio: 'inherit',
      });
    execFileSync('npm', ['--prefix', 'webapp', 'run', 'demo:build', '--', '--logLevel', 'warn'], {
      cwd: work,
      stdio: 'inherit',
    });
    await mkdir(path.dirname(folder), { recursive: true });
    await rename(path.join(work, 'dist/demo'), folder);
    await utimes(folder, new Date(), new Date());
  } finally {
    await rm(work, { recursive: true, force: true });
  }
  return { folder, commit };
}

const TYPES = { html: 'text/html', js: 'text/javascript', css: 'text/css', svg: 'image/svg+xml', woff2: 'font/woff2' };
async function serve(folder) {
  const server = createServer(async (request, response) => {
    const { pathname } = new URL(request.url, 'http://demo');
    const file = path.join(folder, path.normalize(decodeURIComponent(pathname)));
    const found = file !== folder && (await stat(file).catch(() => null))?.isFile();
    if (!found && /\.\w+$/u.test(pathname)) return response.writeHead(404).end();
    const send = found ? file : path.join(folder, 'index.html');
    response.writeHead(200, { 'Content-Type': TYPES[path.extname(send).slice(1)] ?? 'application/octet-stream' });
    response.end(await readFile(send));
  });
  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve));
  return { origin: `http://127.0.0.1:${server.address().port}`, close: () => server.close() };
}

const versions = [];
for (const [index, given] of positionals.entries()) {
  const [, name, version] = /^(?:([^=]*)=)?(.*)$/u.exec(given);
  versions.push({ name: name || version, ...(await buildOf(version)), index });
}
await keepNewest(path.join(store, 'builds'), KEEP_BUILDS);

const started = new Date();
const out = path.resolve(options.out ?? path.join(store, 'packs', started.toISOString().replaceAll(/[:.]/gu, '-')));
if ((await readdir(out).catch(() => [])).length) throw new Error(`${out} already has files in it.`);
await mkdir(out, { recursive: true });

// Pictures go into a few script files, so the page also opens straight from disk.
function partWriter(kind) {
  const known = new Map();
  let part = 0;
  let size = 0;
  let held = [];
  const flush = async () => {
    if (!held.length) return;
    await writeFile(path.join(out, `${kind}-${part}.js`), `sitePackPart("${kind}-${part}",{${held.join(',')}});\n`);
    part += 1;
    size = 0;
    held = [];
  };
  return {
    flush,
    async add(base64) {
      const id = createHash('sha256').update(base64).digest('hex').slice(0, 16);
      if (known.has(id)) return known.get(id);
      if (size && size + base64.length > PART_BYTES) await flush();
      const address = `${kind}-${part}/${id}`;
      known.set(id, address);
      held.push(`"${id}":"${base64}"`);
      size += base64.length;
      return address;
    },
  };
}

const servers = [];
const launch = () => chromium.launch({ executablePath: process.env.FC_BROWSER_EXECUTABLE || undefined });
let browser = await launch();
const views = path.join(out, 'views');
const problems = [];
const entries = [];
const shared = [];
try {
  for (const version of versions) {
    const server = await serve(version.folder);
    servers.push(server);
    version.origin = server.origin;
  }
  const inter = await readFile(
    path.join(webapp, 'node_modules/@fontsource-variable/inter/files/inter-latin-wght-normal.woff2'),
    'base64',
  );
  const useInter = (encoded) => {
    const bytes = Uint8Array.from(atob(encoded), (c) => c.charCodeAt(0));
    for (const family of ['Inter', 'ui-sans-serif']) {
      const face = new FontFace(family, bytes, { weight: '100 900' });
      document.fonts.add(face);
      void face.load();
    }
  };

  // Pages are matched by address, which the demo keeps the same between versions.
  const listing = await browser.newPage();
  const wanted = new Map();
  for (const { origin, index } of versions) {
    await listing.goto(`${origin}/demo.html`);
    const links = await listing.$$eval('#demo-index section', (sections) =>
      sections.flatMap((section) =>
        [...section.querySelectorAll('a')].map((link) => ({
          group: section.querySelector('h2').textContent,
          title: link.textContent,
          address: link.getAttribute('href'),
        })),
      ),
    );
    if (links.length < 50) throw new Error(`The demo index lists only ${links.length} pages.`);
    for (const link of [...links])
      if (/\/workers\/worker_\w+$/u.test(link.address))
        links.push({ ...link, title: `${link.title}, About`, address: `${link.address}?section=about` });
    const published = links.find((link) => link.address.startsWith('/public/'))?.address;
    for (const link of [...links, ...signedOutPages(published)]) {
      const key = `${link.signedOut ? 'out' : 'in'} ${link.address}`;
      if (!wanted.has(key)) wanted.set(key, { ...link, area: areaOf(link), in: [] });
      wanted.get(key).in.push(index);
    }
  }
  await listing.close();
  const only = options.only?.toLowerCase();
  const pages = [...wanted.values()].filter(
    (page) => !only || `${page.area} ${page.group} ${page.title} ${page.address}`.toLowerCase().includes(only),
  );
  if (!pages.length) throw new Error(`No page matches ${options.only}.`);

  const pictures = partWriter('full');
  const previews = partWriter('preview');
  await mkdir(views);
  for (const [size, shape] of Object.entries(SIZES)) {
    for (const signedOut of [false, true]) {
      const left = pages.filter((item) => Boolean(item.signedOut) === signedOut);
      while (left.length) {
        // Long pictures leave a lot of memory behind, so every few pages get a new browser.
        await browser.close();
        browser = await launch();
        const desk = await browser.newPage();
        const context = await browser.newContext({ ...shape, reducedMotion: 'reduce' });
        await context.addInitScript(useInter, inter);
        if (signedOut) await context.addInitScript(refuseSignIn);
        let at = '';
        let page;
        const open = async () => {
          await page?.close();
          page = await context.newPage();
          page.on('pageerror', (error) => problems.push(`${at}: script error: ${error.message}`));
        };
        await open();
        // A busy computer can stall one picture. One more try saves the whole run.
        const take = (address) =>
          capture(page, address, at).catch(async (error) => {
            console.log(`${at}: trying again after ${error.message.split('\n')[0]}`);
            await open();
            return capture(page, address, at);
          });
        for (const wantedPage of left.splice(0, PAGES_AT_ONCE)) {
          const shots = [];
          for (const index of wantedPage.in) {
            at = `${versions[index].name}, ${size}, ${wantedPage.address}`;
            shots.push({ version: index, ...(await take(versions[index].origin + wantedPage.address)) });
          }
          const { views: small, ...result } = await compareVersions(desk, shots, {
            scale: shape.deviceScaleFactor,
            size,
          });
          // Only the Same list shows one picture. If a version lacks this
          // page, the viewer opens every available shot, even if their only
          // difference is vertical movement. The writer deduplicates exact copies.
          const same = wantedPage.in.length === versions.length && !result.found.length;
          const [first] = result.shots;
          for (const shot of result.shots)
            shot.full = shot !== first && same ? first.full : await pictures.add(shot.full);
          const { in: present, ...about } = wantedPage;
          const id = createHash('sha256').update(`${size} ${signedOut} ${about.address}`).digest('hex').slice(0, 8);
          await writeFile(path.join(views, id), JSON.stringify(small));
          entries.push({
            id,
            ...about,
            size,
            missing: present.length < versions.length || undefined,
            ...result,
          });
        }
      }
      console.log(`${size}, ${signedOut ? 'signed out' : 'signed in'}: done`);
    }
  }
  shared.push(...settleChanges(entries));
  const addView = async (id, view) => {
    const addresses = [];
    for (const picture of JSON.parse(await readFile(path.join(views, id), 'utf8'))[view])
      addresses.push(await previews.add(picture));
    return addresses;
  };
  for (const entry of entries) {
    const addresses = await addView(entry.id, entry.view);
    for (const [index, shot] of entry.shots.entries()) shot.preview = addresses[index];
  }
  for (const group of shared) group.pictures = await addView(group.id, group.view);
  await rm(views, { recursive: true });
  await previews.flush();
  await pictures.flush();
} catch (error) {
  if (!options.out) await rm(out, { recursive: true });
  throw error;
} finally {
  await browser.close();
  for (const server of servers) server.close();
}

// A new menu changes every page, which would hide what else changed. So a
// difference with the same pixels on three pages or more is shown once, and a
// page's own picture starts at the first difference only it has.
function settleChanges(all) {
  const groups = [];
  for (const size of Object.keys(SIZES)) {
    const mine = all.filter((entry) => entry.size === size);
    const pagesWith = new Map();
    for (const entry of mine)
      for (const key of new Set(entry.found.map((item) => item.key)))
        pagesWith.set(key, [...(pagesWith.get(key) ?? []), entry]);
    // One picture often has several of them, so it stands for all it has.
    const covered = new Set();
    for (const [key, on] of [...pagesWith].sort(([, one], [, other]) => other.length - one.length)) {
      if (on.length < 3) break;
      if (covered.has(key)) continue;
      const [example] = on;
      const { view } = example.found.find((item) => item.key === key);
      for (const item of example.found) if (item.view === view) covered.add(item.key);
      groups.push({ size, id: example.id, view, on: on.map((entry) => entry.id) });
    }
    for (const entry of mine) {
      const own = entry.found.find((item) => pagesWith.get(item.key).length < 3);
      if (entry.missing) entry.change = 'only';
      else if (own) entry.change = 'page';
      else entry.change = entry.found.length ? 'shared' : 'same';
      entry.view = (own ?? entry.found[0])?.view ?? 0;
      delete entry.found;
      delete entry.missing;
    }
  }
  return groups.sort((one, other) => other.on.length - one.on.length);
}

async function capture(page, address, at) {
  await page.goto(address, { waitUntil: 'domcontentloaded' });
  await page
    .waitForSelector('main, .public-site, h1', { timeout: 10_000 })
    .catch(() => problems.push(`${at}: stayed empty`));
  await page
    .waitForFunction(
      () => !document.querySelector('.page-skeleton, .public-project-skeleton, [aria-busy="true"]'),
      null,
      { timeout: 8_000 },
    )
    .catch(() => problems.push(`${at}: kept loading`));
  await page.addStyleTag({ content: '#demo-strip { display: none !important; }' });
  await page.evaluate(() => document.fonts.ready.then(() => undefined));
  await page.waitForTimeout(150);
  const layout = await page.evaluate(() => {
    const box = document.querySelector('main')?.getBoundingClientRect();
    return {
      width: innerWidth,
      screen: innerHeight,
      height: document.documentElement.scrollHeight,
      extra: document.documentElement.scrollWidth - innerWidth,
      main: box && { left: box.left, top: box.top + scrollY, right: box.right, bottom: box.bottom + scrollY },
    };
  });
  if (layout.extra > 0) problems.push(`${at}: ${layout.extra}px wider than the screen`);
  const height = Math.min(layout.height, TALLEST);
  // A bar fixed to the bottom of the screen would cover the middle of a long picture.
  await page.evaluate((lower) => {
    for (const node of document.querySelectorAll('body *')) {
      if (getComputedStyle(node).position !== 'fixed') continue;
      const box = node.getBoundingClientRect();
      if (box.height && box.top > innerHeight / 2 && box.bottom >= innerHeight - 1)
        node.style.translate = `0 ${lower}px`;
    }
  }, height - layout.screen);
  const picture = await page.screenshot({ fullPage: true, clip: { x: 0, y: 0, width: layout.width, height } });
  return { png: picture.toString('base64'), main: layout.main, cut: layout.height > TALLEST };
}

const pack = {
  title: options.title ?? (versions.length > 1 ? versions.map((item) => item.name).join(', ') : versions[0].name),
  made: started.toISOString(),
  versions: versions.map(({ name, commit }) => ({ name, commit: commit.slice(0, 9) })),
  problems,
  shared,
  entries,
};
await writeFile(path.join(out, 'pack.js'), `sitePackData(${JSON.stringify(pack).replaceAll('<', '\\u003c')});\n`);
await copyFile(path.join(import.meta.dirname, 'site-pack/index.html'), path.join(out, 'index.html'));
if (!options.out) await keepNewest(path.join(store, 'packs'), KEEP_PACKS);

const count = (change) => entries.filter((entry) => entry.change === change).length;
if (versions.length > 1)
  console.log(
    `${count('page')} pictures have a change of their own, ${count('shared')} only one that other pages share, ` +
      `${count('only')} not in every version, ${count('same')} the same.`,
  );
for (const problem of problems) console.log(problem);
console.log(`${entries.length} pictures of each version in ${Math.round((Date.now() - started) / 1000)} s`);
console.log(path.join(out, 'index.html'));
