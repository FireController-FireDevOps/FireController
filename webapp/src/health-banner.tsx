import { useEffect, useRef, useState, useSyncExternalStore, type ReactNode } from 'react';
import { useQuery } from '@tanstack/react-query';
import { useLocation } from 'react-router';
import type { Session } from './workspace';
import type { HealthIssue, HealthIssueList, HealthTriage, StuckWork } from './api';
import { projectHome } from './project-address';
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
  branch_ci_failed: 'Branch CI is red',
};

// A plain label: never the raw kind or an internal ID. Only an offsite
// backup's subject is a human label chosen by the operator.
export function healthIssueLabel(issue: Pick<HealthIssue, 'kind' | 'subject'>): string {
  const label = healthLabels[issue.kind] ?? 'Instance issue';
  return issue.kind === 'backup_offsite' && issue.subject ? `${label} (${issue.subject})` : label;
}

export function isInstanceHealthIssue(issue: HealthIssue): boolean {
  return issue.kind !== 'stuck_review_operation';
}

export function relatedReviewFaultIDs(stuck: StuckWork[] | undefined): Set<string> {
  return new Set(
    (stuck ?? []).flatMap((work) => (work.kind === 'stuck_review_operation' ? (work.related_issue_ids ?? []) : [])),
  );
}

export function isIndependentHealthIssue(issue: HealthIssue, related: Set<string>): boolean {
  return (
    isInstanceHealthIssue(issue) &&
    !(issue.state === 'open' && issue.kind === 'controller_fault' && related.has(issue.id))
  );
}

function openHealthIssues(list: HealthIssueList): HealthIssue[] {
  const related = relatedReviewFaultIDs(list.stuck_work);
  return list.issues.filter((issue) => issue.state === 'open' && isIndependentHealthIssue(issue, related));
}

function openHealthSummary(open: HealthIssue[]): string {
  if (open.length === 0) return '';
  const count =
    open.length === 1 ? '1 instance health issue is open' : `${open.length} instance health issues are open`;
  return open.some((issue) => issue.severity === 'critical') ? `${count} (critical)` : count;
}

type StuckWorkDisplay =
  | StuckWork
  | {
      kind: 'legacy_review_attention';
      issue_id: string;
      detail: string;
      since: string;
      reminders: number;
    };

export function healthVisible(list: HealthIssueList | undefined, projectID: string): boolean {
  return list?.visible === true && list.operations_home_project_id === projectID;
}

export function healthQueryKey(session: Session) {
  return ['fc', session.nonce, session.instanceId, session.project.id, session.worker?.id ?? '', 'health'] as const;
}

// Where the notices sit: compact badges in the header on wide screens, one
// Notices button among the header utilities on phones from 375px to 650px,
// and today's full-width bars below the header elsewhere.
export type NoticePlacement = 'bars' | 'badges' | 'menu';

const badgesQuery = '(min-width: 900px)';
const menuQuery = '(min-width: 375px) and (max-width: 650px)';
function currentPlacement(): NoticePlacement {
  if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return 'bars';
  if (window.matchMedia(badgesQuery).matches) return 'badges';
  return window.matchMedia(menuQuery).matches ? 'menu' : 'bars';
}
function subscribePlacement(change: () => void) {
  if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return () => {};
  const media = [window.matchMedia(badgesQuery), window.matchMedia(menuQuery)];
  for (const query of media) query.addEventListener('change', change);
  return () => {
    for (const query of media) query.removeEventListener('change', change);
  };
}
export function useNoticePlacement(): NoticePlacement {
  return useSyncExternalStore(subscribePlacement, currentPlacement, () => 'bars');
}

