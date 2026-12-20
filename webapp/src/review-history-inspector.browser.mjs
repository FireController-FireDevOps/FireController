import assert from 'node:assert/strict';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';
import { chromium } from '@playwright/test';
import { createServer } from 'vite';

const root = fileURLToPath(new URL('../', import.meta.url));
const path = '/review-history-inspector-fixture';
const entry = '/review-history-inspector-fixture.mjs';
const virtual = '\0review-history-inspector-fixture';
const source = [
  "import { createElement as h } from 'react';",
  "import { createRoot } from 'react-dom/client';",
  "import { QueryClient, QueryClientProvider } from '@tanstack/react-query';",
  "import { MemoryRouter } from 'react-router';",
  "import { ReviewRunsView } from '/src/App.tsx';",
  "import { WorkspaceContext } from '/src/workspace.tsx';",
  "const snapshot = 'stored_snapshot';",
  "const head = 'b'.repeat(40);",
  "const calls = window.fixtureCalls = [];",
  "const run = { id: 'stored_run', source_run_id: 'evidence_one', pull_number: 41, source: 'native-executor', channel: 'cli', head_sha: head, outcome: 'completed', complete: true, attributable: true, finalized: true, coverage_limits: ['Scope retained for this exact run'], found: 0, accepted: 0, routed: 0, fixed: 0, reviewer: 'fixture', scope: 'snapshot', started_at: '2026-12-20T00:00:00Z', finished_at: '2026-12-20T00:03:00Z' };",
  "const pull = { number: 41, head_sha: head, base_sha: 'a'.repeat(40), base_ref: 'main' };",
  "const rounds = { channel: 'cli', configured: true, revision: 1, epoch: 1, closed: false, minimum: 1, maximum: 4, taper: 2, used: 1, dry: 0, tapered: false, pending: 2, pending_execution: 1, pending_adjudication: 1 };",
  "const session = { controller: new AbortController(), api: {",
  "  reviewProgress: async numbers => { calls.push(['progress', numbers]); return { project_id: 'fixture', evaluated_at: '2026-12-20T00:04:00Z', items: [{pull_number:41, channels:[rounds]}] }; },",
  "  reviewRuns: async (number, options) => { calls.push(['runs', number, options.snapshot]); return { items: [run], has_more: false, snapshot_id: snapshot }; },",
  "  reviewRun: async (id, selected) => { calls.push(['findings', id, selected]); return { pull_number: 41, snapshot_id: snapshot, run, findings: [] }; },",
  "} };",
  "const context = { key: ['fixture'], home: '/fixture', session, fail: error => { throw error; } };",
  "const query = new QueryClient({defaultOptions:{queries:{retry:false}}});",
  "createRoot(document.querySelector('#root')).render(h(MemoryRouter, null, h(QueryClientProvider, {client:query}, h(WorkspaceContext.Provider, {value:context}, h(ReviewRunsView, {number: 41, head, snapshot, detail: true, expected: 1, attempts: [], currentPull: window.location.search ? undefined : pull})))));",
].join('\n');

test('reads current stage counts and opens only the selected retained findings on demand', async () => {
  const cacheDir = mkdtempSync(join(tmpdir(), 'fc-review-inspector-'));
  const server = await createServer({ root, cacheDir, configFile: false, server: { host: '127.0.0.1', port: 0, open: false },
    plugins: [{ name: 'review-history-inspection-fixture',
      resolveId(id) { return id === entry ? virtual : null; },
      load(id) { return id === virtual ? source : null; },
      configureServer(vite) { vite.middlewares.use((req, res, next) => {
        if (req.url?.split('?')[0] !== path) return next();
        res.setHeader('content-type', 'text/html');
        res.end('<!doctype html><div id="root"></div><script type="module" src="' + entry + '"></script>');
      }); },
    }],
  });
  let browser;
  try {
    await server.listen();
    const url = 'http://127.0.0.1:' + server.httpServer.address().port + path;
    browser = await chromium.launch(process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE ? { executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE } : {});
    const page = await browser.newPage();
    page.setDefaultTimeout(5000);
    await page.goto(url);
    await page.getByText('1 awaiting review result', { exact: true }).waitFor();
    await page.getByText('1 awaiting adjudication', { exact: true }).waitFor();
    const show = page.getByRole('button', {name: 'Show findings for CodeRabbit CLI run evidence_one'});
    await show.waitFor();
    assert.equal(await page.evaluate(() => window.fixtureCalls.some(call => call[0] === 'findings')), false);
    await show.press('Enter');
    await page.getByText('Scope retained for this exact run', {exact: true}).waitFor();
    assert.deepEqual(await page.evaluate(() => window.fixtureCalls.filter(call => call[0] === 'findings')), [['findings', 'stored_run', 'stored_snapshot']]);
    await page.goto(url + '?historical');
    await page.getByRole('button', {name: 'Show findings for CodeRabbit CLI run evidence_one'}).waitFor();
    assert.deepEqual(await page.evaluate(() => window.fixtureCalls), [['runs', 41, 'stored_snapshot']]);
  } finally {
    try { await browser?.close(); } finally {
      try { await server.close(); } finally { rmSync(cacheDir, { recursive: true, force: true }); }
    }
  }
});
