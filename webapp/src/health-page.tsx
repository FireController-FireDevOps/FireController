import { useEffect, useRef, useState } from 'react';
import { queryOptions, useQuery, useQueryClient } from '@tanstack/react-query';
import { Link, useParams, useSearchParams } from 'react-router';
import { ApiError, type HealthIssue, type HealthIssueList } from './api';
import { ActionNotice, useBrowserAction } from './browser-actions';
import { terminalBrowserSession } from './browser-session';
import {
  healthIssueLabel,
  healthQueryKey,
  healthVisible,
  displayedStuckWorkIssueIDs,
  useHealthBannerIssues,
  useHealthIssue,
} from './health-banner';
import { RelativeTime } from './relative-time';
import { ReadState, useWorkspace, type Session } from './workspace';
import { BackupStatusPanel } from './backup-status-panel';

function handoff(issue: HealthIssue): string {
  return [
    `FireController health issue ${issue.id}: ${healthIssueLabel(issue)} (${issue.severity}), ${issue.state}.`,
    issue.detail,
    `First seen ${issue.first_seen_at}, last seen ${issue.last_seen_at}, ${issue.occurrences} time${issue.occurrences === 1 ? '' : 's'}.`,
    'Read it with health_issue_read, then fix it or report what you found.',
  ].join('\n');
}

function Facts({ issue }: { issue: HealthIssue }) {
  return (
    <p className="item-meta">
      <span>
        First seen <RelativeTime value={issue.first_seen_at} />
      </span>
      <span>
        Last seen <RelativeTime value={issue.last_seen_at} />
      </span>
      <span>{issue.occurrences === 1 ? 'Seen once' : `Seen ${issue.occurrences} times`}</span>
      {issue.notified_at && (
        <span>
          Operator told <RelativeTime value={issue.notified_at} />
        </span>
      )}
      {issue.last_push_at && (
        <span>
          Phone push <RelativeTime value={issue.last_push_at} />
        </span>
      )}
      {issue.reminders > 0 && <span>{issue.reminders === 1 ? '1 reminder' : `${issue.reminders} reminders`}</span>}
    </p>
  );
}

function Handoff({ issue }: { issue: HealthIssue }) {
  const [copyStatus, setCopyStatus] = useState<'copied' | 'failed'>();
  const text = handoff(issue);
  async function copy() {
    try {
      await navigator.clipboard.writeText(text);
      setCopyStatus('copied');
    } catch {
      setCopyStatus('failed');
    }
  }
  return (
    <details>
      <summary>Hand to an agent</summary>
      <pre className="full-text">{text}</pre>
      <button type="button" onClick={() => void copy()}>
        {copyStatus === 'copied' ? 'Copied' : 'Copy'}
      </button>
      {copyStatus === 'failed' && <p role="alert">Select and copy the handoff text.</p>}
    </details>
  );
}

function Resolve({ issue }: { issue: HealthIssue }) {
  const { session } = useWorkspace();
  const worker = session.worker?.id ?? '';
  const queryClient = useQueryClient();
  const [note, setNote] = useState('');
  const action = useBrowserAction<string, HealthIssue>(
    JSON.stringify([worker, 'resolve health issue', issue.id]),
    (note, key, signal) => session.api.resolveHealthIssue(issue.id, note, worker, key, signal),
    async (resolved) => {
      const queryKey = healthQueryKey(session);
      // Stop reads issued before the confirmed write from replacing the
      // corresponding cache rows while the fresh reads are pending.
      await queryClient.cancelQueries({ queryKey });
      if (session.controller.signal.aborted) return;
      queryClient.setQueryData([...queryKey, 'issue', issue.id], (previous?: HealthIssue) =>
        mergeIssueSnapshots(resolved, previous));
      for (const scope of ['banner', 'recent'] as const) {
        queryClient.setQueryData([...queryKey, scope], (previous?: HealthIssueList) =>
          applyConfirmedHealthResolution(previous, session.project.id, resolved, scope === 'banner'));
      }
      await queryClient.invalidateQueries({ queryKey });
    },
  );
  if (issue.state === 'resolved' && !action.locked) return null;
  const trimmedNote = note.trim();
  const invalidNote = /\p{Cc}/u.test(trimmedNote) || new TextEncoder().encode(trimmedNote).byteLength > 300;
  return (
    <details open={action.locked || undefined}>
      <summary>Resolve</summary>
      <form className="browser-action-form health-resolve" onSubmit={(event) => {
        event.preventDefault();
        void action.run(trimmedNote);
      }}>
        <label htmlFor="health-resolution-note">Note</label>
        <textarea
          id="health-resolution-note"
          rows={2}
          placeholder="What fixed it"
          value={action.retained?.input ?? note}
          onChange={(event) => setNote(event.target.value)}
          disabled={action.locked || action.done}
        />
        {invalidNote && <p role="alert">Use one line of up to 300 bytes.</p>}
        <button type="submit" className="primary"
          disabled={action.busy || action.done || (!action.locked && (!trimmedNote || invalidNote))}>
          {action.busy ? 'Resolving…' : action.locked ? 'Retry exact resolution' : 'Resolve issue'}
        </button>
        <ActionNotice error={action.error} done={action.done} />
      </form>
    </details>
  );
}

