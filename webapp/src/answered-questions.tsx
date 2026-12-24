import { useEffect, useRef, useState } from 'react';
import { JobBar } from './question-zones';
import { WorkerLink } from './record-names';
import { RelativeTime } from './relative-time';
import type { JobQuestion, QuestionReceipt } from './types';

export type Answered<Q extends JobQuestion> = {
  question: Q;
  receipt: QuestionReceipt;
  answer: string;
  at: string;
  /** Where the question stood in its list, so nothing on the page moves. */
  index: number;
};

/** The questions waiting for the user, with each answered one still where it stood. */
export function withAnswered<Q extends JobQuestion>(waiting: Q[], sent: Answered<Q>[]): (Q | Answered<Q>)[] {
  // The agent can ask again on the same question, which then needs an answer.
  const kept = sent.filter(
    (item) =>
      !waiting.some((question) => question.id === item.question.id && question.revision > item.receipt.revision),
  );
  const rows: (Q | Answered<Q>)[] = waiting.filter(
    (question) => !kept.some((item) => item.question.id === question.id),
  );
  for (const item of [...kept].sort((a, b) => a.index - b.index)) rows.splice(item.index, 0, item);
  return rows;
}

/** Keeps each answered question where it was, as a confirmation, until the page is left. */
export function useAnswered<Q extends JobQuestion>(waiting: Q[]) {
  const [sent, setSent] = useState<Answered<Q>[]>([]);
  const rows = withAnswered(waiting, sent);
  return {
    rows,
    has: (id: string) => rows.some((row) => isAnswered(row) && row.question.id === id),
    answered: (receipt: QuestionReceipt, question: Q, answer: string) => {
      const index = rows.findIndex((row) => (isAnswered(row) ? row.question.id : row.id) === question.id);
      const item = { question, receipt, answer, at: new Date().toISOString(), index: Math.max(0, index) };
      setSent((items) => [...items.filter((old) => old.question.id !== question.id), item]);
    },
  };
}
export const isAnswered = <Q extends JobQuestion>(row: Q | Answered<Q>): row is Answered<Q> => 'receipt' in row;

/** What was asked, what the user answered and who got it. */
export function AnswerSent<Q extends JobQuestion>({
  item: { question, receipt, answer, at },
  project,
  job,
  later,
}: {
  item: Answered<Q>;
  /** The question's project when it isn't the open one. */
  project?: string;
  job?: { title: string; href: string; project: string };
  /** Where the question is once this confirmation has gone. */
  later: string;
}) {
  const card = useRef<HTMLElement>(null);
  // The button that was pressed is gone, so keyboard and screen readers carry on here.
  useEffect(() => card.current?.focus({ preventScroll: true }), []);
  const delivered = receipt.outcome === 'delivered';
  const holder = receipt.sent_to ?? question.worker_name;
  const label = delivered ? `Sent to ${holder}` : 'Saved for whoever takes this job next';
  return (
    <article ref={card} id={question.id} className="question-card question-sent" tabIndex={-1} aria-label={label}>
      <p className="question-strip question-done">
        <span>
          <span aria-hidden="true">✓ </span>
          {delivered ? (
            <>
              Sent to{' '}
              <WorkerLink id={receipt.sent_to_worker_id ?? question.worker_id} name={holder} project={project} />
            </>
          ) : (
            label
          )}
        </span>{' '}
        <span className="question-when">
          <RelativeTime value={at} />
        </span>
      </p>
      {job && <JobBar {...job} />}
      <div className="question-message">
        <p className="question-meta">
          <WorkerLink id={question.worker_id} name={question.worker_name} project={project} /> asked
        </p>
        <p className="question-text">{question.question}</p>
      </div>
      <div className="question-message question-own">
        <p className="question-meta">You answered</p>
        <p className="question-text">{answer}</p>
      </div>
      <p className="question-meta question-foot">You’ll find it again under “{later}”.</p>
    </article>
  );
}
