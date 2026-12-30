import { readFileSync } from 'node:fs';
import { expect, it } from 'vitest';
import { compactCss } from './css-source.test-support';

it('compacts only CSS whitespace and leaves nonbreaking spaces intact', () => {
  const descendant = '.review-lane .review-round-pill';
  expect(compactCss('\t\r.review-lane\f\n  .review-round-pill\r ')).toBe(descendant);
  expect(compactCss('.review-lane\u00a0.review-round-pill')).not.toBe(descendant);
  expect(compactCss('\u00a0.review-lane\u00a0')).toBe('\u00a0.review-lane\u00a0');
});

it('gives the queue side panel the background of the row it joins, in every state', () => {
  const css = ['review-queue', 'review-states', 'queue-card']
    .map((name) => compactCss(readFileSync(new URL(`./${name}.css`, import.meta.url), 'utf8')))
    .join('');
  const background = (selector: string) => css.split(`${selector}{background:`)[1]?.split(/[;}]/u)[0];
  const panel = '.review-queue-group>.review-queue>.review-queue-schedule';
  for (const state of ['merged', 'closed']) {
    const row = background(`.review-queue>li.review-row-${state}`);
    expect(row).toBeTruthy();
    expect(background(`${panel}:has(+.review-row-${state})`)).toBe(row);
  }
  const shared = css.split(`${panel}{`)[1]!.split('}')[0];
  expect(shared).toContain(`background:${background('.review-queue>li.review-row-open')}`);
});

it('shares the closed PR rail colours with the Closed pill', () => {
  const css = compactCss(readFileSync(new URL('./review-queue.css', import.meta.url), 'utf8'));
  const rail = '.review-row-closed .review-queue-position';
  const pill = '.review-row-closed .review-pull-facts>.badge.review-state-closed:first-child';
  expect(css).toContain(`${rail},${pill}{background:var(--fc-canvas_text,`);
});
