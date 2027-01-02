// The part that opens one page and takes its picture, shared by the PC command
// (pageshot.mjs) and the browser service (service.mjs).
import { readFile } from 'node:fs/promises';

const modules = new URL('../../webapp/node_modules/', import.meta.url);
export const MAX_FULL_HEIGHT = 8000;
export const SIZES = {
  desktop: { viewport: { width: 1440, height: 900 }, deviceScaleFactor: 2 },
  phone: { viewport: { width: 390, height: 844 }, deviceScaleFactor: 2, isMobile: true, hasTouch: true },
};

// A Stop's message is safe to print. Never print another error: browser
// messages can quote request headers.
export class Stop extends Error {}
export class NoPage extends Stop {}
export const stop = (message) => {
  throw new Stop(message);
};

export async function launch(args = [], timeout = 30000) {
  let chromium;
  try {
    ({ chromium } = await import(new URL('@playwright/test/index.mjs', modules)));
  } catch {
    stop('The browser tools are missing. Run "npm --prefix webapp ci" in this checkout first.');
  }
  try {
    return await chromium.launch({
      args: ['--font-render-hinting=none', ...args],
      timeout,
      executablePath: process.env.FC_BROWSER_EXECUTABLE || undefined,
    });
  } catch {
    return stop('The browser could not start. Run "npx --no-install playwright install chromium" in webapp first.');
  }
}

// The site asks for Inter and otherwise falls back to the machine's own font.
// Linux fallbacks are wider and lack middle weights, which shows false wraps.
export async function installFont(context, deadline) {
  const file = new URL('@fontsource-variable/inter/files/inter-latin-wght-normal.woff2', modules);
  const data = (await beforeDeadline(deadline, () => readFile(file))).toString('base64');
  await beforeDeadline(deadline, () => context.addInitScript((encoded) => {
    const bytes = Uint8Array.from(atob(encoded), (c) => c.charCodeAt(0));
    for (const family of ['Inter', 'ui-sans-serif']) {
      const face = new FontFace(family, bytes, { weight: '100 900' });
      document.fonts.add(face);
      void face.load();
    }
  }, data));
}

// Live pages keep an event stream open, so "network idle" never comes. Wait
// until nothing on screen says it is loading and the layout stopped moving.
// The sign-in form also flashes up while the site picks up the cookie, so it
// only counts once the server refused the cookie or the form stayed.
// Standalone function passed into the page; full capture begins at document
// x=0,y=0 with the explicit clip width, whereas viewport capture uses the
// current viewport coordinates.
export function captureLoadingState({ full, maxFullHeight, maxFullWidth, frame = false }) {
  const root = document.documentElement;
  const visible = (node) => {
    const box = node.getBoundingClientRect();
    const visibility = getComputedStyle(node).visibility;
    if (visibility === 'hidden' || visibility === 'collapse') return false;
    const offsetY = full ? scrollY : 0;
    const offsetX = full ? scrollX : 0;
    const height = full ? Math.min(root.scrollHeight, maxFullHeight) : innerHeight;
    const width = full ? maxFullWidth : innerWidth;
    return box.width > 0 && box.height > 0 &&
      box.top + offsetY < height && box.bottom + offsetY > 0 &&
      box.left + offsetX < width && box.right + offsetX > 0;
  };
  const waiting = [
    ...document.querySelectorAll(
      '.page-skeleton, .public-project-skeleton, .review-round-placeholder, [aria-busy="true"]',
    ),
  ].some(visible);
  const signedIn = Boolean(document.querySelector('nav.navigation'));
  const signInForm = Boolean(document.querySelector('#project-credential'));
  const readError = Boolean(document.querySelector('[data-fc-read-error="true"]'));
  return frame
    ? { waiting, signedIn, signInForm, readError, height: root.scrollHeight, scrolled: scrollY, scrolledX: scrollX }
    : { waiting, signedIn, signInForm, shape: `${root.scrollHeight}:${document.body.innerText.length}` };
}

