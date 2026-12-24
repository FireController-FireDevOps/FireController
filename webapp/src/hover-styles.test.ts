import { describe, expect, it, vi } from 'vitest';

describe('hover styles', () => {
  it('apply only on devices that really hover, so a tap never leaves one stuck', async () => {
    const fs = await vi.importActual<{
      readdirSync(path: URL): string[];
      readFileSync(path: URL, encoding: 'utf8'): string;
    }>('node:fs');
    const folder = new URL('./', import.meta.url);
    const stray: string[] = [];
    let guarded = 0;
    for (const file of fs.readdirSync(folder).filter((name) => name.endsWith('.css'))) {
      const css = fs.readFileSync(new URL(file, folder), 'utf8').replace(/\/\*[\s\S]*?\*\//gu, '');
      const blocks: string[] = [];
      for (const [, prelude, mark] of css.matchAll(/([^{};]*)([{};])/gu)) {
        if (mark === '{') {
          const text = prelude!.trim().replace(/\s+/gu, ' ');
          if (text.includes(':hover')) {
            if (blocks.includes('@media (hover: hover)')) guarded++;
            else stray.push(`${file}: ${text}`);
          }
          blocks.push(text);
        } else if (mark === '}') blocks.pop();
      }
    }
    expect(stray).toEqual([]);
    expect(guarded).toBeGreaterThan(20);
  });
});
