import assert from 'node:assert/strict';
import { EventEmitter } from 'node:events';
import test from 'node:test';
import { capture, captureLoadingState, observeCaptureOrigin, MAX_FULL_HEIGHT, NoPage } from './capture.mjs';

const origin = 'https://controller.example';
function fakePage() {
  const page = new EventEmitter();
  let url = origin + '/projects/p';
  const frame = { url: () => url };
  page.mainFrame = () => frame;
  page.url = () => url;
  page.navigate = (next) => {
    url = next;
    page.emit('framenavigated', frame);
  };
  return page;
}

test('foreign final redirect and transient main navigation refuse capture', () => {
  const first = fakePage();
  const check = observeCaptureOrigin(first, origin);
  check(origin + '/projects/p');
  assert.throws(() => check('https://other.example/redirect'), /No picture was taken/);
  first.navigate('https://other.example/redirect');
  first.navigate(origin + '/projects/p');
  assert.throws(check, /No picture was taken/);
});

test('foreign HTTP response refuses capture even if the top-level URL remains unchanged', () => {
  const page = fakePage();
  const check = observeCaptureOrigin(page, origin);
  page.emit('response', { url: () => 'data:image/png;base64,AA' });
  page.emit('response', { url: () => origin + '/same' });
  check();
  page.emit('response', { url: () => 'https://other.example/foreign-resource' });
  assert.throws(check, /No picture was taken/);
});

test('loading check intersects the actual captured width and height', () => {
  const definitions = {};
  const save = (key, value) => {
    definitions[key] = Object.getOwnPropertyDescriptor(globalThis, key);
    Object.defineProperty(globalThis, key, { value, configurable: true, writable: true });
  };
  let top = 1000, left = 10;
  let readError = false;
  const node = { getBoundingClientRect: () => ({ width: 10, height: 20, top, bottom: top + 20, left, right: left + 10 }) };
  save('document', {
    documentElement: { scrollHeight: 20000 },
    body: { innerText: 'text' },
    querySelectorAll: () => [node],
    querySelector: (selector) => selector === '[data-fc-read-error="true"]' && readError ? node : null,
  });
  save('innerHeight', 900);
  save('innerWidth', 500);
  save('scrollX', 0);
  save('scrollY', 0);
  let visibility = 'visible';
  save('getComputedStyle', () => ({ visibility }));
  try {
    const waiting = (full) => captureLoadingState({full, maxFullHeight: MAX_FULL_HEIGHT, maxFullWidth:390}).waiting;
    assert.equal(waiting(false), false);
    assert.equal(waiting(true), true);
    assert.equal(captureLoadingState({full:false, maxFullHeight: MAX_FULL_HEIGHT, maxFullWidth:390, frame:true}).waiting, false);
    assert.equal(captureLoadingState({full:true, maxFullHeight: MAX_FULL_HEIGHT, maxFullWidth:390, frame:true}).waiting, true);
    top = MAX_FULL_HEIGHT;
    assert.equal(waiting(true), false);
    top = MAX_FULL_HEIGHT - 1;
    assert.equal(waiting(true), true);
    globalThis.scrollY = 300;
    assert.equal(waiting(true), false);
    top = 50;
    assert.equal(waiting(false), true);
    assert.equal(waiting(true), true);
    globalThis.scrollY = 0;
    left = 500;
    assert.equal(waiting(false), false);
    assert.equal(waiting(true), false);
    left = 499;
    assert.equal(waiting(false), true);
    assert.equal(waiting(true), false);
    left = 390;
    assert.equal(waiting(true), false);
    left = 389;
    assert.equal(waiting(true), true);
    left = -10;
    assert.equal(waiting(false), false);
    assert.equal(waiting(true), false);
    left = -9;
    assert.equal(waiting(false), true);
    assert.equal(waiting(true), true);
    left = -50;
    globalThis.scrollX = 100;
    assert.equal(waiting(false), false);
    assert.equal(waiting(true), true);
    globalThis.scrollY = 899.6;
    const frame = captureLoadingState({full:false,maxFullHeight:MAX_FULL_HEIGHT,maxFullWidth:390,frame:true});
    assert.equal(frame.scrolled, 899.6);
    assert.equal(frame.readError, false);
    readError = true;
    assert.equal(captureLoadingState({full:false,maxFullHeight:MAX_FULL_HEIGHT,maxFullWidth:390,frame:true}).readError, true);
    for (const hidden of ['hidden', 'collapse']) {
      visibility = hidden;
      assert.equal(waiting(true), false);
      assert.equal(waiting(false), false);
    }
  } finally {
    for (const [key, descriptor] of Object.entries(definitions)) {
      if (descriptor) Object.defineProperty(globalThis, key, descriptor);
      else delete globalThis[key];
    }
  }
});


