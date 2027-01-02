// One browser, one page at a time. Never print request headers, paths, query
// strings, response values or library errors (some contain login details).
import { readFile } from 'node:fs/promises';
import { randomBytes } from 'node:crypto';
import { installFont, launch } from './capture.mjs';
import { measurePopup, slowPhone, warmPreviousBuild } from './first-visit.mjs';
import { isEntryPoint, loadProfile, signIn } from './pageshot.mjs';

const local = process.argv[2] === '--fixture';
const phone = local && !!process.env.FC_TRAFFIC_PRIOR;
let phase = 'setup';
const need = (ok) => {
  if (!ok) throw new Error();
};

async function fixture() {
  // Only the disposable packaged-smoke daemon may receive fixture writes.
  const { origin, instance, project, worker, credential, adminFile, observation } = JSON.parse(
    await readFile(process.argv[3], 'utf8'),
  );
  need(/^http:\/\/127\.0\.0\.1:\d+$/.test(origin));
  const token = (await readFile(credential, 'utf8')).trim();
  const admin = (await readFile(adminFile, 'utf8')).trim();
  const prefix = origin + '/api/v1/projects/' + encodeURIComponent(project);
  async function write(route, body, method = 'POST') {
    const response = await fetch(prefix + route, {
      method,
      redirect: 'error',
      signal: AbortSignal.timeout(5000),
      headers: {
        Authorization: 'Bearer ' + (route === '/reviews/observations' ? admin : token),
        'X-FC-Instance': instance,
        'X-FC-Worker': worker,
        'Idempotency-Key': randomBytes(16).toString('hex'),
        'Content-Type': 'application/json',
      },
      body: JSON.stringify(body),
    });
    if (!response.ok) phase += ' HTTP ' + response.status;
    need(response.ok);
    return response;
  }
  // Use the real observation handler to advance the snapshot so the
  // benchmark exercises changed queue and archive reads as well as 304s.
  async function observe() {
    observation.observed_at = new Date().toISOString();
    const response = await write('/reviews/observations', observation);
    const receipt = await response.json();
    need(receipt.revision === observation.expected_revision + 1);
    observation.expected_revision = receipt.revision;
    return receipt.id;
  }
  phase = 'fixture queue';
  await observe();
  phase = 'fixture jobs and changes';
  for (let n = 1; n <= 25; ++n) {
    const created = await write('/jobs', { title: 'Example job ' + n, brief: 'A synthetic brief.', worker_id: worker });
    const { id, revision } = await created.json();
    const changed = await write(
      '/jobs/' + encodeURIComponent(id),
      {
        expected_revision: revision,
        progress: { summary: 'Progress on example job ' + n, next: 'Check the next step.' },
        what_changed: {
          size: 'big',
          title: 'Change ' + n,
          body: ('The details of example change ' + n + '. ').repeat(8),
        },
      },
      'PATCH',
    );
    await changed.body.cancel();
  }
  phase = 'fixture sign-in';
  const id = randomBytes(16).toString('hex');
  const response = await write('/browser-session', { session_id: id, allow_writes: false, project_switching: false });
  const view = await response.json();
  need(view.allow_writes === false && view.can_edit_presentation === false);
  const binding = {version:1, projectID:view.project_id, instanceID:view.instance_id, sessionID:view.session_id, expiresAt:view.expires_at, selectedworkerID:''};
  const name = 'fc-local-browser-' + id;
  const pair = response.headers.getSetCookie().find((line) => line.startsWith(name + '='));
  return { origin, project, observe, binding, cookie: { name, value: pair.split(';')[0].slice(name.length + 1) } };
}

async function live() {
  need(process.argv[2] === '--live');
  const profile = await loadProfile();
  const {cookie, binding} = await signIn(profile);
  return { origin: profile.origin, project: binding.projectID, cookie, binding };
}

export function streamMeter(cdp) {
  const streams = new Set();
  let decoded = 0, encoded = 0,
    starts = 0;
  cdp.on('Network.responseReceived', ({ requestId, response }) => {
    if (response.mimeType === 'text/event-stream') {
      streams.add(requestId);
      starts++;
    }
  });
  cdp.on('Network.dataReceived', ({ requestId, dataLength, encodedDataLength }) => {
    if (!streams.has(requestId)) return;
    decoded += dataLength;
    encoded += encodedDataLength;
  });
  return () => {
    const result = [starts, encoded, decoded];
    starts = encoded = decoded = 0;
    return result;
  };
}