async function settle(page, deadline, captureDeadline, evaluationBudget, refused, full, maxFullWidth, authenticated) {
  let previous = '';
  let still = 0;
  let formSince = 0;
  let signedIn = false;
  do {
    // The settling window decides whether to start another observation, not
    // whether a valid in-flight observation is allowed to finish. A healthy
    // renderer can respond across that soft boundary (especially at 1s).
    const now = await evaluateBefore(page, Math.min(captureDeadline, Date.now() + evaluationBudget), captureLoadingState, { full, maxFullHeight: MAX_FULL_HEIGHT, maxFullWidth });
    signedIn = now.signedIn;
    formSince = now.signInForm ? formSince || Date.now() : 0;
    if (formSince && (refused() || Date.now() - formSince > 6000)) return 'signed-out';
    still = !now.signInForm && (!authenticated || now.signedIn) && !now.waiting && now.shape === previous ? still + 1 : 0;
    previous = now.shape;
    if (still >= 4) return 'ready';
    await page.waitForTimeout(Math.max(0, Math.min(250, deadline - Date.now())));
  } while (Date.now() < deadline);
  return formSince || (authenticated && !signedIn) ? 'signed-out' : 'still-loading';
}

// Brings a pixel position, or the first place that shows the given words, to the
// top. Headings win over other text, so a section's name finds the section.
const scrollPage = (page, to, deadline) =>
  evaluateBefore(page, deadline, (wanted) => {
    const go = (top) => window.scrollTo({ top, behavior: 'instant' });
    if (/^\d+$/u.test(wanted)) {
      go(Number(wanted));
      return true;
    }
    const plain = (value) => value.replace(/\s+/gu, ' ').trim().toLowerCase();
    const words = plain(wanted);
    const shown = (node) => {
      const box = node.getBoundingClientRect();
      return box.width > 0 && box.height > 0 && plain(node.innerText ?? '').includes(words);
    };
    let found = [...document.querySelectorAll('h1, h2, h3, h4, h5, h6, legend, summary')].find(shown);
    if (!found) {
      found = document.querySelector('main') ?? document.body;
      if (!shown(found)) return false;
      for (let next = found; next; next = [...found.children].find(shown)) found = next;
    }
    // Desktop scroll padding includes the sticky tabs, even before they stick.
    // On phones the tabs are at the bottom and only the mast covers the top.
    const padding = parseFloat(getComputedStyle(document.documentElement).scrollPaddingTop) || 0;
    const header = Math.max(padding, document.querySelector('.mast')?.offsetHeight ?? 0);
    go(found.getBoundingClientRect().top + window.scrollY - header - 24);
    return true;
  }, to);

// Keep only bounded same-origin path labels. A browser failure message can
// contain request credentials or other private details, so it is only compared
// with Chromium's code for a request the page itself cancelled, such as the
// event stream it reopens after the sign-in; that is no failure.
export function observeFailures(page, origin) {
  const failed = new Set();
  // Before response headers, Playwright can report startTime 0 and responseEnd -1.
  const started = new WeakMap();
  page.on('request', (request) => started.set(request, performance.now()));
  let signInRefused = false;
  const pathname = (value) => {
    try {
      const url = new URL(value);
      return ['http:', 'https:'].includes(url.protocol) && url.origin === origin && !url.username && !url.password
        ? url.pathname
        : null;
    } catch {
      return null;
    }
  };
  const record = (category, path) => {
    if (failed.size < 10) failed.add(`${category} ${path.slice(0, 512)}`);
  };
  page.on('response', (response) => {
    if (response.status() < 400) return;
    const path = pathname(response.url());
    if (path === null) return;
    if (path.endsWith('/browser-session') || path.endsWith('/browser-session/adopt')) signInRefused = true;
    // Asked behind the sign-in form; 404 only means the project is unpublished.
    if (response.status() !== 404 || !path.startsWith('/api/v1/public/project-locations/')) record(response.status(), path);
  });
  page.on('requestfailed', (request) => {
    const path = pathname(request.url());
    if (path === null) return;
    if (request.failure()?.errorText === 'net::ERR_ABORTED') {
      // Chromium uses the same error for cancellation and the API's five-second
      // read deadline. Report long aborts without guessing the abort reason.
      if (!path.startsWith('/api/') || path.endsWith('/stream') || request.method() !== 'GET') return;
      const { responseEnd } = request.timing();
      const start = started.get(request);
      if (responseEnd < 0 && start === undefined) return;
      const elapsed = responseEnd >= 0 ? responseEnd : performance.now() - start;
      if (elapsed >= 5000) record('long_abort', path);
      return;
    }
    record('transport_failure', path);
  });
  return {
    refused: () => signInRefused,
    requests: () => [...failed],
  };
}

