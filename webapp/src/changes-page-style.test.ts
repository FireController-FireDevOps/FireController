import { readFileSync } from 'node:fs';
import { expect, it } from 'vitest';

it('wraps long unbroken retained titles inside the change panel', () => {
  const styles = readFileSync(new URL('./changes-page.css', import.meta.url), 'utf8');
  expect(styles.match(/\.change-day h4\s*\{([^}]+)\}/u)?.[1]).toMatch(/overflow-wrap:\s*anywhere;/u);
});