export function transferredBody(status, transfer, encoded, decoded) {
  // Chromium can report the cached response's status after validation.
  // A headers-only transfer has the fixed 300-byte timing overhead.
  return !transfer || transfer === 300 || status === 304 ? [0, 0] : [encoded, decoded];
}

// Report only a category count for failed API reads. Cancellation is
// ambiguous in Chromium; it cannot be classified as a transport failure.
function isTrafficTransportFailure(request, origin) {
  try {
    const url = new URL(request.url());
    const error = request.failure()?.errorText;
    return (
      ['http:', 'https:'].includes(url.protocol) &&
      url.origin === origin &&
      !url.username &&
      !url.password &&
      url.pathname.startsWith('/api/') &&
      !url.pathname.endsWith('/stream') &&
      request.method() === 'GET' &&
      typeof error === 'string' &&
      error.length > 0 &&
      error !== 'net::ERR_ABORTED'
    );
  } catch {
    return false;
  }
}

export function trafficTransportFailures(page, origin) {
  let count = 0;
  page.on('requestfailed', (request) => {
    if (isTrafficTransportFailure(request, origin)) count++;
  });
  return () => {
    const failures = count;
    count = 0;
    return failures;
  };
}

// Navigation/resource timing gives compressed body bytes, independent of
// HTTP version. A cache hit has a decoded size but transfers no response body.
async function meter(page, pageName, origin) {
  const cdp = await page.context().newCDPSession(page);
  await cdp.send('Network.enable');
  if (phone) await slowPhone(page, cdp, pageName);
  const takeStream = streamMeter(cdp);
  // Playwright's simulated clock stubs performance.getEntriesByType().
  // Observe actual completed requests independently of that clock.
  await page.addInitScript(() => {
    const rows = [];
    const observer = new PerformanceObserver((list) => rows.push(...list.getEntries()));
    for (const type of ['resource', 'navigation']) observer.observe({ type, buffered: true });
    window.takeTraffic = () => [...rows.splice(0), ...observer.takeRecords()];
  });
  // Sum only known field names. Never emit free-form object keys or values.
  const fields = {},
    analyses = [];
  const names = [
    'recent_runs',
    'latest_attempts',
    'observation',
    'progress_summary',
    'progress',
    'work',
    'body',
    'findings',
    'title',
    'areas',
    'worker_id',
  ];
  page.on('response', (response) => {
    const url = new URL(response.url());
    if (
      url.origin !== new URL(page.url()).origin ||
      !url.pathname.startsWith('/api/') ||
      response.status() !== 200 ||
      !response.headers()['content-type']?.includes('application/json')
    )
      return;
    analyses.push(
      response
        .json()
        .then((answer) => {
          for (const row of [answer, ...(answer?.items ?? []), ...(answer?.jobs?.items ?? [])]) {
            for (const field of names) {
              if (row?.[field] !== undefined)
                fields[field] = (fields[field] ?? 0) + Buffer.byteLength(JSON.stringify(row[field]));
            }
          }
        })
        .catch(() => {}),
    );
  });
  const pending = new Set();
  page.on('request', (request) => {
    if (!new URL(request.url()).pathname.endsWith('/stream')) pending.add(request);
  });
  page.on('requestfinished', (request) => pending.delete(request));
  page.on('requestfailed', (request) => pending.delete(request));
  const takeTransportFailures = trafficTransportFailures(page, origin);
  return async (name, visit) => {
    for (let i = 0; pending.size && i < 100; ++i) await page.waitForTimeout(50);
    need(!pending.size);
    const entries = await page.evaluate(
      (documentRead) => {
        // Chromium can report a navigation more than once as timing fields
        // settle. Only one top-level document belongs to this page load.
        const entries = window.takeTraffic();
        const navigation = entries.findLastIndex((x) => x.entryType === 'navigation');
        return entries
          .filter((x, i) => x.entryType !== 'navigation' || (documentRead && i === navigation))
          .filter((x) => !new URL(x.name).pathname.endsWith('/stream'))
          .filter((x) => x.name.startsWith(location.origin + '/'))
          .map((x) => {
            const path = new URL(x.name).pathname;
            const kind =
              path === '/browser-build.json'
                ? 'build'
                : path.endsWith('.js')
                  ? 'code'
                  : path.endsWith('.css')
                    ? 'styles'
                    : /\.woff2?$/.test(path)
                      ? 'fonts'
                      : /\.(png|svg|ico|webp)$/.test(path)
                        ? 'images'
                        : path.startsWith('/api/')
                          ? 'data'
                          : 'document';
            const route =
              kind === 'data'
                ? path.replace(/^\/api\/v1\/projects\/[^/]+/, '').replace(/\/(?:[\w-]+_[\w-]+|\d+)(?=\/|$)/g, '/:id') ||
                  'project'
                : kind;
            return [
              kind,
              route,
              x.encodedBodySize,
              x.decodedBodySize,
              x.responseStatus,
              x.transferSize,
              Math.round(x.startTime),
              Math.round(x.responseStart),
              Math.round(x.responseEnd),
            ];
          });
      },
      visit === 'first' ||
        visit === 'return' ||
        visit === 'after-deploy' ||
        visit === 'navigation-base' ||
        (name !== 'rounds' && visit === 'replay-base'),
    );
    const groups = {},
      routes = {};
    function count(table, key, n, compressed, decoded) {
      const v = (table[key] ??= [0, 0, 0]);
      v[0] += n;
      v[1] += compressed;
      v[2] += decoded;
    }
    const errors = [];
    for (const [kind, route, encodedBody, decodedBody, status, network] of entries) {
      if (status >= 400) errors.push([route, status]);
      if (!network) continue;
      const [compressed, decoded] = transferredBody(status, network, encodedBody, decodedBody);
      count(groups, kind, 1, compressed, decoded);
      if (kind === 'data') count(routes, route, 1, compressed, decoded);
    }
    const stream = takeStream();
    if (stream.some(Boolean)) count(groups, 'stream', ...stream);
    if (visit === 'first' || visit === 'return' || visit === 'after-deploy') need(groups.document && groups.data);
    let timing;
    if (phone) {
      const [usefulMS, offset] = await page.evaluate(
        (popup) =>
          popup ? [Math.round(window.popupMS), Math.round(window.popupStart)] : [Math.round(window.usefulAt), 0],
        name === 'rounds',
      );
      need(usefulMS > 0);
      const timeline = entries
        .filter((entry) => entry[5])
        .map(([, route, encoded, decoded, status, transfer, start, response, end]) => [
          route,
          transferredBody(status, transfer, encoded, decoded)[0],
          start - offset,
          response - offset,
          end - offset,
        ]);
      timing = { usefulMS, timeline };
    }
    await Promise.all(analyses.splice(0));
    console.log(JSON.stringify({ name, visit, groups, routes, fields, errors, transportFailures: takeTransportFailures(), timing }));
    for (const field of Object.keys(fields)) delete fields[field];
    if (local && process.env.FC_TRAFFIC_PICTURES && (visit === 'first' || visit === 'open')) {
      await page.screenshot({ path: process.env.FC_TRAFFIC_PICTURES + '/' + name + '.png' });
    }
  };
}

