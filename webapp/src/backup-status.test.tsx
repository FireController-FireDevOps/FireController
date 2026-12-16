import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it } from 'vitest';
import { BackupStatusPanel } from './backup-status-panel';
import { decodeBackupStatus } from './backup-status-model';

const a = '2026-12-15T09:15:00Z';
const b = '2026-12-15T09:25:00Z';
const c = '2026-12-15T09:55:00Z';
const status = {
  version: 1, checked_at: '2026-12-15T10:00:00Z',
  local: { state: 'healthy', last_success_at: a },
  offsite: [{ label: 'Archive', state: 'healthy', last_success_at: b, last_attempt_at: c, last_transfer_at: c }],
  restore: { state: 'unknown' },
};

describe('backup health evidence', () => {
  it('keeps local, transfer and restore evidence separate', () => {
    const result = decodeBackupStatus(status);
    expect(result).toBeDefined();
    const html = renderToStaticMarkup(<BackupStatusPanel result={result} />);
    expect(html).toMatch(/Last completed local copy<\/strong> <time dateTime="2026-12-15T09:15:00Z"/);
    expect(html).toMatch(/Last recorded transfer completion<\/strong> <time dateTime="2026-12-15T09:55:00Z"/);
    expect(html).toContain('Last verified restore</strong> Not recorded');
  });
  it('rejects an unbound transfer clock, private extras, and future evidence', () => {
    expect(decodeBackupStatus({...status, offsite: [{...status.offsite[0], last_transfer_at: b}]})).toBeUndefined();
    expect(decodeBackupStatus({...status, restore: {state: 'healthy', path: 'unused'}})).toBeUndefined();
    expect(decodeBackupStatus({...status, local: {state: 'healthy', last_success_at: '2026-12-15T11:15:00Z'}})).toBeUndefined();
  });
});