test('capture rejects a redirected navigation before screenshot or text collection', async () => {
  const page = fakePage();
  let screenshots = 0, evaluations = 0, closed = false;
  page.goto = async () => {
    page.navigate('https://other.example/redirect');
    return { ok: () => true, url: () => page.url() };
  };
  page.evaluate = async () => { evaluations++; throw new Error('unsafe page evaluation'); };
  page.screenshot = async () => { screenshots++; throw new Error('unsafe screenshot'); };
  const context = {
    route: async () => {}, routeWebSocket: async () => {}, addInitScript: async () => {},
    newPage: async () => page,
    close: async () => { closed = true; },
  };
  await assert.rejects(
    capture({newContext: async () => context}, {origin, target: '/projects/p', size: 'desktop'}),
    /No picture was taken/,
  );
  assert.equal(screenshots, 0);
  assert.equal(evaluations, 0);
  assert.equal(closed, true);
});


test('canonical same-origin 404 remains NoPage, but foreign 404 refuses capture', async () => {
  for (const foreign of [false,true]) {
    const page=fakePage();
    page.goto=async()=>{
      if(foreign)page.navigate('https://other.example/missing');
      return {ok:()=>false,status:()=>404,url:()=>page.url()};
    };
    const context={route:async()=>{},routeWebSocket:async()=>{},addInitScript:async()=>{},
      newPage:async()=>page,close:async()=>{}};
    await assert.rejects(
      capture({newContext:async()=>context},{origin,target:'/projects/p/missing',size:'desktop'}),
      foreign ? /No picture was taken/ : NoPage,
    );
  }
});

function fakeCapture({ signedIn = false, signInForm = false, stuckFonts = false, stuck = '', nearDeadline = false, stuckClose = false, initialURL, settledURL } = {}) {
  const page = fakePage();
  const calls = { closed: 0, screenshots: 0, fonts: 0 };
  page.goto = async () => {
    if (initialURL) page.navigate(initialURL);
    return { ok: () => true, url: () => page.url() };
  };
  let loadingReads = 0;
  let navigatedDuringSettle = false;
  page.waitForTimeout = async () => { if (nearDeadline) await new Promise(resolve => setTimeout(resolve, 35)); };
  page.evaluate = async (fn, arg) => {
    if (fn === captureLoadingState ? stuck === (arg?.frame ? 'height' : 'loading') : String(fn).includes('body.innerText') && (stuck === 'text' || (stuck === 'after-text' && calls.screenshots > 0))) return new Promise(() => {});
    if (fn === captureLoadingState && !arg?.frame) {
      if (settledURL && !navigatedDuringSettle) {
        page.navigate(settledURL);
        navigatedDuringSettle = true;
      }
      if (nearDeadline && ++loadingReads === 2) await new Promise(resolve => setTimeout(resolve, 35));
      return { waiting: false, signedIn, signInForm, shape: '900:12' };
    }
    if (String(fn).includes('document.fonts.ready')) {
      calls.fonts++;
      if (stuckFonts) return new Promise(() => {});
      return;
    }
    if (String(fn).includes('scrollHeight')) return {height:900,scrolled:0,signedIn,signInForm};
    return 'Fixture text';
  };
  page.screenshot = async () => { calls.screenshots++; return Buffer.from('fixture'); };
  const context = { route: async () => {}, routeWebSocket: async () => {}, addInitScript: async () => {},
    addCookies: async () => {}, newPage: async () => page, close: async () => { calls.closed++; if (stuckClose) await new Promise(() => {}); } };
  return { browser: { newContext: async () => context }, calls };
}

