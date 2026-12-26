import type { ReactNode } from 'react';
import { Link } from 'react-router';
import { ApiError } from './api';
import { ActionNotice } from './browser-actions';
import { RelativeTime } from './relative-time';
import './job-questions.css';

/** Which job or PR a card in the inbox is about. */
export function JobBar({
  title,
  href,
  project,
  kind = 'Job',
}: {
  title: string;
  href: string;
  project: string;
  kind?: string;
}) {
  return (
    <div className="question-jobbar">
      <small>{kind}</small>
      <h4>
        <Link to={href}>{title}</Link>
      </h4>
      {project && <small>{project}</small>}
    </div>
  );
}

/** One person's or agent's message, a zone of its own. */
export function Message({
  name,
  at,
  own,
  children,
}: {
  name: ReactNode;
  at: string;
  own?: boolean;
  children: ReactNode;
}) {
  return (
    <div className={`question-message${own ? ' question-own' : ''}`}>
      <p className="question-meta">
        <strong>{name}</strong> <RelativeTime value={at} />
      </p>
      {children}
    </div>
  );
}

/** Why something in the inbox didn't go through, and what to do about it. */
export function QuestionNotice({ error, texts }: { error: unknown; texts?: Record<string, string> }) {
  const refusal = !(error instanceof ApiError)
    ? undefined
    : error.outcomeUnknown
      ? 'The connection dropped, so this may not have gone through. Try again. It can’t go through twice.'
      : texts?.[error.code];
  return refusal ? (
    <p className="notice" role="alert">
      {refusal}
    </p>
  ) : (
    <ActionNotice error={error} />
  );
}
