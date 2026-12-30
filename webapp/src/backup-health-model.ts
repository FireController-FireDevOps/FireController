export type BackupState = 'healthy' | 'running' | 'failed' | 'overdue' | 'unconfigured' | 'unknown';
import { conforms } from './shape';
import type { BackupHealth as BackupHealthWire, BackupHealthRow } from './generated/api-types';

export type { BackupHealthRow };
export interface BackupHealth extends BackupHealthWire {
  offsite: Array<BackupHealthRow & { label: string }>;
}

function object(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === 'object' && !Array.isArray(value);
}
function stamp(value: unknown): value is string {
  if (typeof value !== 'string' || !/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,9})?Z$/.test(value)) return false;
  // Reject rollover (February 30 or 24:00) without rounding fractional seconds.
  const second = value.slice(0, 19);
  const time = Date.parse(second + 'Z');
  return Number.isFinite(time) && new Date(time).toISOString().slice(0, 19) === second;
}
const states = new Set(['healthy', 'running', 'failed', 'overdue', 'unconfigured', 'unknown']);
function row(value: BackupHealthRow, offsite = false): boolean {
  return (
    states.has(value.state) &&
    (value.last_success_at === undefined || stamp(value.last_success_at)) &&
    (value.last_attempt_at === undefined || stamp(value.last_attempt_at)) &&
    (value.last_transfer_at === undefined || stamp(value.last_transfer_at)) &&
    (value.reason === undefined || /^[a-z][a-z0-9_]{0,79}$/.test(value.reason)) &&
    (!offsite ||
      (value.label !== undefined &&
        value.label.trim() === value.label &&
        value.label.length > 0 &&
        !/[\p{C}]/u.test(value.label)))
  );
}
// Version 1 is the only layout this view reads; added fields are accepted.
export function validBackupHealth(value: unknown): value is BackupHealth {
  return (
    conforms(value, 'BackupHealth') &&
    value.version === 1 &&
    stamp(value.checked_at) &&
    row(value.local) &&
    (value.restore === undefined || row(value.restore)) &&
    value.offsite.every((item) => row(item, true))
  );
}

/** Whether a report is too old, or missing, to say anything about now. */
export function backupStatusStale(health: BackupHealth | undefined, now: number): health is undefined {
  return !health || now - Date.parse(health.checked_at) > 120000 || Date.parse(health.checked_at) > now + 30000;
}

/** One word or two for every copy together, worst first. */
export function backupHeadline(
  health: BackupHealth | undefined,
  now = Date.now(),
): { text: string; state: 'ok' | 'tight' | 'off' } {
  if (backupStatusStale(health, now)) return { text: 'Can’t be checked', state: 'off' };
  const rows = [health.local, ...health.offsite];
  const some = (...wanted: BackupState[]) => rows.some(({ state }) => wanted.includes(state));
  if (some('failed')) return { text: 'Needs attention', state: 'tight' };
  if (some('overdue')) return { text: 'Overdue', state: 'tight' };
  if (some('unknown')) return { text: 'Partly unknown', state: 'off' };
  if (rows.every(({ state }) => state === 'unconfigured')) return { text: 'Not set up', state: 'off' };
  if (some('unconfigured')) return { text: 'Partly set up', state: 'off' };
  return { text: some('running') ? 'Running now' : 'Current', state: 'ok' };
}
