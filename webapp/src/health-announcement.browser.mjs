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
import { MemoryRouter, Route, Routes } from 'react-router';
import { ApiError } from '/src/api.ts';
import { BrowserActionMemory } from '/src/browser-actions.tsx';
import { HealthPage } from '/src/health-page.tsx';
import { WorkspaceContext } from '/src/workspace.tsx';
import { HealthBanner, healthQueryKey } from '/src/health-banner.tsx';
import '/src/styles.css';
const client = new QueryClient();
const detail = new URLSearchParams(window.location.search).has('detail');
const failed = new Set();
const session = {
  nonce: 'health-fixture', instanceId: 'fixture', project: { id: 'project_health' },
  controller: new AbortController(), actions: new BrowserActionMemory(), worker: null,
  api: {
    browserCapabilities: { allow_writes: true },
    healthIssues: (_signal, _worker, _all, stuck = true) => read(stuck ? 'banner' : 'base', list),
    healthIssue: () => read('issue', issue),
    resolveHealthIssue: () => { throw new Error('Fixture must not submit the note'); },
  },
};
const key = [...healthQueryKey(session), 'banner'];
const empty = { visible: true, operations_home_project_id: session.project.id, operators_configured: true, issues: [] };
const stamp = '2026-01-01T00:00:00Z';
const issue = {
  id: 'health_issue_0123456789abcdef0123456789abcdef', kind: 'restore_proof', severity: 'critical', state: 'open',
  first_seen_at: stamp, last_seen_at: stamp, occurrences: 1, reminders: 0, detail: 'Restore proof failed.',
};
const list = { ...empty, issues: [issue] };
const baseKey = [...healthQueryKey(session), 'base'];
const issueKey = [...healthQueryKey(session), 'issue', issue.id];
function read(scope, value) {
  if (!detail) throw new Error('Unexpected fixture health fetch');
  if (failed.has(scope)) throw new ApiError('storage_unavailable', 'Fixture temporarily unavailable', 503);
  return value;
}
client.setQueryData(key, detail ? list : empty);
if (detail) {
  client.setQueryData(baseKey, list);
  client.setQueryData(issueKey, issue);
}
window.refreshHealth = (scope, shouldFail) => {
  if (shouldFail) failed.add(scope);
  else failed.delete(scope);
  return client.invalidateQueries({ queryKey: scope === 'base' ? baseKey : issueKey, exact: true });
};
window.pollHealth = state => client.setQueryData(key, state === 'hidden'
  ? { ...empty, visible: false, issues: [issue] }
  : { ...empty, issues: [{ ...issue, state }] });
const home = '/projects/' + session.project.id;
const workspace = { session, key: healthQueryKey(session), home, fail: () => {} };
const view = detail
  ? h(WorkspaceContext.Provider, { value: workspace },
    h(MemoryRouter, { initialEntries: [home + '/health/' + issue.id] },
      h(Routes, null, h(Route, { path: '/projects/:projectId/health/:issueId', element: h(HealthPage) }))))
  : h(MemoryRouter, null, ...['badges', 'menu', 'bars'].map(placement =>
    h(HealthBanner, { key: placement, session, placement })));
createRoot(document.getElementById('fixture')).render(h(QueryClientProvider, { client }, view));
`;

async function withHealthPage(query, exercise) {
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
          if (request.url.split('?')[0] !== '/health-announcement-test') return next();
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
    await page.goto('http://127.0.0.1:' + port + '/health-announcement-test' + query);
    await exercise(page);
  } finally {
    try { await browser?.close(); } finally { await server.close(); }
  }
}

test('one health live region survives result and layout changes', async () => {
  await withHealthPage('', async (page) => {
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
    await check('hidden', '');
    await expect(healthNotice).toHaveCount(0);
  });
});

test('keeps the same resolve input and its draft through temporary reads and recovery', async () => {
  await withHealthPage('?detail', async (page) => {
    await page.getByText('Resolve', { exact: true }).click();
    const note = page.getByPlaceholder('What fixed it', { exact: true });
    const draft = 'Leave this note unsent while the details refresh.';
    const original = await note.elementHandle();
    await note.fill(draft);
    const assertDraft = async () => {
      await expect(note).toHaveValue(draft);
      assert.equal(await original.evaluate(node => node.isConnected), true);
    };
    for (const [scope, notice] of [
      ['base', 'Could not refresh health issues. Showing the last known list.'],
      ['issue', 'Could not refresh this issue. Showing the last known details.'],
    ]) {
      await page.evaluate(value => window.refreshHealth(value, true), scope);
      await expect(page.getByText(notice, { exact: true })).toBeVisible();
      await assertDraft();
    }
    for (const scope of ['base', 'issue']) {
      await page.evaluate(value => window.refreshHealth(value, false), scope);
    }
    await expect(page.getByText(/Could not refresh/)).toHaveCount(0);
    await assertDraft();
  });
});
