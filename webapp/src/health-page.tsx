import { useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Link, useParams, useSearchParams } from 'react-router';
import type { HealthIssue, HealthTriage } from './api';
import { ActionNotice, useBrowserAction } from './browser-actions';
import {
  FaultTriage,
  HealthTriageView,
  healthIssueLabel,
  healthQueryKey,
  healthVisible,
  useHealthBannerIssues,
  useHealthIssue,
} from './health-banner';
import { RelativeTime } from './relative-time';
import { ReadState, useWorkspace } from './workspace';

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
    (resolved) => {
      const queryKey = healthQueryKey(session);
      queryClient.setQueryData([...queryKey, 'issue', issue.id], (previous: HealthIssue | undefined) => ({
        ...previous,
        ...resolved,
      }));
      return queryClient.invalidateQueries({ queryKey });
    },
  );
  if (issue.state === 'resolved' && !action.locked) return null;
  const trimmedNote = note.trim();
  const invalidNote = /\p{Cc}/u.test(trimmedNote) || new TextEncoder().encode(trimmedNote).byteLength > 300;
  return (
    <details open={action.locked || undefined}>
      <summary>Resolve</summary>
      <label>
        Note
        <textarea
          rows={2}
          placeholder="What fixed it"
          value={action.retained?.input ?? note}
          onChange={(event) => setNote(event.target.value)}
          disabled={action.locked || action.done}
        />
      </label>
      <button
        type="button"
        className="primary"
        disabled={action.busy || action.done || (!action.locked && (!trimmedNote || invalidNote))}
        onClick={() => void action.run(trimmedNote)}
      >
        {action.busy ? 'Resolving…' : action.locked ? 'Retry exact resolution' : 'Resolve issue'}
      </button>
      {invalidNote && <p role="alert">Use one line of up to 300 bytes.</p>}
      <ActionNotice error={action.error} done={action.done} />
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

function Row({ issue, href, triage }: { issue: HealthIssue; href?: string; triage?: HealthTriage }) {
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
        <IssueDetail issue={issue} direct={!href} triage={triage} />
      </div>
    </li>
  );
}

function HealthList({ open }: { open: HealthIssue[] }) {
  const { home, session } = useWorkspace();
  const [search, setSearch] = useSearchParams();
  const selected = search.get('status');
  const status = selected === 'all' || selected === 'resolved' ? selected : 'open';
  const query = useQuery({
    queryKey: [...healthQueryKey(session), 'recent'],
    queryFn: ({ signal }) => session.api.healthIssues(signal, session.worker?.id, true),
    staleTime: 60000,
    refetchInterval: 120000,
    retry: false,
  });
  const recent = healthVisible(query.data, session.project.id) ? (query.data?.issues ?? []) : [];
  // The bounded all-state read can fill with resolved issues. Keep the open
  // issues from the banner read even when they fall outside that window.
  const byID = new Map([...open, ...recent].map((issue) => [issue.id, issue]));
  const issues = Array.from(byID.values()).filter((issue) => status === 'all' || issue.state === status);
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
        <ReadState error={query.error} loading={query.isPending} empty={issues.length === 0}>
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

function HealthDetail({ id }: { id: string }) {
  const { session } = useWorkspace();
  const query = useHealthIssue(session, id);
  return (
    <section className="panel">
      <ReadState error={query.error} loading={query.isPending} empty={!query.data}>
        <ul className="job-list">{query.data && <Row issue={query.data} triage={query.data.triage} />}</ul>
      </ReadState>
    </section>
  );
}

export function HealthPage() {
  const { home, session } = useWorkspace();
  const { issueId } = useParams();
  const [search] = useSearchParams();
  const visibility = useHealthBannerIssues(session);
  const visible = healthVisible(visibility.data, session.project.id);
  const filter = search.get('status');
  const back = `${home}/health${filter === 'all' || filter === 'resolved' ? `?status=${filter}` : ''}`;
  return (
    <>
      <div className="page-heading tab-heading">
        <h2>{issueId ? <Link to={back}>Health</Link> : 'Health'}</h2>
        <p>Instance health issues: open now and resolved in the last 90 days.</p>
      </div>
      <ReadState error={visibility.error} loading={visibility.isPending} empty={false}>
        {visible ? (
          issueId ? (
            <HealthDetail key={issueId} id={issueId} />
          ) : (
            <HealthList open={visibility.data?.issues ?? []} />
          )
        ) : (
          <p className="empty">Health issues are unavailable in this project.</p>
        )}
      </ReadState>
    </>
  );
}