async function settled(page) {
  await page.waitForSelector('nav.navigation', { state: 'attached' });
  await page.locator('.page-skeleton:visible').first().waitFor({ state: 'hidden' });
  await page.waitForTimeout(700);
}

// Exercise the real browser timers and real API reads, without generating
// review work. Only the disposable daemon gets an artificial event source.
async function replaySetup(page) {
  await page.clock.install();
  await page.addInitScript(() => {
    const original = window.fetch;
    window.fetch = async (input, init) => {
      const url = new URL(input instanceof Request ? input.url : input, location.href);
      if (!url.pathname.endsWith('/project-events/stream')) return original(input, init);
      const stream = new ReadableStream({
        start(controller) {
          let sequence = 0;
          window.feedTraffic = ({ busy, snapshot }) => {
            const event_cursor = 'sample_' + ++sequence;
            const event_type = snapshot ? 'review.observed' : 'review.activity_observed';
            const resource_id = snapshot ?? 'review_attempt_' + 'a'.repeat(32);
            const data = {
              items: [{ event_type, resource_id, revision: sequence, event_cursor }],
              event_cursor,
              has_more: false,
            };
            const frame = busy
              ? 'event: project-events\nid: ' + event_cursor + '\ndata: ' + JSON.stringify(data) + '\n\n'
              : ': keepalive\n\n';
            controller.enqueue(new TextEncoder().encode(frame));
          };
          init.signal.addEventListener('abort', () => controller.close(), { once: true });
        },
      });
      return new Response(stream, { headers: { 'Content-Type': 'text/event-stream' } });
    };
  });
}