/** Closes a header overlay on Escape (focus back on its trigger) or an outside click. */
export function useHeaderPopover() {
  const ref = useRef<HTMLDetailsElement>(null);
  useEffect(() => {
    const close = (event: Event) => {
      const element = ref.current;
      if (!element?.open) return;
      if (event instanceof KeyboardEvent) {
        if (event.key !== 'Escape') return;
        element.open = false;
        element.querySelector('summary')?.focus();
      } else if (!element.contains(event.target as Node)) element.open = false;
    };
    document.addEventListener('pointerdown', close);
    document.addEventListener('keydown', close);
    return () => {
      document.removeEventListener('pointerdown', close);
      document.removeEventListener('keydown', close);
    };
  }, []);
  return ref;
}

// Minimal instance health notices: shown only in the operations home project
// while a real fault is open. Agent work waits are never health issues; the
// ones holding up the front of a queue after several owner reminders get their
// own separate, non-critical stuck work line. Callers without access see nothing.
export function HealthBannerView({
  list,
  projectID,
  session,
  placement = 'bars',
  healthStatus,
}: {
  list?: HealthIssueList;
  projectID: string;
  session?: Session;
  placement?: NoticePlacement;
  // The Health page filter in view, kept on links into issue details.
  healthStatus?: 'all' | 'resolved';
}) {
  if (!list || !list.visible || list.operations_home_project_id !== projectID) return null;
  const existing = list.stuck_work ?? [];
  const represented = new Set(existing.map((work) => work.issue_id));
  const open = openHealthIssues(list);
  const faults = new Map(
    list.issues
      .filter((issue) => issue.state === 'open' && issue.kind === 'controller_fault')
      .map((issue) => [issue.id, issue]),
  );
  // Older servers still return stalled reviews as Health issues. Keep them
  // visible in Stuck Work until the server emits the exact typed operation.
  const stuck: StuckWorkDisplay[] = [
    ...existing,
    ...list.issues.flatMap((issue): StuckWorkDisplay[] =>
      issue.state === 'open' && !isInstanceHealthIssue(issue) && !represented.has(issue.id)
        ? [
            {
              kind: 'legacy_review_attention',
              issue_id: issue.id,
              detail: issue.detail,
              since: issue.first_seen_at,
              reminders: issue.reminders,
            },
          ]
        : [],
    ),
  ];
  const criticalReviewIDs = new Set(
    list.issues
      .filter(
        (issue) => issue.kind === 'stuck_review_operation' && issue.state === 'open' && issue.severity === 'critical',
      )
      .map((issue) => issue.id),
  );
  if (open.length === 0 && stuck.length === 0) return null;
  const badge = placement === 'badges';
  const notices = (
    <>
      {open.length > 0 && <HealthIssues list={list} open={open} session={session} badge={badge} />}
      {stuck.length > 0 && (
        <StuckWorkLine
          stuck={stuck}
          faults={faults}
          criticalReviewIDs={criticalReviewIDs}
          session={session}
          healthStatus={healthStatus}
          badge={badge}
          noOperator={open.length === 0 && !list.operators_configured}
        />
      )}
    </>
  );
  if (badge)
    return (
      <div className="mast-notices" role="group" aria-label="Health and stuck work">
        {notices}
      </div>
    );
  if (placement === 'menu')
    return <NoticesMenu critical={open.some((issue) => issue.severity === 'critical')}>{notices}</NoticesMenu>;
  return notices;
}

function NoticesMenu({ critical, children }: { critical: boolean; children: ReactNode }) {
  const ref = useHeaderPopover();
  return (
    <details
      ref={ref}
      name="header-popover"
      className={`header-menu mobile-notices${critical ? ' mobile-notices-critical' : ''}`}
    >
      <summary className="header-icon-button">Notices</summary>
      <div className="header-menu-panel">{children}</div>
    </details>
  );
}

// A header badge is one of the exclusive header overlays; a bar expands in place.
function NoticeDetails({
  badge,
  className,
  children,
  announce = true,
}: {
  badge: boolean;
  className: string;
  children: ReactNode;
  announce?: boolean;
}) {
  const ref = useHeaderPopover();
  return badge ? (
    <details
      ref={ref}
      name="header-popover"
      className={`${className} mast-notice`}
      role={announce ? 'status' : undefined}
    >
      {children}
    </details>
  ) : (
    <details className={className} role={announce ? 'status' : undefined}>
      {children}
    </details>
  );
}

