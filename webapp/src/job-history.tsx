import type { ReactNode } from 'react';
import { dropReasons } from './job-finish';
import { EditorialMarkdown } from './editorial-markdown';
import { WorkerName } from './record-names';
import { RelativeTime } from './relative-time';
import type { JobLogEntry } from './types';
import './job-finish.css';

const statuses: Record<string, string> = {
  active: 'started it',
  blocked: 'marked it blocked',
  parked: 'parked it',
  completed: 'finished it',
};

const checkedBy = (entry: JobLogEntry, who: ReactNode) => (
  <>
    Checked by {who}
    {entry.detail === 'same_worker' && ', the same agent name that built it'}
  </>
);

function headline(entry: JobLogEntry, who: ReactNode): ReactNode {
  switch (entry.kind) {
    case 'created':
      return 'Job created';
    case 'update':
      return <>{who} wrote an update</>;
    case 'status':
      return (
        <>
          {who} {statuses[entry.body] ?? `set it to ${entry.body}`}
        </>
      );
    case 'assigned':
      return entry.detail ? (
        <>
          {who} gave it to <WorkerName id={entry.detail} />
        </>
      ) : (
        <>{who} took it off its agent</>
      );
    case 'wait_added':
      return <>{who} said what it waits for</>;
    case 'wait_cleared':
      return 'A wait ended';
    case 'done_when':
      return <>{who} wrote “Done when”</>;
    case 'check_needed':
      return <>{who} asked for a check before it can finish</>;
    case 'check_dropped':
      return <>{who} switched the check off</>;
    case 'dropped':
      return (
        <>
          {who} dropped it: {dropReasons[entry.detail as keyof typeof dropReasons] ?? entry.detail}
        </>
      );
    case 'result':
      return <>{who} recorded the result</>;
    case 'check_matches':
      return <>{checkedBy(entry, who)}: it matches “Done when”</>;
    case 'check_differs':
      return <>{checkedBy(entry, who)}: it doesn’t match “Done when” yet</>;
    case 'approved':
      return entry.body ? <>{who} recorded approved work</> : 'No approved work left';
    case 'question':
      return <>{who} asked a question</>;
    case 'answer':
    case 'question_reply':
      return <>{who} replied</>;
    case 'question_withdrawn':
      return <>{who} withdrew a question</>;
    case 'quiet':
      return <>It went quiet, so FireController asked {who}</>;
    case 'unreachable':
      return <>It went quiet, and FireController couldn’t reach {who}</>;
    case 'no_answer':
      return <>No answer from {who}</>;
    default:
      return <>{who} changed it</>;
  }
}

/** Kinds whose text the headline already says, or that have none. */
const headlineOnly = new Set(['status', 'assigned']);
/** Kinds whose detail is a marker, not words. */
const markedDetail = new Set(['created', 'dropped', 'check_matches', 'check_differs']);
const detailLabels: Record<string, string> = {
  update: 'Next',
  result: 'How it was checked',
  question: 'Waits for the answer',
  wait_cleared: 'Outcome',
  answer: 'Question',
  question_reply: 'Question',
  question_withdrawn: 'Question',
};

export function JobHistoryEntry({ entry }: { entry: JobLogEntry }) {
  const who = entry.user_name || (entry.worker_id ? <WorkerName id={entry.worker_id} /> : 'Someone');
  const words = !headlineOnly.has(entry.kind);
  return (
    <li>
      <p className="job-history-head">
        <strong>{headline(entry, who)}</strong>{' '}
        <span className="question-meta">
          <RelativeTime value={entry.created_at} />
        </span>
      </p>
      {words && entry.body && <EditorialMarkdown>{entry.body}</EditorialMarkdown>}
      {entry.kind === 'created' && entry.detail && (
        <p className="question-meta">Earlier status changes aren’t shown.</p>
      )}
      {words && entry.detail && !markedDetail.has(entry.kind) && (
        <div className="job-history-detail">
          <strong>{detailLabels[entry.kind] ?? 'More'}</strong>
          <EditorialMarkdown>{entry.detail}</EditorialMarkdown>
        </div>
      )}
      {entry.evidence.length > 0 && (
        <ul className="job-history-evidence">
          {entry.evidence.map((reference, index) => (
            <li key={index}>{reference}</li>
          ))}
        </ul>
      )}
      {entry.truncated && <p className="question-meta">Shortened here.</p>}
    </li>
  );
}
