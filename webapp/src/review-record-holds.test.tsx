import { renderToStaticMarkup } from 'react-dom/server';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router';
import { expect, it } from 'vitest';
import { BrowserActionMemory } from './browser-actions';
import { ProjectRecordNotice, ReviewRecordNotice, type ReviewRecordHold } from './review-record-holds';
import { WorkspaceContext, type WorkspaceValue } from './workspace';

const key = ['session', 'project_one'] as const;
const hold = (number: number, change: Partial<ReviewRecordHold> = {}): ReviewRecordHold => ({
  project_id: 'project_one',
  pull_number: number,
  record: 'reviews_left',
  problem: 'Can’t tell how many reviews are left.',
  actions: [{ action: 'set_reviews_left', label: 'Set reviews left', effect: 'Saves the number you give.' }],
  token: `token-${number}`,
  ...change,
});

function render(
  items: ReviewRecordHold[],
  { asked = true, canFix = true, writes = true, unreadable = true, project = false } = {},
) {
  const client = new QueryClient();
  client.setQueryData([...key, 'reviews', 'current', 'record-holds'], {
    items,
    coordinator_asked: asked,
    can_fix: canFix,
  });
  const value = {
    session: {
      api: { browserCapabilities: { allow_writes: writes, can_edit_presentation: false } },
      actions: new BrowserActionMemory(),
      controller: new AbortController(),
      projectController: new AbortController(),
      project: { id: 'project_one' },
    },
    home: '/projects/project_one',
    key,
  } as unknown as WorkspaceValue;
  return renderToStaticMarkup(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <WorkspaceContext.Provider value={value}>
          {project ? <ProjectRecordNotice /> : <ReviewRecordNotice number={7} unreadable={unreadable} />}
        </WorkspaceContext.Provider>
      </QueryClientProvider>
    </MemoryRouter>,
  );
}

it('says what is held and who was told', () => {
  expect(render([hold(7)])).toMatch(/Can’t tell how many reviews are left\..*Coordinator asked/u);
  expect(render([hold(7)], { asked: false })).toContain('Operations told');
  expect(render([hold(7, { settles_by_itself: true })])).toContain('FireController is checking');
  expect(render([hold(8)])).toContain('so its reviews are on hold.');
  expect(render([hold(8)], { unreadable: false })).toBe('');
});

it('offers the fix only to people who may use it, and needs no reason from them', () => {
  const html = render([hold(7)]);
  expect(html).toContain('Saves the number you give.');
  expect(html).toContain('Reviews left');
  expect(html).toContain('Reason (optional)');
  expect(html).toContain('type="submit">Set reviews left');
  expect(render([hold(7)], { canFix: false })).not.toContain('<form');
  expect(render([hold(7)], { writes: false })).not.toContain('<form');
});

it('shows damaged project settings once, away from the PRs', () => {
  const items = [hold(0, { problem: 'Can’t read this project’s review settings.' }), hold(7)];
  const html = render(items, { project: true });
  expect(html).toMatch(/Can’t read this project’s review settings\..*Coordinator asked/u);
  expect(html).not.toContain('reviews are left');
});
