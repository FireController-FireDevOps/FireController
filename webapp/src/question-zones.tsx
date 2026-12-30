import type { ReactNode } from 'react';
import { Link } from 'react-router';
import { ApiError } from './api';
import { ActionNotice, type ActionRecovery } from './browser-actions';
import { RelativeTime } from './relative-time';
import type { MyQuestion } from './types';
import './job-questions.css';

/** A question's job, for its JobBar. The project is named only when it isn't the open one. */
export const questionJob = (question: MyQuestion, openProject: string) => ({
  title: question.job_title,
  href: `/projects/${encodeURIComponent(question.project_handle)}/jobs/${encodeURIComponent(question.job_id)}`,
  project: question.project_id === openProject ? '' : question.project_name,
});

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
export function QuestionNotice({ action, texts }: { action: ActionRecovery; texts?: Record<string, string> }) {
  const { error } = action;
  const refusal = !action.locked && error instanceof ApiError && texts?.[error.code];
  return refusal ? (
    <p className="notice" role="alert">
      {refusal}
    </p>
  ) : (
    <ActionNotice action={action} error={error} />
  );
}
