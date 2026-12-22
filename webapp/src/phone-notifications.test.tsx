import { afterEach, expect, it, vi } from 'vitest';
import { forgetDevice, showIconNumber } from './phone-notifications';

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
