import { describe, expect, it, vi } from 'vitest';
import {
  browserSessionKey,
  browserRecoveryKey,
  clearBrowserSession,
  forgetBrowserSession,
  renewedBrowserSessionBinding,
  historyRecoveryIdentity,
  rememberHistoryRecovery,
  loadBrowserSession,
  saveBrowserSession,
  sessionExpiry,
  terminalBrowserSession,
  type BrowserSessionBinding,
} from './browser-session';

function memoryStorage() {
  const values = new Map<string, string>();
  return {
    values,
    getItem: (key: string) => values.get(key) ?? null,
    setItem: (key: string, value: string) => {
      values.set(key, value);
    },
    removeItem: (key: string) => {
      values.delete(key);
    },
  };
}
const now = Date.parse('2026-10-15T12:00:00Z');
const binding: BrowserSessionBinding = {
  version: 1,
  projectID: 'project_one',
  instanceID: 'instance_one',
  sessionID: 'a'.repeat(32),
  expiresAt: '2026-10-16T12:00:00Z',
  selectedworkerID: 'worker_one',
};

describe('per-tab browser session binding', () => {
  it('restores only bounded public binding metadata across reload without credential or private data', () => {
    const storage = memoryStorage();
    expect(saveBrowserSession(binding, storage, now)).toBe(true);
    expect([...storage.values.keys()]).toEqual([browserSessionKey]);
    const saved = storage.getItem(browserSessionKey)!;
    expect(JSON.parse(saved)).toEqual(binding);
    expect(saved).not.toContain('credential');
    expect(saved).not.toContain('token');
    expect(loadBrowserSession('project_one', undefined, storage, now)).toEqual(binding);
    // A reload/unmount alone does not call the explicit clear operation.
    expect(loadBrowserSession('project_one', undefined, storage, now)).toEqual(binding);
    clearBrowserSession(storage);
    expect(storage.values.size).toBe(0);
  });

  it('retains only exact browser-safe project identities without relaxing other identity fields', () => {
    const storage = memoryStorage();
    for (const projectID of ['release.2026', 'release.β', 'β'.repeat(64), '.mixed']) {
      const retained = { ...binding, projectID };
      expect(saveBrowserSession(retained, storage, now)).toBe(true);
      expect(loadBrowserSession(projectID, undefined, storage, now)).toEqual(retained);
    }
    for (const projectID of [
      '.',
      '..',
      'release/2026',
      'release%2E2026',
      'release?2026',
      'release#2026',
      'release\\2026',
      'release\u00852026',
      'release\u20282026',
      'release\ud800',
      'β'.repeat(65),
    ]) {
      expect(saveBrowserSession({ ...binding, projectID }, storage, now)).toBe(false);
    }
    expect(saveBrowserSession({ ...binding, instanceID: 'instance.other' }, storage, now)).toBe(false);
    expect(saveBrowserSession({ ...binding, selectedworkerID: 'worker.other' }, storage, now)).toBe(false);
    expect(saveBrowserSession({ ...binding, projectID: 'release.2026' }, storage, now)).toBe(true);
    expect(loadBrowserSession('release.2027', undefined, storage, now)).toBeNull();
  });

  it('clears corrupt, expired, mismatched, unknown-field and secret-bearing records', () => {
    const invalid: unknown[] = [
      null,
      [],
      { ...binding, version: 2 },
      { ...binding, sessionID: 'A'.repeat(32) },
      { ...binding, instanceID: '../other' },
      { ...binding, selectedworkerID: null },
      { ...binding, expiresAt: '2026-02-30T12:00:00Z' },
      { ...binding, expiresAt: '2026-10-16T12:00:00+00:00' },
      { ...binding, credential: 'raw-private-token' },
    ];
    for (const value of invalid) {
      const storage = memoryStorage();
      storage.setItem(browserSessionKey, JSON.stringify(value));
      expect(loadBrowserSession('project_one', undefined, storage, now)).toBeNull();
      expect(storage.values.size).toBe(0);
    }
    for (const raw of ['{', 'x'.repeat(2049)]) {
      const storage = memoryStorage();
      storage.setItem(browserSessionKey, raw);
      expect(loadBrowserSession('project_one', undefined, storage, now)).toBeNull();
      expect(storage.values.size).toBe(0);
    }
    for (const projectID of ['project_two', undefined]) {
      const storage = memoryStorage();
      saveBrowserSession(binding, storage, now);
      const expired: BrowserSessionBinding[] = [];
      expect(loadBrowserSession(projectID, (value) => expired.push(value), storage, now)).toBeNull();
      expect(expired).toEqual([binding]);
      expect(storage.values.size).toBe(0);
    }
    const storage = memoryStorage();
    saveBrowserSession(binding, storage, now);
    const expired: BrowserSessionBinding[] = [];
    expect(
      loadBrowserSession('project_one', (value) => expired.push(value), storage, Date.parse(binding.expiresAt)),
    ).toBeNull();
    expect(expired).toEqual([binding]);
    expect(storage.values.size).toBe(0);
    expect(sessionExpiry('2026-10-16T12:00:00.123456789Z')).toBe(true);
  });

  it('keeps metadata for transient transport failures and clears only explicit or terminal access failures', () => {
    const storage = memoryStorage();
    saveBrowserSession(binding, storage, now);
    for (const error of [
      { code: 'connection_failed', status: 0 },
      { code: 'deadline_exceeded', status: 0 },
      { code: 'overloaded', status: 503 },
    ]) {
      if (terminalBrowserSession(error)) clearBrowserSession(storage);
      expect(loadBrowserSession('project_one', undefined, storage, now)).toEqual(binding);
    }
    for (const error of [
      { code: 'unauthorized', status: 401 },
      { code: 'forbidden', status: 403 },
      { code: 'instance_mismatch', status: 409 },
    ]) {
      saveBrowserSession(binding, storage, now);
      if (terminalBrowserSession(error)) clearBrowserSession(storage);
      expect(storage.values.size).toBe(0);
    }
    const denied = {
      getItem() {
        throw new Error('blocked');
      },
      setItem() {
        throw new Error('blocked');
      },
      removeItem() {
        throw new Error('blocked');
      },
    };
    expect(saveBrowserSession(binding, denied, now)).toBe(false);
    expect(loadBrowserSession('project_one', undefined, denied, now)).toBeNull();
    expect(() => clearBrowserSession(denied)).not.toThrow();
  });

  it('removes the prior selected worker when retaining a new selection fails', () => {
    const storage = memoryStorage();
    saveBrowserSession(binding, storage, now);
    const failedWrite = {
      getItem: storage.getItem,
      removeItem: storage.removeItem,
      setItem() {
        throw new Error('quota denied');
      },
    };
    expect(saveBrowserSession({ ...binding, selectedworkerID: 'worker_two' }, failedWrite, now)).toBe(false);
    expect(loadBrowserSession('project_one', undefined, storage, now)).toBeNull();
  });
});