// Chromium may follow a redirect without re-entering Playwright's request
// route handler. Refuse captured foreign content (even a transient navigation
// or foreign HTTP response), but this is not a network-level egress control.
export function observeCaptureOrigin(page, origin) {
  let escaped = false;
  const sameOrigin = (value) => {
    try {
      const url = new URL(value);
      return ['http:', 'https:'].includes(url.protocol) && url.origin === origin && !url.username && !url.password;
    } catch {
      return false;
    }
  };
  page.on('framenavigated', (frame) => {
    if (frame === page.mainFrame() && !sameOrigin(frame.url())) escaped = true;
  });
  page.on('response', (response) => {
    // Data/blob resources do not represent cross-origin HTTP egress.
    try {
      const url = new URL(response.url());
      if (['http:', 'https:'].includes(url.protocol) && !sameOrigin(response.url())) escaped = true;
    } catch {
      escaped = true;
    }
  });
  return (responseURL = page.url()) => {
    if (escaped || !sameOrigin(page.url()) || !sameOrigin(responseURL))
      stop('The page left its configured origin. No picture was taken.');
  };
}

// Playwright setup and evaluate calls have no per-call timeout. Race the
// driver-side call against the same absolute deadline, leaving the browser
// owner responsible for retirement when the call does not settle.
async function beforeDeadline(deadline, work, message = 'Page capture timed out. No picture was taken.') {
  const remaining = deadline - Date.now();
  if (remaining <= 0) stop(message);
  let timer;
  try {
    return await Promise.race([
      new Promise((_, reject) => {
        timer = setTimeout(() => reject(new Stop(message)), remaining);
      }),
      work(),
    ]);
  } finally {
    clearTimeout(timer);
  }
}

function evaluateBefore(page, deadline, fn, arg, message) {
  return beforeDeadline(deadline, () => page.evaluate(fn, arg), message);
}

// The hosted request names the canonical project ID. Compare decoded path
// segments individually: Go PathEscape and browser encodeURIComponent may
// spell legacy IDs differently, but an escaped separator is not another segment.
function requireSettledTarget(origin, target, observed) {
  let matches = false;
  try {
    const expected = new URL(origin + target);
    const actual = new URL(observed);
    const segments = (url) => url.pathname.split('/').map(segment => decodeURIComponent(segment));
    matches = actual.origin === expected.origin &&
      JSON.stringify(segments(actual)) === JSON.stringify(segments(expected)) &&
      actual.search === expected.search && actual.hash === expected.hash;
  } catch {
    // Malformed or unparseable routes cannot prove the requested identity.
  }
  if (!matches) stop('The page opened a different route. No picture was taken.');
}

