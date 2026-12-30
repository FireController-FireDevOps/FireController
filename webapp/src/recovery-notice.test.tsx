import { readdirSync, readFileSync } from 'node:fs';
import { QueryClient } from '@tanstack/react-query';
import { describe, expect, it } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { mergePresentationDraft } from './project-settings';
import { canRetryAction } from './browser-actions';
import { ApiError } from './api';
import { staleRead } from './read-recovery';
import { isRecoverableRead } from './read-retry';
import { SaveFailure } from './recovery-notice';
import { ReadState, WorkspaceContext, type Session } from './workspace';

describe('Shared read and save recovery', () => {
  it('keeps content through a transient failure, never through loss of access', () => {
    const render = (error: Error, data?: string) =>
      renderToStaticMarkup(
        <WorkspaceContext.Provider value={{ session: {} as Session, home: '', fail: () => {}, key: [] }}>
          <ReadState read={{ data, refetch: () => {} }} error={error} loading={false} empty={false}>
            {data}
          </ReadState>
        </WorkspaceContext.Provider>,
      );
    const failure = new ApiError('connection_failed', 'private');
    expect(render(failure, 'Last good')).toBe('Last good');
    expect(render(failure)).toContain('Try again');
    for (const status of [401, 403]) {
      const revoked = new ApiError('forbidden', 'private', status);
      expect(render(revoked, 'Last good')).not.toMatch(/Last good|private|Try again/);
      expect(isRecoverableRead(revoked)).toBe(false);
    }
  });

  it('warns only when a populated read is two minutes old and still failing', () => {
    const client = new QueryClient();
    const q = client.getQueryCache().build(client, { queryKey: ['settings'] });
    const error = new ApiError('connection_failed', 'offline');
    q.setState({ error, status: 'error' });
    expect(staleRead(q, 200000)).toBe(false);
    q.setState({ data: [], dataUpdatedAt: 1000 });
    expect(staleRead(q, 120999)).toBe(false);
    expect(staleRead(q, 121000)).toBe(true);
    q.setState({ error: null, status: 'success' });
    expect(staleRead(q, 121001)).toBe(false);
    client.clear();
  });

  it('distinguishes an uncertain result from a known refusal, even after a conflict', () => {
    const draw = (uncertain: boolean, changed: boolean) =>
      renderToStaticMarkup(
        <SaveFailure name="Priority" uncertain={uncertain} changed={changed} disabled={false} retry={() => {}} />,
      );
    expect(draw(false, false)).toMatch(/wasn’t saved.*Try again/);
    expect(draw(false, true)).toContain('Priority changed');
    expect(draw(false, true)).not.toContain('Try again');
    expect(draw(true, true)).toMatch(/can’t tell.*Try again/);
  });

  it('keeps the local edit without overwriting fresh settings that the person did not edit', () => {
    const base = {
      name: 'Lantern',
      brand_name: 'Team',
      tagline: 'Old',
      headings: '{}',
      theme: '{}',
      worker_order: ['a'],
    };
    const edited = { ...base, name: 'My name', worker_order: ['a'], suggested_max_pr_files: 35 };
    const fresh = { ...base, name: 'New', tagline: 'Fresh', worker_order: ['b'], review_groups: [] };
    expect(mergePresentationDraft(base, edited, fresh)).toEqual({
      ...fresh,
      name: 'My name',
      suggested_max_pr_files: 35,
    });
  });

  it('offers retries for failed lanes and unresolved writes, never a success or a known conflict', () => {
    const mayRetry = (error: unknown, locked = false) =>
      canRetryAction({ error, locked, busy: false, retry: () => {} });
    expect(mayRetry(undefined)).toBe(false);
    expect(mayRetry(new ApiError('review_conflict', 'Changed', 409))).toBe(false);
    expect(mayRetry(new ApiError('forbidden', 'Denied', 403))).toBe(false);
    expect(mayRetry(new ApiError('invalid_request', 'Failed', 400))).toBe(true);
    expect(mayRetry(new Error('No reply'), true)).toBe(true);
  });

  it('keeps retry and reload labels out of individual buttons', () => {
    const folder = new URL('.', import.meta.url);
    const duplicates: string[] = [];
    for (const file of readdirSync(folder, { recursive: true, encoding: 'utf8' })) {
      if (!file.endsWith('.tsx') || file.endsWith('.test.tsx') || file === 'recovery-notice.tsx') continue;
      const source = readFileSync(new URL(file, folder), 'utf8');
      for (const [button] of source.matchAll(/<button\b[^]*?<\/button>/gu)) {
        if (/(?:>|['"`])\s*(?:retry|reload|try (?:[\w ]+ )?again)\b/iu.test(button)) duplicates.push(file);
      }
    }
    expect(duplicates).toEqual([]);
  });
});
