import { useEffect, useState } from 'react';
import { retainedTimestampForParse, retainedTimestampMillis } from './retained-timestamp';

export function formatDurationMinutes(minutes: number): string {
  if (minutes < 60) return `${minutes}m`;
  if (minutes < 1440) return `${Math.floor(minutes / 60)}h ${minutes % 60}m`;
  return `${Math.floor(minutes / 1440)}d ${Math.floor((minutes % 1440) / 60)}h`;
}

export function relativeAge(value: string, now = Date.now()): string {
  const stamp = retainedTimestampMillis(value);
  return relativeAgeFromStamp(stamp, now);
}

function relativeAgeFromStamp(stamp: number, now: number): string {
  if (!Number.isFinite(stamp)) return 'Date unknown';
  const elapsed = now - stamp;
  if (elapsed <= -60000) return 'Future date';
  // Sub-minute client/server clock differences are ordinary display skew.
  const minutes = Math.floor(Math.max(0, elapsed) / 60000);
  if (minutes < 1) return 'just now';
  return `${formatDurationMinutes(minutes)} ago`;
}

/** An age for a past moment, or "in 16m" for one still to come. */
export function relativeMoment(stamp: number, now = Date.now()): string {
  if (!Number.isFinite(stamp) || stamp <= now) return relativeAgeFromStamp(stamp, now);
  return `in ${formatDurationMinutes(Math.ceil((stamp - now) / 60000))}`;
}

/** The exact time, for hover text. */
export function exactTime(stamp: number): string | undefined {
  return Number.isFinite(stamp) ? new Date(stamp).toLocaleString() : undefined;
}

// All the ages in a long list tick together. The last unmount stops
// the clock, so server rendering and pages without ages need no timer.
const minuteListeners = new Set<() => void>();
let minuteTimer: ReturnType<typeof setInterval> | undefined;

export function subscribeMinute(listener: () => void) {
  minuteListeners.add(listener);
  minuteTimer ??= setInterval(() => {
    for (const refresh of minuteListeners) refresh();
  }, 60000);
  return () => {
    minuteListeners.delete(listener);
    if (!minuteListeners.size) {
      clearInterval(minuteTimer);
      minuteTimer = undefined;
    }
  };
}

export function useMinuteRefresh(active: boolean) {
  const [, refresh] = useState(0);
  useEffect(() => {
    if (active) return subscribeMinute(() => refresh((tick) => tick + 1));
  }, [active]);
}

/** A time that may still be ahead, such as the next retry. */
export function UpcomingTime({ value }: { value: string }) {
  useMinuteRefresh(true);
  const stamp = retainedTimestampMillis(value);
  const dateTime = Number.isFinite(stamp) ? htmlDateTime(value, stamp) : undefined;
  const title = exactTime(stamp);
  const moment = relativeMoment(stamp);
  return dateTime ? (
    <time dateTime={dateTime} title={title}>
      {moment}
    </time>
  ) : (
    <span title={title}>{moment}</span>
  );
}

export function RelativeTime({ value, label }: { value: string; label?: string }) {
  useMinuteRefresh(true);
  const stamp = retainedTimestampMillis(value);
  const age = relativeAgeFromStamp(stamp, Date.now());
  // The exact time belongs in the hover text (docs/design-rules/gui.md).
  const exact = Number.isFinite(stamp) ? new Date(stamp).toLocaleString() : age;
  const title = label ? `${label}: ${exact}` : Number.isFinite(stamp) ? exact : undefined;
  const dateTime = Number.isFinite(stamp) ? htmlDateTime(value, stamp) : undefined;
  return dateTime ? (
    <time dateTime={dateTime} title={title}>
      {age}
    </time>
  ) : (
    <span title={title}>{age}</span>
  );
}

function htmlDateTime(value: string, stamp: number): string | undefined {
  const utc = new Date(stamp).toISOString().replace(/\.000Z$/u, 'Z');
  if (!utc.startsWith('0000-') && !utc.startsWith('-')) return utc.replace(/^\+/u, '');

  // HTML local years must be positive, even when the corresponding UTC year
  // is zero. Preserve an ordinary offset spelling for that same instant.
  const local = retainedTimestampForParse(value).replace(/(\.\d{3})\d+(?=[+-])/u, '$1');
  if (
    /^(?!0000-)\d{4}-\d{2}-\d{2}T(?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d(?:\.\d{1,3})?[+-](?:[01]\d|2[0-3]):[0-5]\d(?![\s\S])/u.test(
      local,
    ) &&
    Date.parse(local) === stamp
  )
    return local;
}
