import { useQuery, useQueryClient } from '@tanstack/react-query';
import { useState } from 'react';
import { ApiError, type SettingDetail } from './api';
import { healthQueryKey, healthVisible, useHealthBannerIssues } from './health-banner';
import { retainedTimestampMillis } from './retained-timestamp';
import { UpcomingTime, useMinuteRefresh } from './relative-time';
import type { Session } from './workspace';

const quietKey = 'settings.alerts.quiet_until';
const quietLength = '8h';

/** The end of quiet time while it is still ahead. */
export function quietEnd(detail: SettingDetail | undefined, now = Date.now()): string | undefined {
  const value = detail?.instance.value;
  return value && retainedTimestampMillis(value) > now ? value : undefined;
}

function useQuietTime(session: Session) {
  const cache = useQueryClient();
  const queryKey = [...healthQueryKey(session), 'quiet'];
  const query = useQuery({
    queryKey,
    queryFn: ({ signal }) => session.api.setting(quietKey, signal),
    staleTime: 30_000,
    refetchInterval: 60_000,
  });
  // The people who see platform faults everywhere are the ones who may press it.
  const allowed =
    healthVisible(useHealthBannerIssues(session).data) &&
    session.api.browserCapabilities.allow_writes &&
    Boolean(query.data);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const set = async (value: string | null) => {
    if (busy || !query.data) return;
    setBusy(true);
    setError('');
    try {
      await session.api.replaceQuietTime(value, query.data.instance.revision, crypto.randomUUID());
    } catch (failure) {
      setError(failure instanceof ApiError ? failure.message : 'Quiet time could not be changed. Try again.');
    }
    // Read back what the server holds, also after a lost reply.
    await cache.invalidateQueries({ queryKey });
    setBusy(false);
  };
  return { detail: query.data, allowed, busy, error, set };
}

/** Shown on every page while quiet time runs. */
export function QuietBanner({ session }: { session: Session }) {
  const quiet = useQuietTime(session);
  useMinuteRefresh(true);
  const end = quietEnd(quiet.detail);
  if (!end) return null;
  return (
    <div className="quiet-banner" role="status">
      <span>
        <strong>Quiet.</strong> Agent wake-ups and phone alerts are held. Ends <UpcomingTime value={end} />.
      </span>
      {quiet.allowed && (
        <button type="button" disabled={quiet.busy} onClick={() => void quiet.set(null)}>
          End now
        </button>
      )}
      {quiet.error && <span role="alert">{quiet.error}</span>}
    </div>
  );
}

/** The switch in the project menu, for those who may press it. */
export function QuietSwitch({ session }: { session: Session }) {
  const quiet = useQuietTime(session);
  if (!quiet.allowed) return null;
  const on = Boolean(quietEnd(quiet.detail));
  return (
    <>
      <button type="button" disabled={quiet.busy} onClick={() => void quiet.set(on ? null : quietLength)}>
        {on ? 'End quiet now' : 'Go quiet for 8 hours'}
      </button>
      <p className="quiet-note">Holds all wake-ups and phone alerts. Agents already working carry on.</p>
      {quiet.error && (
        <p className="quiet-note" role="alert">
          {quiet.error}
        </p>
      )}
    </>
  );
}
