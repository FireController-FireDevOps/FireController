import { RelativeTime } from './relative-time';
import type { BackupStatus, BackupStatusRow } from './backup-status-model';

const stateLabels: Record<BackupStatusRow['state'], string> = {
  healthy: 'Last check succeeded',
  running: 'In progress',
  failed: 'Needs attention',
  overdue: 'Overdue',
  unknown: 'Status unavailable',
  unconfigured: 'Not configured',
};

function Evidence({ label, timestamp }: { label: string; timestamp?: string }) {
  return <p><strong>{label}</strong>{' '}{timestamp ? <RelativeTime value={timestamp} /> : 'Not recorded'}</p>;
}

export function BackupStatusPanel({ result, loading = false }: { result?: BackupStatus; loading?: boolean }) {
  return (
    <section aria-label="Backup health">
      <h2>Backup health</h2>
      {!result ? (
        <p role="status">{loading ? 'Checking retained status…' : 'Backup status could not be read.'}</p>
      ) : (
        <>
          <p>Retained evidence only; this view does not test current copies.</p>
          <p className="item-meta">Last checked <RelativeTime value={result.checked_at} /></p>
          <section aria-label="Local backup">
            <h3>Local backup</h3>
            <p>{stateLabels[result.local.state]}</p>
            <Evidence label="Snapshot time of last successful local backup" timestamp={result.local.last_success_at} />
          </section>
          <section aria-label="Offsite transfers">
            <h3>Offsite transfers</h3>
            {!result.offsite.length && <p>No offsite status reports configured.</p>}
            {result.offsite.map((row, index) => (
              <div key={index}>
                <h4>{row.label}</h4>
                <p>{stateLabels[row.state]}</p>
                <Evidence label="Last recorded transfer completion" timestamp={row.last_transfer_at} />
                <Evidence label="Source snapshot in latest delivered copy" timestamp={row.last_success_at} />
              </div>
            ))}
          </section>
          <section aria-label="Verified restore">
            <h3>Verified restore</h3>
            <p>{stateLabels[result.restore.state]}</p>
            <Evidence label="Last verified restore" timestamp={result.restore.last_success_at} />
          </section>
        </>
      )}
    </section>
  );
}
