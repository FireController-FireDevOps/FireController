// Behaviour B25: in the desktop review queue, optional facts take their own
// full-width lines below the slots, so Diff, CI and Merge stay aligned across rows.
// Draws the real queue rows with the built CSS (make build) in Chromium.
import { chromium } from '@playwright/test';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { createElement } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter } from 'react-router';
import { createServer } from 'vite';
import { readdirSync, readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

const root = fileURLToPath(new URL('../', import.meta.url));
const assets = fileURLToPath(new URL('../../internal/webui/assets/assets/', import.meta.url));
// The page loads the index stylesheet before those of single pages.
const css = readdirSync(assets)
  .filter((name) => name.endsWith('.css'))
  .sort((a, b) => Number(b.startsWith('index-')) - Number(a.startsWith('index-')));
if (!css.length) {
  console.error('fact-strip-align: run make build first (no built CSS in internal/webui/assets)');
  process.exit(1);
}
const styles = css.map((name) => readFileSync(assets + name, 'utf8')).join('\n');
const vite = await createServer({ root, logLevel: 'error', appType: 'custom', server: { middlewareMode: true } });
const problems = [];
let browser;
try {
  const { ReviewPullFacts } = await vite.ssrLoadModule('/src/review-workspace.tsx');
  const { ReviewRowDisplay } = await vite.ssrLoadModule('/src/review-display.tsx');
  const { WorkspaceContext } = await vite.ssrLoadModule('/src/workspace.tsx');
  // What the page gives the strip around it: a router, a query cache and a project.
  const workspace = {
    session: { project: { repository: 'example/project' } },
    key: [],
    home: '',
    selectWorker() {},
    fail() {},
    ready: true,
  };
  const draw = ([id, pull]) =>
    renderToStaticMarkup(
      [
        [MemoryRouter, {}],
        [QueryClientProvider, { client: new QueryClient() }],
        [WorkspaceContext.Provider, { value: workspace }],
      ].reduceRight(
        (inner, [part, props]) => createElement(part, props, inner),
        createElement(ReviewRowDisplay, {
          id,
          lifecycle: 'open',
          position: '+01',
          number: pull.number,
          title: pull.title,
          facts: createElement(ReviewPullFacts, { pull }),
        }),
      ),
    );
  const sha = 'a'.repeat(40);
  const pull = {
    number: 1,
    title: 'Change 1',
    state: 'open',
    head_sha: sha,
    base_ref: 'develop',
    base_sha: sha,
    diff: { files: 12, additions: 340, deletions: 56 },
    ci_state: 'success',
    mergeability: 'mergeable',
    merge_status: { state: 'ready', reason: 'github_clean' },
    complete: true,
  };
  const rows = {
    plain: pull,
    observed: { ...pull, observation: { state: 'unavailable', error: 'provider_unavailable' } },
    both: { ...pull, base_sha: '', observation: { state: 'unavailable', error: 'provider_unavailable' } },
  };
  const html = `<!doctype html><style>${styles}</style><ul class="review-queue">${Object.entries(rows).map(draw).join('')}</ul>`;
  browser = await chromium.launch();
  const page = await browser.newPage();
  await page.setContent(html);
  for (const width of [1440, 1024, 651]) {
    await page.setViewportSize({ width, height: 900 });
    const measured = await page.$$eval('.review-queue-row', (nodes) =>
      nodes.map((row) => {
        const box = (node) => {
          const { left, right, top, bottom } = node.getBoundingClientRect();
          return { left, right, top, bottom };
        };
        const slot = '.review-fact-pill';
        const children = [...row.querySelector('.review-pull-facts').children];
        return {
          name: row.id,
          strip: box(row.querySelector('.review-pull-facts')),
          slots: children.filter((node) => node.matches(slot)).map(box),
          optional: children.filter((node) => !node.matches(slot)).map(box),
        };
      }),
    );
    const near = (a, b) => Math.abs(a - b) <= 1;
    const [plain] = measured;
    if (plain.slots.length !== 3 || plain.optional.length)
      problems.push(`${width}px: the plain row should have exactly Diff, CI and Merge`);
    if (!measured[1].optional.length || measured[2].optional.length < 2)
      problems.push(`${width}px: the other rows lost their optional facts, so nothing was checked`);
    for (const row of measured) {
      row.slots.forEach((slot, index) => {
        const same = plain.slots[index];
        if (!same || !near(slot.left, same.left) || !near(slot.right, same.right))
          problems.push(`${width}px: slot ${index + 1} of the ${row.name} row is out of line`);
        if (!near(slot.top, row.slots[0].top)) problems.push(`${width}px: the ${row.name} row's slots wrap`);
      });
      let above = Math.max(...row.slots.map((slot) => slot.bottom));
      for (const fact of row.optional) {
        if (fact.top < above - 1) problems.push(`${width}px: an optional fact shares a line in the ${row.name} row`);
        if (!near(fact.left, row.strip.left) || !near(fact.right, row.strip.right))
          problems.push(`${width}px: an optional fact is not full width in the ${row.name} row`);
        above = fact.bottom;
      }
    }
  }
} finally {
  await browser?.close();
  await vite.close();
}
if (problems.length) {
  console.error(`fact-strip-align:\n  ${problems.join('\n  ')}`);
  process.exit(1);
}
console.log('fact-strip-align: Diff, CI and Merge line up with and without optional facts');
