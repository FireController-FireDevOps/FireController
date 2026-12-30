import assert from 'node:assert/strict';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';
import { chromium } from '@playwright/test';
import { createServer } from 'vite';

async function openGraph(t, partial) {
  const server = await createServer({
    root: fileURLToPath(new URL('../', import.meta.url)),
    configFile: false,
    plugins: [
      {
        name: 'score-fixture',
        resolveId(id) {
          if (id === '/score-fixture.mjs') return id;
        },
        load(id) {
          if (id === '/score-fixture.mjs')
            return `
        import { createElement as h } from 'react';
        import { createRoot } from 'react-dom/client';
        import { ReviewScoreGraphs } from '/src/review-score-graphs.tsx';
        const run = {
          id: 'round-one', channel: 'cli', outcome: 'completed', finalized: true, found: 1, accepted: 1,
          finished_at: '2026-12-01T00:00:00Z',
          accepted_severity: { major: 1, minor: 0, trivial: 0, unknown: 0, complete: true }
        };
        const partial = ${partial};
        const runs = partial ? [
          { ...run, id: 'round-six', finished_at: '2026-12-03T00:00:00Z' },
          { ...run, id: 'round-five', finished_at: '2026-12-02T00:00:00Z' },
          { ...run, id: 'round-four' }
        ] : [run];
        createRoot(document.getElementById('root')).render(h(ReviewScoreGraphs, {
          runs, channelTotals: { cli: partial ? 6 : 1, hosted: 0 }, partial,
          findings: selected => h('p', null, 'Findings for ' + selected.id)
        }));
      `;
        },
      },
    ],
    server: { host: '127.0.0.1', port: 0, hmr: false },
  });
  t.after(() => server.close());
  await server.listen();
  const executablePath = process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE;
  const browser = await chromium.launch({ executablePath });
  t.after(() => browser.close());
  const page = await browser.newPage();
  const origin = new URL(server.resolvedUrls.local[0]).origin;
  await page.route('**/*', (route) => {
    const url = new URL(route.request().url());
    if (url.origin !== origin) return route.abort();
    if (url.pathname !== '/score-fixture') return route.continue();
    return route.fulfill({
      contentType: 'text/html',
      body: '<!doctype html><div id="root"></div><script type="module" src="/score-fixture.mjs"></script>',
    });
  });
  page.setDefaultTimeout(5000);
  await page.goto(origin + '/score-fixture');
  return page;
}

test('a keyboard user can inspect the only round without moving the slider', async (t) => {
  const page = await openGraph(t, false);
  const slider = page.getByRole('slider');
  const findings = page.getByText('Findings for round-one');
  await slider.focus();
  for (const key of ['Enter', 'Space']) {
    assert.equal(await findings.count(), 0);
    await slider.press(key);
    await findings.waitFor({ timeout: 3000 });
    assert.equal(await slider.getAttribute('aria-valuenow'), '1');
    await slider.press(key);
    await findings.waitFor({ state: 'detached', timeout: 3000 });
  }
});

test('slider navigation stays within loaded rounds and never toggles an endpoint off', async (t) => {
  const page = await openGraph(t, true);
  const slider = page.getByRole('slider');
  await slider.focus();
  await page.evaluate(() => {
    document.addEventListener('keydown', (event) => {
      document.body.dataset.handled = event.defaultPrevented ? event.key : '';
    });
  });
  assert.equal(await slider.getAttribute('aria-valuemin'), '4');
  assert.equal(await slider.getAttribute('aria-valuemax'), '6');
  assert.equal(await slider.getAttribute('aria-valuenow'), '6');
  for (const [key, round, name] of [
    ['ArrowDown', 5, 'five'],
    ['ArrowUp', 6, 'six'],
    ['ArrowUp', 6, 'six'],
    ['Home', 4, 'four'],
    ['Home', 4, 'four'],
    ['ArrowDown', 4, 'four'],
    ['ArrowRight', 5, 'five'],
    ['ArrowLeft', 4, 'four'],
    ['End', 6, 'six'],
    ['End', 6, 'six'],
  ]) {
    await slider.press(key);
    assert.equal(await page.locator('body').getAttribute('data-handled'), key);
    assert.equal(await slider.getAttribute('aria-valuenow'), String(round));
    assert.match(await slider.getAttribute('aria-valuetext'), new RegExp(`^Round ${round}:`));
    await page.getByText('Findings for round-' + name, { exact: true }).waitFor();
  }
  await slider.press('Enter');
  await page.locator('.review-score-detail').waitFor({ state: 'detached' });
  await slider.press('Tab');
  assert.equal(await page.locator('body').getAttribute('data-handled'), '');
});
