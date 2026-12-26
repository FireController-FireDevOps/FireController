import { DetailJoin } from './detail-separator';
import type { Computer } from './generated/api-types';
import { RelativeTime, UpcomingTime, useMinuteRefresh } from './relative-time';

const iso = (seconds: number) => new Date(seconds * 1000).toISOString();
const windowName = (minutes: number) =>
  minutes === 10080 ? 'Weekly' : minutes === 300 ? '5-hour' : minutes ? minutes + ' min' : 'Usage';

export function CodexReading({ computer }: { computer: Computer }) {
  const usage = computer.codex;
  useMinuteRefresh(!!usage);
  if (!usage) return null;
  const current = Date.now() / 1000;
  const old = computer.state === 'quiet' || computer.state === 'off' || current >= usage.sampled + 1200;
  return (
    <div className="computer-line codex-reading">
      <p>
        <strong>Codex</strong> {old ? 'Last reading' : 'Checked'} <RelativeTime value={iso(usage.sampled)} />
      </p>
      {usage.windows.map((w, i) => (
        <p key={i}>
          <DetailJoin
            parts={[
              windowName(w.minutes),
              <strong>{w.left}% left</strong>,
              w.reset && w.reset > current ? (
                <span>
                  Resets <UpcomingTime value={iso(w.reset)} />
                </span>
              ) : null,
            ]}
          />
        </p>
      ))}
      <p>
        Credits{' '}
        <strong>
          {usage.unlimited ? 'Unlimited' : (usage.balance ?? (usage.has_credits ? 'Available' : 'Unknown'))}
        </strong>
      </p>
      {!old &&
        usage.reached &&
        (computer.hold_until && computer.hold_until > current ? (
          <strong>Out of usage</strong>
        ) : (
          !usage.held && <strong>Limit reached. Wakes use credits.</strong>
        ))}
    </div>
  );
}

export function CodexWaitText({ until, expected }: { until?: number; expected?: number }) {
  useMinuteRefresh(true);
  if (!until || until <= Date.now() / 1000) return null;
  return (
    <p className="notice" role="status">
      <strong>Codex is out of usage.</strong>{' '}
      {expected ? (
        <>
          Expected back <UpcomingTime value={iso(expected)} />.{' '}
        </>
      ) : null}
      Messages wait in the inbox. The worker will wake when usage returns.
    </p>
  );
}
