import { FormButtons } from './form-actions';
import { useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Link, useParams, useSearchParams } from 'react-router';
import { ApiError, type HealthIssue, type HealthIssueDetail, type HealthIssueList, type HealthTriage } from './api';
import { terminalBrowserSession } from './browser-session';
import { ActionNotice, useBrowserAction } from './browser-actions';
import {
  FaultTriage,
  HealthTriageView,
  healthIssueLabel,
  healthQueryKey,
  healthVisible,
  isIndependentHealthIssue,
  groupedReviewIssueIDs,
  useHealthBannerIssues,
  useHealthIssue,
} from './health-banner';
import { HealthBoard } from './health-board';
import { PhoneAlertsPanel } from './phone-alerts';
import { RelativeTime } from './relative-time';
import { LoadMore, usePages } from './paged-read';
import { ReadState, signalFor, useWorkspace } from './workspace';
import { refreshEvery, retryOverloaded } from './read-retry';

function handoff(issue: HealthIssue): string {
  return [
    `FireController health issue ${issue.id}: ${healthIssueLabel(issue)} (${issue.severity}), ${issue.state}.`,
    issue.detail,
    `First seen ${issue.first_seen_at}, last seen ${issue.last_seen_at}, ${issue.occurrences} time${issue.occurrences === 1 ? '' : 's'}.`,
    'Read it with health_issue_read, then fix it or report what you found.',
  ].join('\n');
}

