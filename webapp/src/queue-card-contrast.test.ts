import { readFileSync } from 'node:fs';
import { expect, it } from 'vitest';

const css = readFileSync(new URL('./queue-card.css', import.meta.url), 'utf8');
const prefix = '.review-pull-facts > .badge';

function statusRule(selector: string) {
  const start = css.indexOf(selector);
  expect(start, selector).toBeGreaterThanOrEqual(0);
  const block = css.slice(css.indexOf('{', start) + 1, css.indexOf('}', start));
  return {
    background: block.match(/(?:^|\n)\s*background:\s*var\(--fc-([a-z_]+),\s*(#[\da-f]+)\);/u),
    color: block.match(/(?:^|\n)\s*color:\s*var\(--fc-([a-z_]+),\s*(#[\da-f]+)\);/u),
  };
}

function luminance(hex: string) {
  const color = hex.length === 4 ? '#' + [...hex.slice(1)].map((char) => char + char).join('') : hex;
  return [1, 3, 5]
    .map((start) => parseInt(color.slice(start, start + 2), 16) / 255)
    .map((value) => (value <= 0.04045 ? value / 12.92 : ((value + 0.055) / 1.055) ** 2.4))
    .reduce((sum, value, index) => sum + value * [0.2126, 0.7152, 0.0722][index], 0);
}

it('pairs first status badge colors with the matching contrast-validated tokens', () => {
  const cases = [
    [':is([class*="review-position-"], [class*="review-state-"]):first-child', 'accent_background', 'accent_text'],
    ['.review-position-empty:first-child', 'surface_background', 'surface_text'],
    ['.review-position-incoming:first-child', 'parked_text', 'parked_background'],
    ['.review-position-subagent:first-child', 'parked_text', 'parked_background'],
    ['.review-position-closed:first-child', 'canvas_text', 'canvas_background'],
    ['.review-state-merged:first-child', 'merged_rail', 'merged_rail_text'],
  ] as const;
  for (const [selector, background, foreground] of cases) {
    const rule = statusRule(prefix + selector);
    expect(rule.background?.[1], selector).toBe(background);
    expect(rule.color?.[1], selector).toBe(foreground);
    const a = luminance(rule.background![2]);
    const b = luminance(rule.color![2]);
    expect((Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05), selector).toBeGreaterThanOrEqual(4.5);
  }
  expect(statusRule(prefix + '.review-position-running:first-child').background?.[1]).toBe('accent_background');
});

it('keeps every fact badge tone readable without configured palette tokens', () => {
  const cases = [
    ['ok', 'completed_background', 'completed_text'],
    ['working', 'active_background', 'active_text'],
    ['bad', 'blocked_background', 'blocked_text'],
    ['waiting', 'parked_background', 'parked_text'],
    ['none', 'canvas_background', 'canvas_muted'],
  ] as const;
  for (const [tone, background, foreground] of cases) {
    // Match the rule itself, not the corresponding animated status dot.
    const selector = `.review-pull-facts > [data-tone="${tone}"] {`;
    const rule = statusRule(selector);
    expect(rule.background?.[1], tone).toBe(background);
    expect(rule.color?.[1], tone).toBe(foreground);
    const a = luminance(rule.background![2]);
    const b = luminance(rule.color![2]);
    expect((Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05), tone).toBeGreaterThanOrEqual(4.5);
  }
});

it('keeps zero-finding public ages on the accent pair without overriding merged queue rows', () => {
  const publicCss = readFileSync(new URL('./public-site.css', import.meta.url), 'utf8');
  const queueCss = readFileSync(new URL('./review-queue.css', import.meta.url), 'utf8');
  expect(publicCss).toContain(
    '.public-project .public-rounds:not(.review-queue-row *) .review-pill-zero .review-pill-age,\n' +
      '.public-project .review-queue-row:not(.review-row-merged) .review-pill-zero .review-pill-age {\n' +
      '  color: var(--fc-accent_text, #fff);\n}',
  );
  expect(queueCss).toContain(
    '.review-row-merged .review-pill-zero time,\n' +
      '.review-row-merged .review-pill-zero .review-pill-age {\n' +
      '  color: var(--fc-merged_rail_text, #fff);\n}',
  );
  const a = luminance('#a51e28');
  const b = luminance('#fff');
  expect((Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05)).toBeGreaterThanOrEqual(4.5);
});

function cssRuleBlock(selector: string): string {
  const start = css.indexOf(selector + ' {');
  expect(start, selector).toBeGreaterThanOrEqual(0);
  return css.slice(css.indexOf('{', start) + 1, css.indexOf('}', start));
}

function mixedHex(foreground: string, weight: number, background: string): string {
  const channels = (hex: string) =>
    (hex.length === 4 ? [...hex.slice(1)].map((char) => char + char) : hex.slice(1).match(/../gu)!).map((value) =>
      parseInt(value, 16),
    );
  const back = channels(background);
  return (
    '#' +
    channels(foreground)
      .map((value, index) =>
        Math.round(value * weight + back[index] * (1 - weight))
          .toString(16)
          .padStart(2, '0'),
      )
      .join('')
  );
}

function contrastRatio(first: string, second: string): number {
  const a = luminance(first);
  const b = luminance(second);
  return (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05);
}

it('keeps secondary fact text at full opacity on every badge fallback', () => {
  const detail = cssRuleBlock('.review-detail-soft');
  const opacity = Number(detail.match(/(?:^|\n)\s*opacity:\s*([\d.]+);/u)?.[1] ?? '1');
  expect(detail).toContain('font-weight: 500;');
  for (const tone of ['ok', 'working', 'bad', 'waiting', 'none']) {
    const rule = statusRule(`.review-pull-facts > [data-tone="${tone}"] {`);
    const background = rule.background![2];
    const text = mixedHex(rule.color![2], opacity, background);
    expect(contrastRatio(text, background), tone).toBeGreaterThanOrEqual(4.5);
  }
  expect(opacity).toBe(1);
});

it('keeps lane summaries readable against every actual mixed fallback background', () => {
  const lane = cssRuleBlock('.review-lane-state');
  const mix = lane.match(
    /background: color-mix\(in srgb, var\(--lane-tone\) (\d+)%, var\(--fc-surface_background, (#[\da-f]+)\)\);/u,
  )!;
  const weight = Number(mix[1]) / 100;
  const background = mix[2];
  const summary = cssRuleBlock('.review-lane-state-summary');
  const foreground = summary.match(/color: var\(--fc-([a-z_]+), (#[\da-f]+)\);/u)!;
  for (const state of ['', '-ok', '-working', '-waiting', '-blocked', '-muted']) {
    const rule = cssRuleBlock('.review-lane-state' + state);
    const tone = rule.match(/--lane-tone: var\(--fc-[a-z_]+, (#[\da-f]+)\);/u)![1];
    const tinted = mixedHex(tone, weight, background);
    expect(contrastRatio(foreground[2], tinted), state || 'default').toBeGreaterThanOrEqual(4.5);
  }
  expect(foreground[1]).toBe('surface_text');
});
