import { readFileSync } from 'node:fs';
import { expect, it } from 'vitest';

const readAsset = (name: string) => readFileSync(new URL(`../public/assets/${name}`, import.meta.url));

it('ships the local bookmark PNGs declared by the document and manifest', () => {
  const document = readFileSync(new URL('../index.html', import.meta.url), 'utf8');
  expect(document).toContain('href="/assets/site.webmanifest"');
  expect(document).toContain('href="/assets/apple-touch-icon.png"');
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
