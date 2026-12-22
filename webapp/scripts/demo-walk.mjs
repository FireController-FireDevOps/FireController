// Opens every page the demo's index lists and reports anything wrong with it:
// script errors, requests that left the page, content wider than the screen.
// Usage: node scripts/demo-walk.mjs [address] [folder for pictures]
import { mkdir } from 'node:fs/promises';
import path from 'node:path';
import { chromium } from '@playwright/test';

const [origin = 'http://127.0.0.1:4173', pictures] = process.argv.slice(2);
const sizes = {
  desktop: { viewport: { width: 1440, height: 900 } },
  phone: { viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true },
};
const browser = await chromium.launch({ executablePath: process.env.FC_BROWSER_EXECUTABLE || undefined });
let wrong = 0;
const report = (...text) => {
  wrong += 1;
  console.log(...text);
};
if (pictures) await mkdir(pictures, { recursive: true });
for (const [size, shape] of Object.entries(sizes)) {
  const context = await browser.newContext({ ...shape, reducedMotion: 'reduce' });
  const page = await context.newPage();
  let at = '/demo.html';
  page.on('pageerror', (error) => report(size, at, 'script error:', error.message));
  page.on('console', (message) => message.type() === 'error' && report(size, at, 'console:', message.text()));
  page.on('request', (request) => {
    const url = new URL(request.url());
    if (/^https?:$/u.test(url.protocol) && (url.origin !== origin || url.pathname.startsWith('/api/')))
      report(size, at, 'left the page:', request.url());
  });
  await page.goto(origin + at);
  const links = await page.$$eval('#demo-index a', (nodes) => nodes.map((node) => node.getAttribute('href')));
  if (links.length < 50) report('The index lists only', links.length, 'pages');
  for (at of ['/demo.html', ...new Set(links)]) {
    await page.goto(origin + at);
    if (at !== '/demo.html')
      await page
        .waitForSelector('main, .public-site, h1', { timeout: 10_000 })
        .catch(() => report(size, at, 'stayed empty'));
    await page
      .waitForFunction(
        () => !document.querySelector('.page-skeleton, .public-project-skeleton, [aria-busy="true"]'),
        null,
        { timeout: 8_000 },
      )
      .catch(() => report(size, at, 'kept loading'));
    await page.waitForTimeout(150);
    const { extra, failed } = await page.evaluate(() => ({
      extra: document.documentElement.scrollWidth - innerWidth,
      failed: [...document.querySelectorAll('[role="alert"], .notice')].map((node) =>
        node.textContent.trim().slice(0, 160),
      ),
    }));
    if (extra > 0) report(size, at, `is ${extra}px wider than the screen`);
    if (process.env.NOTICES) for (const text of failed) console.log(size, at, 'notice:', text);
    if (pictures)
      await page.screenshot({
        path: path.join(pictures, `${size}-${at.replaceAll(/[^a-z0-9]+/giu, '-')}.png`),
        fullPage: true,
      });
  }
  await context.close();
}
await browser.close();
console.log(wrong ? `${wrong} problems` : 'Every page is fine.');
process.exitCode = wrong ? 1 : 0;