/** When an issue was seen; its own page adds the notices and reminders. */
function Facts({ issue, notices = false }: { issue: HealthIssue; notices?: boolean }) {
  return (
    <p className="item-meta">
      <span>
        First seen <RelativeTime value={issue.first_seen_at} />
      </span>
      <span>
        Last seen <RelativeTime value={issue.last_seen_at} />
      </span>
      <span>{issue.occurrences === 1 ? 'Seen once' : `Seen ${issue.occurrences} times`}</span>
      {notices && issue.notified_at && (
        <span>
          Opening notice recorded <RelativeTime value={issue.notified_at} />
        </span>
      )}
      {notices && issue.last_push_at && (
        <span>
          Phone push <RelativeTime value={issue.last_push_at} />
        </span>
      )}
      {notices && issue.reminders > 0 && (
        <span>{issue.reminders === 1 ? '1 reminder' : `${issue.reminders} reminders`}</span>
      )}
      {notices && issue.reminders > 0 && issue.last_reminder_at && (
        <span>
          Latest reminder recorded <RelativeTime value={issue.last_reminder_at} />
        </span>
      )}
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
      await queryClient.cancelQueries({ queryKey });
      if (session.controller.signal.aborted) return;
      queryClient.setQueryData([...queryKey, 'issue', issue.id], (previous?: HealthIssueDetail) => ({
        ...previous,
        ...mergeIssueSnapshots(resolved, previous),
      }));
      for (const scope of ['banner', 'base', 'recent'] as const) {
        queryClient.setQueryData([...queryKey, scope], (list?: HealthIssueList) =>
          applyConfirmedHealthResolution(list, resolved, scope !== 'recent'),
        );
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
      <label className="health-note">
        Note
        <textarea
          rows={2}
          placeholder="What fixed it"
          value={action.retained?.input ?? note}
          onChange={(event) => {
            action.clearNotice();
            setNote(event.target.value);
          }}
          disabled={action.locked || action.done}
        />
      </label>
      <FormButtons
        reason={
          !action.locked &&
          !action.done &&
          (invalidNote ? 'Use one line of up to 300 bytes.' : !trimmedNote && 'Say what fixed it first.')
        }
        notice={<ActionNotice action={action} error={action.error} done={action.done} />}
      >
        <button
          type="button"
          className="primary"
          disabled={action.locked || action.done || !trimmedNote || invalidNote}
          onClick={() => void action.run(trimmedNote)}
        >
          {action.busy ? 'Resolving…' : 'Resolve issue'}
        </button>
      </FormButtons>
    </details>
  );
}

function IssueDetail({ issue, direct, triage }: { issue: HealthIssue; direct: boolean; triage?: HealthTriage }) {
  const { session } = useWorkspace();
  return (
    <>
      {issue.kind === 'controller_fault' &&
        (direct ? (
          triage && (
            <details>
              <summary>Triage</summary>
              <HealthTriageView triage={triage} />
            </details>
          )
        ) : (
          <FaultTriage session={session} id={issue.id} />
        ))}
      <Handoff issue={issue} />
      {session.api.browserCapabilities.allow_writes && <Resolve issue={issue} />}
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

const issueWord = (issue: HealthIssue) =>
  issue.state === 'resolved' ? 'Resolved' : issue.severity === 'critical' ? 'Critical' : 'Warning';

/** The issue's own page. */
function Row({ issue, triage }: { issue: HealthIssue; triage?: HealthTriage }) {
  const badge =
    issue.state === 'resolved'
      ? 'status-completed'
      : issue.severity === 'critical'
        ? 'status-blocked'
        : 'status-active';
  return (
    <li>
      <div>
        <span className={`badge ${badge}`}>{issueWord(issue)}</span>
        <span className="job-title">{healthIssueLabel(issue)}</span>
        <Facts issue={issue} notices />
        <p className="full-text">{issue.detail}</p>
        <IssueDetail issue={issue} direct triage={triage} />
      </div>
    </li>
  );
}

/** One line in the list, which opens to what can be done about it. */
function IssueRow({ issue, href }: { issue: HealthIssue; href: string }) {
  const word = issueWord(issue);
  return (
    <li>
      <details className={`health-issue issue-${word.toLowerCase()}`}>
        <summary>
          <span className="health-pill">{word}</span>
          <span className="health-what">
            <strong>{healthIssueLabel(issue)}</strong>
            <span>{issue.detail}</span>
          </span>
          <span className="health-when">
            <RelativeTime value={issue.last_seen_at} label="Last seen" />
          </span>
          <svg viewBox="0 0 12 12" aria-hidden="true">
            <path d="M2 4l4 4 4-4" />
          </svg>
        </summary>
        <div className="health-more">
          <Facts issue={issue} />
          <IssueDetail issue={issue} direct={false} />
          <Link to={href}>Open this issue ↗</Link>
        </div>
      </details>
    </li>
  );
}

function latestDeliveryTime(a?: string, b?: string): string | undefined {
  if (!a || !b) return a || b;
  return Date.parse(a) >= Date.parse(b) ? a : b;
}

function mergeIssueSnapshots(candidate: HealthIssue, current?: HealthIssue): HealthIssue {
  if (!current || candidate.id !== current.id) return candidate;
  const candidateTime = Date.parse(candidate.last_seen_at);
  const currentTime = Date.parse(current.last_seen_at);
  // An issue ID is never reopened; later incidents receive new IDs.
  let preferred = candidate.severity === current.severity || candidate.severity === 'critical';
  if (candidate.state !== current.state) preferred = candidate.state === 'resolved';
  else if (candidateTime > currentTime || candidateTime < currentTime) preferred = candidateTime > currentTime;
  else if (candidate.occurrences !== current.occurrences) preferred = candidate.occurrences > current.occurrences;
  return {
    ...(preferred ? candidate : current),
    notified_at: latestDeliveryTime(candidate.notified_at, current.notified_at),
    reminders: Math.max(candidate.reminders, current.reminders),
    last_reminder_at: latestDeliveryTime(candidate.last_reminder_at, current.last_reminder_at),
    last_push_at: latestDeliveryTime(candidate.last_push_at, current.last_push_at),
  };
}

export function applyConfirmedHealthResolution(
  list: HealthIssueList | undefined,
  resolved: HealthIssue,
  openOnly: boolean,
): HealthIssueList | undefined {
  if (
    !list ||
    !healthVisible(list) ||
    resolved.state !== 'resolved' ||
    !list.issues.some((issue) => issue.id === resolved.id)
  )
    return list;
  return {
    ...list,
    issues: openOnly
      ? list.issues.filter((issue) => issue.id !== resolved.id)
      : list.issues.map((issue) => (issue.id === resolved.id ? mergeIssueSnapshots(resolved, issue) : issue)),
  };
}

function useRecentHealthIssues(session: ReturnType<typeof useWorkspace>['session'], enabled: boolean) {
  return useQuery({
    enabled,
    queryKey: [...healthQueryKey(session), 'recent'],
    queryFn: ({ signal }) => session.api.healthIssues(signal, session.worker?.id, true),
    staleTime: 60000,
    refetchInterval: refreshEvery(120000),
    retry: retryOverloaded,
  });
}

/** One browsed page, without rows the reader may not see. */
export function healthBrowsePage(list: HealthIssueList) {
  const shown = healthVisible(list);
  return {
    items: shown ? list.issues : [],
    has_more: Boolean(shown && list.page?.has_more),
    cursor: list.page?.next_cursor,
    browsable: shown,
  };
}

export function HealthBrowsePanel({ related, detailSearch }: { related: Set<string>; detailSearch: string }) {
  const { home, session } = useWorkspace();
  const [all, setAll] = useState(false);
  // Separate from the banner/recent keys: browsing does not poll or share a cursor with them.
  const browseKey = [...healthQueryKey(session), 'browse', all];
  const query = usePages({
    queryKey: browseKey,
    read: async (cursor, signal) =>
      healthBrowsePage(
        await session.api.healthIssuesPage({ all, limit: 25, cursor }, signalFor(session, signal), session.worker?.id),
      ),
    staleTime: Infinity,
    refetchOnWindowFocus: false,
    retry: retryOverloaded,
  });
  // More may follow even when the ordinary display filter hides every loaded row.
  const issues = (query.data?.items ?? []).filter((issue) => isIndependentHealthIssue(issue, related));
  return (
    <section className="panel" aria-label="Paged issue browser">
      <label className="health-browse-status">
        Browse status
        <select value={all ? 'all' : 'open'} onChange={(event) => setAll(event.target.value === 'all')}>
          <option value="open">Open issues</option>
          <option value="all">All issues</option>
        </select>
      </label>
      <ReadState read={query} error={query.error} loading={query.isPending} empty={false}>
        {!query.data || query.data.browsable ? (
          issues.length === 0 ? (
            <p className="empty">{all ? 'No health issues.' : 'No open issues.'}</p>
          ) : (
            <ul className="job-list">
              {issues.map((issue) => (
                <li key={issue.id}>
                  <div>
                    <Link className="job-title" to={`${home}/health/${encodeURIComponent(issue.id)}${detailSearch}`}>
                      {healthIssueLabel(issue)}
                    </Link>
                    <span className="badge neutral">{issue.state === 'resolved' ? 'Resolved' : 'Open'}</span>
                    <Facts issue={issue} />
                  </div>
                </li>
              ))}
            </ul>
          )
        ) : (
          <p className="empty">Paged browsing is unavailable for this connection. The regular list is unchanged.</p>
        )}
      </ReadState>

      <LoadMore read={query} label="health issues" />
    </section>
  );
}

function HealthList({ open, related }: { open: HealthIssue[]; related: Set<string> }) {
  const { home, session } = useWorkspace();
  const [search, setSearch] = useSearchParams();
  const [browse, setBrowse] = useState(false);
  const selected = search.get('status');
  const status = selected === 'all' || selected === 'resolved' ? selected : 'open';
  const query = useRecentHealthIssues(session, status !== 'open');
  const recent = healthVisible(query.data) ? (query.data?.issues ?? []) : [];
  // History can change a matching Open row, but cannot add Open membership.
  const byID = new Map(open.map((issue) => [issue.id, issue]));
  for (const issue of recent) {
    const current = byID.get(issue.id);
    if (status === 'open' && !current) continue;
    byID.set(issue.id, mergeIssueSnapshots(issue, current));
  }
  const independent = Array.from(byID.values()).filter((issue) => isIndependentHealthIssue(issue, related));
  const detailSearch = status === 'open' ? '' : `?status=${status}`;
  const href = (issue: HealthIssue) => `${home}/health/${encodeURIComponent(issue.id)}${detailSearch}`;
  return (
    <>
      <HealthBoard
        own={{
          open: independent.filter((issue) => issue.state === 'open'),
          listed: independent.filter((issue) => status === 'all' || issue.state === status),
          status,
          loading: status !== 'open' && query.isPending,
          error: status === 'open' ? null : query.error,
          read: query,
          href,
          row: (issue) => <IssueRow key={issue.id} issue={issue} href={href(issue)} />,
          picker: (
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
          ),
        }}
      />
      <button
        type="button"
        className="health-browse"
        aria-expanded={browse}
        onClick={() => setBrowse((shown) => !shown)}
      >
        {browse ? 'Close paged browser' : 'Browse more health issues'}
      </button>
      {browse && <HealthBrowsePanel related={related} detailSearch={detailSearch} />}
    </>
  );
}

function isTemporaryHealthReadError(error: unknown): boolean {
  return (
    error instanceof ApiError &&
    !terminalBrowserSession(error) &&
    ((error.status >= 500 && error.status < 600) ||
      (error.status === 0 && ['connection_failed', 'deadline_exceeded'].includes(error.code)))
  );
}

function HealthDetail({ id, open }: { id: string; open?: HealthIssue }) {
  const { session } = useWorkspace();
  const query = useHealthIssue(session, id);
  const history = useRecentHealthIssues(session, false).data;
  const matching = healthVisible(history) ? history?.issues.find((issue) => issue.id === id) : undefined;
  const issue = query.data ? mergeIssueSnapshots(mergeIssueSnapshots(query.data, open), matching) : undefined;
  const stale = Boolean(issue) && isTemporaryHealthReadError(query.error);
  return (
    <section className="panel">
      {stale && (
        <p className="notice" role="status">
          Could not refresh this issue. Showing the last known details.
        </p>
      )}
      <ReadState
        error={stale ? null : query.error}
        loading={query.isPending}
        empty={!issue && 'This issue can’t be shown.'}
      >
        <ul className="job-list">{issue && <Row issue={issue} triage={query.data?.triage} />}</ul>
      </ReadState>
    </section>
  );
}

export function HealthPage() {
  const { home, session } = useWorkspace();
  const { issueId } = useParams();
  const [search] = useSearchParams();
  const visibility = useQuery({
    queryKey: [...healthQueryKey(session), 'base'],
    queryFn: ({ signal }) => session.api.healthIssues(signal, session.worker?.id, false, false),
    staleTime: 60000,
    refetchInterval: refreshEvery(120000),
    retry: retryOverloaded,
  });
  const decoration = useHealthBannerIssues(session);
  const visible = healthVisible(visibility.data);
  const stale = visible && isTemporaryHealthReadError(visibility.error);
  const filter = search.get('status');
  const back = `${home}/health${filter === 'all' || filter === 'resolved' ? `?status=${filter}` : ''}`;
  return (
    <>
      <div className="page-heading tab-heading">
        <h2>{issueId ? <Link to={back}>Health</Link> : 'Health'}</h2>
        <p>FireController and the computers its agents run on.</p>
      </div>
      {stale && (
        <p className="notice" role="status">
          Could not refresh health issues. Showing the last known list.
        </p>
      )}
      <ReadState error={stale ? null : visibility.error} loading={visibility.isPending} empty={false}>
        {visible ? (
          issueId ? (
            <HealthDetail
              key={issueId}
              id={issueId}
              open={visibility.data?.issues.find((issue) => issue.id === issueId)}
            />
          ) : (
            <>
              {decoration.isError && (
                <p className="notice" role="status">
                  Stuck Work is unavailable. Other health issues are still available.
                </p>
              )}
              <HealthList
                open={visibility.data?.issues ?? []}
                related={groupedReviewIssueIDs(
                  !decoration.isError && healthVisible(decoration.data) ? decoration.data?.stuck_work : undefined,
                )}
              />
              <PhoneAlertsPanel />
            </>
          )
        ) : (
          <>
            <p className="empty">Health issues are unavailable in this project.</p>
            {!issueId && <HealthBoard />}
          </>
        )}
      </ReadState>
      {/* The computers are a separate read, so they stay when this one fails. */}
      {!issueId && !stale && visibility.isError && <HealthBoard />}
    </>
  );
}