function IssueDetail({ issue }: { issue: HealthIssue }) {
  const { session } = useWorkspace();
  return (
    <>
      <Handoff issue={issue} />
      {session.api.browserCapabilities.allow_writes && session.worker && <Resolve issue={issue} />}
      {issue.state === 'resolved' && (
        <p className="full-text">
          <strong>Resolved</strong>
          {issue.resolved_at && (
            <>
              {' '}
              <RelativeTime value={issue.resolved_at} />
            </>
          )}
          . {issue.resolution_note}
        </p>
      )}
    </>
  );
}

function Row({ issue, href }: { issue: HealthIssue; href?: string }) {
  const badge =
    issue.state === 'resolved'
      ? 'status-completed'
      : issue.severity === 'critical'
        ? 'status-blocked'
        : 'status-active';
  const text = issue.state === 'resolved' ? 'Resolved' : issue.severity === 'critical' ? 'Critical' : 'Open';
  return (
    <li>
      <div>
        <span className={`badge ${badge}`}>{text}</span>
        {href ? (
          <Link className="job-title" to={href}>
            {healthIssueLabel(issue)}
          </Link>
        ) : (
          <span className="job-title">{healthIssueLabel(issue)}</span>
        )}
        <Facts issue={issue} />
        <p className="full-text">{issue.detail}</p>
        {!href && <IssueDetail issue={issue} />}
      </div>
    </li>
  );
}

function preferIssueSnapshot(candidate: HealthIssue, current: HealthIssue): boolean {
  // An issue ID is never reopened: a later incident has its own ID.
  if (candidate.state !== current.state) return candidate.state === 'resolved';
  // Occurrences advance in the writer even if its wall clock moves backward.
  if (candidate.occurrences !== current.occurrences) return candidate.occurrences > current.occurrences;
  const candidateTime = Date.parse(candidate.last_seen_at);
  const currentTime = Date.parse(current.last_seen_at);
  if (candidateTime > currentTime) return true;
  if (candidateTime < currentTime) return false;
  // Reported warnings can escalate without advancing last_seen_at or occurrences.
  return candidate.severity === current.severity || candidate.severity === 'critical';
}

// These delivery facts advance independently of the issue observation. Neither
// response must have seen all of the deliveries seen by the other response.
function latestDeliveryTime(a?: string, b?: string): string | undefined {
  if (!a || !b) return a || b;
  return Date.parse(a) >= Date.parse(b) ? a : b;
}

function mergeIssueSnapshots(candidate: HealthIssue, current?: HealthIssue): HealthIssue {
  if (!current) return candidate;
  const observation = preferIssueSnapshot(candidate, current) ? candidate : current;
  return {
    ...observation,
    notified_at: latestDeliveryTime(candidate.notified_at, current.notified_at),
    reminders: Math.max(candidate.reminders, current.reminders),
    last_reminder_at: latestDeliveryTime(candidate.last_reminder_at, current.last_reminder_at),
    last_push_at: latestDeliveryTime(candidate.last_push_at, current.last_push_at),
  };
}

export function applyConfirmedHealthResolution(
  list: HealthIssueList | undefined,
  projectID: string,
  resolved: HealthIssue,
  openOnly: boolean,
): HealthIssueList | undefined {
  if (!list || !healthVisible(list, projectID) || resolved.state !== 'resolved') return list;
  const matching = list.issues.find((issue) => issue.id === resolved.id);
  const projectedPrimary = list.stuck_work?.some(work => work.issue_id === resolved.id);
  const projected = projectedPrimary || list.stuck_work?.some(work => work.related_issue_ids?.includes(resolved.id));
  if (!matching && !projected) return list;
  const wasOpen = matching ? matching.state === 'open' : projectedPrimary;
  const wasCritical = matching?.state === 'open' && matching.severity === 'critical';
  const openCount = list.open_count === undefined ? undefined : Math.max(0, list.open_count - 1);
  const criticalCount = list.open_critical_count === undefined ? undefined :
    Math.min(openCount ?? Infinity, Math.max(0, list.open_critical_count - Number(wasCritical)));
  return {
    ...list,
    // A projected primary establishes membership, but not its severity.
    ...(wasOpen && openCount !== undefined ? { open_count: openCount } : {}),
    ...(wasOpen && criticalCount !== undefined ? { open_critical_count: criticalCount } : {}),
    ...(projected ? { stuck_work: list.stuck_work?.filter(work => work.issue_id !== resolved.id).map(work =>
      work.related_issue_ids?.includes(resolved.id)
        ? { ...work, related_issue_ids: work.related_issue_ids.filter(id => id !== resolved.id) }
        : work,
    ) } : {}),
    issues: openOnly
      ? list.issues.filter((issue) => issue.id !== resolved.id)
      : list.issues.map((issue) => issue.id === resolved.id ? mergeIssueSnapshots(resolved, issue) : issue),
  };
}

