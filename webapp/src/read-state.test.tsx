import { renderToStaticMarkup } from 'react-dom/server';
import { expect, it, vi } from 'vitest';
import { ReadState, WorkspaceContext, type WorkspaceValue } from './workspace';

it('marks only the rendered read-error state for the page rehearsal', () => {
  const value = { fail: vi.fn() } as unknown as WorkspaceValue;
  const render = (error: unknown, loading = false) =>
    renderToStaticMarkup(
      <WorkspaceContext.Provider value={value}>
        <ReadState error={error} loading={loading} empty={false}>
          Content
        </ReadState>
      </WorkspaceContext.Provider>,
    );
  expect(render(new Error('fixture read failed'))).toContain('data-fc-read-error="true"');
  expect(render(null)).not.toContain('data-fc-read-error');
  expect(render(null, true)).not.toContain('data-fc-read-error');
});