test('hosted capture refuses a different same-origin settled target before reading text or taking a picture', async () => {
  for (const redirected of [
    '/projects/p/jobs/another',
    '/projects/other/jobs/wanted',
    '/projects/p/jobs/wanted?different=true',
    '/projects/p/jobs/wanted#unrequested',
    '/projects/p/jobs%2Fwanted',
  ]) {
    for (const navigation of [
      { initialURL: origin + redirected },
      { initialURL: origin + '/projects/p/jobs/wanted', settledURL: origin + redirected },
    ]) {
      const f = fakeCapture({ signedIn: true, ...navigation });
      await assert.rejects(capture(f.browser, {
        origin, target: '/projects/p/jobs/wanted', size: 'desktop',
        requireRequestedRoute: true, cookie: {name:'fixture',value:'fixture'},
      }), /different route/);
      assert.deepEqual(f.calls, { closed: 1, screenshots: 0, fonts: 0 });
    }
  }
});

test('hosted capture allows the exact target after authentication and normalized legacy ID encoding', async () => {
  const f = fakeCapture({ signedIn: true, initialURL: origin + '/signin',
    settledURL: origin + '/projects/p%2Btag/jobs/wanted' });
  const result = await capture(f.browser, {
    origin, target: '/projects/p+tag/jobs/wanted', size: 'desktop',
    requireRequestedRoute: true, cookie: {name:'fixture',value:'fixture'},
  });
  assert.equal(result.page, '/projects/p%2Btag/jobs/wanted');
  assert.deepEqual(f.calls, { closed: 1, screenshots: 1, fonts: 1 });
});

test('local capture still reports its actual same-origin redirect target', async () => {
  const f = fakeCapture({ initialURL: origin + '/projects/p/redirected' });
  const result = await capture(f.browser, { origin, target: '/projects/p', size: 'desktop' });
  assert.equal(result.page, '/projects/p/redirected');
  assert.deepEqual(f.calls, { closed: 1, screenshots: 1, fonts: 1 });
});

test('static capture settles without authenticated navigation, but authenticated captures refuse absent navigation', async () => {
  const unsigned = fakeCapture();
  const result = await capture(unsigned.browser, { origin, target: '/projects/p', size: 'desktop', settleBudget: 1000 });
  assert.equal(result.state, 'ready');
  assert.deepEqual(unsigned.calls, { closed: 1, screenshots: 1, fonts: 1 });
  const signed = fakeCapture();
  await assert.rejects(capture(signed.browser, { origin, target: '/projects/p', size: 'desktop', settleBudget: 20, cookie: {name:'fixture',value:'fixture'} }), /asked for a sign-in/);
  assert.deepEqual(signed.calls, { closed: 1, screenshots: 0, fonts: 0 });
});

test('unresolved fonts refuse capture within budget and close the context', async () => {
  const f = fakeCapture({ signedIn: true, stuckFonts: true });
  await assert.rejects(capture(f.browser, { origin, target: '/projects/p', size: 'desktop', settleBudget: 20, cookie: {name:'fixture',value:'fixture'} }), /fonts did not become ready/);
  assert.deepEqual(f.calls, { closed: 1, screenshots: 0, fonts: 1 });
});

test('local copy of a protected Controller without a key refuses its sign-in form', async () => {
  const local = fakeCapture({ signInForm: true });
  await assert.rejects(capture(local.browser, { origin, target: '/projects/p', size: 'desktop', settleBudget: 20 }), /asked for a sign-in/);
  assert.deepEqual(local.calls, { closed: 1, screenshots: 0, fonts: 0 });
});

test('hanging loading, height and text evaluation end safely and close the context', async () => {
  for (const stuck of ['loading', 'height', 'text', 'after-text']) {
    const f = fakeCapture({ signedIn: true, stuck });
    await assert.rejects(capture(f.browser, { origin, target: '/projects/p', size: 'desktop', settleBudget: 20, cookie: {name:'fixture',value:'fixture'} }), /Page capture timed out/);
    assert.equal(f.calls.closed, 1);
    assert.equal(f.calls.screenshots, stuck === 'after-text' ? 1 : 0);
  }
});

