import { readFileSync } from 'node:fs';
import { afterEach, expect, it, vi } from 'vitest';
import { clearSettledNotifications, forgetDevice, showIconNumber } from './phone-notifications';
import type { MyQuestions } from './types';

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

it('clears only the notifications of settled questions and read replies, and never fails', async () => {
  const shown = ['question_waiting', 'question_done', 'question_open', '', 'msg_read', 'msg_new'].map((tag) => ({
    tag,
    close: vi.fn(),
  }));
  const register = vi.fn(() => Promise.resolve({ getNotifications: () => Promise.resolve(shown) }));
  const lists = { waiting_for_agent: [{ id: 'question_waiting' }], closed: [{ id: 'question_done' }] };
  const replies = [
    { id: 'msg_read', unread: false },
    { id: 'msg_new', unread: true },
  ];
  const list = (more: boolean) =>
    ({ ...lists, replies: [{ questions: [{ replies }] }], replies_more: more }) as unknown as MyQuestions;
  const closes = () => shown.map((notification) => notification.close.mock.calls.length);
  vi.stubGlobal('navigator', { standalone: true, serviceWorker: { register } });
  vi.stubGlobal('pushManager', { getSubscription: () => Promise.resolve(null) });
  await clearSettledNotifications(list(false), Date.now());
  // Without notifications here, nothing is registered.
  expect(register).not.toHaveBeenCalled();
  vi.stubGlobal('pushManager', { getSubscription: () => Promise.resolve({}) });
  await clearSettledNotifications(list(false), Date.now());
  expect(closes()).toEqual([1, 1, 0, 0, 1, 0]);
  // An old or cut-off list may not have the reply yet.
  await clearSettledNotifications(list(false), Date.now() - 60_000);
  await clearSettledNotifications(list(true), Date.now());
  expect(closes()).toEqual([3, 3, 0, 0, 1, 0]);
  register.mockRejectedValue(new Error('not allowed'));
  await clearSettledNotifications(list(false), Date.now());
  vi.stubGlobal('navigator', { standalone: true });
  await clearSettledNotifications(list(false), Date.now());
});

it('keeps the background script empty', () => {
  const script = readFileSync(new URL('../public/notifications.js', import.meta.url), 'utf8');
  expect(script.split('\n').filter((line) => line && !line.startsWith('//'))).toEqual([]);
});
