import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it, vi } from 'vitest';
import { Pager } from './workspace';

vi.mock('./api', () => ({ ApiError: class extends Error {} }));
vi.mock('./loading', () => ({ PageSkeleton: () => null }));
vi.mock('./browser-session', () => ({ terminalBrowserSession: () => false }));

describe('cursor pagination during browser updates', () => {
  it.each([
    { number: 1, reloadRetained: false, unsafe: false },
    { number: 2, reloadRetained: false, unsafe: true },
    { number: 2, reloadRetained: true, unsafe: false },
  ])(
    'marks page $number with reload retention $reloadRetained as unsafe=$unsafe',
    ({ number, reloadRetained, unsafe }) => {
      const paging = { number, reloadRetained, cursor: '', previous: vi.fn(), next: vi.fn() };
      expect(renderToStaticMarkup(<Pager paging={paging} label="workers" busy={false} />)).toContain(
        `data-browser-window-unsafe="${unsafe}"`,
      );
    },
  );
});
