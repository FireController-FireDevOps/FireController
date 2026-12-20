import { expect, it, vi } from 'vitest';
import type { Session } from './workspace';
import { reviewProgressQuery } from './review-progress-view';

const pull = (number: number) => ({number, head_sha: 'a'.repeat(40), base_sha: 'b'.repeat(40), base_ref: 'main'});
it('batches the retained read by comparison and scopes it to the connected workspace', async () => {
  const read = vi.fn(async () => ({project_id: 'fixture', items: [], evaluated_at: '2026-12-20T00:00:00Z'}));
  const session = { api: { reviewProgress: read }, controller: new AbortController() } as unknown as Session;
  const scope = ['fc', 'session', 'instance', 'project_fixture'];
  const selected = reviewProgressQuery(session, scope, [pull(43), pull(41)]);
  const reordered = reviewProgressQuery(session, scope, [pull(41), pull(43)]);
  expect(selected.queryKey).toEqual(reordered.queryKey);
  expect(selected.queryKey).not.toEqual(reviewProgressQuery(session, scope, [{ ...pull(41), base_ref: 'develop' }, pull(43)]).queryKey);
  expect(selected.queryKey).not.toEqual(reviewProgressQuery(session, [...scope, 'another-worker'], [pull(41), pull(43)]).queryKey);
  expect(reviewProgressQuery(session, scope, []).enabled).toBe(false);
  await selected.queryFn({ signal: new AbortController().signal });
  expect(read).toHaveBeenCalledOnce();
  expect(read).toHaveBeenCalledWith([41, 43], expect.any(AbortSignal));
});