test('standalone capture bounds context creation and every setup step with one deadline', {timeout: 2000}, async t => {
  t.mock.timers.enable({ apis: ['Date', 'setTimeout'], now: 100000 });
  for (const stuck of ['context', 'route', 'routeWebSocket', 'addCookies', 'addInitScript', 'newPage']) {
    const page = fakePage();
    let browserClosed = 0, contextClosed = 0, navigated = 0, entered;
    page.goto = async () => { navigated++; throw new Error('must not navigate'); };
    const started = new Promise(resolve => { entered = resolve; });
    let finish;
    const hang = () => {
      entered();
      return new Promise(resolve => { finish = resolve; });
    };
    const context = {
      route: async () => {}, routeWebSocket: async () => {}, addCookies: async () => {},
      addInitScript: async () => {}, newPage: async () => page, close: async () => { contextClosed++; },
    };
    if (stuck !== 'context') context[stuck] = hang;
    const browser = {
      newContext: stuck === 'context' ? hang : async () => { t.mock.timers.tick(1000); return context; },
      close: async () => { browserClosed++; },
    };
    const runStandalone = async () => {
      try {
        await capture(browser, { origin, target: '/projects/p', size: 'desktop', settleBudget: 20,
          cookie: {name:'fixture',value:'fixture'} });
      } finally {
        await browser.close();
      }
    };
    const refused = assert.rejects(runStandalone(), {message:'Page capture timed out. No picture was taken.'});
    await started;
    // The 20ms settle preference and existing 5s reserve define the one
    // standalone deadline, not a fresh allowance after each setup step.
    t.mock.timers.tick(stuck === 'context' ? 5019 : 4019);
    assert.equal(browserClosed, 0);
    t.mock.timers.tick(1);
    await refused;
    assert.equal(browserClosed, 1);
    assert.equal(contextClosed, stuck === 'context' ? 0 : 1);
    assert.equal(navigated, 0);
    // A late setup result cannot start navigation after owner retirement.
    finish(stuck === 'context' ? context : undefined);
    await Promise.resolve();
    assert.equal(navigated, 0);
  }
});

test('an already expired hosted capture deadline does not acquire a browser context', async () => {
  let acquired = 0;
  await assert.rejects(capture({
    newContext: async () => {
      acquired++;
      throw new Error('must not acquire');
    },
  }, {origin, target:'/projects/p', size:'desktop', captureDeadline:Date.now() - 1}),
  {message:'Page capture timed out. No picture was taken.'});
  assert.equal(acquired, 0);
});

test('standalone capture refuses stuck context cleanup and releases browser owner', {timeout: 5000}, async () => {
  await Promise.all(['loading', ''].map(async stuck => {
    const f = fakeCapture({ signedIn: true, stuck, stuckClose: true });
    let browserClosed = false;
    f.browser.close = async () => { browserClosed = true; };
    const runStandalone = async () => {
      try {
        await capture(f.browser, {origin, target: '/projects/p', size: 'desktop', settleBudget: 20});
      } finally {
        // The standalone command's browser cleanup must become reachable
        // even when the capture's context did not close.
        await f.browser.close();
      }
    };
    await assert.rejects(runStandalone(), /The browser context did not close. No picture was taken./);
    assert.equal(browserClosed, true);
    assert.equal(f.calls.closed, 1);
    assert.equal(f.calls.screenshots, stuck ? 0 : 1);
  }));
});

test('a healthy final observation may finish just after the soft settle window', async () => {
  const f = fakeCapture({ signedIn: true, nearDeadline: true });
  const result = await capture(f.browser, { origin, target: '/projects/p', size: 'desktop', settleBudget: 60, cookie: {name:'fixture',value:'fixture'} });
  assert.equal(result.state, 'still-loading');
  assert.deepEqual(f.calls, { closed: 1, screenshots: 1, fonts: 1 });
});