export async function replayClockTick(page, pending) {
  const drain = async () => {
    for (let i = 0; pending.size && i < 100; ++i) await page.waitForTimeout(50);
    need(!pending.size);
  };
  await page.clock.fastForward(500);
  await page.waitForTimeout(60);
  await drain();
  await page.clock.fastForward(29500);
  await page.waitForTimeout(100);
  await drain();
}

async function replay(page, name, record, observe) {
  await page.waitForFunction(() => typeof window.feedTraffic === 'function');
  const pending = new Set();
  const start = (request) => {
    if (!new URL(request.url()).pathname.endsWith('/stream')) pending.add(request);
  };
  const finish = (request) => pending.delete(request);
  page.on('request', start);
  page.on('requestfinished', finish);
  page.on('requestfailed', finish);
  for (const busy of [false, true]) {
    for (let tick = 0; tick < 20; ++tick) {
      const snapshot = busy && tick % 2 === 0 ? await observe() : undefined;
      await page.evaluate((event) => window.feedTraffic(event), { busy, snapshot });
      await replayClockTick(page, pending);
    }
    await record(name, busy ? 'review-replay-600s' : 'idle-replay-600s');
  }
  page.off('request', start);
  page.off('requestfinished', finish);
  page.off('requestfailed', finish);
}

