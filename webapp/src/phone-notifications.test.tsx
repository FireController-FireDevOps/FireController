import { readFileSync } from 'node:fs';
import { afterEach, expect, it, vi } from 'vitest';
import { clearSettledNotifications, forgetDevice, showIconNumber } from './phone-notifications';

afterEach(() => vi.unstubAllGlobals());

it('sets and clears the number on the icon, and never fails without one', async () => {
  const setAppBadge = vi.fn(() => Promise.reject(new Error('not allowed')));
  const clearAppBadge = vi.fn(() => Promise.resolve());
  vi.stubGlobal('navigator', { setAppBadge, clearAppBadge });
  showIconNumber(3);
  showIconNumber(0);
  expect(setAppBadge).toHaveBeenCalledWith(3);
  expect(clearAppBadge).toHaveBeenCalledOnce();
  vi.stubGlobal('navigator', {});
  showIconNumber(3);
  await forgetDevice({ questionDevices: vi.fn(), changeQuestionDevice: vi.fn() });
});

it('stops this device when its user signs out', async () => {
  const unsubscribe = vi.fn(() => Promise.resolve(true));
  vi.stubGlobal('navigator', { standalone: true });
  vi.stubGlobal('pushManager', { getSubscription: () => Promise.resolve({ endpoint: 'here', unsubscribe }) });
  const device = { silent: false, failed_at: '', created_at: '' };
  const questionDevices = vi.fn(() =>
    Promise.resolve({
      key: 'k',
      devices: [
        { ...device, id: 'device_other', endpoint: 'there' },
        { ...device, id: 'device_own', endpoint: 'here' },
      ],
    }),
  );
  const changeQuestionDevice = vi.fn(() => Promise.resolve({ id: 'device_own' }));
  await forgetDevice({ questionDevices, changeQuestionDevice });
  expect(unsubscribe).toHaveBeenCalledOnce();
  expect(changeQuestionDevice).toHaveBeenCalledWith({ remove: 'device_own' }, expect.any(String));
});

it('clears only the notifications of settled questions, and never fails', async () => {
  const shown = ['question_waiting', 'question_done', 'question_open', ''].map((tag) => ({ tag, close: vi.fn() }));
  const register = vi.fn(() => Promise.resolve({ getNotifications: () => Promise.resolve(shown) }));
  const lists = { waiting_for_agent: [{ id: 'question_waiting' }], closed: [{ id: 'question_done' }] } as never;
  vi.stubGlobal('navigator', { standalone: true, serviceWorker: { register } });
  vi.stubGlobal('pushManager', { getSubscription: () => Promise.resolve(null) });
  await clearSettledNotifications(lists);
  // Without notifications here, nothing is registered.
  expect(register).not.toHaveBeenCalled();
  vi.stubGlobal('pushManager', { getSubscription: () => Promise.resolve({}) });
  await clearSettledNotifications(lists);
  expect(shown.map((notification) => notification.close.mock.calls.length)).toEqual([1, 1, 0, 0]);
  register.mockRejectedValue(new Error('not allowed'));
  await clearSettledNotifications(lists);
  vi.stubGlobal('navigator', { standalone: true });
  await clearSettledNotifications(lists);
});

it('keeps the background script empty', () => {
  const script = readFileSync(new URL('../public/notifications.js', import.meta.url), 'utf8');
  expect(script.split('\n').filter((line) => line && !line.startsWith('//'))).toEqual([]);
});
