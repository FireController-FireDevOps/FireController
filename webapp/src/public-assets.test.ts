import { readFileSync } from 'node:fs';
import { expect, it } from 'vitest';

const readAsset = (name: string) => readFileSync(new URL(`../public/assets/${name}`, import.meta.url));

// index.html uses a static, double-quoted head. Refuse other structures
// rather than searching inert templates or script text for asset links.
function hasHeadLink(document: string, rel: string, href: string) {
  const head = document.replace(/<!--[\s\S]*?-->/g, '').match(/<head>([\s\S]*?)<\/head>/i)?.[1];
  if (!head || /<(?!\/?(?:meta|link|title)\b)/i.test(head)) return false;
  const withoutTitle = head.replace(/<title>[^<]*<\/title>/gi, '');
  return [...withoutTitle.matchAll(/<link\b((?:\s+[\w-]+="[^"<>]*")*)\s*\/?>/gi)].some(([, tag]) => {
    const pairs = [...tag.matchAll(/\s+([\w-]+)="([^"<>]*)"/g)];
    const attrs = new Map(pairs.map(([, key, value]) => [key.toLowerCase(), value]));
    return attrs.size === pairs.length && attrs.get('rel') === rel && attrs.get('href') === href;
  });
}

it('requires an active matching link in the head', () => {
  const href = '/assets/site.webmanifest';
  expect(hasHeadLink('<head><link href="/assets/site.webmanifest" rel="manifest" /></head>', 'manifest', href)).toBe(
    true,
  );
  expect(
    hasHeadLink('<head><!-- <link rel="manifest" href="/assets/site.webmanifest" /> --></head>', 'manifest', href),
  ).toBe(false);
  expect(hasHeadLink('<head><link rel="icon" href="/assets/site.webmanifest" /></head>', 'manifest', href)).toBe(false);
});

it('ships the local bookmark PNGs declared by the document and manifest', () => {
  const document = readFileSync(new URL('../index.html', import.meta.url), 'utf8');
  expect(hasHeadLink(document, 'manifest', '/assets/site.webmanifest')).toBe(true);
  expect(hasHeadLink(document, 'apple-touch-icon', '/assets/apple-touch-icon.png')).toBe(true);
  const manifest = JSON.parse(readAsset('site.webmanifest').toString('utf8'));
  expect(manifest.icons).toEqual([
    { src: '/assets/icon-192.png', sizes: '192x192', type: 'image/png' },
    { src: '/assets/icon-512.png', sizes: '512x512', type: 'image/png' },
  ]);
  for (const [name, size] of [
    ['apple-touch-icon.png', 180],
    ['icon-192.png', 192],
    ['icon-512.png', 512],
  ] as const) {
    const png = readAsset(name);
    expect(png.toString('hex', 0, 8)).toBe('89504e470d0a1a0a');
    expect(png.toString('ascii', 12, 16)).toBe('IHDR');
    expect(png.readUInt32BE(16)).toBe(size);
    expect(png.readUInt32BE(20)).toBe(size);
  }
});

it('references the bundled heading font and retains its license notice', () => {
  const css = readFileSync(new URL('./styles.css', import.meta.url), 'utf8');
  expect(css).toContain('url("./fonts/inter-600-latin.woff2")');
  expect(readFileSync(new URL('./fonts/inter-600-latin.woff2', import.meta.url)).toString('ascii', 0, 4)).toBe('wOF2');
  expect(readFileSync(new URL('../public/fonts/Inter-OFL.txt', import.meta.url), 'utf8')).toContain(
    'SIL OPEN FONT LICENSE',
  );
});
