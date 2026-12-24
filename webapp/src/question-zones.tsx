import type { ReactNode } from 'react';
import { Link } from 'react-router';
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
export function Message({ name, at, own, children }: { name: string; at: string; own?: boolean; children: ReactNode }) {
  return (
    <div className={`question-message${own ? ' question-own' : ''}`}>
      <p className="question-meta">
        <strong>{name}</strong> <RelativeTime value={at} />
      </p>
      {children}
    </div>
  );
}
