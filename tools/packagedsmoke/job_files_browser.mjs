// Driven by TestPackagedJobFilesBrowser. Prints a fixed line only: errors name
// the step, never a request, because those hold the fixture's credential.
import { randomBytes } from 'node:crypto';
import { readFile } from 'node:fs/promises';
import path from 'node:path';
import { chromium } from '../../webapp/node_modules/@playwright/test/index.mjs';

const config = JSON.parse(await readFile(process.argv[2], 'utf8'));
const token = (await readFile(config.credential_file, 'utf8')).trim();
const api = `${config.origin}/api/v1/projects/${config.project}`;
let step = 'start';
let browser;

const need = (ok, what) => {
  if (!ok) throw new Error(what);
};
async function send(route, body) {
  const response = await fetch(api + route, {
    method: 'POST',
    headers: {
      Authorization: `Bearer ${token}`,
      'X-FC-Instance': config.instance,
      'X-FC-Worker': config.worker,
      'Idempotency-Key': randomBytes(12).toString('hex'),
      'Content-Type': 'application/json',
    },
    body: JSON.stringify(body),
  });
  need(response.ok, `HTTP ${response.status}`);
  return response;
}
const demo = (name) => readFile(new URL(`../../webapp/demo/files/${name}`, import.meta.url));

try {
  browser = await chromium.launch({ executablePath: config.executable || undefined });
  step = 'draw the pictures';
  const drawing = await browser.newPage({ viewport: { width: 390, height: 700 }, deviceScaleFactor: 2 });
  const draw = async (name) => {
    await drawing.setContent(`<body style="margin:0">${await demo(name)}`);
    return (await drawing.screenshot()).toString('base64');
  };
  const saved = await draw('saved-list.svg');
  const storage = await draw('storage.svg');
  await drawing.close();
  const page = Buffer.from(
    String(await demo('choices.html')).replace(
      '</html>',
      '<script>document.querySelector("h1").textContent = "The script ran"</script></html>',
    ),
  ).toString('base64');

  step = 'add the files';
  const post = async (route, body) => (await send(route, body)).json();
  const job = await post('/jobs', { title: 'Read saved articles offline', worker_id: config.worker, status: 'active' });
  const add = async (caption, data) => (await post(`/jobs/${job.id}/files`, { caption, data })).id;
  const asked = [await add('Saved articles on a phone', saved), await add('The three choices side by side', page)];
  await add('Storage settings, first version', storage);
  await post(`/jobs/${job.id}/questions`, {
    question: 'How long should saved articles stay on the phone?',
    detail: 'Longer is handier on trips, but each article takes about 2 MB.',
    options: ['30 days', 'Until they are read', 'Forever'],
    recommended: 'Until they are read',
    held_step: 'Clearing out old articles',
    files: asked,
  });

  step = 'sign in';
  const session = randomBytes(16).toString('hex');
  const signedIn = await send('/browser-session', { session_id: session, project_switching: true });
  const [pair] = signedIn.headers
    .getSetCookie()
    .find((line) => line.includes(`browser-${session}=`))
    .split(';');
  const at = pair.indexOf('=');
  const cookie = { name: pair.slice(0, at), value: pair.slice(at + 1), url: config.origin };

  for (const [size, viewport] of Object.entries({
    phone: { width: 390, height: 844 },
    computer: { width: 1280, height: 900 },
  })) {
    const context = await browser.newContext({
      viewport,
      isMobile: size === 'phone',
      hasTouch: size === 'phone',
      deviceScaleFactor: 2,
      reducedMotion: 'reduce',
    });
    await context.addCookies([{ ...cookie, httpOnly: true, sameSite: 'Strict' }]);
    const font = await readFile(
      new URL(
        '../../webapp/node_modules/@fontsource-variable/inter/files/inter-latin-wght-normal.woff2',
        import.meta.url,
      ),
    );
    await context.addInitScript((encoded) => {
      const bytes = Uint8Array.from(atob(encoded), (c) => c.charCodeAt(0));
      const face = new FontFace('Inter', bytes, { weight: '100 900' });
      document.fonts.add(face);
      void face.load();
    }, font.toString('base64'));
    const tab = await context.newPage();
    const shoot = async (name, whole = false) => {
      if (!config.proof) return;
      // A taller screen, not a stitched picture, keeps the phone's bottom bar at the bottom.
      const height = await tab.evaluate(() => document.documentElement.scrollHeight);
      if (whole) await tab.setViewportSize({ ...viewport, height });
      await tab.screenshot({ path: path.join(config.proof, `job-files-${size}-${name}.png`) });
      await tab.setViewportSize(viewport);
    };

    for (const [name, route] of [
      ['inbox', '/inbox'],
      ['job', `/jobs/${job.id}`],
    ]) {
      step = `${size} ${name}`;
      await tab.goto(`${config.origin}/projects/${config.project}${route}`);
      const card = tab.locator('.question-card');
      await card.locator('.job-file').nth(1).waitFor();
      for (const image of await tab.locator('.job-file img').all()) {
        await image.scrollIntoViewIfNeeded();
        await image.evaluate((node) => node.decode());
      }
      const frame = card.frameLocator('iframe');
      need((await frame.locator('h1').textContent()) === 'How long saved articles stay', 'page preview');
      need(await tab.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'wider than the screen');
      const called = tab.getByLabel('What should agents call you?');
      if (name === 'inbox' && (await called.isVisible())) {
        await called.fill('Sam');
        await tab.getByRole('button', { name: 'Save', exact: true }).click();
        await called.waitFor({ state: 'detached' });
      }
      await tab.evaluate(() => scrollTo(0, 0));
      await shoot(name, true);
    }

    step = `${size} open a picture`;
    const viewer = tab.locator('.job-file-popup:popover-open');
    const closed = () => viewer.waitFor({ state: 'detached', timeout: 5000 });
    const address = tab.url();
    // The page has to stay visible around the popup, or it looks like another page.
    const framed = async () => {
      const box = await viewer.boundingBox();
      need(
        box &&
          box.x >= 12 &&
          box.x + box.width <= viewport.width - 12 &&
          box.y >= 40 &&
          box.height <= viewport.height - 80,
        'the page around the popup',
      );
    };
    const picture = tab.locator('.job-file', { hasText: 'Saved articles on a phone' });
    await picture.click();
    const image = viewer.locator('img');
    await image.evaluate((node) => node.decode());
    await framed();
    await shoot('picture');
    const before = (await image.boundingBox()).width;
    await viewer.getByRole('button', { name: 'Zoom in' }).click();
    need((await image.boundingBox()).width >= before * 1.9, 'a larger picture');
    await framed();
    await shoot('zoomed');
    await viewer.getByRole('button', { name: 'Zoom out' }).click();
    need((await image.boundingBox()).width === before, 'the first size again');
    await viewer.getByRole('button', { name: 'Close' }).click();
    await closed();
    step = `${size} press outside`;
    await picture.click();
    await image.waitFor();
    // The bottom edge lies over the phone's tab bar, which must not take the tap too.
    const [x, y] = [viewport.width / 2, viewport.height - 14];
    await (size === 'phone' ? tab.touchscreen.tap(x, y) : tab.mouse.click(x, y));
    await closed();
    await tab.waitForTimeout(400);
    need(tab.url() === address, 'the same page after pressing outside');
    step = `${size} open a page`;
    await tab.locator('.job-file', { hasText: 'side by side' }).click();
    const heading = viewer.frameLocator('iframe').locator('h1');
    need((await heading.textContent()) === 'How long saved articles stay', 'the page or its script');
    await framed();
    await shoot('page');
    await tab.keyboard.press('Escape');
    await closed();
    await context.close();
  }
  console.log('{"state":"PASS"}');
} catch (error) {
  console.log(JSON.stringify({ state: 'FAIL', step, line: /browser\.mjs:(\d+)/u.exec(error?.stack ?? '')?.[1] }));
  process.exitCode = 1;
} finally {
  await browser?.close();
}