describe('cookie-bound recovery metadata', () => {
  it('rehydrates exact project metadata without a credential and retains absolute expiry', () => {
    const tab = memoryStorage(),
      durable = memoryStorage(),
      recreated = memoryStorage();
    const project = { ...binding, projectID: 'release.β', selectedworkerID: '_worker' };
    expect(saveBrowserSession(project, tab, now, durable)).toBe(true);
    expect(loadBrowserSession('release.β', undefined, recreated, now, durable, false)).toBeNull();
    expect(recreated.getItem(browserSessionKey)).toBeNull();
    expect(loadBrowserSession('release.β', undefined, recreated, now, durable)).toEqual(project);
    expect(loadBrowserSession('other', undefined, memoryStorage(), now, durable)).toBeNull();
    expect(
      loadBrowserSession('release.β', undefined, memoryStorage(), Date.parse(binding.expiresAt), durable),
    ).toBeNull();
    expect(durable.getItem(browserRecoveryKey)).toBeNull();
  });
  it('locates a saved stable handle only as metadata for exact ID verification', () => {
    const tab = memoryStorage(),
      durable = memoryStorage();
    const entry = { ...binding, projectHandle: 'stable-one' };
    expect(saveBrowserSession(entry, tab, now, durable)).toBe(true);
    expect(loadBrowserSession('stable-one', undefined, memoryStorage(), now, durable)).toEqual(entry);
    expect(loadBrowserSession('unverified', undefined, memoryStorage(), now, durable)).toBeNull();
    expect(saveBrowserSession({ ...entry, projectHandle: 'bad/alias' }, tab, now, durable)).toBe(false);
  });
  it('binds reload recovery to its own history selector instead of another tab’s newer record', () => {
    const oldTab = memoryStorage(),
      newTab = memoryStorage(),
      durable = memoryStorage();
    const state = { idx: 4, key: 'router', usr: { view: 'private' } };
    const target = { state, replaceState: vi.fn() };
    rememberHistoryRecovery(binding, target);
    const saved = target.replaceState.mock.calls[0][0];
    expect(saved).toMatchObject(state);
    const marker = historyRecoveryIdentity(saved)!;
    expect(marker).toEqual({
      projectID: binding.projectID,
      instanceID: binding.instanceID,
      sessionID: binding.sessionID,
    });
    saveBrowserSession(binding, oldTab, now, durable);
    expect(loadBrowserSession(binding.projectID, undefined, memoryStorage(), now, durable, true, marker)).toEqual(
      binding,
    );
    saveBrowserSession({ ...binding, sessionID: 'b'.repeat(32) }, newTab, now, durable);
    expect(loadBrowserSession(binding.projectID, undefined, memoryStorage(), now, durable, true, marker)).toBeNull();
  });
  it('does not erase a newer same-project selector when retiring the old one', () => {
    const oldTab = memoryStorage(),
      newTab = memoryStorage(),
      durable = memoryStorage();
    const newer = { ...binding, sessionID: 'b'.repeat(32) };
    expect(saveBrowserSession(binding, oldTab, now, durable)).toBe(true);
    expect(saveBrowserSession(newer, newTab, now, durable)).toBe(true);
    expect(saveBrowserSession({ ...binding, selectedworkerID: 'stale_worker' }, oldTab, now, durable, false)).toBe(
      true,
    );
    forgetBrowserSession(binding, oldTab, durable);
    expect(oldTab.getItem(browserSessionKey)).toBeNull();
    expect(loadBrowserSession(binding.projectID, undefined, memoryStorage(), now, durable)).toEqual(newer);
    expect(newTab.getItem(browserSessionKey)).not.toBeNull();
  });
  it('rejects mismatched selectors, instance, project and invalid expiry changes on renewal', () => {
    const response = {
      session_id: binding.sessionID,
      instance_id: binding.instanceID,
      project_id: binding.projectID,
      expires_at: binding.expiresAt,
    };
    expect(renewedBrowserSessionBinding(binding, { ...response, expires_at: '2026-10-17T12:00:00Z' })).toEqual({
      ...binding,
      expiresAt: '2026-10-17T12:00:00Z',
    });
    expect(renewedBrowserSessionBinding(binding, response)).toEqual(binding);
    for (const invalid of [
      { session_id: 'b'.repeat(32) },
      { instance_id: 'other' },
      { project_id: 'other' },
      { expires_at: '2026-10-15T12:00:00Z' },
      { expires_at: '2026-11-16T12:00:00Z' },
      { expires_at: 'invalid' },
    ]) {
      expect(renewedBrowserSessionBinding(binding, { ...response, ...invalid })).toBeNull();
    }
  });
});
