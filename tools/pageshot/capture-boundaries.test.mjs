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

test('full loading check includes only the actual captured document height', () => {
  const definitions = {};
  const save = (key, value) => {
    definitions[key] = Object.getOwnPropertyDescriptor(globalThis, key);
    Object.defineProperty(globalThis, key, { value, configurable: true, writable: true });
  };
  let top = 1000;
  const node = { getBoundingClientRect: () => ({ width: 10, height: 20, top, bottom: top + 20 }) };
  save('document', {
    documentElement: { scrollHeight: 20000 },
    body: { innerText: 'text' },
    querySelectorAll: () => [node],
    querySelector: () => null,
  });
  save('innerHeight', 900);
  save('scrollY', 0);
  try {
    const waiting = (full) => captureLoadingState({full, maxFullHeight: MAX_FULL_HEIGHT}).waiting;
    assert.equal(waiting(false), false);
    assert.equal(waiting(true), true);
    top = MAX_FULL_HEIGHT;
    assert.equal(waiting(true), false);
    top = MAX_FULL_HEIGHT - 1;
    assert.equal(waiting(true), true);
    globalThis.scrollY = 300;
    assert.equal(waiting(true), false);
    top = 50;
    assert.equal(waiting(false), true);
    assert.equal(waiting(true), true);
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
