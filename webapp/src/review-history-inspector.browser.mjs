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
  "import { ApiError } from '/src/api.ts';",
  "import { ReviewProgressView } from '/src/review-progress-view.tsx';",
  "import { ReviewAttemptBadge } from '/src/review-attempt-badge.tsx';",
  "import { ReviewOperationWaitBadge } from '/src/review-operation-wait.tsx';",
  "import { reviewPillMobileQuery } from '/src/review-pill-capacity.ts';",
  "import '/src/styles.css';",
  "import '/src/review-states.css';",
  "window.fixtureIsMobile = () => matchMedia(reviewPillMobileQuery).matches;",
  "const mode = new URLSearchParams(window.location.search);",
  "let reads = 0;",

  "import { WorkspaceContext } from '/src/workspace.tsx';",
  "const snapshot = 'stored_snapshot';",
  "const head = 'b'.repeat(40);",
  "const calls = window.fixtureCalls = [];",
  "const run = { id: 'stored_run', source_run_id: 'evidence_one', pull_number: 41, source: 'native-executor', channel: 'cli', head_sha: head, outcome: 'completed', complete: true, attributable: true, finalized: true, coverage_limits: ['Scope retained for this exact run'], found: 0, accepted: 0, routed: 0, fixed: 0, reviewer: 'fixture', scope: 'snapshot', started_at: '2026-12-20T00:00:00Z', finished_at: '2026-12-20T00:03:00Z' };",
  "const pull = { number: 41, head_sha: head, base_sha: 'a'.repeat(40), base_ref: 'main' };",
  "const rounds = { channel: 'cli', configured: true, revision: 1, epoch: 1, closed: false, minimum: 1, maximum: 4, taper: 2, used: 1, dry: 0, tapered: false, pending: 2, pending_execution: 1, pending_adjudication: 1 };",
  "const session = { controller: new AbortController(), api: {",
  "  reviewProgress: async numbers => { calls.push(['progress', numbers]); ++reads; if ((reads === 1 && mode.has('progress-error')) || (reads === 2 && mode.has('progress-stale'))) throw new ApiError('unavailable', 'Synthetic fixture unavailable', 503); return { project_id: 'fixture', evaluated_at: '2026-12-20T00:04:00Z', items: [{pull_number:41, channels:[rounds]}] }; },",
  "  reviewRuns: async (number, options) => { calls.push(['runs', number, options.snapshot]); return { items: [run], has_more: false, snapshot_id: snapshot }; },",
  "  reviewRun: async (id, selected) => { calls.push(['findings', id, selected]); return { pull_number: 41, snapshot_id: snapshot, run, findings: [] }; },",
  "} };",
  "const context = { key: ['fixture'], home: '/fixture', session, fail: error => { if (!mode.has('progress-error') && !mode.has('progress-stale')) throw error; } };",
  "const query = new QueryClient({defaultOptions:{queries:{retry:false}}});",
  "window.refreshProgress = () => query.invalidateQueries({queryKey:['fixture','reviews','current','round-progress']});",
  "const root = createRoot(document.querySelector('#root'));",
  "const wait = { paused:false, baseline_attempt_id:'review_attempt_' + 'c'.repeat(32), retry_not_before:'2026-12-20T00:05:00Z' };",
  "window.renderBadge = (attempt, started) => root.render(h('div', null, h('button', null, 'Before'), h(ReviewAttemptBadge, {key:attempt, channel:'cli', status:{text:started ? 'Reviewing' : 'Requested', activity:{startedAt:'2026-12-20T00:00:00Z', explanation:started ? 'Process observed' : 'Awaiting activity', evidence:started ? {kind:'cli_process_spawned', process_started_at:'2026-12-20T00:00:00Z'} : undefined}}}), h('button', null, 'After')));",
  "if (mode.has('badge-focus')) window.renderBadge('first', false);",
  "else if (mode.has('lane-summary')) root.render(h('div', null, h('div', {id:'narrow-card', style:{width:'180px'}}, h(ReviewProgressView, {value:rounds, status:h('span', null, 'Active'), after:[{text:'ExtendedLabel'.repeat(8), detail:'Summary details'}]})), h(ReviewAttemptBadge, {channel:'hosted', status:{text:'Queued', description:'Compact badge'}})));",
  "else if (mode.has('quota')) root.render(h(ReviewOperationWaitBadge, {channel:'cli', wait}));",
  "else if (mode.has('hosted-clock')) root.render(h(ReviewOperationWaitBadge, {channel:'hosted', wait:{...wait, queue_ahead_pull_number:40}}));",
  "else root.render(h(MemoryRouter, null, h(QueryClientProvider, {client:query}, h(WorkspaceContext.Provider, {value:context}, h(ReviewRunsView, {number: 41, head, snapshot, detail: true, expected: 1, attempts: [], currentPull: mode.has('historical') ? undefined : pull})))));",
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
    await page.waitForFunction(() => typeof window.fixtureIsMobile === 'function');
    for (const [width, expected] of [[760, true], [761, false]]) {
      await page.setViewportSize({ width, height: 600 });
      assert.equal(await page.evaluate(() => window.fixtureIsMobile()), expected);
    }
    await page.getByText('1 awaiting review result').waitFor();
    await page.getByText('1 awaiting adjudication').waitFor();
    const show = page.getByRole('button', {name: 'Show findings for CodeRabbit CLI run evidence_one'});
    await show.waitFor();
    assert.equal(await page.evaluate(() => window.fixtureCalls.some(call => call[0] === 'findings')), false);
    await show.press('Enter');
    await page.getByText('Scope retained for this exact run', {exact: true}).waitFor();
    assert.deepEqual(await page.evaluate(() => window.fixtureCalls.filter(call => call[0] === 'findings')), [['findings', 'stored_run', 'stored_snapshot']]);
    await page.goto(url + '?historical');
    await page.getByRole('button', {name: 'Show findings for CodeRabbit CLI run evidence_one'}).waitFor();
    assert.deepEqual(await page.evaluate(() => window.fixtureCalls), [['runs', 41, 'stored_snapshot']]);

    await page.goto(url + '?progress-error');
    await page.getByRole('status').filter({ hasText: 'Current review progress could not be loaded.' }).waitFor();
    await page.getByRole('button', {name: 'Show findings for CodeRabbit CLI run evidence_one'}).waitFor();
    await page.getByRole('button', {name: 'Retry current progress'}).click();
    await page.getByText('1 awaiting adjudication').waitFor();
    assert.equal(await page.getByRole('button', {name: 'Retry current progress'}).count(), 0);
    assert.deepEqual(await page.evaluate(() => window.fixtureCalls.filter(call => call[0] === 'progress')), [['progress', [41]], ['progress', [41]]]);

    await page.goto(url + '?progress-stale');
    await page.getByText('1 awaiting adjudication').waitFor();
    await page.evaluate(() => window.refreshProgress());
    await page.getByRole('status').filter({ hasText: 'Current review progress could not be loaded.' }).waitFor();
    assert.equal(await page.getByText('1 awaiting adjudication').count(), 0);
    await page.getByRole('button', {name: 'Show findings for CodeRabbit CLI run evidence_one'}).waitFor();
    await page.getByRole('button', {name: 'Retry current progress'}).click();
    await page.getByText('1 awaiting adjudication').waitFor();

    await page.clock.install({time: new Date('2026-12-20T00:00:00Z')});
    await page.goto(url + '?hosted-clock');
    const hosted = page.getByRole('button', { name: 'hosted execution: Behind #40' });
    await hosted.dispatchEvent('click');
    const hostedDetails = page.getByRole('tooltip');
    await hostedDetails.getByText(/Earliest recheck: in 5m/u).waitFor();
    await page.clock.fastForward(5 * 60_000 + 1000);
    await hostedDetails.getByText(/Earliest recheck: now/u).waitFor();

    await page.clock.setSystemTime(new Date('2026-12-20T00:00:00Z'));
    await page.goto(url + '?badge-focus');
    const before = page.getByRole('button', { name: 'Before' });
    const after = page.getByRole('button', { name: 'After' });
    const badge = page.getByRole('button', { name: /^cli execution:/u });
    await before.focus();
    await badge.hover();
    await before.hover();
    await page.keyboard.press('Tab');
    await page.clock.fastForward(200);
    assert.equal(await badge.getAttribute('aria-expanded'), 'true');
    assert.equal(await badge.evaluate(node => node === document.activeElement), true);
    const original = await badge.elementHandle();
    await page.evaluate(() => window.renderBadge('first', true));
    await page.getByRole('tooltip').getByText('Process observed').waitFor();
    await page.getByRole('button', { name: 'cli execution: Reviewing · just now' }).waitFor();
    await page.getByRole('tooltip').locator('time').getByText('just now').waitFor();
    await page.clock.fastForward(61_000);
    await page.getByRole('button', { name: 'cli execution: Reviewing · 1m' }).waitFor();
    await page.getByRole('tooltip').locator('time').getByText('1m ago').waitFor();
    assert.equal(await original.evaluate(node => node === document.activeElement), true);
    assert.equal(await badge.getAttribute('aria-expanded'), 'true');
    await after.focus();
    assert.equal(await badge.getAttribute('aria-expanded'), 'false');
    await badge.focus();
    assert.equal(await badge.getAttribute('aria-expanded'), 'true');
    await page.evaluate(() => window.renderBadge('second', false));
    await page.getByRole('button', { name: 'cli execution: Requested' }).waitFor();
    assert.equal(await original.evaluate(node => node.isConnected), false);
    assert.equal(await badge.getAttribute('aria-expanded'), 'false');

    await page.goto(url + '?lane-summary');
    const summary = page.locator('.review-lane-state-summary .review-activity-label');
    await summary.waitFor();
    assert.equal(await summary.evaluate(node => getComputedStyle(node).whiteSpace), 'normal');
    assert.equal(await summary.evaluate(node => node.clientHeight > 2 * parseFloat(getComputedStyle(node).lineHeight)), true);
    assert.equal(await page.locator('#narrow-card').evaluate(node => node.scrollWidth <= node.clientWidth), true);
    await summary.dispatchEvent('click');
    await page.getByRole('tooltip').getByText('Summary details').waitFor();
    const compact = page.getByRole('button', { name: 'hosted execution: Queued' });
    assert.equal(await compact.evaluate(node => getComputedStyle(node).whiteSpace), 'nowrap');

    await page.goto(url + '?quota');
    const quota = page.getByRole('button', { name: 'Quota wait' });
    await quota.waitFor();
    assert.equal(await quota.getAttribute('aria-expanded'), 'false');
    // No hover, pointer or focus precedes this click-only activation.
    await quota.dispatchEvent('click');
    assert.equal(await quota.getAttribute('aria-expanded'), 'true');
    await page.getByRole('tooltip').getByText(/Next quota recheck/u).waitFor();
    await quota.dispatchEvent('click');
    assert.equal(await quota.getAttribute('aria-expanded'), 'false');
    await quota.focus();
    await quota.press('Escape');
    assert.equal(await quota.getAttribute('aria-expanded'), 'false');
    await quota.press('Enter');
    assert.equal(await quota.getAttribute('aria-expanded'), 'true');

  } finally {
    try { await browser?.close(); } finally {
      try { await server.close(); } finally { rmSync(cacheDir, { recursive: true, force: true }); }
    }
  }
});
