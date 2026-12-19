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

export function displayedStuckWorkIssueIDs(list: HealthIssueList | undefined): ReadonlySet<string> {
  return list ? stuckReviewRows(list).displayed : new Set<string>();
}

function stuckReviewRows(list: HealthIssueList) {
  const byID = new Map(list.issues.filter(issue => issue.state === 'open').map(issue => [issue.id, issue]));
  const displayed = new Set<string>();
  const rows = (list.stuck_work ?? []).map(work => {
    displayed.add(work.issue_id);
    const related = (work.related_issue_ids ?? []).flatMap(id => {
      const issue = byID.get(id);
      if (issue?.kind !== 'controller_fault') return [];
      displayed.add(issue.id);
      return [issue];
    });
    return { id: work.issue_id, detail: work.detail, firstSeen: work.since, related,
      critical: byID.get(work.issue_id)?.severity === 'critical' };
  });
  for (const issue of byID.values()) {
    if (issue.kind === 'stuck_review_operation' && !displayed.has(issue.id)) {
      displayed.add(issue.id);
      rows.push({ id: issue.id, detail: issue.detail, firstSeen: issue.first_seen_at, related: [], critical: issue.severity === 'critical' });
    }
  }
  return { rows, displayed };
}

export function HealthBanner({ list, projectID, healthStatus }: {
  list?: HealthIssueList;
  projectID: string;
  healthStatus?: 'all' | 'resolved';
}) {
  const detailHref = (issueID: string) =>
    `/projects/${encodeURIComponent(projectID)}/health/${encodeURIComponent(issueID)}${healthStatus ? `?status=${healthStatus}` : ''}`;
  const visible = healthVisible(list, projectID) ? list : undefined;
  const open = visible?.issues.filter((issue) => issue.state === 'open') ?? [];
  const { rows, displayed } = visible ? stuckReviewRows(visible) : { rows: [], displayed: new Set<string>() };
  // Critical severity is only known for grouped issues in this page.
  const grouped = open.filter(issue => displayed.has(issue.id));
  const independent = open.filter(issue => !displayed.has(issue.id));
  // The projection can represent open primaries outside the issue page.
  const openCount = visible?.open_count === undefined
    ? independent.length
    : Math.max(0, visible.open_count - displayed.size);
  const criticalCount = open.filter(issue => issue.severity === 'critical').length;
  const groupedCritical = grouped.filter(issue => issue.severity === 'critical').length;
  const critical = (visible?.open_critical_count ?? criticalCount) > groupedCritical;
  const summary = openCount === 0 ? '' :
    (openCount === 1 ? '1 instance health issue is open' : `${openCount} instance health issues are open`) +
    (critical ? ' (critical)' : '');
  const stuckSummary = rows.length === 0 ? '' :
    `${rows.length} stuck work ${rows.length === 1 ? 'item' : 'items'}` +
    (groupedCritical > 0 ? ' (critical)' : '');
  return (
    <>
      <p className="health-announcement" role="status" aria-live="polite" aria-atomic="true">
        {[summary, stuckSummary]
          .filter(Boolean).join(' · ')}
      </p>
      {summary && (
        <details className={`health-banner health-banner-${critical ? 'critical' : 'warning'}`}>
          <summary>
            {summary}
            {visible?.operators_configured ? '' : ' · No operator assigned'}
          </summary>
          <ul>
            {independent.map((issue) => (
              <li key={issue.id}>
                <strong>{issue.severity === 'critical' ? 'Critical: ' : ''}{healthIssueLabel(issue)}.</strong>{' '}
                {issue.detail}{' '}
                <span className="item-meta">First seen <RelativeTime value={issue.first_seen_at} />.</span>
              </li>
            ))}
          </ul>
        </details>
      )}
      {rows.length > 0 && (
        <details className={`health-banner stuck-work ${groupedCritical ? 'health-banner-critical' : 'health-banner-warning'}`}>
          <summary>
            {stuckSummary}
            {!summary && visible?.operators_configured === false ? ' · No operator assigned' : ''}
          </summary>
          <ul>
            {rows.map(work => (
              <li key={work.id}>
                <strong>
                  {work.critical ? 'Critical: ' : ''}
                  {work.id ? (
                    <a href={detailHref(work.id)}>
                      Review needs attention
                    </a>
                  ) : 'Review needs attention'}.
                </strong>{' '}{work.detail}{' '}
                <span className="item-meta">First seen <RelativeTime value={work.firstSeen} />.</span>
                {work.related.map(issue => (
                  <p key={issue.id}>
                    <strong>
                      {issue.severity === 'critical' ? 'Critical: ' : ''}
                      <a href={detailHref(issue.id)}>
                        {healthIssueLabel(issue)}
                      </a>.
                    </strong>{' '}{issue.detail}
                  </p>
                ))}
              </li>
            ))}
          </ul>
        </details>
      )}
    </>
  );
}

export function useHealthBannerIssues(session: Session, poll = false) {
  return useQuery({
    queryKey: [...healthQueryKey(session), 'banner'],
    queryFn: ({ signal }) => session.api.healthIssues(signal, session.worker?.id, false, true),
    staleTime: 60000,
    refetchInterval: poll ? 120000 : false,
    retry: false,
  });
}
