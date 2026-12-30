import assert from 'node:assert/strict';
import test from 'node:test';
import { chromium } from '@playwright/test';
import { compareVersions } from './compare.mjs';

test('compare the whole width, including the placement of a narrow main column', async (t) => {
  const browser = await chromium.launch({ executablePath: process.env.FC_BROWSER_EXECUTABLE || undefined });
  t.after(() => browser.close());
  const page = await browser.newPage({ viewport: { width: 390, height: 180 } });
  const shot = async (left, top, extra = '') => {
    await page.setContent(
      `<main style="position:absolute;left:${left}px;top:${top}px;width:160px;height:80px;background:black"></main>${extra}`,
    );
    const main = await page.locator('main').evaluate((node) => node.getBoundingClientRect().toJSON());
    return { main, png: (await page.screenshot()).toString('base64') };
  };
  const first = await shot(100, 30);
  const compare = (other) => compareVersions(page, [first, other], { scale: 1, size: 'phone' });
  const moved = await compare(await shot(70, 30));
  const aside = await compare(
    await shot(100, 30, '<aside style="position:absolute;top:50px;width:50px;height:40px;background:red"></aside>'),
  );
  assert.ok(moved.found.length, 'horizontal movement was lost');
  assert.ok(aside.found.length, 'a change beside the main column was lost');
  assert.equal((await compare(first)).found.length, 0);
});
