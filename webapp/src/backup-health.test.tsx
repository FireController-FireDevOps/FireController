import { describe, expect, it } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { BackupCard, backupStatusClock } from './backup-health';
import { backupHeadline, validBackupHealth, type BackupHealth, type BackupState } from './backup-health-model';

const now = Date.parse('2026-10-23T10:00:00Z');
const health: BackupHealth = {
  version: 1,
  checked_at: '2026-10-23T10:00:00Z',
  local: { state: 'healthy', last_success_at: '2026-10-23T09:30:00Z' },
  offsite: [
    {
      label: 'OneDrive',
      state: 'healthy',
      last_success_at: '2026-10-23T09:00:00Z',
      last_transfer_at: '2026-10-23T09:20:00Z',
    },
  ],
  restore: { state: 'healthy', last_success_at: '2026-10-22T09:00:00Z' },
};
const card = (value?: BackupHealth, at = now, loading = false) =>
  renderToStaticMarkup(
    <BackupCard health={value} now={at} loading={loading} tile={{ state: 'ok', text: 'TILE' }}>
      <p>ISSUES</p>
    </BackupCard>,
  );
const copy = (html: string, name: string) => {
  const at = html.indexOf(`<strong>${name}</strong>`);
  return html.slice(html.lastIndexOf('<li', at), html.indexOf('</li>', at));
};

describe('private recorded backup status', () => {
  it('shows every copy and the last restore test, under what is wrong', () => {
    const html = card(health);
    expect(html.indexOf('ISSUES')).toBeLessThan(html.indexOf('On the server'));
    expect(copy(html, 'On the server')).toMatch(/>Current<.*Last run/u);
    expect(copy(html, 'OneDrive')).toMatch(/>Current<.*Last reached it.*Holds everything up to/u);
    expect(copy(html, 'Restore test')).toMatch(/>Passed<.*Last passed/u);
    const bare = card({ ...health, local: { state: 'unconfigured' }, offsite: [], restore: undefined });
    expect(copy(bare, 'On the server')).toMatch(/>Not set up<.*Hasn’t run yet/u);
    expect(bare).toContain('No copies away from the server are set up.');
    expect(bare).not.toContain('Restore test');
  });
  it('says the worst thing about all the copies together', () => {
    const offsite = (state: BackupState) => backupHeadline({ ...health, offsite: [{ label: 'S3', state }] }, now);
    expect(backupHeadline(health, now)).toEqual({ text: 'Current', state: 'ok' });
    expect(offsite('running')).toEqual({ text: 'Running now', state: 'ok' });
    expect(offsite('failed')).toEqual({ text: 'Needs attention', state: 'tight' });
    expect(offsite('overdue')).toEqual({ text: 'Overdue', state: 'tight' });
    expect(offsite('unknown')).toEqual({ text: 'Partly unknown', state: 'off' });
    expect(offsite('unconfigured')).toEqual({ text: 'Partly set up', state: 'off' });
    expect(backupHeadline({ ...health, local: { state: 'unconfigured' }, offsite: [] }, now).text).toBe('Not set up');
  });
  it('never displays a stale or missing report as healthy', () => {
    for (const at of [now + 121000, now - 31000]) {
      expect(card({ ...health, offsite: [] }, at)).not.toContain('No copies away from the server are set up.');
    }
    for (const [value, at] of [
      [undefined, now],
      [health, now + 121000],
      [health, now - 31000],
    ] as const) {
      expect(backupHeadline(value, at)).toEqual({ text: 'Can’t be checked', state: 'off' });
      const html = card(value, at);
      expect(html).toContain('couldn’t check the backups');
      expect(html).not.toContain('OneDrive');
      expect(html).toContain('ISSUES');
    }
    expect(card(undefined, now, true)).not.toContain('couldn’t check');
  });
  it('keeps the last known status while a fresh check runs after the app wakes', () => {
    const woke = now + 10 * 60000;
    expect(backupHeadline(health, backupStatusClock(health, true, woke)).text).toBe('Current');
    expect(backupHeadline(health, backupStatusClock(health, false, woke)).state).toBe('off');
    expect(backupStatusClock(undefined, true, woke)).toBe(woke);
  });
  it.each([
    '2026-02-30T10:00:00Z',
    '2100-02-29T10:00:00Z',
    '2026-04-31T10:00:00Z',
    '2026-10-23T24:00:00Z',
    '2026-10-23T10:60:00Z',
    '2026-10-23T10:00:60Z',
    '2026-10-23T10:00:00.1234567890Z',
  ])('rejects invalid backup timestamps without normalizing %s', (stamp) => {
    expect(validBackupHealth({ ...health, checked_at: stamp })).toBe(false);
    expect(validBackupHealth({ ...health, local: { ...health.local, last_attempt_at: stamp } })).toBe(false);
    expect(validBackupHealth({ ...health, restore: { ...health.restore, last_success_at: stamp } })).toBe(false);
    expect(validBackupHealth({ ...health, offsite: [{ ...health.offsite[0], last_transfer_at: stamp }] })).toBe(false);
  });
  it.each(['2000-02-29T23:59:59.123456789Z', '2024-02-29T00:00:00Z', '2026-04-30T10:00:00.1Z'])(
    'accepts valid UTC backup timestamps including %s',
    (stamp) => {
      expect(validBackupHealth({ ...health, checked_at: stamp })).toBe(true);
    },
  );
  it('rejects invalid states, labels and timestamps but accepts added fields', () => {
    for (const bad of [
      { ...health, offsite: [{ label: 'x', state: 'success' }] },
      { ...health, offsite: [{ label: 'x\nsecret', state: 'healthy' }] },
      { ...health, offsite: [{ state: 'healthy' }] },
      { ...health, checked_at: 'bad' },
      { ...health, restore: { state: 'success' } },
      { ...health, restore: { state: 'healthy', last_success_at: 'bad' } },
      { ...health, offsite: [{ label: 'x', state: 'healthy', last_transfer_at: 'bad' }] },
      { ...health, version: 2 },
    ])
      expect(validBackupHealth(bad)).toBe(false);
    expect(validBackupHealth({ ...health, added_later: 1, local: { ...health.local, added_later: 1 } })).toBe(true);
  });
  it('shows the failed first attempt without implying a successful run', () => {
    const local = { state: 'failed' as const, last_attempt_at: health.checked_at };
    const first = copy(card({ ...health, local }), 'On the server');
    expect(first).toContain('Last attempt');
    expect(first).not.toContain('Hasn’t run yet');
    const retry = copy(card({ ...health, local: { ...health.local, ...local } }), 'On the server');
    expect(retry).toContain('Last worked');
    expect(retry).not.toContain('Last attempt');
  });
  it('says when only the clearing of older copies failed', () => {
    const html = card({
      ...health,
      local: { ...health.local, state: 'failed', reason: 'retention_failed' },
      offsite: [{ ...health.offsite[0], state: 'failed', reason: 'last_attempt_failed' }],
    });
    expect(copy(html, 'On the server')).toMatch(/>Failed<.*Last worked.*clearing older copies didn’t/u);
    expect(copy(html, 'OneDrive')).toContain('>Failed<');
    expect(copy(html, 'OneDrive')).not.toContain('older copies');
  });
});
