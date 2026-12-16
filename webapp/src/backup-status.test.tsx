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
    expect(html).toMatch(/Snapshot time of last successful local backup<\/strong> <time dateTime="2026-12-15T09:15:00Z"/);
    expect(html).toMatch(/Last recorded transfer completion<\/strong> <time dateTime="2026-12-15T09:55:00Z"/);
    expect(html).toContain('Last verified restore</strong> Not recorded');
  });
  it('labels a missing local snapshot time as not recorded', () => {
    const result = decodeBackupStatus({ ...status, local: { state: 'unknown' } });
    expect(result).toBeDefined();
    const html = renderToStaticMarkup(<BackupStatusPanel result={result} />);
    expect(html).toContain('Snapshot time of last successful local backup</strong> Not recorded');
  });
  it('rejects an unbound transfer clock, private extras, and future evidence', () => {
    expect(decodeBackupStatus({...status, offsite: [{...status.offsite[0], last_transfer_at: b}]})).toBeUndefined();
    expect(decodeBackupStatus({...status, restore: {state: 'healthy', path: 'unused'}})).toBeUndefined();
    expect(decodeBackupStatus({...status, local: {state: 'healthy', last_success_at: '2026-12-15T11:15:00Z'}})).toBeUndefined();
  });
  it('rejects nonexistent calendar dates for the status sample and retained evidence', () => {
    for (const stamp of ['2026-04-31T09:15:00Z', '1900-02-29T09:15:00Z', '2026-02-29T09:15:00Z']) {
      expect(decodeBackupStatus({...status, checked_at: stamp})).toBeUndefined();
      expect(decodeBackupStatus({...status, local: { state: 'healthy', last_success_at: stamp }})).toBeUndefined();
      expect(decodeBackupStatus({...status, restore: { state: 'running', last_attempt_at: stamp }})).toBeUndefined();
      const transfer = { ...status.offsite[0], last_attempt_at: stamp, last_transfer_at: stamp };
      expect(decodeBackupStatus({...status, offsite: [transfer]})).toBeUndefined();
    }
  });
  it('accepts legitimate UTC leap dates and exact equivalent nanosecond precision without reformatting', () => {
    const sample = { ...status, checked_at: '2000-02-29T09:15:00.123Z', offsite: [],
      local: { state: 'healthy', last_success_at: '2000-02-29T09:15:00.123000000Z' },
      restore: { state: 'healthy', last_success_at: '0004-02-29T08:15:00.123456789Z' },
    };
    expect(decodeBackupStatus(sample)).toEqual(sample);
    expect(decodeBackupStatus({...sample, local: { state: 'healthy', last_success_at: '2000-02-29T09:15:00.123000001Z' }})).toBeUndefined();
    expect(decodeBackupStatus({...sample, restore: { state: 'running', last_attempt_at: '2000-02-29T09:15:00.123000001Z' }})).toBeUndefined();
  });
  it('keeps UTC-only and 9-digit precision bounds without normalizing the clock', () => {
    for (const checked_at of ['2000-02-29T24:00:00Z', '2000-02-29T23:59:60Z', '2000-02-29T23:59:59.1234567890Z',
      '2000-02-29T23:59:59+00:00', '2000-02-29T23:59:59Z\n']) {
      expect(decodeBackupStatus({...status, checked_at})).toBeUndefined();
    }
    const sample = {...status, checked_at: '2026-12-15T10:00:00.000000000Z',
      restore: { state: 'healthy', last_success_at: '2026-12-15T10:00:00Z' }};
    expect(decodeBackupStatus(sample)).toEqual(sample);
  });
});
