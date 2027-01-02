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
import { ReviewObligations } from '/src/review-obligations.tsx';
import { WorkspaceContext } from '/src/workspace.tsx';
import { ApiError } from '/src/api.ts';
import { terminalBrowserSession } from '/src/browser-session.ts';

const client = new QueryClient();
const project = { id: 'project-test', repository: 'fixture/repository' };
const reads = window.fixtureReads = { list: 0, detail: 0 };
window.fixtureDeferredReads = 0;
const scenario = location.hash.slice(1);
let receiver = 12;
let visible = !scenario.startsWith('empty-');
let failuresRemaining = scenario === 'continuation-retry-fails' ? 2 : 1;
window.showRouteFixture = () => { visible = true; };
window.hideRouteFixture = () => { visible = false; };
let deferredCount = scenario === 'deferred-exit' ? 1 : 0;
let deferredCountFailure = scenario === 'empty-deferred-count-error';
const countKey = ['route-test', 'reviews', 'current', 'deferred-findings', 9, 'total'];
const routedKey = ['route-test', 'reviews', 'current', 'routed-findings', 9];
const deferredPage = total => ({ project_id: project.id, pull_number: 9, total, items: [], has_more: false });
window.fixtureReadsSettled = () =>
  client.getQueryCache().find({ queryKey: routedKey, exact: false })?.state.status === 'success' &&
  client.getQueryState(countKey)?.status === 'success';
