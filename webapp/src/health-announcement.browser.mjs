// Run with: node --test src/health-announcement.browser.mjs
import assert from 'node:assert/strict';
import { fileURLToPath } from 'node:url';
import { test } from 'node:test';

import { chromium, expect } from '@playwright/test';
import { createServer } from 'vite';

const root = fileURLToPath(new URL('../', import.meta.url)).split(String.fromCharCode(92)).join('/');
const fixture = '/health-announcement-fixture.mjs';
const fixtureSource = `
import { createElement as h } from 'react';
import { createRoot } from 'react-dom/client';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router';
import { HealthBanner, healthQueryKey } from '/src/health-banner.tsx';
import '/src/styles.css';
const client = new QueryClient();
const session = {
  nonce: 'health-fixture', instanceId: 'fixture', project: { id: 'project_health' },
  api: { healthIssues: () => { throw new Error('Unexpected fixture health fetch'); } },
};
const key = [...healthQueryKey(session), 'banner'];
const empty = { visible: true, operations_home_project_id: session.project.id, operators_configured: true, issues: [] };
const stamp = '2026-01-01T00:00:00Z';
const issue = {
  id: 'health-fixture-issue', kind: 'restore_proof', severity: 'critical', state: 'open',
  first_seen_at: stamp, last_seen_at: stamp, occurrences: 1, reminders: 0, detail: 'Restore proof failed.',
};
client.setQueryData(key, empty);
window.pollHealth = state => client.setQueryData(key, state === 'foreign'
  ? { ...empty, operations_home_project_id: 'project_foreign', issues: [issue] }
  : { ...empty, issues: [{ ...issue, state }] });
createRoot(document.getElementById('fixture')).render(h(QueryClientProvider, { client },
  h(MemoryRouter, null, ...['badges', 'menu', 'bars'].map(placement =>
    h(HealthBanner, { key: placement, session, placement })))),
);
`;

test('one health live region survives result and layout changes', async () => {
  const server = await createServer({
    root,
    configFile: false,
    oxc: { jsx: { runtime: 'automatic' } },
    server: { host: '127.0.0.1', port: 0, hmr: false },
    plugins: [{
      name: 'health-announcement-browser-fixture',
      resolveId(id) { if (id === fixture) return root + fixture.slice(1); },
      load(id) { if (id === root + fixture.slice(1)) return fixtureSource; },
      configureServer(current) {
        current.middlewares.use(async (request, response, next) => {
          if (request.url !== '/health-announcement-test') return next();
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
      ...(process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE ? { executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE } : {}),
      ...(process.env.PLAYWRIGHT_BROWSER_CHANNEL ? { channel: process.env.PLAYWRIGHT_BROWSER_CHANNEL } : {}),
    });
    const page = await browser.newPage({ viewport: { width: 800, height: 900 } });
    page.setDefaultTimeout(5000);
    await page.goto('http://127.0.0.1:' + port + '/health-announcement-test');
    const live = page.getByRole('status');
    await expect(live).toHaveCount(1);
    await expect(live).toHaveAttribute('aria-live', 'polite');
    await expect(live).toHaveAttribute('aria-atomic', 'true');
    const original = await live.elementHandle();
    const healthNotice = page.locator('details.health-banner');
    await expect(healthNotice).toHaveCount(0);
    await expect(live).toHaveText('');
    const check = async (state, summary) => {
      await page.evaluate(value => window.pollHealth(value), state);
      await expect(live).toHaveCount(1);
      await expect(live).toHaveText(summary);
      assert.equal(await original.evaluate(node => node === document.querySelector('[role="status"]')), true);
    };
    const critical = '1 instance health issue is open (critical)';
    await check('open', critical);
    await expect(healthNotice.locator('summary')).toHaveText(critical);
    await page.setViewportSize({ width: 1000, height: 900 });
    await expect(healthNotice).toHaveClass(/mast-notice/u);
    await check('resolved', '');
    await expect(healthNotice).toHaveCount(0);
    await check('open', critical);
    await expect(healthNotice.locator('summary')).toHaveText(critical);
    await check('foreign', '');
    await expect(healthNotice).toHaveCount(0);
  } finally {
    try { await browser?.close(); } finally { await server.close(); }
  }
});
