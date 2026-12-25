import { useEffect, useRef, useState, useSyncExternalStore, type ReactNode } from 'react';
import { useQuery } from '@tanstack/react-query';
import { useLocation } from 'react-router';
import type { Session } from './workspace';
import type { HealthIssue, HealthIssueList, HealthTriage, StuckWork } from './api';
import { projectHome } from './project-address';
import { RelativeTime } from './relative-time';
import { retryOverloaded } from './read-retry';

const healthLabels: Record<string, string> = {
  backup_local: 'Local backup',
  backup_offsite: 'Offsite backup',
  unclean_restart: 'Unclean restart',
  stuck_review_operation: 'Review needs attention',
  disk_low: 'Low disk space on the server',
  memory_high: 'High memory use on the server',
  overload: 'Server overloaded',
  coderabbit_chat_limit: 'CodeRabbit chat limit',
  computer_quiet: 'Computer gone quiet',
  contact_missing: 'Project has no coordinator',
  ci_read_passed: 'CI passed by a coordinator',
  ci_read_failed: 'PR checks can’t be read',
  restore_proof: 'Restore proof',
  wake_failed: 'Worker wake failed',
  wake_stuck: 'Worker wake stuck',
  controller_fault: 'Reported controller fault',
  branch_ci_failed: 'Branch CI is red',
};

