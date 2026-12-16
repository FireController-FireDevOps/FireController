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
const utc = /^(\d{4})-(\d\d)-(\d\d)T(?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d(?:\.(\d{1,9}))?Z$/;
const record = (value: unknown): value is Record<string, unknown> =>
  value !== null && typeof value === 'object' && !Array.isArray(value);

function instantKey(value: unknown): string | undefined {
  if (typeof value !== 'string') return;
  const match = utc.exec(value);
  if (!match || match[0] !== value) return;
  const [, yyyy, mm, dd, fraction = ''] = match;
  const year = Number(yyyy), month = Number(mm), day = Number(dd);
  const leap = year % 4 === 0 && (year % 100 !== 0 || year % 400 === 0);
  const days = [31, leap ? 29 : 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31];
  if (month < 1 || month > days.length || day < 1 || day > days[month - 1]) return;
  // Compare exact UTC instants, without Date.parse rollover or millisecond
  // truncation. The comparison key is not returned to the caller.
  return value.slice(0, 19) + '.' + fraction.padEnd(9, '0');
}

const row = (value: unknown, checked: string, offsite = false): boolean => {
  if (!record(value) || !states.includes(value.state as State)) return false;
  if (Object.keys(value).some(key => !fields.has(key) && !(offsite && ['label', 'last_transfer_at'].includes(key)))) return false;
  if (offsite && (typeof value.label !== 'string' || value.label.trim() !== value.label || value.label.length === 0 || value.label.length > 80 || /[\p{Cc}\p{Cf}]/u.test(value.label))) return false;
  if (value.reason !== undefined && (typeof value.reason !== 'string' || !/^[a-z][a-z0-9_]{0,79}$/.test(value.reason))) return false;
  for (const key of ['last_attempt_at', 'last_success_at', 'last_transfer_at']) {
    if (value[key] === undefined) continue;
    const at = instantKey(value[key]);
    if (!at || at > checked) return false;
  }
  return value.last_transfer_at === undefined || value.last_transfer_at === value.last_attempt_at && value.last_success_at !== undefined;
};

export function decodeBackupStatus(value: unknown): BackupStatus | undefined {
  if (!record(value) || Object.keys(value).length !== 5 || value.version !== 1
    || !Array.isArray(value.offsite) || value.offsite.length > 8) return;
  const checked = instantKey(value.checked_at);
  if (!checked || !row(value.local, checked) || !row(value.restore, checked) || !value.offsite.every(item => row(item, checked, true))) return;
  return value as BackupStatus;
}