function StuckWorkLine({
  stuck,
  faults,
  criticalReviewIDs,
  session,
  healthStatus,
  badge,
  noOperator,
}: {
  stuck: StuckWorkDisplay[];
  faults: Map<string, HealthIssue>;
  criticalReviewIDs: ReadonlySet<string>;
  session?: Session;
  healthStatus?: 'all' | 'resolved';
  badge: boolean;
  // Shown here only while no instance health line carries the warning.
  noOperator: boolean;
}) {
  const hasItems = stuck.some(
    (work) => work.kind === 'legacy_review_attention' || work.kind === 'stuck_review_operation' || work.job_id,
  );
  const count = stuck.length;
  const critical = stuck.some((work) => work.issue_id !== undefined && criticalReviewIDs.has(work.issue_id));
  const label = hasItems
    ? `${count} stuck work ${count === 1 ? 'item' : 'items'}`
    : count === 1
      ? '1 PR has stuck work'
      : `${count} PRs have stuck work`;
  return (
    <NoticeDetails badge={badge} className="health-banner stuck-work">
      <summary>
        {label}
        {critical ? ' (critical)' : ''}
        {noOperator ? ' - no operator assigned' : ''}
      </summary>
      <ul>
        {stuck.map((work) =>
          work.kind === 'legacy_review_attention' || work.kind === 'stuck_review_operation' ? (
            <li key={work.issue_id}>
              <strong>{criticalReviewIDs.has(work.issue_id ?? '') ? 'Critical: ' : ''}Review needs attention.</strong>{' '}
              {work.detail}{' '}
              <span className="health-banner-meta">
                First seen <RelativeTime value={work.since} />.
              </span>
              {work.kind === 'stuck_review_operation' &&
                work.related_issue_ids?.map((id) => {
                  const fault = faults.get(id);
                  if (!fault) return null;
                  const title = healthIssueLabel(fault);
                  return (
                    <p key={id}>
                      {session ? (
                        <a
                          href={`${projectHome(session.project)}/health/${encodeURIComponent(id)}${healthStatus ? `?status=${healthStatus}` : ''}`}
                        >
                          {title}
                        </a>
                      ) : (
                        title
                      )}
                      {': '}
                      {fault.detail}
                    </p>
                  );
                })}
            </li>
          ) : (
            <li key={`${work.project_id}/${work.kind ?? 'pr'}/${work.job_id ?? work.pull_number}`}>
              {work.detail}{' '}
              <span className="health-banner-meta">
                {work.job_id ? 'Flagged' : 'Blocked since'} <RelativeTime value={work.since} />
                {work.unowned
                  ? work.job_id
                    ? '; no recipient available.'
                    : '; no review owner to remind.'
                  : work.reminders > 0
                    ? work.job_id
                      ? `; ${work.reminders >= 3 ? '3+' : work.reminders} ${work.reminders === 1 ? 'reminder' : 'reminders'} sent.`
                      : `; owner reminded ${work.reminders}+ times.`
                    : ''}
              </span>
            </li>
          ),
        )}
      </ul>
    </NoticeDetails>
  );
}

function TriageSection({ title, lines }: { title: string; lines: string[] }) {
  return (
    <>
      <dt>{title}</dt>
      <dd>
        {lines.length === 0 ? (
          'None.'
        ) : (
          <ul>
            {lines.map((line, index) => (
              <li key={index}>
                <code>{line}</code>
              </li>
            ))}
          </ul>
        )}
      </dd>
    </>
  );
}

