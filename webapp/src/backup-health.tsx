import { useEffect, useState, type ReactNode } from 'react';
import { useQuery } from '@tanstack/react-query';
import { DetailJoin } from './detail-separator';
import {
  validBackupHealth,
  backupStatusStale,
  type BackupHealth,
  type BackupHealthRow,
  type BackupState,
} from './backup-health-model';
import { refreshEvery, retryOverloaded } from './read-retry';
import { RelativeTime } from './relative-time';
import { useWorkspace } from './workspace';

const copyStates: Record<BackupState, [label: string, place: string]> = {
  healthy: ['Current', 'ok'],
  running: ['Running now', 'ok'],
  failed: ['Failed', 'tight'],
  overdue: ['Overdue', 'tight'],
  unconfigured: ['Not set up', 'off'],
  unknown: ['Unknown', 'off'],
};

function Copy({
  name,
  row,
  healthy,
  children,
}: {
  name: string;
  row: BackupHealthRow;
  healthy?: string;
  children: ReactNode;
}) {
  const [label, place] = copyStates[row.state];
  return (
    <li className={`backup-copy place-${place}`}>
      <span className="health-pill">{(row.state === 'healthy' && healthy) || label}</span>
      <span className="health-what">
        <strong>{name}</strong>
        <span>{children}</span>
        {row.state === 'failed' && row.reason?.includes('retention') && (
          <span>The backup worked, but clearing older copies didn’t.</span>
        )}
      </span>
    </li>
  );
}

const when = (words: string, value?: string) =>
  value && (
    <>
      {words} <RelativeTime value={value} />
    </>
  );

/** Every backup copy and the last restore test, under whatever is wrong with them. */
export function BackupCard({
  health,
  now,
  loading,
  tile,
  children,
}: {
  health?: BackupHealth;
  now: number;
  loading: boolean;
  tile: { state: string; text: string };
  children?: ReactNode;
}) {
  return (
    <section className={`panel computer-card place-${tile.state}`} aria-label="Backups">
      <header>
        <h3>Backups</h3>
        <span className="health-pill">{tile.text}</span>
      </header>
      {children}
      {backupStatusStale(health, now) ? (
        !loading && <p>FireController couldn’t check the backups just now.</p>
      ) : (
        <ul className="health-rows">
          <Copy name="On the server" row={health.local}>
            {when(health.local.state === 'failed' ? 'Last worked' : 'Last run', health.local.last_success_at) ??
              'Hasn’t run yet'}
          </Copy>
          {health.offsite.map((row, index) => (
            <Copy key={index} name={row.label} row={row}>
              <DetailJoin
                parts={[
                  when('Last reached it', row.last_transfer_at),
                  when('Holds everything up to', row.last_success_at) ?? 'No copy there yet',
                ]}
              />
            </Copy>
          ))}
          {health.restore && (
            <Copy name="Restore test" row={health.restore} healthy="Passed">
              {when('Last passed', health.restore.last_success_at) ?? 'Hasn’t passed yet'}
            </Copy>
          )}
        </ul>
      )}
      {health?.offsite.length === 0 && <p className="computer-line">No copies away from the server are set up.</p>}
    </section>
  );
}

/** While a check is in flight the last known status keeps its age, so only a check that fails reads as unavailable. */
export function backupStatusClock(health: BackupHealth | undefined, checking: boolean, now: number): number {
  return checking && health ? Math.min(now, Date.parse(health.checked_at)) : now;
}

/** The recorded backup status. Any reader of the project sees it. */
export function useBackups(): { health?: BackupHealth; now: number; loading: boolean } {
  const { session } = useWorkspace();
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), 30000);
    return () => clearInterval(timer);
  }, []);
  const query = useQuery({
    queryKey: ['fc', session.nonce, session.instanceId, session.project.id, 'backup-health'],
    queryFn: async ({ signal }) => {
      const value = await session.api.backupHealth(signal);
      if (!validBackupHealth(value)) throw new Error('Invalid backup status.');
      return value;
    },
    staleTime: 30000,
    refetchInterval: refreshEvery(60000),
    retry: retryOverloaded,
  });
  const { refetch } = query;
  // A woken phone has a stale clock and paused polling: check again at once.
  useEffect(() => {
    const visible = () => {
      if (document.visibilityState !== 'visible') return;
      setNow(Date.now());
      void refetch();
    };
    document.addEventListener('visibilitychange', visible);
    return () => document.removeEventListener('visibilitychange', visible);
  }, [refetch]);
  return {
    health: query.isError ? undefined : query.data,
    now: backupStatusClock(query.data, query.isFetching, now),
    loading: query.isPending,
  };
}
