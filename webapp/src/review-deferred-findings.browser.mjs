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
import { ReviewRoutedFindings } from '/src/review-routed-findings.tsx';
import { WorkspaceContext } from '/src/workspace.tsx';
const client = new QueryClient();
const key = ['deferral-test'];
const deferred = {
  total: 2,
  items: [
    { run_id: 'one', finding: 0, title: 'First fixture finding', pull_number: 12 },
    { run_id: 'two', finding: 0, title: 'Second fixture finding', pull_number: 12 },
  ],
};
client.setQueryData([...key, 'reviews', 'current', 'deferred-findings', 'all', ''], deferred);
client.setQueryData([...key, 'reviews', 'current', 'deferred-findings', 'all', 'total'], deferred);
const routedKey = [...key, 'reviews', 'current', 'routed-findings', 'attention', ''];
client.setQueryData(routedKey, {
  project_id: 'p', view: 'attention', pull_number: 0, has_more: false,
  counts: { open: 0, fixed: 0, rejected: 0, resolved: 0 }, items: [],
});
const failedRead = new Error('Synthetic routed read failed');
const workspace = {
  key, home: '/fixture',
  session: { controller: new AbortController(), api: { reviewRoutedFindings: () => Promise.reject(failedRead) } },
  fail: error => { if (error !== failedRead) throw error; },
};
// Only the synthetic routed-list read can fail; no service is contacted.
window.failRoutedRead = () => client.refetchQueries({ queryKey: routedKey, exact: true });
createRoot(document.getElementById('fixture')).render(
  h(QueryClientProvider, { client },
    h(MemoryRouter, null,
      h(WorkspaceContext.Provider, { value: workspace }, h(ReviewRoutedFindings)))),
);
`;

test('the Deferred count filters the routed findings list to deferred findings in a real DOM', async (t) => {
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
    // Nothing is open, so the folded line shows the deferred count instead.
    await page.getByRole('button', { name: 'Routed Findings Deferred: 2' }).click();
    const panel = page.locator('section.review-routed-findings');
    const filter = panel.getByRole('button', { name: 'Deferred: 2' });
    assert.equal(await filter.getAttribute('aria-pressed'), 'false');
    assert.equal(await panel.locator('li').count(), 0);
    await filter.click();
    assert.equal(await filter.getAttribute('aria-pressed'), 'true');
    const guidance = await panel.getByText('Real findings left for later.', { exact: false }).innerText();
    assert.match(guidance, /Real findings left for later\. They never block a PR\./);
    assert.match(guidance, /native decision, change it to accepted in its\s+review workflow/);
    assert.match(guidance, /imported decision, update its source observation instead\./);
    const first = panel.locator('li').nth(0).locator('details');
    const second = panel.locator('li').nth(1).locator('details');
    await first.locator('summary').click();
    await second.locator('summary').click();
    await first.locator('summary').click();
    assert.equal(await first.evaluate(element => element.open), false);
    assert.equal(await second.evaluate(element => element.open), true);
    await filter.click();
    await panel.locator('li').first().waitFor({ state: 'detached' });
    assert.equal(await filter.getAttribute('aria-pressed'), 'false');

    await t.test('preserves the focused selected filter while routed counts disappear', async () => {
      await filter.click();
      const original = await filter.elementHandle();
      assert.ok(original);
      await filter.focus();
      await page.evaluate(() => window.failRoutedRead());
      await panel.locator('[aria-label="All matching routed finding counts"]').waitFor({ state: 'detached' });
      assert.equal(await original.evaluate(element => element.isConnected && document.activeElement === element), true);
      assert.equal(await filter.getAttribute('aria-pressed'), 'true');
      await filter.click();
      await panel.getByText('Routed findings could not be checked', { exact: false }).waitFor();
    });

    await t.test('moves focus to the expanded heading if the folded control disappears', async () => {
      await page.reload();
      const folded = page.getByRole('button', { name: 'Routed Findings Deferred: 2' });
      await folded.focus();
      await page.evaluate(() => window.failRoutedRead());
      const heading = panel.getByRole('heading', { name: 'Routed Findings' });
      await heading.waitFor();
      assert.equal(await heading.evaluate(element => document.activeElement === element), true);
    });

    await t.test('keeps the explicit open and close focus destinations', async () => {
      await page.reload();
      const folded = page.getByRole('button', { name: 'Routed Findings Deferred: 2' });
      await folded.focus();
      await folded.click();
      const heading = panel.getByRole('heading', { name: 'Routed Findings' });
      assert.equal(await heading.evaluate(element => document.activeElement === element), true);
      const close = panel.getByRole('button', { name: 'Close' });
      await close.focus();
      await close.click();
      assert.equal(await folded.evaluate(element => document.activeElement === element), true);
    });
  } finally {
    try { await browser?.close(); } finally { await server.close(); }
  }
});
