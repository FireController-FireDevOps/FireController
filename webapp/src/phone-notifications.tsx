import { useEffect, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { useBrowserAction } from './browser-actions';
import { QuestionNotice } from './question-zones';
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
// These installations need settled question and unread reply IDs on every refresh.
export const needsNotificationDetails = () => typeof navigator !== 'undefined' && !!pushManager();
const isPhone = () => 'standalone' in navigator && navigator.maxTouchPoints > 1;

/** Sets the number on the app's icon. Browsers without one ignore it. */
export function showIconNumber(count: number): void {
  const badge: Partial<Pick<Navigator, 'setAppBadge' | 'clearAppBadge'>> = navigator;
  void (count ? badge.setAppBadge?.(count) : badge.clearAppBadge?.())?.catch(() => {});
}

// A reply waits longer than this before it notifies, so a list this fresh has it.
const freshMs = 20_000;

/**
 * Takes this phone's notifications for settled questions and read replies away,
 * also ones that were dealt with on another device. Only when the app is open: Apple allows no
 * message that shows nothing. Notifications arrive the same whether this works
 * or not.
 */
export async function clearSettledNotifications(
  questions: Pick<MyQuestions, 'waiting_for_agent' | 'closed' | 'replies' | 'replies_more'>,
  updatedAt: number,
): Promise<void> {
  try {
    if (!(await pushManager()?.getSubscription())) return;
    const registration = await navigator.serviceWorker.register('/notifications.js', {
      scope: '/',
      updateViaCache: 'none',
    });
    // A question that isn't listed may be newer than this list, so it stays.
    const settled = new Set([...questions.waiting_for_agent, ...questions.closed].map((question) => question.id));
    const unread = new Set(
      questions.replies.flatMap((item) =>
        item.questions.flatMap((question) => question.replies.filter((reply) => reply.unread).map((reply) => reply.id)),
      ),
    );
    const read = (tag: string) => tag.startsWith('msg_') && !unread.has(tag);
    const shown = await registration.getNotifications();
    const complete = !questions.replies_more && Date.now() - updatedAt < freshMs;
    for (const notification of shown)
      if (settled.has(notification.tag) || (complete && read(notification.tag))) notification.close();
  } catch {
    // The notification stays until the user clears it.
  }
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
  too_many_devices: 'Ten icons already get your questions and replies. Turn one off first.',
  unsupported_device: 'This browser can’t notify you. On an iPhone, open the site from its Home Screen icon.',
};

type Choice = 'sound' | 'quiet' | 'off';
// Apple shows every notification, so there is no choice for the number alone.
const choices: [Choice, string][] = [
  ['sound', 'Notification with sound'],
  ['quiet', 'Notification without sound'],
  ['off', 'No notification'],
];

/** What this Home Screen icon does about new questions and replies, in the user's own inbox. */
export function PhoneNotifications({ user }: { user: MyQuestions['user'] }) {
  const { session, key } = useWorkspace();
  const queryClient = useQueryClient();
  const manager = pushManager();
  const [endpoint, setEndpoint] = useState<string>();
  const [problem, setProblem] = useState('');
  const query = useQuery({
    queryKey: [...key, 'question-devices', user?.id ?? ''],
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
        To get agents’ questions and replies on this phone, add this site to your Home Screen and open it from there.
        This needs iOS 26 or later.
      </p>
    ) : null;
  const device = query.data?.devices.find((item) => item.endpoint === endpoint);
  const save = async (silent: boolean) => {
    setProblem('');
    try {
      // The phone only asks for permission straight after a tap.
      if ((await Notification.requestPermission()) !== 'granted') {
        setProblem('Notifications are blocked for this site. Allow them in your phone’s settings, then try again.');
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
      setProblem('Notifications couldn’t be turned on. Try again.');
    }
  };
  const turnOff = async (id: string) => {
    setProblem('');
    await (await manager.getSubscription())?.unsubscribe().catch(() => false);
    await action.run({ remove: id });
  };
  const retained = action.retained?.input;
  const now: Choice = !device ? 'off' : device.silent ? 'quiet' : 'sound';
  const asked: Choice | undefined = retained && ('remove' in retained ? 'off' : retained.silent ? 'quiet' : 'sound');
  const choose = (choice: Choice) => {
    if (choice === 'off') return device && turnOff(device.id);
    return save(choice === 'quiet');
  };
  return (
    <section className="panel question-setup" aria-label="Notifications on this icon">
      <ReadState error={query.error} loading={false} empty={false} retained>
        {query.data && endpoint !== undefined && (
          <>
            <fieldset disabled={action.locked}>
              <legend>When an agent asks you something or replies to you</legend>
              {choices.map(([choice, label]) => (
                <label key={choice}>
                  <input
                    type="radio"
                    name="question-notifications"
                    checked={(asked ?? now) === choice}
                    onChange={() => void choose(choice)}
                  />
                  {label}
                </label>
              ))}
            </fieldset>
            <p className="question-meta">
              With either kind of notification, the app’s icon also shows how many questions need your answer. Replies
              don’t count in that number. This icon covers all your projects, so you don’t need to turn on another one
              on this phone.
            </p>
            {device?.failed_at && <p>The last notification couldn’t be sent here.</p>}
            {retained && !action.busy && (
              <button type="button" className="primary" onClick={() => void action.run(retained)}>
                Try again
              </button>
            )}
            {problem && (
              <p className="notice" role="alert">
                {problem}
              </p>
            )}
            <QuestionNotice error={action.error} texts={refusals} />
          </>
        )}
      </ReadState>
    </section>
  );
}