export function HealthTriageView({ triage }: { triage: HealthTriage }) {
  return (
    <dl className="health-triage">
      <dt>Likely cause</dt>
      <dd>{triage.likely_cause}</dd>
      {triage.pull_number ? (
        <>
          <dt>Lane</dt>
          <dd>
            PR #{triage.pull_number}, {triage.channel}
          </dd>
        </>
      ) : null}
      <TriageSection title="GitHub’s last answers" lines={triage.github_answers} />
      <TriageSection title="CodeRabbit’s last answers" lines={triage.review_answers} />
      <TriageSection title="Deploys and restarts, last 24h" lines={triage.deploys} />
      <TriageSection title="Same fault earlier this week" lines={triage.earlier_this_week} />
      <TriageSection title="Matching log lines" lines={triage.log_lines} />
    </dl>
  );
}

export function useHealthIssue(session: Session, id: string) {
  return useQuery({
    queryKey: [...healthQueryKey(session), 'issue', id],
    queryFn: ({ signal }) => session.api.healthIssue(id, signal, session.worker?.id),
    staleTime: 60000,
    retry: false,
  });
}

function IssueTriage({ session, id }: { session: Session; id: string }) {
  const query = useHealthIssue(session, id);
  if (query.error) return <p className="health-banner-meta">Triage could not be loaded.</p>;
  if (!query.data) return <p className="health-banner-meta">Loading triage…</p>;
  return query.data.triage ? <HealthTriageView triage={query.data.triage} /> : null;
}

export function FaultTriage({ session, id }: { session: Session; id: string }) {
  const [open, setOpen] = useState(false);
  return (
    <details onToggle={(event) => setOpen((event.target as HTMLDetailsElement).open)}>
      <summary>Triage</summary>
      {open && <IssueTriage session={session} id={id} />}
    </details>
  );
}

function HealthIssues({
  list,
  open,
  session,
  badge,
}: {
  list: HealthIssueList;
  open: HealthIssue[];
  session?: Session;
  badge: boolean;
}) {
  const critical = open.some((issue) => issue.severity === 'critical');
  return (
    <NoticeDetails
      badge={badge}
      announce={false}
      className={`health-banner health-banner-${critical ? 'critical' : 'warning'}`}
    >
      <summary>
        {openHealthSummary(open)}
        {list.operators_configured ? '' : ' - no operator assigned'}
      </summary>
      <ul>
        {open.map((issue: HealthIssue) => (
          <li key={issue.id}>
            <strong>
              {issue.severity === 'critical' ? 'Critical: ' : ''}
              {healthIssueLabel(issue)}.
            </strong>{' '}
            {issue.detail}{' '}
            <span className="health-banner-meta">
              First seen <RelativeTime value={issue.first_seen_at} />.
            </span>
            {session && issue.kind === 'controller_fault' && <FaultTriage session={session} id={issue.id} />}
          </li>
        ))}
      </ul>
    </NoticeDetails>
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

// Rendered at each of the three spots; only the one matching the current width shows.
export function HealthBanner({ session, placement }: { session: Session; placement: NoticePlacement }) {
  const shown = useNoticePlacement() === placement;
  const query = useHealthBannerIssues(session, shown);
  const location = useLocation();
  if (!shown && placement !== 'bars') return null;
  const healthPath = `${projectHome(session.project)}/health`;
  const onHealth = location.pathname === healthPath || location.pathname.startsWith(`${healthPath}/`);
  const status = new URLSearchParams(location.search).get('status');
  const healthStatus = onHealth && (status === 'all' || status === 'resolved') ? status : undefined;
  const list = query.data;
  const announcement =
    placement === 'bars' && list && healthVisible(list, session.project.id)
      ? openHealthSummary(openHealthIssues(list))
      : '';
  return (
    <>
      {placement === 'bars' && (
        <p className="visually-hidden health-announcement" role="status" aria-live="polite" aria-atomic="true">
          {announcement}
        </p>
      )}
      {shown && (
        <HealthBannerView
          list={list}
          projectID={session.project.id}
          session={session}
          placement={placement}
          healthStatus={healthStatus}
        />
      )}
    </>
  );
}
