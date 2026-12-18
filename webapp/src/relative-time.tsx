import { useEffect, useState } from 'react';
import { retainedTimestampForParse, retainedWideOffset } from './retained-timestamp';

export function formatDurationMinutes(minutes: number): string {
  if (minutes < 60) return `${minutes}m`;
  if (minutes < 1440) return `${Math.floor(minutes / 60)}h ${minutes % 60}m`;
  return `${Math.floor(minutes / 1440)}d ${Math.floor((minutes % 1440) / 60)}h`;
}

export function relativeAge(value: string, now = Date.now()): string {
  const parsed = retainedTimestampForParse(value);
  const wideOffset = retainedWideOffset(parsed);
  const stamp = wideOffset ? Date.parse(wideOffset.local) - wideOffset.offset : Date.parse(parsed);
  if (!Number.isFinite(stamp)) return 'Date unknown';
  const elapsed = now - stamp;
  if (elapsed <= -60000) return 'Future date';
  // Sub-minute client/server clock differences are ordinary display skew.
  const minutes = Math.floor(Math.max(0, elapsed) / 60000);
  if (minutes < 1) return 'just now';
  return `${formatDurationMinutes(minutes)} ago`;
}

/** Re-renders the caller once a minute while active, for times written into labels. */
export function useMinuteRefresh(active: boolean) {
  const [, refresh] = useState(0);
  useEffect(() => {
    if (!active) return;
    const timer = setInterval(() => refresh((tick) => tick + 1), 60000);
    return () => clearInterval(timer);
  }, [active]);
}

export function RelativeTime({ value, label }: { value: string; label?: string }) {
  const [, refresh] = useState(0);
  useEffect(() => {
    const timer = setInterval(() => refresh((tick) => tick + 1), 60000);
    return () => clearInterval(timer);
  }, []);
  return (
    <time dateTime={value} title={label ? `${label}: ${relativeAge(value)}` : undefined}>
      {relativeAge(value)}
    </time>
  );
}
