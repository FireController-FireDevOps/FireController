import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it, vi } from 'vitest';
import { ApiError } from './api';
import { ReviewDeferredFindings } from './review-deferred-findings';
import { ReviewObligations } from './review-obligations';

const fixture = vi.hoisted(() => ({
  number: 1,
  error: undefined as ApiError | undefined,
  data: undefined as undefined | { items: []; total: number; next_cursor?: string },
}));

vi.mock('@tanstack/react-query', () => ({
  useQuery: () => ({ data: fixture.data, error: fixture.error, isFetching: !fixture.data }),
  useMutation: () => ({}),
  useQueryClient: () => ({ getQueryState: () => ({}) }),
}));

vi.mock('./workspace', () => ({
  useWorkspace: () => ({ session: {}, key: [], fail: () => {} }),
  usePaging: () => ({ number: fixture.number, cursor: fixture.number === 1 ? '' : 'cursor_two' }),
  errorText: (error: Error) => error.message,
  Pager: () => <span>Shared pager</span>,
}));

describe('persistent reload guards for review pagination', () => {
  it('protects the custom obligation pager and its loading interval', () => {
    fixture.data = { items: [], total: 2, next_cursor: 'cursor_next' };
    fixture.number = 1;
    expect(renderToStaticMarkup(<ReviewObligations number={42} />)).not.toContain('data-browser-window-unsafe="true"');
    fixture.number = 2;
    expect(renderToStaticMarkup(<ReviewObligations number={42} />)).toContain(
      'aria-label="PR #42 carried review work" data-browser-window-unsafe="true"',
    );
    fixture.data = undefined;
    expect(renderToStaticMarkup(<ReviewObligations number={42} />)).toContain(
      'aria-label="PR #42 carried review work" data-browser-window-unsafe="true"',
    );
  });

  it('protects the terminal deferred continuation when its pager is absent', () => {
    fixture.data = undefined;
    fixture.error = new ApiError('unauthorized', 'Session ended', 401);
    try {
      fixture.number = 1;
      expect(renderToStaticMarkup(<ReviewDeferredFindings />)).not.toContain('data-browser-window-unsafe="true"');
      fixture.number = 2;
      const html = renderToStaticMarkup(<ReviewDeferredFindings />);
      expect(html).toContain('role="status" data-browser-window-unsafe="true"');
      expect(html).not.toContain('Shared pager');
    } finally {
      fixture.error = undefined;
    }
  });
});
