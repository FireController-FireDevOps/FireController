import assert from 'node:assert/strict';
import { fileURLToPath } from 'node:url';
import { test } from 'node:test';
import { chromium } from '@playwright/test';
import { createServer } from 'vite';

const root = fileURLToPath(new URL('../', import.meta.url));
const fixture = '/review-queue-browser-fixture.mjs';
const fixtureSource = `
import { createElement as h } from 'react';
import { createRoot } from 'react-dom/client';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router';
import { ReviewQueueView } from '/src/App.tsx';
import { WorkspaceContext } from '/src/workspace.tsx';
import '/src/styles.css';

const project = { id: 'project-fixture', repository: 'fixture/repo' };
const calls = window.queueFixtureCalls = [];
const summary = (number, title, state, queue_position, extra) => ({
  number, title, state, queue_position, head_sha: '', base_sha: '', base_ref: 'main',
  ci_state: 'unknown', mergeability: 'unknown', complete: true, run_count: 0,
  run_counts: { hosted: 0, cli: 0, manual: 0, subagent: 0 }, recent_runs: [],
  latest_attempts: [], attempt_count: 0, ...extra,
});
const session = {
  project, controller: new AbortController(),
  api: {
    async reviewQueue({ view, cursor }) {
      calls.push([view, cursor ?? null]);
      const base = {
        configured: true, project_id: project.id, revision: 12, snapshot_id: 'fixture-snapshot',
        source: 'fixture', observed_at: '2026-12-20T08:00:00Z', recorded_at: '2026-12-20T08:00:00Z',
      };
      if (view === 'recent' && !cursor) {
        return { ...base, items: [summary(17, 'Already merged', 'merged', 0)],
          head_position: 1, cursor: 'retained-next', has_more: true };
      }
      if (view === 'recent' && cursor === 'retained-next') {
        return { ...base, items: [summary(18, 'Queue head fixture', 'open', 1,
          { parent_pull_number: 17, parent_base_moved: true })], head_position: 1, has_more: false };
      }
      return { ...base, items: [summary(17, 'Already merged', 'merged', 0)], has_more: false };
    },
    async reviewRoutedFindings() {
      return { items: [], counts: { open: 0, fixed: 0, rejected: 0, resolved: 0 }, has_more: false };
    },
  },
};
const workspace = { key: ['fixture-review-queue'], home: '/fixture', session, fail: error => { throw error; } };
createRoot(document.getElementById('fixture')).render(
  h(QueryClientProvider, { client: new QueryClient({ defaultOptions: { queries: { retry: false } } }) },
    h(MemoryRouter, { initialEntries: ['/fixture/reviews?view=recent'] },
      h(WorkspaceContext.Provider, { value: workspace }, h(ReviewQueueView)))),
);
`;

test('navigates a retained recent queue to its active head and merged-only history', async () => {
  const server = await createServer({
    root,
    configFile: false,
    oxc: { jsx: { runtime: 'automatic' } },
    server: { host: '127.0.0.1', port: 0, hmr: false },
    plugins: [{
      name: 'review-queue-browser-fixture',
      resolveId(id) { if (id === fixture) return root + fixture.slice(1); },
      load(id) { if (id === root + fixture.slice(1)) return fixtureSource; },
      configureServer(current) {
        current.middlewares.use(async (request, response, next) => {
          if (request.url !== '/review-queue-test') return next();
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
      ...(process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE
        ? { executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE }
        : {}),
    });
    const page = await browser.newPage();
    page.setDefaultTimeout(5000);
    await page.goto('http://127.0.0.1:' + port + '/review-queue-test');
    await page.getByRole('button', { name: 'Jump to active head' }).press('Enter');
    await page.getByRole('heading', { name: 'Queue head fixture' }).waitFor();
    assert.equal(await page.locator('#review-queue-pr-18').evaluate(row => document.activeElement === row), true);
    await page.getByText('Position 2', { exact: true }).waitFor();
    await page.getByText('Observed parent: PR #17 · Parent moved at the last observation', { exact: true }).waitFor();
    await page.getByRole('link', { name: 'Finished PR history' }).click();
    await page.getByRole('link', { name: 'Merged PRs only' }).click();
    await page.getByRole('heading', { name: 'Merged pull requests' }).waitFor();
    await page.getByRole('heading', { name: 'Already merged' }).waitFor();
    assert.deepEqual(await page.evaluate(() => window.queueFixtureCalls), [
      ['recent', null], ['recent', 'retained-next'], ['finished', null], ['merged', null],
    ]);
  } finally {
    try { await browser?.close(); } finally { await server.close(); }
  }
});