async function measure(browser, { origin, project, cookie, binding, observe }, afterDeploy = false) {
  const simulate = local && process.env.FC_TRAFFIC_REPLAY === '1';
  const pull = local ? 123 : Number(process.argv[3]);
  need(Number.isSafeInteger(pull) && pull > 0);
  const paths = {
    start: '',
    queue: '/reviews',
    pull: '/reviews/pulls/' + pull,
    review: null,
    jobs: '', // This stack still opens the jobs list at the project root.
    job: null,
    workers: '/workers',
    inbox: '/inbox',
    health: '/health',
  };
  const dwell = Number(process.env.FC_TRAFFIC_SECONDS || 0);
  need(Number.isInteger(dwell) && dwell >= 0 && dwell <= 600);
  const open = async (name, url) => {
    const context = await browser.newContext({
      viewport: phone ? { width: 390, height: 844 } : { width: 1440, height: 900 },
      isMobile: phone,
      hasTouch: phone,
      serviceWorkers: 'block',
    });
    await installFont(context, Date.now() + 10000);
    await context.addInitScript(({origin, binding}) => {
      if (location.origin === origin && !sessionStorage.getItem('firecontroller.browser-session.v1'))
        sessionStorage.setItem('firecontroller.browser-session.v1', JSON.stringify(binding));
    }, {origin, binding});
    await context.addCookies([
      { ...cookie, url: origin, secure: origin.startsWith('https:'), httpOnly: true, sameSite: 'Strict' },
    ]);
    if (afterDeploy) await warmPreviousBuild(context, url);
    const page = await context.newPage();
    page.setDefaultTimeout(15000);
    return { page, record: await meter(page, name, origin) };
  };
  const rounds = async (page, record, visit) => {
    // A read-only fixture cannot open an editor. Older builds omit it altogether.
    if (!(await page.locator('summary[aria-label="CLI rounds"]:visible, summary[aria-label="Hosted rounds"]:visible').count())) return;
    phase = 'rounds popup ' + visit;
    if (phone) await measurePopup(page);
    await page
      .locator('summary[aria-label="CLI rounds"]:visible, summary[aria-label="Hosted rounds"]:visible')
      .first()
      .click();
    phase += ' dialog';
    await page.locator('.review-rounds-editor:visible').waitFor();
    await page.waitForTimeout(600);
    await record('rounds', visit);
    if (visit === 'replay-base') {
      await replay(page, 'rounds', record, observe);
      await page.locator('.review-rounds-editor:visible').waitFor();
    }
    phase += ' close';
    await page.keyboard.press('Escape');
    await page.locator('.review-rounds-editor:visible').waitFor({ state: 'hidden' });
  };
  const base = origin + '/projects/' + encodeURIComponent(project);
  const visits = Object.keys(paths);
  // Resume after completed visits without repeating live reads.
  const from = visits.indexOf(process.env.FC_TRAFFIC_FROM ?? 'start');
  need(from >= 0 && paths[visits[from]] !== null);
  for (const name of visits.slice(from)) {
    phase = name + ' first';
    if (paths[name] === null) continue;
    const { page, record } = await open(name, base + paths[name]);
    await page.goto(base + paths[name]);
    if (phone) {
      phase = name + ' useful content';
      await page.waitForFunction(() => window.usefulAt > 0);
    }
    await settled(page);
    if (local) {
      // The empty personal inbox on this fixture is larger than its badge.
      const questions = await page.evaluate(() =>
        performance
          .getEntriesByType('resource')
          .filter((entry) => new URL(entry.name).pathname.endsWith('/my-questions'))
          .map((entry) => new URL(entry.name).search),
      );
      if (questions.length) need(questions.length === 1 && questions[0] === (['jobs', 'job', 'inbox'].includes(name) ? '' : '?view=count'));
    }
    if (local && name === 'health') {
      // Opening Health directly must load both its board and the accompanying stylesheet.
      const board = page.locator('.health-board');
      await board.waitFor();
      need(await board.evaluate((element) => getComputedStyle(element).display === 'grid'));
    }
    await record(name, afterDeploy ? 'after-deploy' : 'first');
    if (local && name === 'queue') await rounds(page, record, afterDeploy ? 'open-after-deploy' : 'open');
    if (name === 'pull' || name === 'jobs') {
      const target = name === 'pull' ? 'reviews/runs' : 'jobs';
      const href = await page
        .locator('.main-content a[href*="/' + target + '/"]')
        .first()
        .getAttribute('href');
      const link = new URL(href, origin);
      need(link.origin === origin && link.pathname.includes('/' + target + '/'));
      paths[name === 'pull' ? 'review' : 'job'] =
        link.pathname.slice(link.pathname.indexOf('/' + target + '/')) + link.search;
    }
    if (phone) {
      await page.context().close();
      continue;
    }
    phase = name + ' return';
    await page.reload();
    await settled(page);
    await record(name, 'return');
    if (local && name === 'queue') await rounds(page, record, 'reopen');
    if (simulate) {
      phase = name + ' local replay';
      await replaySetup(page);
      await page.reload();
      await settled(page);
      await record(name, 'replay-base');
      await replay(page, name, record, observe);
      if (name === 'queue') await rounds(page, record, 'replay-base');
    }
    if (dwell && (!process.env.FC_TRAFFIC_PAGE || process.env.FC_TRAFFIC_PAGE === name)) {
      await page.waitForTimeout(dwell * 1000);
      await record(name, 'open-' + dwell + 's');
    }
    await page.context().close();
  }
  if (phone) return;
  const { page, record } = await open();
  await page.goto(base);
  await settled(page);
  await record('start', 'navigation-base');
  const home = new URL(page.url()).pathname;
  for (const name of [...Object.keys(paths).slice(1), 'start']) {
    if (paths[name] === null) continue;
    phase = name + ' navigation';
    const target = home + paths[name];
    if (new URL(page.url()).pathname === target && name === 'jobs') continue;
    const link = page.locator('a').filter({ visible: true });
    const index = await link.evaluateAll(
      (links, path) => links.findIndex((a) => a.origin === location.origin && a.pathname + a.search === path),
      target,
    );
    if (index < 0) {
      // Use the same router's history listener for pages reached via a menu.
      await page.evaluate((path) => {
        history.pushState({}, '', path);
        dispatchEvent(new PopStateEvent('popstate'));
      }, target);
    } else await link.nth(index).click();
    await page.waitForURL((url) => url.pathname === target.split('?')[0]);
    await settled(page);
    await record(name, 'navigate');
    if (local && name === 'queue') await rounds(page, record, 'navigate');
  }
  await page.context().close();
}

if (await isEntryPoint(import.meta, process.argv[1], process.execArgv)) {
  let browser;
  try {
    const source = await (local ? fixture() : live());
    phase = 'launch';
    browser = await launch();
    await measure(browser, source);
    if (phone) await measure(browser, source, true);
  } catch (error) {
    console.error('Traffic measurement failed during ' + phase + (error.name === 'TimeoutError' ? ' (timeout)' : ''));
    process.exitCode = 1;
  } finally {
    await browser?.close();
  }
}
