import { useLayoutEffect, useRef, useState } from 'react';
import { QuestionConversation } from './question-conversation';
import { useWorkspace } from './workspace';
import { JobBar } from './question-zones';
import { WorkerLink } from './record-names';
import { RelativeTime } from './relative-time';
import type { JobFile, JobQuestion, QuestionReceipt } from './types';

export type Answered<Q extends JobQuestion> = {
  question: Q;
  receipt: QuestionReceipt;
  answer: string;
  at: string;
  /** Where the question stood in its list, so nothing on the page moves. */
  index: number;
  previousTop?: number;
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
export function useAnswered<Q extends JobQuestion>(waiting: Q[], current: JobQuestion[] = waiting) {
  const [sent, setSent] = useState<Answered<Q>[]>([]);
  // A later revision can be in a different section (for example, an accepted typed reply).
  const rows = withAnswered(
    waiting,
    sent.filter((item) => !current.some((q) => q.id === item.question.id && q.revision > item.receipt.revision)),
  );
  return {
    rows,
    has: (id: string) => rows.some((row) => isAnswered(row) && row.question.id === id),
    answered: (receipt: QuestionReceipt, question: Q, answer: string) => {
      const index = rows.findIndex((row) => (isAnswered(row) ? row.question.id : row.id) === question.id);
      const box = document.getElementById(question.id)?.getBoundingClientRect();
      const previousTop = box && box.bottom > 0 && box.top < window.innerHeight ? box.top : undefined;
      const item = { question, receipt, answer, previousTop, at: new Date().toISOString(), index: Math.max(0, index) };
      setSent((items) => [...items.filter((old) => old.question.id !== question.id), item]);
    },
  };
}
export const isAnswered = <Q extends JobQuestion>(row: Q | Answered<Q>): row is Answered<Q> => 'receipt' in row;

/** What was asked, what the user answered and who got it. */
export function AnswerSent<Q extends JobQuestion>({
  item: { question, receipt, answer, at, previousTop },
  project,
  job,
  later,
  files,
  me,
}: {
  item: Answered<Q>;
  /** The question's project when it isn't the open one. */
  project?: string;
  job?: { title: string; href: string; project: string };
  /** Where the question is once this confirmation has gone. */
  later: string;
  files?: JobFile[];
  me?: string;
}) {
  const card = useRef<HTMLElement>(null);
  // The button that was pressed is gone, so keyboard and screen readers carry on here.
  useLayoutEffect(() => {
    const node = card.current;
    if (!node) return;
    node.focus({ preventScroll: true });
    if (previousTop === undefined) return;
    // When previews fold, the browser can anchor to the next question instead.
    // Keep this card in place unless the new reply would hide under the mast.
    const reply = node.querySelector('.question-thread > :last-child');
    if (!reply) return;
    const edge = (document.querySelector('.mast')?.getBoundingClientRect().bottom ?? 0) + 12;
    const delta = Math.min(node.getBoundingClientRect().top - previousTop, reply.getBoundingClientRect().top - edge);
    if (Math.abs(delta) > 1) window.scrollBy({ top: delta, behavior: 'instant' });
  }, [previousTop]);
  const { session } = useWorkspace();
  const picked = receipt.state === 'answered';
  const turn = picked ? 'Answered' : 'Waiting for the agent';
  const delivered = receipt.outcome === 'delivered';
  const holder = receipt.sent_to ?? question.worker_name;
  const label = delivered ? `Sent to ${holder}` : 'Saved for whoever takes this job next';
  return (
    <article
      ref={card}
      id={question.id}
      className="question-card question-sent"
      tabIndex={-1}
      aria-label={`${turn}. ${picked ? 'You answered' : 'You wrote'}: ${answer}. ${label}`}
    >
      <p className="question-strip question-confirmed">
        <span>{turn}</span>
        <span className="question-when">
          <RelativeTime value={at} />
        </span>
      </p>
      {job && <JobBar {...job} />}
      <QuestionConversation
        question={question}
        me={me}
        files={files}
        projectId={project ?? session.project.id}
        sent={{ answer, picked, at }}
      />
      <p className="question-meta question-foot">
        <span>
          {delivered ? (
            <>
              Sent to{' '}
              <WorkerLink id={receipt.sent_to_worker_id ?? question.worker_id} name={holder} project={project} />
            </>
          ) : (
            label
          )}
        </span>
        <span>You’ll find it again under “{later}”.</span>
      </p>
    </article>
  );
}
