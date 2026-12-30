// The page picture browser service. FireController asks it for one picture at a
// time; it holds no credential, keeps nothing and opens one configured site.
// The browser starts for the first request and closes once the line is empty.
import { rmSync } from 'node:fs';
import { createServer } from 'node:http';
import { connect, createServer as createTunnel } from 'node:net';
import { join } from 'node:path';
import { capture, launch, NoPage, SIZES } from './capture.mjs';

const number = (name, fallback) => {
  const value = Number(process.env[name] ?? fallback);
  if (!Number.isInteger(value) || value < 1) throw new Error(`${name} must be a positive whole number.`);
  return value;
};
const site = new URL(process.env.FC_PAGE_PICTURE_ORIGIN ?? '');
const port = number('FC_PAGE_PICTURE_PORT', 8090);
const host = process.env.FC_PAGE_PICTURE_HOST || '127.0.0.1';
// The folder FireController shares with a service on its own machine. With it,
// both directions use Unix sockets and this service needs no network.
const sockets = process.env.FC_PAGE_PICTURE_SOCKETS || '';
// Optional address that serves the site inside a private network.
let connectTo = process.env.FC_PAGE_PICTURE_CONNECT_TO || '';
const idle = number('FC_PAGE_PICTURE_IDLE_MS', 15000);
const limit = number('FC_PAGE_PICTURE_LIMIT_MS', 30000);
const local = (name) => ['127.0.0.1', 'localhost', '[::1]'].includes(name);
const loopback = local(site.hostname);
if (process.env.FC_PAGE_PICTURE_ORIGIN !== site.origin || !(site.protocol === 'https:' || loopback))
  throw new Error('FC_PAGE_PICTURE_ORIGIN must be the FireController https origin without a path.');
if (connectTo && !/^[A-Za-z0-9.-]+:\d{1,5}$/u.test(connectTo))
  throw new Error('FC_PAGE_PICTURE_CONNECT_TO must be HOST:PORT.');
// The browser sends the sign-in there. Over https the certificate proves where
// it went; plain HTTP may not leave this machine.
if (connectTo && site.protocol !== 'https:' && !local(connectTo.split(':')[0]))
  throw new Error('FC_PAGE_PICTURE_CONNECT_TO may only lead to another address when FC_PAGE_PICTURE_ORIGIN is https.');
if (sockets && connectTo) throw new Error('FC_PAGE_PICTURE_SOCKETS replaces FC_PAGE_PICTURE_CONNECT_TO. Set only one.');

