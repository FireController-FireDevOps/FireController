import { ResetTime } from './codex-wait';
import type { ReactNode } from 'react';
import type { Computer, ExpectedResets, UsageWindow } from './generated/api-types';
import { RelativeTime, useMinuteRefresh } from './relative-time';

const iso = (seconds: number) => new Date(seconds * 1000).toISOString();
const windowName = (minutes: number) =>
  minutes === 10080 ? 'Weekly' : minutes === 300 ? '5-hour' : minutes ? minutes + ' min' : 'Usage';

function expectations(resets?: ExpectedResets, now = Date.now() / 1000) {
  return [{ label: 'Weekly', at: resets?.weekly ?? 0 }, ...(resets?.extra ?? []).map((at) => ({ label: 'Extra', at }))]
    .filter(({ at }) => at > now)
    .sort((a, b) => a.at - b.at);
}

function UsageReading({
  provider,
  sampled,
  expected,
  windows,
  old,
  children,
}: {
  provider: string;
  sampled?: number;
  expected: ReturnType<typeof expectations>;
  windows: UsageWindow[];
  old: boolean;
  children?: ReactNode;
}) {
  // Codex may report two windows of the same duration. Disambiguate
  // identical resets in source order before sorting by remaining usage.
  const seen = new Map<string, number>();
  const readings = windows.map((w) => {
    const id = w.minutes + ':' + w.reset;
    const ordinal = seen.get(id) ?? 0;
    seen.set(id, ordinal + 1);
    return { w, key: id + ':' + ordinal };
  });
  return (
    <section className="computer-line usage-reading" aria-label={provider + ' usage'}>
      <div className="usage-heading">
        <strong>{provider}</strong>
        {sampled && (
          <span>
            {old ? 'Last reading' : 'Checked'} <RelativeTime value={iso(sampled)} />
          </span>
        )}
      </div>
      {readings
        .sort((a, b) => a.w.left - b.w.left)
        .map(({ w, key }) => (
          <div key={key} className="usage-window">
            <span>
              <strong>{w.left}% left</strong> {windowName(w.minutes)}
            </span>
            {w.reset && w.reset > Date.now() / 1000 ? (
              <span>
                Resets <ResetTime seconds={w.reset} />
              </span>
            ) : null}
          </div>
        ))}
      {expected.map(({ label, at }) => (
        <div key={label + at} className="usage-window">
          <span>{label} reset</span>
          <span>
            Expected <ResetTime seconds={at} />
          </span>
        </div>
      ))}
      {children}
    </section>
  );
}

export function ClaudeReading({ computer }: { computer: Computer }) {
  const reading = renderClaudeReading(computer, Date.now() / 1000);
  useMinuteRefresh(!!reading);
  return reading;
}

// The Workers list uses the same result to decide whether to show the computer name.
export function renderClaudeReading(computer: Computer, now: number) {
  const usage = computer.claude;
  const expected = expectations(computer.claude_expected, now);
  const windows = usage?.windows.filter((window) => window.reset > now) ?? [];
  if (!windows.length && !expected.length) return null;
  return <UsageReading provider="Claude" sampled={usage?.sampled} windows={windows} expected={expected} old />;
}

export function CodexReading({ computer }: { computer: Computer }) {
  const usage = computer.codex;
  useMinuteRefresh(!!usage);
  if (!usage) return null;
  const current = Date.now() / 1000;
  const old = computer.state === 'quiet' || computer.state === 'off' || current >= usage.sampled + 1200;
  const held = !old && usage.held && (computer.hold_until ?? 0) > current;
  const credits = usage.unlimited ? 'Unlimited' : (usage.balance ?? (usage.has_credits ? 'Available' : 'Unknown'));
  return (
    <UsageReading
      provider="Codex"
      expected={expectations(computer.codex_expected)}
      sampled={usage.sampled}
      windows={usage.windows}
      old={old}
    >
      <div className="usage-heading">
        {held && <strong>Out of usage</strong>}
        {!old && usage.reached && !usage.held && <strong>Limit reached. Wakes use credits.</strong>}
        <span>Credits {credits}</span>
      </div>
    </UsageReading>
  );
}
