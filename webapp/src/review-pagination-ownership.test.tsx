import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it, vi } from 'vitest';
import { ReviewDeferredFindings } from './review-deferred-findings';
import { ReviewObligations } from './review-obligations';

const fixture = vi.hoisted(() => ({
  number: 1,
  data: undefined as undefined | { items: []; total: number; next_cursor?: string },
}));

vi.mock('@tanstack/react-query', () => ({
  useQuery: () => ({ data: fixture.data, isFetching: !fixture.data }),
  useMutation: () => ({}),
  useQueryClient: () => ({ getQueryState: () => ({}) }),
}));

vi.mock('./workspace', () => ({
  useWorkspace: () => ({ session: {}, key: [], fail: () => {} }),
  usePaging: () => ({ number: fixture.number, cursor: fixture.number === 1 ? '' : 'cursor_two' }),
  Pager: () => <span>Shared pager</span>,
}));

describe('persistent reload guards for review pagination', () => {
  it('protects the custom obligation pager and its loading interval', () => {
    fixture.data = { items: [], total: 2, next_cursor: 'cursor_next' };
    fixture.number = 1;
    expect(renderToStaticMarkup(<ReviewObligations number={42} />)).not.toContain('data-browser-window-unsafe="true"');
    fixture.number = 2;
    expect(renderToStaticMarkup(<ReviewObligations number={42} />))
      .toContain('aria-label="PR #42 carried review work" data-browser-window-unsafe="true"');
    fixture.data = undefined;
    expect(renderToStaticMarkup(<ReviewObligations number={42} />))
      .toContain('aria-label="PR #42 carried review work" data-browser-window-unsafe="true"');
  });

  it('protects a collapsed deferred continuation even with no mounted pager', () => {
    fixture.data = { items: [], total: 2 };
    fixture.number = 1;
    expect(renderToStaticMarkup(<ReviewDeferredFindings />)).not.toContain('data-browser-window-unsafe="true"');
    fixture.number = 2;
    for (const data of [fixture.data, undefined]) {
      fixture.data = data;
      const html = renderToStaticMarkup(<ReviewDeferredFindings />);
      expect(html).toContain('<details class="panel review-routed-findings review-deferred-findings" data-browser-window-unsafe="true"');
      expect(html).not.toContain('Shared pager');
    }
  });
});
