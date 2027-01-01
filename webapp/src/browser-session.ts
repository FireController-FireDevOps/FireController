// This per-tab record contains only public binding metadata. A read-only
// session is retained in a nonce-specific HttpOnly cookie.
export const browserSessionKey = 'firecontroller.browser-session.v1';
export const browserRecoveryKey = 'firecontroller.browser-recovery.v1';
export type BrowserSessionBinding = {
  version: 1;
  projectID: string;
  projectHandle?: string;
  instanceID: string;
  sessionID: string;
  expiresAt: string;
  selectedworkerID: string;
};
type StorageAccess = Pick<Storage, 'getItem' | 'setItem' | 'removeItem'>;
type RecoveryIdentity = Pick<BrowserSessionBinding, 'projectID' | 'instanceID' | 'sessionID'>;
const historyKey = 'firecontrollerRecovery';
export function historyRecoveryIdentity(state: unknown): RecoveryIdentity | undefined {
  if (typeof state !== 'object' || state === null || Array.isArray(state)) return undefined;
  const value = (state as Record<string, unknown>)[historyKey];
  if (typeof value !== 'object' || value === null || Array.isArray(value)) return undefined;
  const v = value as Record<string, unknown>;
  if (
    Object.keys(v).length !== 3 ||
    !sessionProjectIdentity(v.projectID) ||
    !sessionIdentity(v.instanceID) ||
    !sessionSelector(v.sessionID)
  )
    return undefined;
  return { projectID: v.projectID, instanceID: v.instanceID, sessionID: v.sessionID };
}
export function rememberHistoryRecovery(
  binding: BrowserSessionBinding,
  target: Pick<History, 'state' | 'replaceState'> = history,
): void {
  try {
    const state = target.state;
    if (state !== null && (typeof state !== 'object' || Array.isArray(state))) return;
    const { projectID, instanceID, sessionID } = binding;
    target.replaceState({ ...state, [historyKey]: { projectID, instanceID, sessionID } }, '');
  } catch {
    /* History metadata is optional, never an authorization source. */
  }
}

export function sessionIdentity(value: unknown): value is string {
  return typeof value === 'string' && /^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$/u.test(value);
}
// Match the bounded ASCII worker identifiers accepted in presentation order.
export function workerIdentity(value: unknown): value is string {
  return typeof value === 'string' && value.length >= 1 && value.length <= 128 && !/[^A-Za-z0-9_-]/u.test(value);
}
// Match core.ValidRetainedProjectID for project bindings only. A Unicode
// surrogate that is not paired cannot represent a valid UTF-8 identity.
export function sessionProjectIdentity(value: unknown): value is string {
  return (
    typeof value === 'string' &&
    value.length > 0 &&
    value.length <= 128 &&
    value !== '.' &&
    value !== '..' &&
    !/[\/\\%?#\p{White_Space}\p{Control}\p{Surrogate}]/u.test(value) &&
    new TextEncoder().encode(value).length <= 128
  );
}
export function sessionSelector(value: unknown): value is string {
  return typeof value === 'string' && /^[a-f0-9]{32}$/u.test(value);
}
export function sessionExpiry(value: unknown): value is string {
  return (
    typeof value === 'string' &&
    value.length <= 64 &&
    /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,9})?Z$/u.test(value) &&
    Number.isFinite(Date.parse(value)) &&
    new Date(value).toISOString().slice(0, 19) === value.slice(0, 19)
  );
}
export function newSessionID(): string {
  return Array.from(crypto.getRandomValues(new Uint8Array(16)), (value) => value.toString(16).padStart(2, '0')).join(
    '',
  );
}
function storage(): StorageAccess | undefined {
  try {
    return globalThis.sessionStorage;
  } catch {
    return undefined;
  }
}
function validBinding(value: unknown): value is BrowserSessionBinding {
  if (typeof value !== 'object' || value === null || Array.isArray(value)) return false;
  const v = value as Record<string, unknown>;
  const fields = ['version', 'projectID', 'instanceID', 'sessionID', 'expiresAt', 'selectedworkerID'];
  return (
    Object.keys(v).every((key) => fields.includes(key) || key === 'projectHandle') &&
    fields.every((key) => Object.hasOwn(v, key)) &&
    (v.projectHandle === undefined ||
      (typeof v.projectHandle === 'string' && /^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/u.test(v.projectHandle))) &&
    v.version === 1 &&
    sessionProjectIdentity(v.projectID) &&
    sessionIdentity(v.instanceID) &&
    sessionSelector(v.sessionID) &&
    sessionExpiry(v.expiresAt) &&
    (v.selectedworkerID === '' || workerIdentity(v.selectedworkerID))
  );
}
function recoveryStorage(): StorageAccess | undefined {
  try {
    return typeof window === 'undefined' ? undefined : globalThis.localStorage;
  } catch {
    return undefined;
  }
}
function readTab(target: StorageAccess | undefined): BrowserSessionBinding | null {
  try {
    const raw = target?.getItem(browserSessionKey);
    if (!raw || raw.length > 2048) return null;
    const value: unknown = JSON.parse(raw);
    return validBinding(value) ? value : null;
  } catch {
    return null;
  }
}
function recoveryBindings(target: StorageAccess | undefined): BrowserSessionBinding[] {
  try {
    const raw = target?.getItem(browserRecoveryKey);
    if (!raw || raw.length > 16384) return [];
    const value: unknown = JSON.parse(raw);
    return Array.isArray(value) &&
      value.length <= 8 &&
      value.every(validBinding) &&
      new Set(value.map((binding) => binding.projectID)).size === value.length
      ? value
      : [];
  } catch {
    return [];
  }
}
function writeRecovery(bindings: BrowserSessionBinding[], target: StorageAccess | undefined): void {
  try {
    if (bindings.length) target?.setItem(browserRecoveryKey, JSON.stringify(bindings));
    else target?.removeItem(browserRecoveryKey);
  } catch {
    /* Durable recovery is optional metadata, not authority. */
  }
}
function sameBinding(a: BrowserSessionBinding, b: BrowserSessionBinding): boolean {
  return a.instanceID === b.instanceID && a.projectID === b.projectID && a.sessionID === b.sessionID;
}
// Forget only this selector; a stale tab may not erase another tab's newer one.
export function forgetBrowserSession(
  binding: BrowserSessionBinding,
  target = storage(),
  recovery = recoveryStorage(),
): void {
  const current = readTab(target);
  if (current && sameBinding(current, binding)) {
    try {
      target?.removeItem(browserSessionKey);
    } catch {
      /* storage may be disabled */
    }
  }
  writeRecovery(
    recoveryBindings(recovery).filter((value) => !sameBinding(value, binding)),
    recovery,
  );
}
export function clearBrowserSession(target = storage(), recovery = recoveryStorage()): void {
  const binding = readTab(target);
  if (binding) forgetBrowserSession(binding, target, recovery);
  else
    try {
      target?.removeItem(browserSessionKey);
    } catch {
      /* storage may be disabled */
    }
}
export function saveBrowserSession(
  binding: BrowserSessionBinding,
  target = storage(),
  now = Date.now(),
  recovery = recoveryStorage(),
  promote = true,
): boolean {
  if (!validBinding(binding) || Date.parse(binding.expiresAt) <= now || !target) {
    clearBrowserSession(target, recovery);
    return false;
  }
  try {
    target.setItem(browserSessionKey, JSON.stringify(binding));
  } catch {
    clearBrowserSession(target, recovery);
    return false;
  }
  const retained = recoveryBindings(recovery).filter((value) => Date.parse(value.expiresAt) > now);
  const previous = retained.find((value) => value.projectID === binding.projectID);
  // A stale tab's worker selection or renewal may update its own selector,
  // never make itself the durable recovery choice over another verified tab.
  if (promote || !previous || sameBinding(previous, binding))
    writeRecovery([...retained.filter((value) => value.projectID !== binding.projectID), binding].slice(-8), recovery);
  return true;
}
// The server caps renewals at the original sign-in deadline. A late
// response must never shorten this tab's last verified expiry.
export function validRenewalExpiry(previous: string, next: string): boolean {
  return (
    sessionExpiry(next) &&
    Date.parse(next) >= Date.parse(previous) &&
    Date.parse(next) <= Date.parse(previous) + 30 * 24 * 60 * 60 * 1000
  );
}

