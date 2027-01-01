// Design rule "labels never wrap" (docs/design-rules/gui.md): every review pill
// status label must fit on one line at the narrowest pill width. Renders the
// built CSS (make build) in Chromium with the shipped Inter face, so the
// result does not depend on the fonts installed on the machine.
// Add a new pill status label to LABELS when you introduce one.
import { chromium } from '@playwright/test';
import { readdirSync, readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

const LABELS = [
  'No result',
  'Waiting',
  'Import failed',
  'Needs attention',
  'Abandoned',
  'Running',
  'Requested',
  'Confirming',
  'Sending',
  'Adjudicating',
  'Fixes due',
  'Fixes due<span class="review-detail-gap">, </span><span class="review-detail-soft">12</span>',
  'Closed with PR',
  'Status unknown',
  'Incomplete',
  'Reviewed',
  'Finished',
];
// The narrowest pills: fixed 76px tiles in narrow lanes, and six-slot tiles
// just above the point where a lane falls back to them.
const PILL_WIDTH = 76;

const assets = fileURLToPath(new URL('../../internal/webui/assets/assets/', import.meta.url));
const css = readdirSync(assets).filter((name) => name.endsWith('.css'));
const font = readdirSync(assets).find((name) => /^inter-600.*\.woff2$/.test(name));
if (!css.length || !font) {
  console.error('pill-label-fit: run make build first (no built CSS or Inter font in internal/webui/assets)');
  process.exit(1);
}
const styles = css.map((name) => readFileSync(assets + name, 'utf8')).join('\n');
const fontData = readFileSync(assets + font).toString('base64');
const pill = (label) =>
  `<span class="review-round-pill"><strong>9/9/9</strong><span class="review-pill-status">${label}</span><span class="review-pill-age">5d 0h ago</span></span>`;
const pills = LABELS.map(pill).join('');
const html = `<!doctype html><html><head><style>${styles}
@font-face { font-family: PillFitInter; font-weight: 100 900; src: url(data:font/woff2;base64,${fontData}) format('woff2'); }
body, body * { font-family: PillFitInter !important; }
</style></head><body><div class="review-lane"><div class="review-lane-body">
<div id="flex" class="review-round-pills">${pills}</div>
<div id="slots" class="review-round-pills review-round-slots" style="width:${PILL_WIDTH * 6 + 30}px">${pills}</div>
</div></div></body></html>`;

const overflowingLabels = (nodes) =>
  nodes
    .filter((node) => {
      const label = node.getBoundingClientRect();
      if (label.height > parseFloat(getComputedStyle(node).lineHeight) * 1.5) return true;
      // Measure the text itself, including nested counts, even if CSS clips it.
      const range = document.createRange();
      range.selectNodeContents(node);
      const text = range.getBoundingClientRect();
      // Glyph bounds can extend past a CSS line box, even for a single line.
      // Detect distinct line positions rather than treating that natural font
      // overhang as clipping. Empty rectangles (for example, a BR) aren't text.
      const rects = Array.from(range.getClientRects()).filter((rect) => rect.width > 0 && rect.height > 0);
      const first = rects[0];
      const lineHeight = parseFloat(getComputedStyle(node).lineHeight);
      if (first && rects.some((rect) => Math.abs(rect.top + rect.bottom - first.top - first.bottom) > lineHeight))
        return true;
      const pill = node.parentElement.getBoundingClientRect();
      return text.left < Math.max(label.left, pill.left) - 0.5 || text.right > Math.min(label.right, pill.right) + 0.5;
    })
    .map(
      (node) =>
        `${node.closest('[id]').id}: "${node.textContent}" in a ${Math.round(node.parentElement.getBoundingClientRect().width)}px pill`,
    );

const browser = await chromium.launch();
try {
  const page = await browser.newPage({ viewport: { width: 1440, height: 900 } });
  // A fixed-height label can hide a second line without growing its own box.
  // Exercise the same layout check with a one-line control and clipped text.
  await page.setContent(`<style>
    .fixture { width: 150px; height: 30px; overflow: hidden; }
    .review-pill-status { display: block; font: 10px/30px Arial, sans-serif; height: 30px; overflow: hidden; }
  </style>
  <div id="control" class="fixture"><span class="review-pill-status">Fits</span></div>
  <div id="clipped" class="fixture"><span class="review-pill-status">First<br>Second</span></div>`);
  const fixtureOverflow = await page.$$eval('.review-pill-status', overflowingLabels);
  if (fixtureOverflow.length !== 1 || !fixtureOverflow[0].startsWith('clipped:')) {
    throw new Error('pill-label-fit: clipped text regression check failed');
  }
  await page.setContent(html);
  await page.evaluate(() => document.fonts.ready);
  const overflow = await page.$$eval('.review-pill-status', overflowingLabels);
  if (overflow.length) {
    console.error(`pill-label-fit: labels wrap or overflow:\n  ${overflow.join('\n  ')}`);
    process.exit(1);
  }
  console.log(`pill-label-fit: ${LABELS.length} labels fit on one line at ${PILL_WIDTH}px`);
} finally {
  await browser.close();
}
