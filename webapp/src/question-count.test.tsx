import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderToStaticMarkup } from 'react-dom/server';
import { afterEach, expect, it, vi } from 'vitest';
import { QuestionCount } from './job-questions';
import { WorkspaceContext } from './workspace';

afterEach(() => vi.unstubAllGlobals());

function badge(client: QueryClient, countOnly: boolean) {
  return renderToStaticMarkup(
    <QueryClientProvider client={client}>
      <WorkspaceContext.Provider value={{ session: { api: {} }, key: ['k'] } as never}>
        <QuestionCount countOnly={countOnly} />
      </WorkspaceContext.Provider>
    </QueryClientProvider>,
  );
}

it('keeps the newer count while switching, and never fills the inbox with a number', () => {
  const client = new QueryClient();
  const key = ['k', 'my-questions'];
  const small = [...key, 'count'];
  client.setQueryData(['other', 'my-questions'], { needs_answer_count: 99 });
  expect(badge(client, true)).toBe('');
  client.setQueryData(small, { needs_answer_count: 3 }, { updatedAt: 10 });
  expect(badge(client, false)).toContain('3 questions');
  expect(client.getQueryData(key)).toBeUndefined();
  client.setQueryData(key, { needs_answer_count: 2 }, { updatedAt: 20 });
  expect(badge(client, true)).toContain('2 questions');
  client.setQueryData(small, { needs_answer_count: 0 }, { updatedAt: 30 });
  expect(badge(client, false)).toBe('');
  expect(client.getQueryData(key)).toEqual({ needs_answer_count: 2 });
});

it('keeps the full inbox query on phones that can clear notifications', () => {
  vi.stubGlobal('navigator', { standalone: true });
  vi.stubGlobal('pushManager', { getSubscription: vi.fn() });
  const client = new QueryClient();
  badge(client, true);
  expect(
    client
      .getQueryCache()
      .getAll()
      .map((q) => q.queryKey),
  ).toEqual([['k', 'my-questions']]);
});