function useRecentHealthIssues(session: ReturnType<typeof useWorkspace>['session'], enabled: boolean) {
  return useQuery({
    enabled,
    queryKey: [...healthQueryKey(session), 'recent'],
    queryFn: ({ signal }) => session.api.healthIssues(signal, session.worker?.id, true),
    staleTime: 60000,
    refetchInterval: 120000,
    retry: false,
  });
}

function HealthList({ open, displayed }: { open: HealthIssue[]; displayed: ReadonlySet<string> }) {
  const { home, session } = useWorkspace();
  const [search, setSearch] = useSearchParams();
  const selected = search.get('status');
  const status = selected === 'all' || selected === 'resolved' ? selected : 'open';
  const query = useRecentHealthIssues(session, status !== 'open');
  const recent = healthVisible(query.data, session.project.id) ? (query.data?.issues ?? []) : [];
  // The bounded all-state read can fill with resolved issues. Keep the open
  // issues from the banner read even when they fall outside that window.
  const openByID = new Map(open.map((issue) => [issue.id, issue]));
  const byID = new Map(openByID);
  for (const issue of recent) {
    const current = byID.get(issue.id);
    // History may update an existing Open row, but only the banner read
    // supplies Open membership. A retained resolution removes the exact row.
    if (status === 'open' && !current) continue;
    byID.set(issue.id, mergeIssueSnapshots(issue, current));
  }
  const issues = Array.from(byID.values()).filter((issue) => {
    if (status !== 'all' && issue.state !== status) return false;
    // A projected ID alone does not show critical severity in the banner.
    const bannerIssue = openByID.get(issue.id);
    if (issue.severity === 'critical' && (bannerIssue?.state !== 'open' || bannerIssue.severity !== 'critical')) return true;
    // Group only open rows. A completed report remains in the existing history view.
    return issue.state !== 'open' || !displayed.has(issue.id) ||
      (issue.kind !== 'stuck_review_operation' && issue.kind !== 'controller_fault');
  });
  const detailSearch = status === 'open' ? '' : `?status=${status}`;
  return (
    <>
      <div className="filters">
        <label>
          Status
          <select
            aria-label="Issue status"
            value={status === 'all' ? '' : status}
            onChange={(event) => {
              const next = event.target.value;
              setSearch(next === 'open' ? {} : { status: next || 'all' });
            }}
          >
            <option value="open">Open issues</option>
            <option value="">All issues</option>
            <option value="resolved">Resolved</option>
          </select>
        </label>
      </div>
      <section className="panel">
        <ReadState
          error={status === 'open' ? null : query.error}
          loading={status !== 'open' && query.isPending}
          empty={issues.length === 0}
        >
          <ul className="job-list">
            {issues.map((issue) => (
              <Row
                key={issue.id}
                issue={issue}
                href={`${home}/health/${encodeURIComponent(issue.id)}${detailSearch}`}
              />
            ))}
          </ul>
        </ReadState>
      </section>
    </>
  );
}

function isTemporaryHealthReadError(error: unknown): boolean {
  return error instanceof ApiError && !terminalBrowserSession(error) &&
    (error.status >= 500 && error.status < 600 ||
      error.status === 0 && ['connection_failed', 'deadline_exceeded'].includes(error.code));
}

export function healthDetailDisappearanceRefresh() {
  let observedBanner: number | undefined;
  let wasOpen = false;
  let retry = false;
  let queued = false;
  let reading = false;
  let epoch = 0;
  return {
    observe(banner: number | undefined, open: boolean, exactSettled: boolean, cachedOpen = false,
      fetching = false, terminal = false): number | undefined {
      if (terminal) {
        queued = retry = false;
        return undefined;
      }
      if (retry && exactSettled) retry = false;
      const newBanner = banner !== undefined && banner !== observedBanner;
      if (newBanner) {
        observedBanner = banner;
        if (open) {
          queued = retry = false;
          wasOpen = true;
          epoch++;
        } else {
          // A bounded banner can omit a still-open exact row. Confirm
          // it once per later successful revision until it is terminal.
          if (wasOpen || cachedOpen) queued = true;
          wasOpen = false;
        }
      }
      // Never let a read started before the disappearance consume this
      // confirmation. isFetching and finish each wake this same check.
      if (banner === undefined || open || fetching || reading || (!queued && !(newBanner && retry))) return undefined;
      queued = retry = false;
      reading = true;
      return epoch;
    },
    finish(attempt: number, temporary: boolean): boolean {
      reading = false;
      // A newer disappearance remains queued even if this read succeeded.
      if (attempt === epoch) retry = temporary;
      return queued;
    },
  };
}

