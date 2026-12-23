import { expect, it, vi } from 'vitest';

it('wraps long unbroken retained titles inside the change panel', async () => {
  const { readFileSync } = await vi.importActual<{ readFileSync(path: URL, encoding: 'utf8'): string }>('node:fs');
  const styles = readFileSync(new URL('./changes-page.css', import.meta.url), 'utf8');
  expect(styles.match(/\.change-day h4\s*\{([^}]+)\}/u)?.[1]).toMatch(/overflow-wrap:\s*anywhere;/u);
});