// Any page of one project; FireController puts the caller's own project in front.
const PATH =
  /^\/projects\/[A-Za-z0-9][A-Za-z0-9_-]*(?:\/[A-Za-z0-9_-]+)*(?:\?[A-Za-z0-9_.~%&=+-]+)?(?:#[A-Za-z0-9_-]+)?$/u;
const COOKIE = /^(?:__Host-fc-browser|fc-local-browser)-[0-9a-f]{32}$/u;
const MAX_IMAGE = 2 << 20;
const MAX_TEXT = 64 << 10;

// The browser can't open a Unix socket, so a loopback port leads it to the
// site's socket.
if (sockets && site.protocol === 'http:') {
  const tunnel = createTunnel((browserSide) => {
    const siteSide = connect(join(sockets, 'site.sock'));
    for (const [from, to] of [
      [browserSide, siteSide],
      [siteSide, browserSide],
    ]) {
      from.on('error', () => to.destroy());
      from.on('close', () => to.destroy());
      from.pipe(to);
    }
  });
  await new Promise((resolve, reject) => tunnel.once('error', reject).listen(0, '127.0.0.1', resolve));
  connectTo = `127.0.0.1:${tunnel.address().port}`;
}

// Nothing but the site resolves, so the browser cannot look up another host.
const sitePort = site.port || (site.protocol === 'https:' ? '443' : '80');
// Chromium EXCLUDE matches the hostname without IPv6 URL brackets, whereas
// an explicit port-specific MAP matches the bracketed host:port spelling.
const excludeHost = site.hostname.startsWith('[') ? site.hostname.slice(1, -1) : site.hostname;
const rules = connectTo
  ? `MAP ${site.hostname}:${sitePort} ${connectTo}, MAP * ~NOTFOUND`
  : `MAP * ~NOTFOUND, EXCLUDE ${excludeHost}`;

let browser = null;
// The startup lease includes custody of a late browser until it actually closes.
let starting = null;
// Hold the old browser until the driver confirms close, including idle retirement.
let retiring = null;
let closing = null;
let line = Promise.resolve();
let waiting = 0;

function cancelIdleClose() {
  clearTimeout(closing);
  closing = null;
}

async function closeBrowser() {
  cancelIdleClose();
  if (retiring) return retiring.grace;
  if (!browser) return;
  const old = browser;
  const lease = {};
  retiring = lease;
  // A stuck driver must not overlap a replacement browser. As with a stuck
  // startup, the isolated service exits so its container can retire the
  // processes. The queue can refuse promptly while retirement owns the slot.
  lease.watchdog = setTimeout(() => {
    if (retiring === lease) process.exit(1);
  }, limit + 3000);
  const closed = Promise.resolve().then(() => old.close()).then(() => {
    clearTimeout(lease.watchdog);
    if (retiring === lease) {
      browser = null;
      retiring = null;
    }
  }, () => process.exit(1));
  lease.grace = soon(closed);
  return lease.grace;
}

// Bound the wait, not the custody: a pending close retains its retirement
// lease until confirmed, so a later request must refuse rather than launch.
const soon = async (work) => {
  let timer;
  try {
    return await Promise.race([
      Promise.resolve(work).catch(() => undefined),
      new Promise((resolve) => { timer = setTimeout(resolve, 3000); }),
    ]);
  } finally {
    clearTimeout(timer);
  }
};

async function take(request, response) {
  cancelIdleClose();
  if (response.destroyed) return;
  if (starting || retiring) return answer(response, 502, { error: 'capture_failed' });
  let timer;
  let over = false;
  // This clock starts before browser startup, not after it. Leave a small
  // margin for encoding the response before the outer request timer fires.
  const captureDeadline = Date.now() + limit - Math.min(250, Math.floor(limit / 10));
  const abandoned = new Promise((_, reject) => {
    timer = setTimeout(() => reject(new Error('timeout')), limit);
    response.once('close', () => reject(new Error('gone')));
  });
  abandoned.catch(() => undefined);
  const work = async () => {
    if (browser && !browser.isConnected()) {
      await closeBrowser();
      if (over || retiring) throw new Error('retirement pending');
    }
    if (!browser) {
      const lease = {};
      starting = lease;
      try {
        const started = await launch([`--host-resolver-rules=${rules}`, '--disable-dev-shm-usage'], limit / 2);
        if (over) {
          await started.close().catch(() => process.exit(1));
          throw new Error('late');
        }
        browser = started;
      } finally {
        clearTimeout(lease.watchdog);
        if (starting === lease) starting = null;
      }
    }
    // Phone text is unreadable at one pixel per point; desktop is not.
    return capture(browser, {
      origin: site.origin,
      target: request.path,
      size: request.size,
      scrollTo: request.scroll_to,
      scale: request.size === 'phone' ? 2 : 1,
      cookie: { name: request.cookie_name, value: request.cookie_value },
      settleBudget: Math.max(1000, limit - 8000),
      captureDeadline,
    });
  };
  const running = work();
  running.catch(() => undefined);
  try {
    const { image, text, state, address, page_height, scrolled_to, section_found, cut_off, failed_requests } =
      await Promise.race([running, abandoned]);
    if (image.length > MAX_IMAGE) throw new Error('size');
    let words = Buffer.from(text).subarray(0, MAX_TEXT).toString('utf8');
    while (Buffer.byteLength(words) > MAX_TEXT) words = words.slice(0, -1);
    answer(response, 200, {
      state: state === 'ready' ? 'ready' : 'still_loading',
      address,
      page_height,
      scrolled_to,
      section_found,
      cut_off,
      failed_requests,
      text: words,
      image: image.toString('base64'),
    });
  } catch (error) {
    if (error instanceof NoPage) return answer(response, 404, { error: 'no_page' });
    over = true;
    if (starting) {
      const lease = starting;
      // The driver normally times out startup itself. If it never settles,
      // exit the isolated browser service rather than overlap another launch.
      // The Deployment restarts the container and retires its browser processes.
      lease.watchdog = setTimeout(() => {
        if (starting === lease) process.exit(1);
      }, limit + 3000);
    }
    // Retire this browser; no replacement may launch until close is confirmed.
    answer(response, 502, { error: 'capture_failed' });
    await closeBrowser();
    await soon(running);
  } finally {
    clearTimeout(timer);
  }
}

function answer(response, status, body) {
  if (response.destroyed || response.headersSent) return;
  response.writeHead(status, { 'Content-Type': 'application/json', 'Cache-Control': 'no-store' });
  response.end(JSON.stringify(body));
}

async function read(request, response) {
  const parts = [];
  let size = 0;
  for await (const part of request.iterator({ destroyOnReturn: false })) {
    size += part.length;
    if (size > 16 << 10) {
      // Returning from the default iterator destroys the underlying socket.
      // Stop collecting bytes, close after the typed response, and never wait
      // for the client to finish an oversized upload.
      request.pause();
      response.shouldKeepAlive = false;
      response.setHeader('Connection', 'close');
      return null;
    }
    parts.push(part);
  }
  try {
    const body = JSON.parse(Buffer.concat(parts).toString('utf8'));
    const valid =
      body !== null && typeof body === 'object' && !Array.isArray(body) &&
      body.origin === site.origin &&
      typeof body.path === 'string' && PATH.test(body.path) &&
      typeof body.size === 'string' && Object.hasOwn(SIZES, body.size) &&
      // The container goes live just before the FireController that sends scroll_to.
      (body.scroll_to === undefined ||
        (typeof body.scroll_to === 'string' && Buffer.byteLength(body.scroll_to) <= 200)) &&
      typeof body.cookie_name === 'string' && COOKIE.test(body.cookie_name) &&
      typeof body.cookie_value === 'string' && /^[A-Za-z0-9_=-]{1,4096}$/u.test(body.cookie_value);
    return valid ? body : null;
  } catch {
    return null;
  }
}

const server = createServer(async (request, response) => {
  try {
    if (request.method === 'GET' && request.url === '/healthz') return answer(response, 200, { status: 'ok' });
    if (request.method !== 'POST' || request.url !== '/capture') return answer(response, 404, { error: 'not_found' });
    const wanted = await read(request, response);
    if (!wanted) return answer(response, 400, { error: 'invalid_request' });
    // FireController sends one at a time; this only guards against overlap.
    if (waiting >= 4) return answer(response, 429, { error: 'busy' });
    waiting += 1;
    line = line.then(() => take(wanted, response)).catch(() => answer(response, 502, { error: 'capture_failed' }));
    await line;
    waiting -= 1;
    if (waiting === 0) {
      // Refused or already-abandoned requests also reach this point. Never
      // overwrite a still-owned idle timer with a second callback.
      cancelIdleClose();
      closing = setTimeout(closeBrowser, idle);
    }
  } catch {
    answer(response, 400, { error: 'invalid_request' });
  }
});
server.requestTimeout = 10000;
if (sockets) {
  const path = join(sockets, 'service.sock');
  rmSync(path, { force: true }); // left by the container before this one
  server.listen(path, () => console.log('Page picture service ready on its socket'));
} else server.listen(port, host, () => console.log(`Page picture service ready on ${host}:${port}`));
for (const signal of ['SIGTERM', 'SIGINT'])
  process.once(signal, async () => {
    server.close();
    await closeBrowser();
    process.exit(0);
  });