test('slow navigation and a continually loading page preserve the final capture reserve', async t => {
  let now = 100000;
  t.mock.method(Date, 'now', () => now);
  const page = fakePage();
  let navigationTimeout, finalTimeout, fontStarted, closed = false;
  page.goto = async (_, options) => {
    navigationTimeout = options.timeout;
    now += 4000;
    return { ok: () => true, status: () => 200, url: () => page.url() };
  };
  page.waitForTimeout = async ms => { now += ms; };
  page.evaluate = async (fn, arg) => {
    if (fn === captureLoadingState && !arg?.frame) {
      now += 125;
      return { waiting: true, signedIn: true, signInForm: false, shape: '900:12' };
    }
    if (String(fn).includes('document.fonts.ready')) { fontStarted = now; return; }
    if (String(fn).includes('scrollHeight')) return {height:900,scrolled:0,signedIn:true,signInForm:false};
    return 'Fixture text';
  };
  page.screenshot = async options => { finalTimeout = options.timeout; return Buffer.from('fixture'); };
  const context = { route: async () => {}, routeWebSocket: async () => {},
    addInitScript: async () => {}, addCookies: async () => {}, newPage: async () => page,
    close: async () => { closed = true; } };
  const result = await capture({newContext: async () => context}, {
    origin, target: '/projects/p', size: 'desktop', settleBudget: 9000,
    captureDeadline: 110000, cookie: {name:'fixture',value:'fixture'},
  });
  assert.equal(result.state, 'still-loading');
  assert.ok(navigationTimeout <= 5000, navigationTimeout);
  assert.ok(fontStarted <= 106000, fontStarted);
  assert.ok(finalTimeout >= 4000 && finalTimeout <= 6000, finalTimeout);
  assert.equal(closed, true);
});

function changingFrame({ loseSection = false, persistent = false, loseAuth = false, scrollDrift = false, loading = '', navigate = '', scrollOffset, horizontalDrift = false, heightOverride, textChange = '', readError = false } = {}) {
  const page = fakePage();
  let visibleText = 'Queued';
  const calls = { screenshots: [], closed: false, scrolls: [] };
  page.goto = async () => ({ ok: () => true, status: () => 200, url: () => page.url() });
  page.waitForTimeout = async () => {};
  page.evaluate = async (fn, arg) => {
    if (fn === captureLoadingState && !arg?.frame) return { waiting: false, signedIn: true, signInForm: false, shape: '900:12' };
    const source = String(fn);
    if (source.includes('window.scrollTo')) { calls.scrolls.push(arg); calls.scrollPage = fn; return !loseSection || calls.scrolls.length === 1; }
    if (source.includes('document.fonts.ready')) return;
    if (source.includes('scrollHeight')) {
      const height = heightOverride ?? (scrollOffset !== undefined || horizontalDrift || scrollDrift ? 1800 : loading || navigate ? 7900 : 7900 + 200 * (persistent ? calls.screenshots.length : Math.min(1,calls.screenshots.length)));
      const waiting = loading === 'before' ? calls.screenshots.length === 0 : loading === 'after' && calls.screenshots.length > 0;
      const frame = { height, waiting, readError: readError === 'after' ? calls.screenshots.length > 0 : readError, scrolled: scrollDrift ? 800 + 100*Math.min(1,calls.screenshots.length) : scrollOffset ?? 0, scrolledX: horizontalDrift ? Math.min(1,calls.screenshots.length)*10 : 0, signedIn: !loseAuth || calls.screenshots.length === 0, signInForm: loseAuth && calls.screenshots.length > 0 };
      if (source.includes('querySelector')) return frame;
      return frame;
    }
    return textChange ? visibleText : 'Fixture text';
  };
  page.screenshot = async options => {
    const picturedText = visibleText;
    calls.screenshots.push(options);
    if (textChange === 'persistent' || (textChange === 'once' && calls.screenshots.length === 1))
      visibleText = visibleText === 'Queued' ? 'Active' : 'Queued';
    if (navigate) {
      page.navigate(origin + '/projects/p/jobs');
      if (navigate === 'transient') page.navigate(origin + '/projects/p');
    }
    return Buffer.from(textChange ? picturedText : String(calls.screenshots.length));
  };
  const context = { route: async () => {}, routeWebSocket: async () => {}, addInitScript: async () => {},
    addCookies: async () => {}, newPage: async () => page, close: async () => { calls.closed = true; } };
  return { browser: {newContext: async () => context}, calls };
}

