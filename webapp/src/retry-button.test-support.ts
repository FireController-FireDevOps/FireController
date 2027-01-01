import { expect } from 'vitest';

// The error text itself can contain “Try again”. Only the button can recover.
export function expectEnabledRetry(html: string) {
  const buttons = html.match(/<button\b[^>]*>Try again<\/button>/gu) ?? [];
  expect(buttons).toHaveLength(1);
  expect(buttons[0]).toContain('type="button"');
  expect(buttons[0]).not.toMatch(/\sdisabled(?:=|\s|>)|aria-disabled="true"/u);
}
