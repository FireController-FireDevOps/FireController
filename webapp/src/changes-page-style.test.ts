import { expect, it, vi } from 'vitest';

it('wraps long unbroken retained titles inside the change panel', async () => {
  const { readFileSync } = await vi.importActual<{ readFileSync(path: URL, encoding: 'utf8'): string }>('node:fs');
  const styles = readFileSync(new URL('./changes-page.css', import.meta.url), 'utf8');
  const heading = styles.match(/\.change-day h4\s*\{([^}]+)\}/u)?.[1];
  expect(heading).not.toMatch(/(?:overflow(?:-[xy])?:\s*(?:hidden|clip)|text-overflow:\s*ellipsis)/u);
  expect(heading).toMatch(/overflow-wrap:\s*anywhere;/u);
});