function HealthDetail({ id, open, bannerRevision }: { id: string; open?: HealthIssue; bannerRevision?: number }) {
  const { session } = useWorkspace();
  const query = useHealthIssue(session, id);
  const refresh = useRef(healthDetailDisappearanceRefresh());
  // A scoped history read may have a newer observation or the terminal
  // receipt before the exact detail or banner refreshes. Observe its cache
  // without enabling the history poll on the detail route.
  const history = useRecentHealthIssues(session, false).data;
  const matching = healthVisible(history, session.project.id)
    ? history?.issues.find((issue) => issue.id === id)
    : undefined;
  const issue = query.data
    ? mergeIssueSnapshots(mergeIssueSnapshots(query.data, open), matching)
    : undefined;
  const terminalIssue = issue?.state === 'resolved';
  const { refetch, isSuccess, isError, isFetching, error } = query;
  const [refreshCheck, setRefreshCheck] = useState(0);
  const observedOpen = Boolean(open);
  const cachedOpen = query.data?.state === 'open';
  useEffect(() => {
    const state = refresh.current;
    const terminal = terminalIssue || (isError && !isTemporaryHealthReadError(error));
    const attempt = state.observe(bannerRevision, observedOpen, isSuccess, cachedOpen, isFetching, terminal);
    if (attempt === undefined) return;
    const finish = (temporary: boolean) => {
      if (state.finish(attempt, temporary)) setRefreshCheck((value) => value + 1);
    };
    // Banner absence is not proof of resolution; the next authorized exact
    // read settles it. A temporary failure waits for a later banner update.
    void refetch({ cancelRefetch: false }).then(
      (result) => finish(isTemporaryHealthReadError(result.error)),
      () => finish(false),
    );
  }, [bannerRevision, cachedOpen, error, isError, isFetching, isSuccess, observedOpen, refetch, refreshCheck, terminalIssue]);
  const stale = Boolean(issue) && isTemporaryHealthReadError(query.error);
  return (
    <section className="panel">
      {stale && <p className="notice" role="status">Could not refresh this issue. Showing the last known details.</p>}
      <ReadState error={stale ? null : query.error} loading={query.isPending} empty={!issue}>
        <ul className="job-list">{issue && <Row issue={issue} />}</ul>
      </ReadState>
    </section>
  );
}

export function backupHealthQueryOptions(session: Session) {
  return queryOptions({
    queryKey: [...healthQueryKey(session), 'backups'],
    queryFn: ({ signal }) => session.api.backupHealth(signal, session.worker?.id),
    staleTime: 60000,
    retry: false,
    refetchInterval: ({ state: { error } }) =>
      error instanceof ApiError && terminalBrowserSession(error) ? false : 120000,
    refetchIntervalInBackground: false,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
  });
}

function BackupHealthSection({ session }: { session: Session }) {
  const query = useQuery(backupHealthQueryOptions(session));
  return <BackupStatusPanel result={query.isSuccess ? query.data : undefined} loading={query.isPending} />;
}

export function HealthPage() {
  const { home, session } = useWorkspace();
  const { issueId } = useParams();
  const [search] = useSearchParams();
  const visibility = useHealthBannerIssues(session);
  const visible = healthVisible(visibility.data, session.project.id);
  const stale = visible && isTemporaryHealthReadError(visibility.error);
  const filter = search.get('status');
  const back = `${home}/health${filter === 'all' || filter === 'resolved' ? `?status=${filter}` : ''}`;
  return (
    <>
      <div className="page-heading tab-heading">
        <h2>{issueId ? <Link to={back}>Health</Link> : 'Health'}</h2>
        <p>Instance health issues: open now and resolved in the last 90 days.</p>
      </div>
      <ReadState error={stale ? null : visibility.error} loading={visibility.isPending} empty={false}>
        {visible ? (
          issueId ? (
            <HealthDetail
              key={JSON.stringify([...healthQueryKey(session), issueId])}
              id={issueId}
              open={visibility.data?.issues.find((issue) => issue.id === issueId)}
              bannerRevision={visibility.isSuccess ? visibility.dataUpdatedAt : undefined}
            />
          ) : (
            <>
              {visibility.isSuccess && <BackupHealthSection session={session} />}
              <HealthList open={visibility.data?.issues ?? []} displayed={displayedStuckWorkIssueIDs(visibility.data)} />
            </>
          )
        ) : (
          <p className="empty">Health issues are unavailable in this project.</p>
        )}
      </ReadState>
    </>
  );
}
