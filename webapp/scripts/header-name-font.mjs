// The project's name must look the same in every header: alone, as visitors and
// people with one project see it, and on the project switcher. Asks Chromium
// which font it really draws with the built CSS (make build), because two
// styles can name the same size and weight and still draw different fonts.
import { chromium } from '@playwright/test';
import { readdirSync, readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

const assets = fileURLToPath(new URL('../../internal/webui/assets/assets/', import.meta.url));
const css = readdirSync(assets).filter((name) => name.endsWith('.css'));
if (!css.length) {
  console.error('header-name-font: run make build first (no built CSS in internal/webui/assets)');
  process.exit(1);
}
const styles = css
  .map((name) => readFileSync(assets + name, 'utf8'))
  .join('\n')
  .replace(/url\([^)]*\/([^/)]+\.woff2)["']?\)/g, (_, file) => {
    return `url(data:font/woff2;base64,${readFileSync(assets + file).toString('base64')})`;
  });
// The same elements as the headers in App.tsx and visitor.tsx.
const header = (title) =>
  `<header class="mast workspace-mast"><div class="mast-inner"><div class="mast-identity"><div class="mast-title">${title}</div></div></div></header>`;
const html = `<!doctype html><html><head><style>${styles}</style></head><body>
${header('<a class="brand" href="#"><span id="alone" class="mast-name">Lantern</span></a>')}
${header('<a class="brand" href="#"></a><label class="project-switcher"><span id="switcher" class="project-switcher-name">Lantern</span></label>')}
</body></html>`;

const browser = await chromium.launch();
try {
  const page = await browser.newPage();
  await page.setContent(html);
  await page.evaluate(() => document.fonts.ready);
  const devtools = await page.context().newCDPSession(page);
  await devtools.send('DOM.enable');
  await devtools.send('CSS.enable');
  const { root } = await devtools.send('DOM.getDocument');
  const drawn = async (id) => {
    const { nodeId } = await devtools.send('DOM.querySelector', { nodeId: root.nodeId, selector: `#${id}` });
    const { fonts } = await devtools.send('CSS.getPlatformFontsForNode', { nodeId });
    const { size, weight, width } = await page.locator(`#${id}`).evaluate((node) => {
      const style = getComputedStyle(node);
      return { size: style.fontSize, weight: style.fontWeight, width: node.getBoundingClientRect().width.toFixed(1) };
    });
    return `${fonts.map((font) => font.familyName).join(' and ')}, ${size}, weight ${weight}, ${width}px wide`;
  };
  const [alone, switcher] = [await drawn('alone'), await drawn('switcher')];
  if (alone !== switcher) {
    console.error(`header-name-font: the project's name differs:\n  alone: ${alone}\n  on the switcher: ${switcher}`);
    process.exit(1);
  }
  console.log(`header-name-font: the project's name is the same in every header (${alone})`);
} finally {
  await browser.close();
}