test('trial capture refuses a rendered read error but ordinary pictures still show it', async () => {
  const failed = changingFrame({ heightOverride: 1800, readError: true });
  await assert.rejects(capture(failed.browser, { origin, target: '/projects/p', size: 'desktop', rejectReadErrors: true }), /page reported a read error/);
  assert.equal(failed.calls.screenshots.length, 0);
  assert.equal(failed.calls.closed, true);
  const late = changingFrame({ heightOverride: 1800, readError: 'after' });
  await assert.rejects(capture(late.browser, { origin, target: '/projects/p', size: 'desktop', rejectReadErrors: true }), /page reported a read error/);
  assert.equal(late.calls.screenshots.length, 1);
  assert.equal(late.calls.closed, true);
  const ordinary = changingFrame({ heightOverride: 1800, readError: true });
  await capture(ordinary.browser, { origin, target: '/projects/p', size: 'desktop' });
  assert.equal(ordinary.calls.screenshots.length, 1);
});

test('unchanged capture text accepts the first picture', async () => {
  const f = changingFrame({ heightOverride: 1800, textChange: 'unchanged' });
  const result = await capture(f.browser, { origin, target: '/projects/p', size: 'desktop' });
  assert.equal(result.image.toString(), 'Queued');
  assert.equal(result.text, 'Queued');
  assert.equal(result.state, 'ready');
  assert.equal(f.calls.screenshots.length, 1);
  assert.equal(f.calls.closed, true);
});

test('same-size text change discards the old picture and retries once', async () => {
  const f = changingFrame({ heightOverride: 1800, textChange: 'once' });
  const result = await capture(f.browser, { origin, target: '/projects/p', size: 'desktop' });
  assert.equal(result.image.toString(), 'Active');
  assert.equal(result.text, 'Active');
  assert.equal(result.state, 'still-loading');
  assert.equal(f.calls.screenshots.length, 2);
  assert.equal(f.calls.closed, true);
});

test('repeated same-size text changes refuse without a third screenshot', async () => {
  const f = changingFrame({ heightOverride: 1800, textChange: 'persistent' });
  await assert.rejects(capture(f.browser, { origin, target: '/projects/p', size: 'desktop' }), /page text changed/);
  assert.equal(f.calls.screenshots.length, 2);
  assert.equal(f.calls.closed, true);
});

test('a changed capture height discards the old picture and remeasures once', async () => {
  const f = changingFrame();
  const result = await capture(f.browser, { origin, target: '/projects/p', size: 'desktop', full: true, cookie: {name:'fixture',value:'fixture'} });
  assert.equal(result.image.toString(), '2');
  assert.equal(result.page_height, 8100);
  assert.equal(result.cut_off, true);
  assert.deepEqual(f.calls.screenshots.map(x => x.clip.height), [7900, 8000]);
  assert.equal(f.calls.closed, true);
});

test('repeated capture drift or lost authentication refuses without another retry', async () => {
  for (const [options, failure, count] of [
    [{ persistent:true }, /layout changed/, 2],
    [{ loseAuth:true }, /asked for a sign-in/, 1],
  ]) {
    const f = changingFrame(options);
    await assert.rejects(capture(f.browser, { origin, target: '/projects/p', size: 'desktop', full: true, cookie: {name:'fixture',value:'fixture'} }), failure);
    assert.equal(f.calls.screenshots.length, count);
    assert.equal(f.calls.closed, true);
  }
});

test('a section removed by loading is missing from the final picture', async () => {
  const f = changingFrame({heightOverride:1800, loseSection:true});
  const result = await capture(f.browser, { origin, target: '/projects/p', size: 'desktop', scrollTo: 'Jobs' });
  assert.equal(f.calls.scrolls.length, 2);
  assert.equal(result.section_found, false);
});

