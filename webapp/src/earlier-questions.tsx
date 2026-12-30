import { useState, type ReactNode } from 'react';
import { useInfiniteQuery } from '@tanstack/react-query';
import { QuestionConversation } from './question-conversation';
import { JobBar, questionJob } from './question-zones';
import { WorkerLink } from './record-names';
import { RelativeTime } from './relative-time';
import type { JobFile, MyQuestion } from './types';
import { ReadState, signalFor, useWorkspace } from './workspace';

/** Each person's last answer. The question may have gone to someone else after the first. */
function lastAnswers(question: MyQuestion) {
  const answers = question.replies.filter((reply) => reply.writer === 'user');
  return answers.filter((reply, index) => !answers.slice(index + 1).some((later) => later.user_id === reply.user_id));
}

/** A settled question in short: what was asked, what the agent recommended and what was answered. */
function EarlierQuestion({ question, files, me }: { question: MyQuestion; files?: JobFile[]; me?: string }) {
  const { session } = useWorkspace();
  const [open, setOpen] = useState(false);
  const other = question.project_id === session.project.id ? undefined : question.project_id;
  const answers = lastAnswers(question);
  return (
    <article id={question.id} className="question-card" aria-label={question.question}>
      <p className="question-strip question-done">
        <span>{question.state === 'withdrawn' ? 'Withdrawn' : 'Answered'}</span>
        <span className="question-when">
          <RelativeTime value={question.updated_at} />
        </span>
      </p>
      <JobBar {...questionJob(question, session.project.id)} />
      <div className="question-message">
        <p className="question-text">{question.question}</p>
        <dl className="question-outcome">
          {question.recommended && (
            <div>
              <dt>Agent recommended</dt>
              <dd>{question.recommended}</dd>
            </div>
          )}
          {answers.map((reply) => (
            <div key={reply.user_id}>
              <dt>{me && me === reply.user_id ? 'You' : reply.name} answered</dt>
              <dd>
                <strong>{reply.body}</strong>
                {reply.body === question.recommended && <span className="question-agreed">As recommended</span>}
              </dd>
            </div>
          ))}
          {question.withdraw_reason && (
            <div>
              <dt>Why it was withdrawn</dt>
              <dd>{question.withdraw_reason}</dd>
            </div>
          )}
        </dl>
      </div>
      <details className="question-whole-conversation" onToggle={(event) => setOpen(event.currentTarget.open)}>
        <summary>Whole conversation</summary>
        {open && (
          <>
            <QuestionConversation question={question} files={files} projectId={question.project_id} me={me} />
            <p className="question-meta">
              <WorkerLink id={question.worker_id} name={question.worker_name} project={other} />
            </p>
          </>
        )}
      </details>
    </article>
  );
}

/**
 * The person's settled questions, folded away. Opening it reads them a page at a
 * time, back to the first. Until that arrives it shows the newest, which the
 * inbox already has.
 */
export function EarlierQuestions({
  title,
  closed,
  files,
  me,
  forced,
  elsewhere,
  unconfirmed,
}: {
  title: string;
  closed: MyQuestion[];
  files?: JobFile[];
  me?: string;
  /** Something in it needs to be seen. */
  forced: boolean;
  /** Questions this page still shows higher up. */
  elsewhere: (id: string) => boolean;
  /** The card for an answer whose result is unknown, which can be tried again. */
  unconfirmed: (question: MyQuestion, files?: JobFile[]) => ReactNode;
}) {
  const { session, key } = useWorkspace();
  const [open, setOpen] = useState(forced);
  const history = useInfiniteQuery({
    queryKey: [...key, 'my-questions', 'history'],
    enabled: open,
    initialPageParam: undefined as string | undefined,
    queryFn: ({ pageParam, signal }) => session.api.myQuestionHistory(pageParam, signalFor(session, signal)),
    getNextPageParam: (page) => (page.has_more ? page.cursor : undefined),
    staleTime: 60_000,
  });
  // A page that failed is read again on its own, not everything before it.
  const again = () => (history.isFetchNextPageError ? history.fetchNextPage() : history.refetch());
  const pages = history.data?.pages;
  const shown = new Map((pages ? pages.flatMap((page) => page.items) : closed).map((item) => [item.id, item]));
  const attached = pages ? pages.flatMap((page) => page.files ?? []) : files;
  const rows = [...shown.values()].filter((item) => !elsewhere(item.id));
  if (!closed.length) return null;
  return (
    <details open={forced || undefined} onToggle={(event) => setOpen(event.currentTarget.open)}>
      <summary>{title}</summary>
      <section className="question-section" aria-label={title}>
        {rows.map(
          (item) =>
            unconfirmed(item, attached) || <EarlierQuestion key={item.id} question={item} files={attached} me={me} />,
        )}
        <ReadState read={{ ...history, refetch: again }} error={history.error} loading={false} empty={false}>
          {history.hasNextPage && (
            <div>
              <button type="button" disabled={history.isFetching} onClick={() => void history.fetchNextPage()}>
                {history.isFetchingNextPage ? 'Loading more…' : 'Load more questions'}
              </button>
            </div>
          )}
          {history.isFetchNextPageError && (
            <p className="notice" role="alert">
              More questions could not be loaded. Try again.
            </p>
          )}
        </ReadState>
      </section>
    </details>
  );
}
