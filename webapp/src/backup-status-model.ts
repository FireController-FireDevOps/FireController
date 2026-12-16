const states = ['healthy', 'running', 'failed', 'overdue', 'unconfigured', 'unknown'] as const;
type State = (typeof states)[number];
export type BackupStatusRow = {
  state: State;
  label?: string;
  reason?: string;
  last_attempt_at?: string;
  last_success_at?: string;
};
export type BackupStatus = {
  version: 1;
  checked_at: string;
  local: BackupStatusRow;
  offsite: Array<BackupStatusRow & { last_transfer_at?: string }>;
  restore: BackupStatusRow;
};

const fields = new Set(['state', 'reason', 'last_attempt_at', 'last_success_at']);
const utc = /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,9})?Z$/;
const record = (value: unknown): value is Record<string, unknown> =>
  value !== null && typeof value === 'object' && !Array.isArray(value);
const instant = (value: unknown): value is string => typeof value === 'string' && utc.test(value) && Number.isFinite(Date.parse(value));
const row = (value: unknown, checked: number, offsite = false): boolean => {
  if (!record(value) || !states.includes(value.state as State)) return false;
  if (Object.keys(value).some(key => !fields.has(key) && !(offsite && ['label', 'last_transfer_at'].includes(key)))) return false;
  if (offsite && (typeof value.label !== 'string' || value.label.trim() !== value.label || value.label.length === 0 || value.label.length > 80 || /[\p{Cc}\p{Cf}]/u.test(value.label))) return false;
  if (value.reason !== undefined && (typeof value.reason !== 'string' || !/^[a-z][a-z0-9_]{0,79}$/.test(value.reason))) return false;
  return ['last_attempt_at', 'last_success_at', 'last_transfer_at'].every(key =>
    value[key] === undefined || instant(value[key]) && Date.parse(value[key]) <= checked
  ) && (value.last_transfer_at === undefined || value.last_transfer_at === value.last_attempt_at && value.last_success_at !== undefined);
};

export function decodeBackupStatus(value: unknown): BackupStatus | undefined {
  if (!record(value) || Object.keys(value).length !== 5 || value.version !== 1 || !instant(value.checked_at)
    || !Array.isArray(value.offsite) || value.offsite.length > 8) return;
  const checked = Date.parse(value.checked_at);
  if (!row(value.local, checked) || !row(value.restore, checked) || !value.offsite.every(item => row(item, checked, true))) return;
  return value as BackupStatus;
}