test('picture text targets clear the desktop tabs or phone mast, pixel targets stay exact', async t => {
  const f = changingFrame({heightOverride:1800});
  await capture(f.browser, { origin, target: '/projects/p', size: 'desktop', scrollTo: 'Jobs' });
  // Run the same page function that Playwright receives, including its second pass.
  let padding = '98.25px';
  const window = { scrollY: 0, scrollTo({top}) { this.scrollY = top; } };
  const heading = { innerText: 'Jobs', getBoundingClientRect: () => ({width:80, height:25, top:700-window.scrollY}) };
  const document = { documentElement: {}, querySelector: () => ({offsetHeight:51}), querySelectorAll: () => [heading] };
  for (const [key, value] of Object.entries({ window, document, getComputedStyle: () => ({scrollPaddingTop:padding}) })) {
    const prior = Object.getOwnPropertyDescriptor(globalThis, key);
    t.after(() => prior ? Object.defineProperty(globalThis, key, prior) : delete globalThis[key]);
    Object.defineProperty(globalThis, key, {value, configurable:true});
  }
  for (const [target, top] of [['Jobs', 577.75], ['Jobs', 577.75], ['450', 450]]) {
    assert.equal(f.calls.scrollPage(target), true);
    assert.equal(window.scrollY, top);
  }
  padding = 'auto';
  assert.equal(f.calls.scrollPage('Jobs'), true);
  assert.equal(window.scrollY, 625);
});

test('canonical viewport retry reapplies scroll target and reports matching offset', async () => {
  const f = changingFrame({scrollDrift:true});
  const result = await capture(f.browser, { origin, target: '/projects/p', size: 'desktop', scrollTo: '900', cookie: {name:'fixture',value:'fixture'} });
  assert.equal(result.image.toString(), '2');
  assert.equal(result.page_height, 1800);
  assert.equal(result.scrolled_to, 900);
  assert.equal(result.section_found, true);
  assert.equal(result.cut_off, false);
  assert.deepEqual(f.calls.scrolls, ['900', '900', '900']);
  assert.ok(f.calls.screenshots.every(x => !x.fullPage));
  assert.equal(f.calls.closed, true);
});

test('loading markers immediately before or after screenshot prevent a ready result', async () => {
  for (const loading of ['before', 'after']) {
    const f = changingFrame({ loading });
    const result = await capture(f.browser, { origin, target: '/projects/p', size: 'desktop', cookie: {name:'fixture',value:'fixture'} });
    assert.equal(result.state, 'still-loading');
    assert.equal(f.calls.screenshots.length, 1);
    assert.equal(f.calls.closed, true);
  }
});

test('same-origin route changes or transient main navigation cannot pair a picture with another page', async () => {
  for (const navigate of ['changed', 'transient']) {
    const f = changingFrame({ navigate });
    await assert.rejects(capture(f.browser, { origin, target: '/projects/p', size: 'desktop', cookie: {name:'fixture',value:'fixture'} }), /No picture was taken/);
    assert.equal(f.calls.screenshots.length, 1);
    assert.equal(f.calls.closed, true);
  }
});

test('viewport cutoff reports only content below its actual stable scroll position', async () => {
  for (const [scrollOffset, cutOff] of [[900, false], [899.6, true], [0, true]]) {
    const f = changingFrame({scrollOffset});
    const result = await capture(f.browser, {origin,target:'/projects/p',size:'desktop',cookie:{name:'fixture',value:'fixture'}});
    assert.equal(result.cut_off, cutOff);
    assert.equal(f.calls.screenshots.length, 1);
  }
  for (const [heightOverride, cutOff] of [[7900,false],[8100,true]]) {
    const f = changingFrame({scrollOffset:7000,heightOverride});
    const result = await capture(f.browser, {origin,target:'/projects/p',size:'desktop',full:true,cookie:{name:'fixture',value:'fixture'}});
    assert.equal(result.cut_off, cutOff);
    assert.equal(f.calls.screenshots[0].clip.y, 0);
  }
});

test('viewport scroll drift discards the first picture and remeasures once', async () => {
  for (const options of [{scrollDrift:true},{horizontalDrift:true}]) {
    const f = changingFrame(options);
    const result = await capture(f.browser,{origin,target:'/projects/p',size:'desktop',cookie:{name:'fixture',value:'fixture'}});
    assert.equal(result.image.toString(),'2');
    assert.equal(result.state,'still-loading');
    assert.equal(f.calls.screenshots.length,2);
  }
});