window.clearDeferredCountFixture = () => {
  deferredCount = 0;
  client.setQueryData(countKey, deferredPage(0));
};
window.failRoutedListFixture = () => {
  client.getQueryCache().find({ queryKey: routedKey, exact: false })?.setState({
    status: 'error', error: new Error('fixture routed list unavailable'),
  });
};
const cursors = window.fixtureCursors = [];
window.rerouteFixture = () => { receiver = 17; };
const item = () => ({
  id: 'route-' + receiver, kind: 'native', state: 'open', title: 'Fixture finding',
  target_state: 'open', target_pull_number: receiver, source_pull_numbers: [9], revision: 1,
});
const session = {
  project,
  controller: new AbortController(),
  api: {
    reviewObligations: async (_number, { cursor }) => {
      if (cursor) await new Promise((resolve) => { window.releaseKeyboardPage = resolve; });
      return {
        items: [{ id: cursor ? 'second' : 'first', source_key: cursor ? 'second' : 'first',
          kind: 'finding', status: 'open', revision: 1, affected_pull_numbers: [9] }],
        next_cursor: cursor ? undefined : 'second-page',
      };
    },
    reviewRoutedFindings: async ({ cursor }) => {
      reads.list++;
      if (scenario === 'first-attention-retry') {
        if (reads.list === 1) {
          await new Promise((resolve) => { window.releaseInitialRead = resolve; });
          throw new ApiError('store_unavailable', 'fixture first list unavailable', 503);
        }
        await new Promise((resolve) => { window.releaseRetryRead = resolve; });
      }
      if (scenario === 'keyboard-routes' && cursor) {
        await new Promise((resolve) => { window.releaseKeyboardPage = resolve; });
      }
      if (scenario === 'continuation' || scenario === 'continuation-retry-fails' || scenario === 'keyboard-routes') {
        cursors.push(cursor ?? null);
        if (!cursor && window.firstPageGate) await window.firstPageGate;
        if (cursor && failuresRemaining > 0 && scenario !== 'keyboard-routes') {
          failuresRemaining--;
          throw new ApiError('store_unavailable', 'fixture continuation unavailable', 503);
        }
        return {
          items: [{ ...item(), id: cursor ? 'route-second' : 'route-first', title: cursor ? 'Second route' : (window.firstPageTitle ?? 'First route') }],
          counts: { open: 2, fixed: 0, rejected: 0, resolved: 0 },
          cursor: cursor ? undefined : 'second-page',
          has_more: !cursor,
        };
      }
      return { items: visible ? [item()] : [], counts: { open: visible ? 1 : 0, fixed: 0, rejected: 0, resolved: 0 },
        has_more: false };
    },
    reviewDeferredFindings: async ({ limit }) => {
      if (limit === 1) {
        window.fixtureDeferredReads++;
        if (deferredCountFailure) {
          deferredCountFailure = false;
          throw new Error('fixture deferred count unavailable');
        }
        return deferredPage(deferredCount);
      }
      return deferredPage(0);
    },
    reviewRoute: async (id) => {
      reads.detail++;
      if (scenario === 'first-detail-retry') {
        if (reads.detail === 1) throw new ApiError('store_unavailable', 'fixture first detail unavailable', 503);
        await new Promise((resolve) => { window.releaseRetryRead = resolve; });
      }
      if (scenario === 'detail-error' && id === 'route-12')
        throw new ApiError('store_unavailable', 'fixture detail unavailable', 503);
      return {
        route: { ...item(), id, project_id: project.id, source_pull_number: 9, routing_reason: 'Fixture reason', disposition: 'accepted', reason: 'Receiving reason' },
        source_finding: { finding: 6, title: 'Original finding', detail: 'Original detail', severity: 'low', path: 'fixture.go', start_line: 4, end_line: 7 },
        source_anchor: { repository: 'fixture/repository', candidate_sha: 'old-head', base_sha: 'old-base' },
      };
    },
  },
};
const workspace = { key: ['route-test'], home: '/fixture', session, fail: error => { if (terminalBrowserSession(error)) throw error; } };
createRoot(document.getElementById('fixture')).render(
  h(QueryClientProvider, { client },
    h(MemoryRouter, null,
      h(WorkspaceContext.Provider, { value: workspace }, scenario === 'keyboard-obligations'
        ? h(ReviewObligations, { number: 9 })
        : h(ReviewRoutedFindings, { number: scenario.endsWith('-attention') || scenario === 'first-attention-retry' ? undefined : 9 })))),
);
`;

async function withRoutedFixture(scenario, run) {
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
    await page.goto('http://127.0.0.1:' + port + '/routed-findings-test#' + scenario);
    await run(page);
  } finally {
    try { await browser?.close(); } finally { await server.close(); }
  }
}

test('cached native assignment reads as a snapshot and refresh finds its replacement', async () => {
  await withRoutedFixture('', async (page) => {
    const panel = page.getByRole('region', { name: 'PR #9 routed findings' });
    const toggle = panel.getByRole('button', { name: 'Fixture finding' });
    assert.match(await panel.locator('.review-routed-direction').innerText(), /Receiving in this snapshot:\s*PR #12/);
    await toggle.click();
    await panel.getByRole('heading', { name: 'Original finding' }).waitFor();
    await panel.getByText('Original source fields', { exact: true }).click();
    assert.deepEqual(JSON.parse(await panel.locator('.review-finding-raw pre').innerText()), {
      finding: 6,
      title: 'Original finding',
      detail: 'Original detail',
      severity: 'low',
      path: 'fixture.go',
      start_line: 4,
      end_line: 7,
    });
    await panel.getByText('Receiving decision', { exact: true }).waitFor();
    await panel.getByText('Receiving reason', { exact: true }).first().waitFor();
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
  });
});

test('populated routed list remains refreshable when its only detail read fails', async () => {
  await withRoutedFixture('detail-error', async (page) => {
    const panel = page.getByRole('region', { name: 'PR #9 routed findings' });
    const refresh = panel.getByRole('button', { name: 'Refresh routed findings', exact: true });
    await refresh.waitFor();
    await panel.getByRole('button', { name: 'Fixture finding' }).click();
    await panel.getByRole('alert').getByRole('button', { name: 'Try again', exact: true }).waitFor();
    await page.evaluate(() => window.rerouteFixture());
    await refresh.click();
    await panel.getByRole('link', { name: 'PR #17' }).waitFor();
    assert.equal(await panel.getByRole('link', { name: 'PR #12' }).count(), 0);
    assert.deepEqual(await page.evaluate(() => window.fixtureReads), { list: 2, detail: 1 });
  });
});

test('an initially checked-empty PR list stays hidden', async () => {
  await withRoutedFixture('empty-pull', async (page) => {
    const panel = page.getByRole('region', { name: 'PR #9 routed findings' });
    await page.waitForFunction(() => window.fixtureReadsSettled());
    await page.evaluate(() => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))));
    assert.equal(await panel.count(), 0);
    assert.equal(await page.getByRole('button', { name: 'Refresh routed findings', exact: true }).count(), 0);
    assert.deepEqual(await page.evaluate(() => window.fixtureReads), { list: 1, detail: 0 });
  });
});

test('an explicit refresh keeps a previously mounted empty PR list recoverable', async () => {
  await withRoutedFixture('refresh-to-empty', async (page) => {
    const panel = page.getByRole('region', { name: 'PR #9 routed findings' });
    const refresh = panel.getByRole('button', { name: 'Refresh routed findings', exact: true });
    await panel.getByRole('button', { name: 'Fixture finding' }).waitFor();
    await page.evaluate(() => window.hideRouteFixture());
    await refresh.click();
    await panel.getByText('No routes recorded.').waitFor();
    await page.evaluate(() => window.showRouteFixture());
    await refresh.click();
    await panel.getByRole('button', { name: 'Fixture finding' }).waitFor();
    assert.deepEqual(await page.evaluate(() => window.fixtureReads), { list: 3, detail: 0 });
  });
});

test('an empty routed PR can retry its failed deferred count', async () => {
  await withRoutedFixture('empty-deferred-count-error', async (page) => {
    const panel = page.getByRole('region', { name: 'PR #9 routed findings' });
    await panel.getByText('Deferred finding count could not be checked.').waitFor();
    await panel.getByRole('button', { name: 'Deferred', exact: true }).waitFor();
    await panel.getByRole('button', { name: 'Retry deferred count' }).click();
    await page.waitForFunction(() => window.fixtureReadsSettled());
    await panel.getByText('Deferred finding count could not be checked.').waitFor({ state: 'hidden' });
    await panel.getByText('No routes recorded.').waitFor();
    assert.equal(await page.evaluate(() => window.fixtureDeferredReads), 2);
  });
});

test('the selected Deferred filter retains an exit after zero count and a routed read failure', async () => {
  await withRoutedFixture('deferred-exit', async (page) => {
    const panel = page.getByRole('region', { name: 'PR #9 routed findings' });
    await panel.getByRole('button', { name: 'Deferred: 1', exact: true }).click();
    await panel.getByText('No deferred findings.').waitFor();
    await page.evaluate(() => window.clearDeferredCountFixture());
    const exit = panel.getByRole('button', { name: 'Deferred: 0', exact: true });
    await exit.waitFor();
    assert.equal(await exit.getAttribute('aria-pressed'), 'true');
    await page.evaluate(() => window.failRoutedListFixture());
    await panel.locator('.review-routed-counts').waitFor({ state: 'hidden' });
    await exit.click();
    await panel.getByText(/Routed findings could not be checked/).waitFor();
    assert.equal(await panel.getByText('No deferred findings.').count(), 0);
  });
});

for (const recovery of ['retry', 'previous']) {
  test('a failed continuation recovers through ' + recovery, async () => {
    await withRoutedFixture('continuation', async (page) => {
      const panel = page.getByRole('region', { name: 'PR #9 routed findings' });
      await panel.getByRole('button', { name: 'Next routed findings' }).click();
      await panel.getByRole('alert').getByText(/Routed findings could not be checked/).waitFor();
      await panel.getByText('Page 2', { exact: true }).waitFor();
      assert.deepEqual(await page.evaluate(() => window.fixtureCursors), [null, 'second-page']);
      if (recovery === 'retry') {
        await panel.getByRole('alert').getByRole('button', { name: 'Try again', exact: true }).click();
        await panel.getByRole('button', { name: 'Second route' }).waitFor();
        assert.deepEqual(await page.evaluate(() => window.fixtureCursors), [null, 'second-page', 'second-page']);
      } else {
        await panel.getByRole('button', { name: 'Previous routed findings' }).click();
        await panel.getByRole('button', { name: 'First route' }).waitFor();
        await panel.getByText(/Page 1/).waitFor();
        assert.deepEqual(await page.evaluate(() => window.fixtureCursors), [null, 'second-page']);
      }
      assert.equal(await panel.getByRole('alert').count(), 0);
    });
  });
}

test('a second continuation failure leaves the previously loaded page cached', async () => {
  await withRoutedFixture('continuation-retry-fails', async (page) => {
    const panel = page.getByRole('region', { name: 'PR #9 routed findings' });
    await panel.getByRole('button', { name: 'First route' }).waitFor();
    await panel.getByRole('button', { name: 'Next routed findings' }).click();
    const retry = panel.getByRole('alert').getByRole('button', { name: 'Try again', exact: true });
    await retry.click();
    await page.waitForFunction(() => window.fixtureCursors.length === 3);
    await panel.getByRole('button', { name: 'Previous routed findings' }).click();
    await panel.getByRole('button', { name: 'First route' }).waitFor();
    assert.deepEqual(await page.evaluate(() => window.fixtureCursors), [null, 'second-page', 'second-page']);
    assert.equal(await panel.getByRole('alert').count(), 0);
  });
});

test('refresh on a later page rereads earlier pages instead of reusing the old snapshot', async () => {
  await withRoutedFixture('continuation', async (page) => {
    const panel = page.getByRole('region', { name: 'PR #9 routed findings' });
    await panel.getByRole('button', { name: 'Next routed findings' }).click();
    await panel.getByRole('alert').getByRole('button', { name: 'Try again', exact: true }).click();
    await panel.getByRole('button', { name: 'Second route' }).waitFor();
    await page.evaluate(() => {
      window.firstPageTitle = 'Refreshed first route';
      window.firstPageGate = new Promise((resolve) => { window.releaseFirstPage = resolve; });
    });
    await panel.getByRole('button', { name: 'Refresh routed findings', exact: true }).click();
    await page.waitForFunction(() => window.fixtureCursors.length === 4);
    await panel.getByRole('button', { name: 'Previous routed findings' }).click();
    await page.waitForFunction(() => window.fixtureCursors.length === 5);
    // The old page-1 snapshot must not show while its fresh read is held.
    await panel.getByText('Checking routed findings…').waitFor();
    assert.equal(await panel.getByRole('button', { name: 'First route', exact: true }).count(), 0);
    await page.evaluate(() => window.releaseFirstPage());
    await panel.getByRole('button', { name: 'Refreshed first route' }).waitFor();
    assert.deepEqual(await page.evaluate(() => window.fixtureCursors),
      [null, 'second-page', 'second-page', 'second-page', null]);
  });
});

for (const [scenario, headingName, nextLabel, loading] of [
  ['keyboard-routes', 'Routed Findings', 'Next routed findings', 'Checking routed findings…'],
  ['keyboard-obligations', 'Carried review work', 'Next carried obligations', 'Loading carried review work'],
]) {
  test('keyboard focus survives an uncached ' + scenario + ' page', async () => {
    await withRoutedFixture(scenario, async (page) => {
      const heading = page.getByRole('heading', { name: headingName });
      await page.getByRole('button', { name: nextLabel }).press('Enter');
      await page.getByText(loading, { exact: true }).waitFor();
      assert.equal(await heading.evaluate((element) => element === document.activeElement), true);
      await page.waitForFunction(() => Boolean(window.releaseKeyboardPage));
      await page.evaluate(() => window.releaseKeyboardPage());
      await page.getByText(/^Page 2/).waitFor();
      assert.equal(await heading.evaluate((element) => element === document.activeElement), true);
    });
  });
}

test('first failed attention read keeps the heading focused through retry', async () => {
  await withRoutedFixture('first-attention-retry', async (page) => {
    const panel = page.getByRole('region', { name: 'Routed findings requiring attention' });
    await page.waitForFunction(() => Boolean(window.releaseInitialRead));
    assert.equal(await panel.count(), 0);
    await page.evaluate(() => window.releaseInitialRead());

    const retry = panel.getByRole('alert').getByRole('button', { name: 'Try again', exact: true });
    await retry.focus();
    await page.keyboard.press('Enter');
    await panel.getByText('Checking routed findings…', { exact: true }).waitFor();
    const heading = panel.getByRole('heading', { name: 'Routed Findings', exact: true });
    assert.ok(await heading.evaluate((node) => document.activeElement === node));
    await page.waitForFunction(() => Boolean(window.releaseRetryRead));
    await page.evaluate(() => window.releaseRetryRead());
    await panel.getByRole('button', { name: 'Fixture finding' }).waitFor();
    assert.ok(await heading.evaluate((node) => document.activeElement === node));
  });
});

test('the attention list folds and unfolds with keyboard focus kept', async () => {
  await withRoutedFixture('folded-attention', async (page) => {
    const panel = page.getByRole('region', { name: 'Routed findings requiring attention' });
    const line = panel.getByRole('button', { name: 'Routed Findings Open: 1' });
    await line.press('Enter');
    await panel.getByRole('button', { name: 'Fixture finding' }).waitFor();
    const heading = panel.getByRole('heading', { name: 'Routed Findings', exact: true });
    assert.ok(await heading.evaluate((node) => document.activeElement === node));
    await panel.getByRole('button', { name: 'Close', exact: true }).press('Enter');
    await line.waitFor();
    assert.ok(await line.evaluate((node) => document.activeElement === node));
    assert.equal(await panel.getByRole('button', { name: 'Fixture finding' }).count(), 0);
  });
});

test('first failed detail read keeps one focus anchor through retry and success', async () => {
  await withRoutedFixture('first-detail-retry', async (page) => {
    await page.getByRole('button', { name: 'Fixture finding' }).click();
    const details = page.getByRole('group', { name: 'Routed finding details' });
    await details.getByRole('alert').getByRole('button', { name: 'Try again', exact: true }).focus();
    await page.keyboard.press('Enter');
    await details.getByText('Loading finding details…', { exact: true }).waitFor();
    const pendingAnchor = await details.elementHandle();
    assert.ok(await pendingAnchor.evaluate((node) => document.activeElement === node));
    await page.waitForFunction(() => Boolean(window.releaseRetryRead));
    await page.evaluate(() => window.releaseRetryRead());
    await page.getByRole('heading', { name: 'Original finding' }).waitFor();
    assert.ok(await pendingAnchor.evaluate((node) => node.isConnected && document.activeElement === node));
  });
});
