import { renderToStaticMarkup } from 'react-dom/server';
import type { ReactNode } from 'react';
import { expect, it, vi } from 'vitest';
import { HealthBoard, type OwnIssues } from './health-board';

vi.mock('./workspace', () => ({ ReadState: ({ children }: { children: ReactNode }) => children }));
vi.mock('./codex-wait', () => ({ useComputers: () => ({ isPending: false, data: { items: [] } }) }));
vi.mock('./backup-health', () => ({
  useBackups: () => ({
    loading: false,
    now: 0,
    health: { checked_at: '1970-01-01T00:00:00Z', local: { state: 'failed' }, offsite: [] },
  }),
  BackupCard: () => <section aria-label="Backups" />,
}));

it('waits for the first issue list before opening a failing backup', () => {
  const own: OwnIssues = {
    open: [],
    listed: [],
    status: 'open',
    loading: true,
    error: null,
    picker: null,
    row: () => null,
    href: () => '',
  };
  expect(renderToStaticMarkup(<HealthBoard own={own} />)).toContain('aria-label="FireController"');
  expect(renderToStaticMarkup(<HealthBoard own={{ ...own, loading: false }} />)).toContain('aria-label="Backups"');
  const tile = (change: Partial<OwnIssues>) =>
    renderToStaticMarkup(<HealthBoard own={{ ...own, ...change }} />).split('</button>')[0];
  expect(tile({})).toContain('Checking');
  expect(tile({ loading: false, error: new Error() })).toContain('Can’t be checked');
  expect(tile({ loading: false })).toContain('Fine');
  const warning: OwnIssues['open'][number] = {
    id: 'example',
    kind: 'disk_low',
    severity: 'warning',
    state: 'open',
    detail: 'Low disk',
    first_seen_at: '2026-10-12T01:00:00Z',
    last_seen_at: '2026-10-12T01:00:00Z',
    occurrences: 1,
    reminders: 0,
  };
  expect(tile({ open: [warning] })).toContain('1 warning');
  expect(tile({ error: new Error(), loading: false, open: [{ ...warning, severity: 'critical' }] })).toContain(
    '1 critical',
  );
  expect(renderToStaticMarkup(<HealthBoard />)).toContain('aria-label="Backups"');
});
