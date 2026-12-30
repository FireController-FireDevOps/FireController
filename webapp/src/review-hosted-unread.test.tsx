import { expect, it } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { BrowserActionMemory } from './browser-actions';
import { ReleaseUnread, type HostedUnreadComments } from './review-hosted-unread';
import { WorkspaceContext, type WorkspaceValue } from './workspace';

const review = {
  attempt_id: 'review_attempt_one',
  attempt_revision: 5,
  operation_id: 'review_operation_one',
} as HostedUnreadComments;

function render(allowWrites: boolean) {
  const value = {
    session: {
      api: { browserCapabilities: { allow_writes: allowWrites, can_edit_presentation: false } },
      actions: new BrowserActionMemory(),
      controller: new AbortController(),
      projectController: new AbortController(),
    },
    key: ['session', 'project_one'],
  } as unknown as WorkspaceValue;
  return renderToStaticMarkup(
    <QueryClientProvider client={new QueryClient()}>
      <WorkspaceContext.Provider value={value}>
        <ReleaseUnread review={review} />
      </WorkspaceContext.Provider>
    </QueryClientProvider>,
  );
}

it('lets a project writer release an unread review, and only with a reason', () => {
  const html = render(true);
  expect(html).toContain('Record its findings first');
  expect(html).toContain('disabled="">Let the PR carry on');
  expect(render(false)).toBe('');
});
