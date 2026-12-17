// Run with: node --test src/review-deferred-findings.browser.mjs
import assert from 'node:assert/strict';
import { fileURLToPath } from 'node:url';
import { test } from 'node:test';

import { chromium } from '@playwright/test';
import { createServer } from 'vite';

const root = fileURLToPath(new URL('../', import.meta.url)).split(String.fromCharCode(92)).join('/');
const fixture = '/review-deferred-browser-fixture.mjs';
const fixtureSource = `
import { createElement as h } from 'react';
import { createRoot } from 'react-dom/client';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router';
import { ReviewDeferredFindings } from '/src/review-deferred-findings.tsx';
import { WorkspaceContext } from '/src/workspace.tsx';
const client = new QueryClient();
const key = ['deferral-test'];
client.setQueryData([...key, 'reviews', 'current', 'deferred-findings', 'all', ''], {
  total: 2,
  items: [
    { run_id: 'one', finding: 0, title: 'First fixture finding', pull_number: 12 },
    { run_id: 'two', finding: 0, title: 'Second fixture finding', pull_number: 12 },
  ],
});
const workspace = { key, home: '/fixture', session: {}, fail: error => { throw error; } };
createRoot(document.getElementById('fixture')).render(
  h(QueryClientProvider, { client },
    h(MemoryRouter, null,
      h(WorkspaceContext.Provider, { value: workspace }, h(ReviewDeferredFindings)))),
);
`;

test('only the outer details toggle closes deferred findings in a real DOM', async () => {
  const server = await createServer({
    root,
    configFile: false,
    oxc: { jsx: { runtime: 'automatic' } },
    server: { host: '127.0.0.1', port: 0, hmr: false },
    plugins: [{
      name: 'deferred-findings-browser-fixture',
      resolveId(id) { if (id === fixture) return root + fixture.slice(1); },
      load(id) { if (id === root + fixture.slice(1)) return fixtureSource; },
      configureServer(current) {
        current.middlewares.use(async (request, response, next) => {
          if (request.url !== '/deferred-findings-test') return next();
          const html = '<!doctype html><div id="fixture"></div><script type="module" src="' + fixture + '"></script>';
          response.setHeader('Content-Type', 'text/html');
          response.end(await current.transformIndexHtml(request.url, html));
        });
      },
    }],
  });
  let browser;
  try {
    await server.listen();
    const { port } = server.httpServer.address();
    browser = await chromium.launch({
      ...(process.env.PLAYWRIGHT_BROWSER_CHANNEL ? { channel: process.env.PLAYWRIGHT_BROWSER_CHANNEL } : {}),
    });
    const page = await browser.newPage();
    page.setDefaultTimeout(5000);
    await page.goto('http://127.0.0.1:' + port + '/deferred-findings-test');
    const panel = page.locator('details.review-deferred-findings');
    await panel.locator(':scope > summary').click();
    const guidance = await panel.locator('.review-routed-empty').innerText();
    assert.match(guidance, /native decision, change\s+it to accepted in its review workflow/);
    assert.match(guidance, /imported decision, update its source observation/);
    const first = panel.locator('li').nth(0).locator('details');
    const second = panel.locator('li').nth(1).locator('details');
    await first.locator('summary').click();
    await second.locator('summary').click();
    await first.locator('summary').click();
    // Let the browser deliver its native queued toggle before asserting React state.
    await panel.evaluate(() => new Promise(resolve => requestAnimationFrame(() => {
      requestAnimationFrame(() => resolve());
    })));
    assert.equal(await panel.evaluate(element => element.open), true);
    assert.equal(await first.evaluate(element => element.open), false);
    assert.equal(await second.evaluate(element => element.open), true);
    await panel.locator(':scope > summary').click();
    await panel.locator('li').first().waitFor({ state: 'detached' });
    assert.equal(await panel.evaluate(element => element.open), false);
  } finally {
    try { await browser?.close(); } finally { await server.close(); }
  }
});