export function renewedBrowserSessionBinding(
  binding: BrowserSessionBinding,
  value: { session_id: string; instance_id: string; project_id: string; expires_at: string },
): BrowserSessionBinding | null {
  if (
    !validBinding(binding) ||
    value.session_id !== binding.sessionID ||
    value.instance_id !== binding.instanceID ||
    value.project_id !== binding.projectID ||
    !validRenewalExpiry(binding.expiresAt, value.expires_at)
  )
    return null;
  return { ...binding, expiresAt: value.expires_at };
}
export function loadBrowserSession(
  projectID: string | undefined,
  discarded?: (binding: BrowserSessionBinding) => void,
  target = storage(),
  now = Date.now(),
  recovery = recoveryStorage(),
  recoverMissingTab = true,
  historyIdentity?: RecoveryIdentity,
): BrowserSessionBinding | null {
  const value = readTab(target);
  if (
    value &&
    (value.projectID === projectID || (value.projectHandle !== undefined && value.projectHandle === projectID)) &&
    Date.parse(value.expiresAt) > now
  )
    return value;
  clearBrowserSession(target, recovery);
  if (value) discarded?.(value);
  if (!recoverMissingTab) return null;
  // A saved handle is only a metadata candidate. The caller must verify the
  // handle returned by the exact ID-bound service GET before displaying data.
  // A candidate is public metadata: the caller must
  // authenticate the HttpOnly cookie with an instance/project-bound GET.
  const retained = recoveryBindings(recovery);
  const live = retained.filter((binding) => Date.parse(binding.expiresAt) > now);
  if (live.length !== retained.length) writeRecovery(live, recovery);
  const candidates = live.filter(
    (binding) =>
      (binding.projectID === projectID ||
        (binding.projectHandle !== undefined && binding.projectHandle === projectID)) &&
      (!historyIdentity ||
        (binding.projectID === historyIdentity.projectID &&
          binding.instanceID === historyIdentity.instanceID &&
          binding.sessionID === historyIdentity.sessionID)),
  );
  if (candidates.length !== 1 || !target) return null;
  const candidate = candidates[0];
  try {
    target.setItem(browserSessionKey, JSON.stringify(candidate));
  } catch {
    return null;
  }
  return candidate;
}
export function terminalBrowserSession(error: { code: string; status: number }): boolean {
  return (
    error.status === 401 ||
    error.status === 403 ||
    ['unauthorized', 'forbidden', 'instance_mismatch'].includes(error.code)
  );
}
