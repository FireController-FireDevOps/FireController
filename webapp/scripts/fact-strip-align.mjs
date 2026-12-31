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
  const draw = ([id, pull, facts]) =>
    renderToStaticMarkup(
      [
        [MemoryRouter, {}],
        [QueryClientProvider, { client: new QueryClient() }],
        [WorkspaceContext.Provider, { value: workspace }],
      ].reduceRight(
        (inner, [part, props]) => createElement(part, props, inner),
        createElement(ReviewRowDisplay, {
          id,
          lifecycle: pull.state,
          position: '+01',
          number: pull.number,
          title: pull.title,
          facts: createElement(ReviewPullFacts, { pull, ...facts }),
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
  // The first segment of every row in the review queue. It is measured in its own list.
  const queue = [
    ['queued', pull, { queueSlot: 'queued' }],
    ['loading', pull, { queueSlot: 'loading' }],
    ['closed', pull, { queueSlot: 'queued', status: { kind: 'closed', text: 'Review closed', description: '' } }],
    ['unread', pull, { queueSlot: 'unknown' }],
    ['state-unknown', { ...pull, state: 'unknown' }, { queueSlot: 'queued' }],
    ['merged', { ...pull, state: 'merged', merged_at: new Date(Date.now() - 719 * 60_000).toISOString() }],
  ];
  const html = `<!doctype html><style>${styles}</style><ul class="review-queue">${Object.entries(rows).map(draw).join('')}</ul><section class="review-queue-panel"><ul class="review-queue" id="queue" style="width:calc(100vw - 244px)">${queue.map(draw).join('')}</ul></section>`;
  browser = await chromium.launch();
  const page = await browser.newPage();
  await page.setContent(html);
  for (const width of [1440, 1200, 1024, 651]) {
    await page.setViewportSize({ width, height: 900 });
    const measured = await page.$$eval('.review-queue:not(#queue) .review-queue-row', (nodes) =>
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
    if (plain.optional.length) problems.push(`${width}px: the plain row should have exactly Diff, CI and Merge`);
    if (!measured[1].optional.length || measured[2].optional.length < 2)
      problems.push(`${width}px: the other rows lost their optional facts, so nothing was checked`);
    for (const row of measured) {
      if (row.slots.length !== 3)
        problems.push(`${width}px: the ${row.name} row should have exactly Diff, CI and Merge`);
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
    const states = await page.$$eval('#queue .review-queue-row', (nodes) =>
      nodes.map((row) => ({
        name: row.id,
        start: row.querySelector('.review-pull-facts').getBoundingClientRect().left,
        // Optional facts keep their own lines below the strip; the rows above check those.
        cells: [
          ...row.querySelectorAll(
            '.review-pull-facts > :is(.badge:first-child, .review-merged-age, .review-fact-pill)',
          ),
        ].map((node) => {
          const { left, right, top } = node.getBoundingClientRect();
          return { slot: node.className, left, right, top, cut: node.scrollWidth > node.clientWidth };
        }),
      })),
    );
    const cell = (row, name) => row.cells.find((item) => item.slot.includes(name));
    const [first] = states;
    // Narrower windows leave the ordinary status out, and the strip starts at Diff.
    if (width < 1200) {
      for (const row of states.filter((item) => ['queued', 'loading'].includes(item.name)))
        if (row.cells[0].right > row.cells[0].left || !near(cell(row, 'review-diff').left, row.start))
          problems.push(`${width}px: the ${row.name} row should start at Diff`);
      if (states.some((row) => cell(row, 'review-merged-age')?.cut))
        problems.push(`${width}px: the merged row's age is cut short`);
      continue;
    }
    for (const row of states) {
      if (row.cells.some((item) => !near(item.top, row.cells[0].top)))
        problems.push(`${width}px: the ${row.name} row's segments wrap`);
      if (
        !near(row.cells[0].left, first.cells[0].left) ||
        !near(cell(row, 'review-diff').left, cell(first, 'review-diff').left)
      )
        problems.push(`${width}px: the ${row.name} row's status and Diff are out of line`);
      if (row.name !== 'merged')
        for (const name of ['review-ci', 'review-mergeability'])
          if (!near(cell(row, name).left, cell(first, name).left))
            problems.push(`${width}px: ${name} of the ${row.name} row is out of line`);
      if (row.cells.slice(0, row.name === 'merged' ? 2 : 1).some((item) => item.cut))
        problems.push(`${width}px: the ${row.name} row's status is cut short`);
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
console.log('fact-strip-align: Diff, CI and Merge line up with and without optional facts, and after every status');
