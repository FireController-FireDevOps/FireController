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

export function healthIssueLabel(issue: Pick<HealthIssue, 'kind'>): string {
  return healthLabels[issue.kind] ?? 'Instance issue';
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
  const openCount = list?.open_count ?? open.length;
  if (openCount === 0) return null;
  const critical = list?.open_critical_count !== undefined
    ? list.open_critical_count > 0
    : open.some((issue) => issue.severity === 'critical');
  return (
    <details className={`health-banner health-banner-${critical ? 'critical' : 'warning'}`}>
      <summary>
        {openCount === 1 ? '1 instance health issue is open' : `${openCount} instance health issues are open`}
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