// A plain label: never the raw kind or an internal ID. An offsite backup's
// subject is a label the operator chose; a branch's is "<project ID> <branch>".
export function healthIssueLabel(issue: Pick<HealthIssue, 'kind' | 'subject'>): string {
  if (issue.kind === 'overload' && issue.subject === 'webhooks') return 'GitHub webhooks refused';
  const label = healthLabels[issue.kind] ?? 'Instance issue';
  const name =
    issue.kind === 'backup_offsite'
      ? issue.subject
      : issue.kind === 'branch_ci_failed'
        ? issue.subject?.split(' ')[1]
        : undefined;
  return name ? `${label} (${name})` : label;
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

// A bad restart stays open for a day so a repeat is counted with it. After a
// quiet hour there is nothing left to do, so only the Health page lists it.
const restartSettles = 3600000;
function settledRestart(issue: HealthIssue): boolean {
  return issue.kind === 'unclean_restart' && Date.now() - Date.parse(issue.last_seen_at) >= restartSettles;
}

function openHealthIssues(list: HealthIssueList): HealthIssue[] {
  const related = relatedReviewFaultIDs(list.stuck_work);
  return list.issues.filter(
    (issue) => issue.state === 'open' && isIndependentHealthIssue(issue, related) && !settledRestart(issue),
  );
}

// Names each notice for "seen on this device"; one that turns critical counts as new.
function noticeKeys(open: HealthIssue[], stuck: StuckWork[]): string[] {
  return [
    ...open.map((issue) => `${issue.id} ${issue.severity}`),
    ...stuck.map((work) =>
      [work.project_id, work.kind ?? 'pr', work.issue_id ?? work.job_id ?? work.pull_number, work.since].join(' '),
    ),
  ];
}
const seenNoticesKey = 'fc.notices-seen';
function readSeenNotices(): string[] {
  try {
    const value: unknown = JSON.parse(globalThis.localStorage.getItem(seenNoticesKey) ?? '[]');
    return Array.isArray(value) ? value.filter((key) => typeof key === 'string') : [];
  } catch {
    return [];
  }
}
function saveSeenNotices(keys: string[]) {
  try {
    globalThis.localStorage.setItem(seenNoticesKey, JSON.stringify(keys.slice(-200)));
  } catch {
    // Private browsing: seen lasts until the page closes.
  }
}

function openHealthSummary(open: HealthIssue[]): string {
  if (open.length === 0) return '';
  const count =
    open.length === 1 ? '1 instance health issue is open' : `${open.length} instance health issues are open`;
  return open.some((issue) => issue.severity === 'critical') ? `${count} (critical)` : count;
}

/** What the header says about open instance health issues, or nothing when there are none to show. */
export function openHealthNotice(list: HealthIssueList | undefined): string {
  return list && healthVisible(list) ? openHealthSummary(openHealthIssues(list)) : '';
}

// Platform faults are instance-wide: a caller the server lets see them sees
// them on every project page, not only on the operations home project.
export function healthVisible(list: HealthIssueList | undefined): boolean {
  return list?.visible === true;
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
  return useSyncExternalStore(subscribePlacement, currentPlacement, currentPlacement);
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

// Two notices. Platform faults are instance-wide: shown on every project page
// to a caller the server lets see them, while a real fault is open. Stuck work
// is the current project's own work (quiet jobs, missing worker startups,
// stalled reviews, PR waits whose owner ignored reminders or that have no
// owner): shown to anyone who can read the project, never in another project.
export function HealthBannerView({
  list,
  session,
  placement = 'bars',
  healthStatus,
}: {
  list?: HealthIssueList;
  session?: Session;
  placement?: NoticePlacement;
  // The Health page filter in view, kept on links into issue details.
  healthStatus?: 'all' | 'resolved';
}) {
  if (!list) return null;
  // Stuck work is this project's own work, for anyone who can read it; the
  // server returns only the current project's rows.
  const stuck = list.stuck_work ?? [];
  const open = list.visible ? openHealthIssues(list) : [];
  const faults = new Map(
    list.issues
      .filter((issue) => issue.state === 'open' && issue.kind === 'controller_fault')
      .map((issue) => [issue.id, issue]),
  );
  const criticalReviewIDs = new Set(
    list.issues
      .filter(
        (issue) => issue.kind === 'stuck_review_operation' && issue.state === 'open' && issue.severity === 'critical',
      )
      .map((issue) => issue.id),
  );
  if (open.length === 0 && stuck.length === 0) return null;
  const badge = placement === 'badges';
  const health = open.length > 0 && <HealthIssues list={list} open={open} session={session} badge={badge} />;
  const stuckWork = stuck.length > 0 && (
    <StuckWorkLine
      stuck={stuck}
      faults={faults}
      criticalReviewIDs={criticalReviewIDs}
      session={session}
      healthStatus={healthStatus}
      badge={badge}
    />
  );
  if (badge)
    return (
      <div className="mast-notices" role="group" aria-label="Health and stuck work">
        {stuckWork}
        {health}
      </div>
    );
  // Side by side, instance health sits rightmost; stacked, it stays on top.
  const notices = (
    <>
      {health}
      {stuckWork}
    </>
  );
  if (placement === 'menu') return <NoticesMenu keys={noticeKeys(open, stuck)}>{notices}</NoticesMenu>;
  return notices;
}

// The number is every notice in the panel. The fill means one is new to this
// device, and goes once the panel has been opened.
function NoticesMenu({ keys, children }: { keys: string[]; children: ReactNode }) {
  const ref = useHeaderPopover();
  const [seen, setSeen] = useState(readSeenNotices);
  const fresh = keys.some((key) => !seen.includes(key));
  const markSeen = () => {
    if (!ref.current?.open || !fresh) return;
    const next = [...new Set([...readSeenNotices(), ...keys])];
    saveSeenNotices(next);
    setSeen(next);
  };
  // A notice that arrives while the panel is open is seen too.
  useEffect(markSeen);
  return (
    <details
      ref={ref}
      name="header-popover"
      className={`header-menu mobile-notices${fresh ? ' mobile-notices-new' : ''}`}
      onToggle={markSeen}
    >
      <summary className="header-icon-button">
        Notices{' '}
        <span className="count-bubble mobile-notices-count">
          <span>{keys.length > 99 ? '99+' : keys.length}</span>
          <span className="visually-hidden">
            {keys.length === 1 ? ' needs attention' : ' need attention'}
            {fresh ? ', new' : ''}
          </span>
        </span>
      </summary>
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
}: {
  stuck: StuckWork[];
  faults: Map<string, HealthIssue>;
  criticalReviewIDs: ReadonlySet<string>;
  session?: Session;
  healthStatus?: 'all' | 'resolved';
  badge: boolean;
}) {
  const hasItems = stuck.some((work) => work.kind === 'stuck_review_operation' || work.job_id);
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
      </summary>
      <ul>
        {stuck.map((work) =>
          work.kind === 'stuck_review_operation' ? (
            <li key={work.issue_id}>
              {session && work.issue_id ? (
                <strong>
                  {criticalReviewIDs.has(work.issue_id) ? 'Critical: ' : ''}
                  <a
                    href={`${projectHome(session.project)}/health/${encodeURIComponent(work.issue_id)}${healthStatus ? `?status=${healthStatus}` : ''}`}
                  >
                    Review needs attention
                  </a>
                  .
                </strong>
              ) : (
                <strong>{criticalReviewIDs.has(work.issue_id ?? '') ? 'Critical: ' : ''}Review needs attention.</strong>
              )}{' '}
              {work.detail}{' '}
              <span className="health-banner-meta">
                First seen <RelativeTime value={work.since} />.
              </span>
              {work.related_issue_ids?.map((id) => {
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
              {session && (work.job_id || work.pull_number) ? (
                <a
                  href={`${projectHome(session.project)}/${work.job_id ? `jobs/${encodeURIComponent(work.job_id)}` : `reviews/pulls/${work.pull_number}`}`}
                >
                  {work.detail}
                </a>
              ) : (
                work.detail
              )}{' '}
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
    retry: retryOverloaded,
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
    retry: retryOverloaded,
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
    placement === 'bars' && list && healthVisible(list) ? openHealthSummary(openHealthIssues(list)) : '';
  return (
    <>
      {placement === 'bars' && (
        <p className="visually-hidden health-announcement" role="status" aria-live="polite" aria-atomic="true">
          {announcement}
        </p>
      )}
      {shown && <HealthBannerView list={list} session={session} placement={placement} healthStatus={healthStatus} />}
    </>
  );
}
