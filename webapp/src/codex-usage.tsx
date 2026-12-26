import { useState } from 'react';
import type { Computer } from './generated/api-types';
import { exactTime, RelativeTime, UpcomingTime, useMinuteRefresh } from './relative-time';

const iso = (seconds: number) => new Date(seconds * 1000).toISOString();
const windowName = (minutes: number) =>
  minutes === 10080 ? 'Weekly' : minutes === 300 ? '5-hour' : minutes ? minutes + ' min' : 'Usage';

/** Hover for the local clock time, or tap on a phone. */
function ResetTime({ seconds }: { seconds: number }) {
  const [expanded, setExpanded] = useState(false);
  return (
    <>
      <button
        type="button"
        className="text-button"
        aria-expanded={expanded}
        onClick={() => setExpanded((value) => !value)}
      >
        <UpcomingTime value={iso(seconds)} />
      </button>
      {expanded && <span> ({exactTime(seconds * 1000)})</span>}
    </>
  );
}

export function CodexReading({ computer }: { computer: Computer }) {
  const usage = computer.codex;
  useMinuteRefresh(!!usage);
  if (!usage) return null;
  const current = Date.now() / 1000;
  const old = computer.state === 'quiet' || computer.state === 'off' || current >= usage.sampled + 1200;
  const held = !old && usage.held && (computer.hold_until ?? 0) > current;
  const windows = [...usage.windows].sort((a, b) => a.left - b.left);
  const credits = usage.unlimited ? 'Unlimited' : (usage.balance ?? (usage.has_credits ? 'Available' : 'Unknown'));
  return (
    <section className="computer-line codex-reading" aria-label="Codex usage">
      <div className="codex-heading">
        <strong>Codex</strong>
        <span>
          {old ? 'Last reading' : 'Checked'} <RelativeTime value={iso(usage.sampled)} />
        </span>
      </div>
      {windows.map((w, i) => (
        <div key={i} className="codex-window">
          <span>
            <strong>{w.left}% left</strong> {windowName(w.minutes)}
          </span>
          {w.reset && w.reset > current ? (
            <span>
              Resets <ResetTime seconds={w.reset} />
            </span>
          ) : null}
        </div>
      ))}
      <div className="codex-heading">
        {held && <strong>Out of usage</strong>}
        {!old && usage.reached && !usage.held && <strong>Limit reached. Wakes use credits.</strong>}
        <span>Credits {credits}</span>
      </div>
    </section>
  );
}

export function CodexWaitText({ until, expected }: { until?: number; expected?: number }) {
  useMinuteRefresh(!!until);
  if (!until || until <= Date.now() / 1000) return null;
  return (
    <p className="notice" role="status">
      <strong>Codex is out of usage.</strong>{' '}
      {expected ? (
        <>
          Expected back <ResetTime seconds={expected} />.{' '}
        </>
      ) : null}
      Your message waits in the inbox. The worker will wake when usage returns.
    </p>
  );
}
