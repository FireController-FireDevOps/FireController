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

it('retains layout for the legacy connection and run cards while their markup is mounted', () => {
  const css = compactCss(readFileSync(new URL('./styles.css', import.meta.url), 'utf8'));
  const rule = (selector: string) => css.split(`${selector}{`)[1]?.split('}')[0] ?? '';
  expect(rule('.hero-side')).toContain('padding:25px');
  expect(rule('.connection-card')).toContain('padding:20px 22px');
  expect(rule('.connection-card')).toContain('background:');
  expect(rule('.connection-card .eyebrow')).toContain('display:block');
  expect(rule('.connection-card strong')).toContain('display:block');
  expect(rule('.hero-actions')).toContain('flex-wrap:wrap');
  expect(rule('.review-round')).toContain('display:flex');
  expect(rule('.review-round')).toContain('flex-direction:column');
  expect(rule('.review-round')).toContain('gap:4px');
  expect(rule('.review-round>strong small')).toContain('display:block');
  expect(rule('.review-round.review-outcome-failed,.review-round.review-outcome-uncertain')).toContain(
    'color:var(--fc-blocked_text,',
  );
});

it('visually clips the legacy health announcement without removing it from accessibility', () => {
  const css = compactCss(readFileSync(new URL('./styles.css', import.meta.url), 'utf8'));
  const rule = css.split('.health-announcement{')[1]?.split('}')[0] ?? '';
  expect(rule).toContain('position:absolute');
  expect(rule).toContain('width:1px');
  expect(rule).toContain('height:1px');
  expect(rule).toContain('clip-path:inset(50%)');
  expect(rule).not.toContain('display:none');
  expect(rule).not.toContain('visibility:hidden');
});

it('allows the legacy review snapshot provenance and unbroken identifier to wrap at narrow widths', () => {
  const css = compactCss(readFileSync(new URL('./styles.css', import.meta.url), 'utf8'));
  const rule = css.split('.review-provenance{')[1]?.split('}')[0] ?? '';
  expect(rule).toContain('overflow-wrap:anywhere');
});
