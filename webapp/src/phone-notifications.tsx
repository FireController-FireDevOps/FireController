import { useEffect, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { ApiError } from './api';
import { ActionNotice, useBrowserAction } from './browser-actions';
import type { MyQuestions } from './types';
import { newSessionID } from './browser-session';
import { ReadState, signalFor, useWorkspace, type WorkspaceValue } from './workspace';

export type QuestionDeviceInput =
  { remove: string } | { endpoint: string; p256dh: string; auth: string; silent: boolean };

// Safari shows notifications without a service worker, through the push
// manager on the window. Only a site opened from its Home Screen icon gets
// them: an ordinary window has no icon for the number, and Safari on a Mac has
// crashed on a message that carries one (WebKit bug 296773).
const installed = () => (navigator as { standalone?: boolean }).standalone === true;
const pushManager = () => (installed() ? (globalThis as { pushManager?: PushManager }).pushManager : undefined);
const isPhone = () => 'standalone' in navigator && navigator.maxTouchPoints > 1;

/** Sets the number on the app's icon. Browsers without one ignore it. */
export function showIconNumber(count: number): void {
  const badge: Partial<Pick<Navigator, 'setAppBadge' | 'clearAppBadge'>> = navigator;
  void (count ? badge.setAppBadge?.(count) : badge.clearAppBadge?.())?.catch(() => {});
}

/** Stops this device's notifications before its user signs out. */
export async function forgetDevice(
  api: Pick<WorkspaceValue['session']['api'], 'questionDevices' | 'changeQuestionDevice'>,
): Promise<void> {
  showIconNumber(0);
  const subscription = await pushManager()?.getSubscription();
  if (!subscription) return;
  // Either half is enough to stop them, so one failing doesn't matter.
  await subscription.unsubscribe().catch(() => false);
  const own = (await api.questionDevices()).devices.find((item) => item.endpoint === subscription.endpoint);
  if (own) await api.changeQuestionDevice({ remove: own.id }, `browser_action_${newSessionID()}`);
}

const refusals: Record<string, string> = {
  too_many_devices: 'Ten devices already show your questions. Turn one off first.',
  unsupported_device:
    'This browser can’t show questions as notifications. On an iPhone, open the site from its Home Screen icon.',
};

/** The switch for this phone or computer, in the user's own inbox. */
export function PhoneNotifications({ user }: { user: NonNullable<MyQuestions['user']> }) {
  const { session, key } = useWorkspace();
  const queryClient = useQueryClient();
  const manager = pushManager();
  const [endpoint, setEndpoint] = useState<string>();
  const [problem, setProblem] = useState('');
  const query = useQuery({
    queryKey: [...key, 'question-devices', user.id],
    queryFn: ({ signal }) => session.api.questionDevices(signalFor(session, signal)),
    enabled: Boolean(manager),
  });
  useEffect(() => {
    let current = true;
    void manager
      ?.getSubscription()
      .then((subscription) => current && setEndpoint(subscription?.endpoint ?? ''))
      .catch(() => current && setEndpoint(''));
    return () => {
      current = false;
    };
  }, [manager]);
  const action = useBrowserAction<QuestionDeviceInput, unknown>(
    JSON.stringify(['question-device']),
    (input, actionKey, signal) => session.api.changeQuestionDevice(input, actionKey, signal),
    () => queryClient.invalidateQueries({ queryKey: [...key, 'question-devices'] }),
  );
  if (!session.api.browserCapabilities.allow_writes) return null;
  if (!manager)
    return isPhone() ? (
      <p className="question-meta">
        To see the number of questions on your phone’s icon, add this site to your Home Screen and open it from there.
        This needs iOS 26 or later.
      </p>
    ) : null;
  const device = query.data?.devices.find((item) => item.endpoint === endpoint);
  const save = async (silent: boolean) => {
    setProblem('');
    try {
      // The phone only asks for permission straight after a tap.
      if ((await Notification.requestPermission()) !== 'granted') {
        setProblem('Notifications are blocked for this site. Allow them in the device’s settings, then try again.');
        return;
      }
      let subscription = await manager.getSubscription();
      if (!device) {
        // One the service doesn't know may belong to an older key.
        await subscription?.unsubscribe();
        subscription = null;
      }
      subscription ??= await manager.subscribe({ userVisibleOnly: true, applicationServerKey: query.data!.key });
      const { p256dh = '', auth = '' } = subscription.toJSON().keys ?? {};
      setEndpoint(subscription.endpoint);
      await action.run({ endpoint: subscription.endpoint, p256dh, auth, silent });
    } catch {
      setProblem('This device could not turn on notifications. Try again.');
    }
  };
  const turnOff = async (id: string) => {
    setProblem('');
    await (await manager.getSubscription())?.unsubscribe().catch(() => false);
    await action.run({ remove: id });
  };
  const retained = action.retained?.input;
  const refusal =
    action.error instanceof ApiError && !action.error.outcomeUnknown ? refusals[action.error.code] : undefined;
  return (
    <section className="panel question-setup" aria-label="Notifications on this device">
      <ReadState error={query.error} loading={false} empty={false} retained>
        {query.data && endpoint !== undefined && (
          <>
            <p>
              {device
                ? 'This device shows how many questions need your answer, and tells you about each new one.'
                : 'This device can show how many questions need your answer on the app’s icon, and tell you about each new one.'}
            </p>
            {device?.failed_at && <p>The last notification to this device could not be sent.</p>}
            {retained && !action.busy ? (
              <button type="button" className="primary" onClick={() => void action.run(retained)}>
                Retry exact change
              </button>
            ) : device ? (
              <div className="question-options">
                <button type="button" disabled={action.locked} onClick={() => void save(!device.silent)}>
                  {device.silent ? 'Buzz for new questions' : 'Stop buzzing, keep the number'}
                </button>
                <button type="button" disabled={action.locked} onClick={() => void turnOff(device.id)}>
                  Turn off on this device
                </button>
              </div>
            ) : (
              <button type="button" className="primary" disabled={action.locked} onClick={() => void save(false)}>
                Turn on for this device
              </button>
            )}
            {problem && (
              <p className="notice" role="alert">
                {problem}
              </p>
            )}
            {refusal ? (
              <p className="notice" role="alert">
                {refusal}
              </p>
            ) : (
              <ActionNotice error={action.error} />
            )}
          </>
        )}
      </ReadState>
    </section>
  );
}
