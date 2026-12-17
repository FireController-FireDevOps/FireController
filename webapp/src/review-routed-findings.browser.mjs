import assert from 'node:assert/strict';
import { fileURLToPath } from 'node:url';
import { test } from 'node:test';
import { chromium } from '@playwright/test';
import { createServer } from 'vite';

const root = fileURLToPath(new URL('../', import.meta.url)).replaceAll('\\', '/');
const fixture = '/review-routed-browser-fixture.mjs';
const fixtureSource = `
import { createElement as h } from 'react';
import { createRoot } from 'react-dom/client';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router';
import { ReviewRoutedFindings } from '/src/review-routed-findings.tsx';
import { WorkspaceContext } from '/src/workspace.tsx';

const client = new QueryClient();
const project = { id: 'project-test', repository: 'fixture/repository' };
const reads = window.fixtureReads = { list: 0, detail: 0 };
let receiver = 12;
window.rerouteFixture = () => { receiver = 17; };
const item = () => ({
  id: 'route-' + receiver, kind: 'native', state: 'open', title: 'Fixture finding',
  target_state: 'open', target_pull_number: receiver, source_pull_numbers: [9], revision: 1,
});
const session = {
  project,
  controller: new AbortController(),
  api: {
    reviewRoutedFindings: async () => {
      reads.list++;
      return { items: [item()], counts: { open: 1, fixed: 0, rejected: 0, resolved: 0 }, has_more: false };
    },
    reviewRoute: async (id) => {
      reads.detail++;
      return {
        route: { ...item(), id, project_id: project.id, source_pull_number: 9, routing_reason: 'Fixture reason', disposition: 'unadjudicated', reason: '' },
        source_finding: { title: 'Original finding', detail: 'Original detail', severity: 'low' },
        source_anchor: { repository: 'fixture/repository', candidate_sha: 'old-head', base_sha: 'old-base' },
      };
    },
  },
};
const workspace = { key: ['route-test'], home: '/fixture', session, fail: error => { throw error; } };
createRoot(document.getElementById('fixture')).render(
  h(QueryClientProvider, { client },
    h(MemoryRouter, null,
      h(WorkspaceContext.Provider, { value: workspace }, h(ReviewRoutedFindings, { number: 9 })))),
);
`;

test('cached native assignment reads as a snapshot and refresh finds its replacement', async () => {
  const server = await createServer({
    root,
    configFile: false,
    oxc: { jsx: { runtime: 'automatic' } },
    server: { host: '127.0.0.1', port: 0, hmr: false },
    plugins: [{
      name: 'routed-findings-browser-fixture',
      resolveId(id) { if (id === fixture) return root + fixture.slice(1); },
      load(id) { if (id === root + fixture.slice(1)) return fixtureSource; },
      configureServer(current) {
        current.middlewares.use(async (request, response, next) => {
          if (request.url !== '/routed-findings-test') return next();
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
    await page.goto('http://127.0.0.1:' + port + '/routed-findings-test');
    const panel = page.getByRole('region', { name: 'PR #9 routed findings' });
    const toggle = panel.getByRole('button', { name: 'Fixture finding' });
    assert.match(await panel.locator('.review-routed-direction').innerText(), /Receiving in this snapshot:\s*PR #12/);
    await toggle.click();
    await panel.getByRole('heading', { name: 'Original finding' }).waitFor();
    await toggle.click();
    await page.evaluate(() => window.rerouteFixture());
    await toggle.click();
    await panel.getByText('This assignment reflects the last loaded snapshot.').waitFor();
    assert.equal(await panel.getByRole('link', { name: 'PR #12' }).count(), 1);
    assert.deepEqual(await page.evaluate(() => window.fixtureReads), { list: 1, detail: 1 });

    await panel.getByRole('button', { name: 'Refresh routed findings' }).click();
    await panel.getByRole('link', { name: 'PR #17' }).waitFor();
    assert.equal(await panel.getByRole('link', { name: 'PR #12' }).count(), 0);
    assert.equal(await toggle.getAttribute('aria-expanded'), 'false');
    assert.deepEqual(await page.evaluate(() => window.fixtureReads), { list: 2, detail: 1 });
    await toggle.click();
    await panel.getByRole('heading', { name: 'Original finding' }).waitFor();
    assert.deepEqual(await page.evaluate(() => window.fixtureReads), { list: 2, detail: 2 });
  } finally {
    try { await browser?.close(); } finally { await server.close(); }
  }
});
