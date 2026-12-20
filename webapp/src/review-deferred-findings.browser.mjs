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
import { ReviewObligations } from '/src/review-obligations.tsx';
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
const rows = [
  { id: 'first-route', source_key: 'first-route-source' },
  { id: 'second-route', source_key: 'second-route-source' },
].map(row => ({
  ...row, namespace: 'sealed-source', kind: 'route', status: 'open',
  revision: 1, affected_pull_numbers: [12],
}));
const obligationReads = { lists: [], details: [] };
window.obligationReads = obligationReads;
const api = {
  async reviewObligations(number) {
    obligationReads.lists.push(number);
    return { items: rows };
  },
  async reviewObligation(id) {
    obligationReads.details.push(id);
    const row = rows.find(candidate => candidate.id === id);
    return {
      ...row, project_id: 'project_one', source_revision: 1,
      source: { namespace: 'sealed-source', repository_id: 17, snapshot_sha256: 'a'.repeat(64) },
      original: {
        source_key: row.source_key, kind: 'route', affected_pull_numbers: [12],
        summary: 'Loaded selected route: ' + id, evidence: [], original_status: 'pending',
      },
      actor_id: 'principal_one', worker_id: 'worker_one',
      created_at: '2026-10-16T01:00:00Z', resolution: null,
    };
  },
};
const workspace = {
  key, home: '/fixture', session: { api, controller: new AbortController() },
  fail: error => { throw error; },
};
createRoot(document.getElementById('fixture')).render(
  h(QueryClientProvider, { client },
    h(MemoryRouter, null,
      h(WorkspaceContext.Provider, { value: workspace }, h(ReviewDeferredFindings), h(ReviewObligations, { number: 12 })))),
);
`;

test('mounted deferred findings preserve toggles and carried details load only on demand', async () => {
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

    const carried = page.getByRole('region', { name: 'PR #12 carried review work' });
    const firstRoute = carried.getByLabel('Read carried routed finding first-route-source');
    const secondRoute = carried.getByLabel('Read carried routed finding second-route-source');
    await firstRoute.waitFor();
    await secondRoute.waitFor();
    assert.deepEqual(await page.evaluate(() => window.obligationReads), { lists: [12], details: [] });
    await secondRoute.click();
    await carried.getByText('Loaded selected route: second-route').waitFor();
    assert.deepEqual(await page.evaluate(() => window.obligationReads), {
      lists: [12], details: ['second-route'],
    });
  } finally {
    try { await browser?.close(); } finally { await server.close(); }
  }
});
