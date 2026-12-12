import { useQuery } from '@tanstack/react-query';
import type { Session } from './workspace';
import type { HealthIssue, HealthIssueList } from './api';
import { RelativeTime } from './relative-time';

const healthLabels: Record<string, string> = {
  backup_local: 'Local backup',
  backup_offsite: 'Offsite backup',
  unclean_restart: 'Unclean restart',
  stuck_review_operation: 'Review needs attention',
  disk_low: 'Low disk space',
  memory_high: 'High memory use',
  restore_proof: 'Restore proof',
  wake_failed: 'Worker wake failed',
  wake_stuck: 'Worker wake stuck',
  controller_fault: 'Reported controller fault',
};

// A plain label: never the raw kind or an internal ID. Only an offsite
// backup's subject is a human label chosen by the operator.
export function healthIssueLabel(issue: Pick<HealthIssue, 'kind' | 'subject'>): string {
  const label = healthLabels[issue.kind] ?? 'Instance issue';
  return issue.kind === 'backup_offsite' && issue.subject ? `${label} (${issue.subject})` : label;
}

export function healthVisible(list: HealthIssueList | undefined, projectID: string): boolean {
  return list?.visible === true && list.operations_home_project_id === projectID;
}

export function healthQueryKey(session: Session) {
  return ['fc', session.nonce, session.instanceId, session.project.id, session.worker?.id ?? '', 'health'] as const;
}

export function useHealthIssue(session: Session, id: string) {
  return useQuery({
    queryKey: [...healthQueryKey(session), 'issue', id],
    queryFn: ({ signal }) => session.api.healthIssue(id, signal, session.worker?.id),
    staleTime: 60000,
    retry: false,
  });
}

export function HealthBanner({ list, projectID }: { list?: HealthIssueList; projectID: string }) {
  if (!healthVisible(list, projectID)) return null;
  const open = list?.issues.filter((issue) => issue.state === 'open') ?? [];
  if (open.length === 0) return null;
  const critical = open.some((issue) => issue.severity === 'critical');
  return (
    <details className={`health-banner health-banner-${critical ? 'critical' : 'warning'}`}>
      <summary>
        {open.length === 1 ? '1 instance health issue is open' : `${open.length} instance health issues are open`}
        {critical ? ' (critical)' : ''}
        {list?.operators_configured ? '' : ' · No operator assigned'}
      </summary>
      <ul>
        {open.map((issue) => (
          <li key={issue.id}>
            <strong>{issue.severity === 'critical' ? 'Critical: ' : ''}{healthIssueLabel(issue)}.</strong>{' '}
            {issue.detail}{' '}
            <span className="item-meta">First seen <RelativeTime value={issue.first_seen_at} />.</span>
          </li>
        ))}
      </ul>
    </details>
  );
}

export function useHealthBannerIssues(session: Session, poll = false) {
  return useQuery({
    queryKey: [...healthQueryKey(session), 'banner'],
    queryFn: ({ signal }) => session.api.healthIssues(signal, session.worker?.id),
    staleTime: 60000,
    refetchInterval: poll ? 120000 : false,
    retry: false,
  });
}
