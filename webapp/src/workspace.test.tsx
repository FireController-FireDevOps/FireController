import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it, vi } from 'vitest';
import { Pager } from './workspace';

describe('cursor pagination during browser updates', () => {
  it.each(['workers', 'worker sidebar', 'checklist history', 'updates', 'checkpoints', 'thread', 'review queue'])(
    'guards the in-memory %s page only after advancing past the first page',
    (label) => {
      const nav = { previous: vi.fn(), next: vi.fn() };
      const marker = (number: number) =>
        renderToStaticMarkup(<Pager paging={{ ...nav, number }} label={label} busy={false} />);
      expect(marker(1)).toContain('data-browser-window-unsafe="false"');
      expect(marker(2)).toContain('data-browser-window-unsafe="true"');
    },
  );
});
