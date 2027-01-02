// The page picture browser service. FireController asks it for one picture at a
// time; it holds no credential, keeps nothing and opens one configured site.
// The browser starts for the first request and closes once the line is empty.
import { createServer } from 'node:http';
import { capture, launch, SIZES } from './capture.mjs';

const number = (name, fallback) => {
  const value = Number(process.env[name] ?? fallback);
  if (!Number.isInteger(value) || value < 1) throw new Error(`${name} must be a positive whole number.`);
  return value;
};
const site = new URL(process.env.FC_PAGE_PICTURE_ORIGIN ?? '');
const port = number('FC_PAGE_PICTURE_PORT', 8090);
const host = process.env.FC_PAGE_PICTURE_HOST || '127.0.0.1';
// Optional address that serves the site inside a private network.
const connectTo = process.env.FC_PAGE_PICTURE_CONNECT_TO || '';
const idle = number('FC_PAGE_PICTURE_IDLE_MS', 15000);
const limit = number('FC_PAGE_PICTURE_LIMIT_MS', 30000);
const loopback = ['127.0.0.1', 'localhost', '[::1]'].includes(site.hostname);
if (process.env.FC_PAGE_PICTURE_ORIGIN !== site.origin || !(site.protocol === 'https:' || (site.protocol === 'http:' && loopback)))
  throw new Error('FC_PAGE_PICTURE_ORIGIN must be the FireController https origin without a path.');
if (connectTo && !/^[A-Za-z0-9.-]+:\d{1,5}$/u.test(connectTo))
  throw new Error('FC_PAGE_PICTURE_CONNECT_TO must be HOST:PORT.');

// Mirror the browser/core retained project identity and Go url.PathEscape's
// segment encoding. The caller's exact raw ID remains in the session binding;
// only its one URL segment is escaped. Item paths keep their old ASCII grammar.
function projectPathMatches(path, project) {
  if (typeof path !== 'string' || typeof project !== 'string' || !project ||
      project === '.' || project === '..' || /[\/\\%?#\p{White_Space}\p{Control}\p{Surrogate}]/u.test(project)) return false;
  const bytes = Buffer.from(project, 'utf8');
  if (bytes.length > 128) return false;
  const escaped = Array.from(bytes, byte => {
    const char = String.fromCharCode(byte);
    return /[A-Za-z0-9._~$&+:=@-]/u.test(char)
      ? char : '%' + byte.toString(16).toUpperCase().padStart(2, '0');
  }).join('');
  const root = '/projects/' + escaped;
  return path === root || (path.startsWith(root + '/') &&
    path.slice(root.length + 1).split('/').every(segment => segment.length > 0 && !/[^A-Za-z0-9_-]/u.test(segment)));
}
const COOKIE = /^(?:__Host-fc-browser|fc-local-browser)-[0-9a-f]{32}$/u;
const MAX_IMAGE = 2 << 20;
const MAX_TEXT = 64 << 10;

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
  const scrollTo = request.scroll_to?.trim() ?? '';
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
      requireRequestedRoute: true,
      size: request.size,
      scrollTo,
      scale: request.size === 'phone' ? 2 : 1,
      cookie: { name: request.cookie_name, value: request.cookie_value },
      binding: {version:1, projectID:request.project_id, instanceID:request.instance_id, sessionID:request.session_id, expiresAt:request.expires_at, selectedworkerID:request.worker_id},
      settleBudget: Math.max(1000, limit - 8000),
      captureDeadline,
    });
  };
  const running = work();
  running.catch(() => undefined);
  try {
    const { image, text, state, page_height, scrolled_to, section_found, cut_off, failed_requests } = await Promise.race([running, abandoned]);
    if (image.length > MAX_IMAGE) throw new Error('size');
    let words = Buffer.from(text).subarray(0, MAX_TEXT).toString('utf8');
    while (Buffer.byteLength(words) > MAX_TEXT) words = words.slice(0, -1);
    answer(response, 200, {
      state: state === 'ready' ? 'ready' : 'still_loading',
      page_height,
      ...(scrollTo ? { scrolled_to, section_found } : {}),
      cut_off,
      failed_requests,
      text: words,
      image: image.toString('base64'),
    });
  } catch {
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
      projectPathMatches(body.path, body.project_id) &&
      (body.scroll_to === undefined ||
        (typeof body.scroll_to === 'string' && Buffer.byteLength(body.scroll_to) <= 200)) &&
      typeof body.size === 'string' && Object.hasOwn(SIZES, body.size) &&
      typeof body.cookie_name === 'string' && COOKIE.test(body.cookie_name) &&
      typeof body.session_id === 'string' && /^[a-f0-9]{32}$/u.test(body.session_id) && body.cookie_name.endsWith("-"+body.session_id) &&
      typeof body.instance_id === 'string' && /^[A-Za-z0-9_-]{1,128}$/u.test(body.instance_id) &&
      typeof body.expires_at === "string" && Number.isFinite(Date.parse(body.expires_at)) && Date.parse(body.expires_at) > Date.now() && Date.parse(body.expires_at) <= Date.now()+125000 &&
      typeof body.worker_id === "string" && /^[A-Za-z0-9_-]{0,128}$/u.test(body.worker_id) &&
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
server.listen(port, host, () => console.log(`Page picture service ready on ${host}:${port}`));
for (const signal of ['SIGTERM', 'SIGINT'])
  process.once(signal, async () => {
    server.close();
    await closeBrowser();
    process.exit(0);
  });
