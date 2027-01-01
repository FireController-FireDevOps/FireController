import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it, vi } from 'vitest';
import { ApiError } from './api';
import { ReviewDeferredFindings } from './review-deferred-findings';
import { ReviewObligations } from './review-obligations';

const fixture = vi.hoisted(() => ({
  depth: 1,
  error: undefined as ApiError | undefined,
  data: undefined as undefined | { items: []; has_more: boolean; cursor?: string },
}));

vi.mock('@tanstack/react-query', () => ({ useQuery: () => ({}), useQueryClient: () => ({}) }));

vi.mock('./paged-read', () => ({
  usePages: () => ({ ...fixture, retained: false, isFetching: !fixture.data }),
  pagesUnsafe: ({ depth, retained }: { depth: number; retained: boolean }) => depth > 1 && !retained,
  LoadMore: () => <span>Shared Load more</span>,
}));

vi.mock('./workspace', () => ({
  useWorkspace: () => ({ session: {}, key: [], fail: () => {} }),
  errorText: (error: Error) => error.message,
}));

describe('persistent reload guards for review pagination', () => {
  it('protects the obligation list and its loading interval', () => {
    fixture.data = { items: [], has_more: true, cursor: 'cursor_next' };
    fixture.depth = 1;
    expect(renderToStaticMarkup(<ReviewObligations number={42} />)).not.toContain('data-browser-window-unsafe="true"');
    fixture.depth = 2;
    expect(renderToStaticMarkup(<ReviewObligations number={42} />)).toContain(
      'aria-label="PR #42 carried review work" data-browser-window-unsafe="true"',
    );
    fixture.data = undefined;
    expect(renderToStaticMarkup(<ReviewObligations number={42} />)).toContain(
      'aria-label="PR #42 carried review work" data-browser-window-unsafe="true"',
    );
  });

  it('protects the terminal deferred continuation when its button is absent', () => {
    fixture.data = undefined;
    fixture.error = new ApiError('unauthorized', 'Session ended', 401);
    try {
      fixture.depth = 1;
      expect(renderToStaticMarkup(<ReviewDeferredFindings />)).not.toContain('data-browser-window-unsafe="true"');
      fixture.depth = 2;
      const html = renderToStaticMarkup(<ReviewDeferredFindings />);
      expect(html).toContain('role="status" data-browser-window-unsafe="true"');
      expect(html).not.toContain('Shared Load more');
    } finally {
      fixture.error = undefined;
    }
  });
});