// Each picture gets its own browser context, so no cookie, storage or cache
// carries over. Browser routing blocks direct foreign requests; redirects may
// bypass that routing. The installed service also requires network isolation.
export async function capture(browser, { origin, target, size, full = false, cookie, binding, scale, requireRequestedRoute = false, rejectReadErrors = false, scrollTo = '', settleBudget = 25000, captureDeadline: requestDeadline }) {
  const captureDeadline = requestDeadline ?? Date.now() + settleBudget + 5000;
  let context;
  try {
    context = await beforeDeadline(captureDeadline, () => browser.newContext({
      ...SIZES[size],
      ...(scale ? { deviceScaleFactor: scale } : {}),
      reducedMotion: 'reduce',
      serviceWorkers: 'block',
      acceptDownloads: false,
    }));
    await beforeDeadline(captureDeadline, () => context.route(
      (url) => url.origin !== origin && !['data:', 'blob:'].includes(url.protocol),
      (route) => route.abort(),
    ));
    await beforeDeadline(captureDeadline, () => context.routeWebSocket(/.*/u, (socket) => socket.close()));
    if (cookie)
      await beforeDeadline(captureDeadline, () => context.addCookies([
        { ...cookie, url: origin, secure: origin.startsWith('https:'), httpOnly: true, sameSite: 'Strict' },
      ]));
    if (binding) await beforeDeadline(captureDeadline, () => context.addInitScript(({origin, binding}) => {
      if (location.origin === origin && !sessionStorage.getItem('firecontroller.browser-session.v1'))
        sessionStorage.setItem('firecontroller.browser-session.v1', JSON.stringify(binding));
    }, {origin,binding}));
    await installFont(context, captureDeadline);
    const page = await beforeDeadline(captureDeadline, () => context.newPage());
    const failures = observeFailures(page, origin);
    const requireOrigin = observeCaptureOrigin(page, origin);
    // Navigation and settling share an absolute budget. Reserve time for the
    // fonts, dimensions, screenshot and text even when navigation was slow.
    const reserve = Math.min(5000, Math.max(1, Math.floor((captureDeadline - Date.now()) / 2)));
    const settleCutoff = captureDeadline - reserve;
    // A final in-flight observation may cross the soft cutoff by up to one
    // second, without consuming the entire final capture reserve.
    const observationCutoff = settleCutoff + Math.min(1000, Math.floor(reserve / 5));
    const navigationBudget = settleCutoff - Date.now();
    if (navigationBudget <= 0) stop('Page capture timed out. No picture was taken.');
    const response = await page
      .goto(origin + target, { waitUntil: 'domcontentloaded', timeout: navigationBudget })
      .catch(() => null);
    if (response) requireOrigin(response.url());
    if (response?.status?.() === 404) throw new NoPage('There is no page at that address.');
    if (!response?.ok()) stop(`The page did not open (${response ? `HTTP ${response.status()}` : 'no answer'}).`);
    const deadline = Math.min(settleCutoff, Date.now() + settleBudget);
    const { viewport } = SIZES[size];
    let state = await settle(page, deadline, observationCutoff, settleBudget, failures.refused, full, viewport.width, Boolean(cookie || binding));
    requireOrigin();
    if (state === 'signed-out') stop('The page asked for a sign-in. The view-only key may not cover this project.');
    // A picture and its text must describe one settled main-frame identity.
    // Never retry into another route, even if it has the same height, or
    // accept a transient navigation that returned to the original URL.
    const settledURL = page.url();
    // Authentication may navigate before settling. The final route must be
    // the one the hosted daemon labels, not another same-origin page.
    if (requireRequestedRoute) requireSettledTarget(origin, target, settledURL);
    let navigated = false;
    page.on('framenavigated', frame => {
      if (frame === page.mainFrame()) navigated = true;
    });
    const requireFrameIdentity = () => {
      requireOrigin();
      if (navigated || page.url() !== settledURL)
        stop('The page changed during capture. No picture was taken.');
    };
    await evaluateBefore(page, Math.min(captureDeadline, Date.now() + Math.min(settleBudget, 5000)), () => document.fonts.ready.then(() => undefined), undefined, 'The page fonts did not become ready. No picture was taken.');
    let sectionFound = true;
    if (scrollTo) {
      sectionFound = await scrollPage(page, scrollTo, Math.min(captureDeadline, Date.now() + settleBudget));
      // Parts further down can load once they are on screen and move the rest.
      if (sectionFound && state === 'ready') {
        const remaining = deadline - Date.now();
        state = remaining > 0 ? await settle(page, deadline, observationCutoff, settleBudget, failures.refused, full, viewport.width, Boolean(cookie || binding)) : 'still-loading';
        if (state === 'signed-out') stop('The page asked for a sign-in. The view-only key may not cover this project.');
        requireOrigin();
        sectionFound = await scrollPage(page, scrollTo, Math.min(captureDeadline, Date.now() + settleBudget));
      }
    }
    const readFrame = async () => {
      requireFrameIdentity();
      const frame = await evaluateBefore(page, Math.min(captureDeadline, Date.now() + settleBudget), captureLoadingState, { full, maxFullHeight: MAX_FULL_HEIGHT, maxFullWidth: viewport.width, frame: true });
      requireFrameIdentity();
      if (frame.signInForm || (Boolean(cookie || binding) && !frame.signedIn))
        stop('The page asked for a sign-in. The view-only key may not cover this project.');
      if (rejectReadErrors && frame.readError) stop('The page reported a read error.');
      return frame;
    };
    const readText = async () => {
      requireFrameIdentity();
      const text = await evaluateBefore(page, Math.min(captureDeadline, Date.now() + settleBudget), () => document.body.innerText);
      requireFrameIdentity();
      return text;
    };
    for (let attempt = 0; attempt < 2; attempt++) {
      const before = await readFrame();
      const { height, scrolled, scrolledX } = before;
      const beforeText = await readText();
      const remaining = captureDeadline - Date.now();
      if (remaining <= 0) stop('Page capture timed out. No picture was taken.');
      const image = await page.screenshot({
        timeout: remaining,
        ...(full ? { fullPage: true, clip: { x: 0, y: 0, width: viewport.width, height: Math.min(height, MAX_FULL_HEIGHT) } } : {}),
      });
      const text = await readText();
      const after = await readFrame();
      if (before.waiting || after.waiting) state = 'still-loading';
      const layoutChanged = height !== after.height || (!full && (scrolled !== after.scrolled || scrolledX !== after.scrolledX));
      // Same-sized live updates can change the meaning of the picture without changing its geometry.
      // Equality is a bounded sampling check, not an atomic renderer snapshot;
      // transient changes that return to the original text or layout can be missed.
      if (layoutChanged || beforeText !== text) {
        if (attempt === 1) stop(layoutChanged
          ? 'The page layout changed during capture. No picture was taken.'
          : 'The page text changed during capture. No picture was taken.');
        state = 'still-loading';
        if (scrollTo) sectionFound = await scrollPage(page, scrollTo, Math.min(captureDeadline, Date.now() + settleBudget));
        continue;
      }
      return {
        image,
        text,
        page: new URL(page.url()).pathname,
        address: page.url().slice(origin.length),
        state,
        page_height: height,
        scrolled_to: full ? 0 : Math.round(scrolled),
        section_found: sectionFound,
        cut_off: height > (full ? MAX_FULL_HEIGHT : scrolled + viewport.height),
        failed_requests: failures.requests(),
      };
    }
  } finally {
    if (context && requestDeadline !== undefined) {
      // The service owns an outer deadline and retires the entire browser on failure.
      await context.close();
    } else if (context) {
      // The standalone command owns the browser. A renderer that ignores context
      // closure must not prevent the command's finally from closing that browser.
      let timer;
      try {
        await Promise.race([
          context.close(),
          new Promise((_, reject) => {
            timer = setTimeout(() => reject(new Stop('The browser context did not close. No picture was taken.')), 3000);
          }),
        ]);
      } finally {
        clearTimeout(timer);
      }
    }
  }
}
