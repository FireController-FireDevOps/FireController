import { useEffect, useState } from 'react';
import type { FormEvent, ReactNode } from 'react';
import { queryOptions, useQuery, useQueryClient } from '@tanstack/react-query';
import { Link } from 'react-router';
import { ApiError } from './api';
import { ActionNotice, useBrowserAction } from './browser-actions';
import { DetailJoin } from './detail-separator';
import { EditorialMarkdown } from './editorial-markdown';
import { PhoneNotifications, showIconNumber } from './phone-notifications';
import { RelativeTime } from './relative-time';
import type { Job, JobQuestion, MyQuestion, MyQuestions, QuestionReceipt, QuestionUser } from './types';
import { ReadState, signalFor, useWorkspace, type WorkspaceValue } from './workspace';
import './job-questions.css';

export type AnswerInput = {
  projectId: string;
  questionId: string;
  expectedRevision: number;
  option?: string;
  reply?: string;
};
export type QuestionUserInput = { name: string } | { same_person: true } | Record<string, never>;

/**
 * The user's questions in every project this login can open. Only the open
 * project has a live feed, so the others are read once a minute.
 */
export function myQuestionsQuery({ session, key }: Pick<WorkspaceValue, 'session' | 'key'>) {
  return queryOptions({
    queryKey: [...key, 'my-questions'],
    queryFn: ({ signal }) => session.api.myQuestions(signalFor(session, signal)),
    staleTime: 60_000,
    refetchInterval: 60_000,
    // A phone reopens the app where it was, with the number it last showed.
    refetchOnWindowFocus: 'always',
  });
}

/** How many questions need the user's answer, shown on the inbox tab. */
export function QuestionCount() {
  const query = useQuery(myQuestionsQuery(useWorkspace()));
  const count = query.data ? query.data.needs_answer.length + query.data.elsewhere : undefined;
  useEffect(() => {
    if (count !== undefined) showIconNumber(count);
  }, [count, query.dataUpdatedAt]);
  if (!count) return null;
  return (
    <span className="question-count">
      <span aria-hidden="true">{count}</span>
      <span className="visually-hidden">
        {count === 1 ? '1 question needs your answer' : `${count} questions need your answer`}
      </span>
    </span>
  );
}

/** The open project's questions that need the user's answer. */
export function useProjectQuestions(): MyQuestion[] {
  const workspace = useWorkspace();
  const query = useQuery(myQuestionsQuery(workspace));
  return (query.data?.needs_answer ?? []).filter((question) => question.project_id === workspace.session.project.id);
}

const refusals: Record<string, string> = {
  question_revision_conflict: 'This question changed while you were answering. Read it again, then answer.',
  question_settled: 'This question is already settled.',
  not_your_question: 'This question is for someone else.',
  too_many_replies: 'This question has no room for more replies. Pick an option, or message the agent instead.',
  job_completed: 'This job is finished, so its questions are closed.',
  login_already_linked: 'This login already belongs to someone else.',
  no_project_user: 'This project has no user yet. Give your name instead.',
};
function QuestionNotice({ error }: { error: unknown }) {
  const refusal = error instanceof ApiError && !error.outcomeUnknown ? refusals[error.code] : undefined;
  return refusal ? (
    <p className="notice" role="alert">
      {refusal}
    </p>
  ) : (
    <ActionNotice error={error} />
  );
}

export const undelivered = (question: JobQuestion) =>
  question.replies.some((reply) => reply.writer === 'user' && !reply.delivered);

function strip(question: JobQuestion): { tone: string; label: ReactNode } {
  if (question.state === 'withdrawn') return { tone: 'done', label: 'Withdrawn' };
  if (question.state !== 'open' && undelivered(question))
    return { tone: 'wait', label: 'Saved for whoever takes this job next' };
  if (question.state === 'answered') return { tone: 'done', label: 'Answered' };
  if (question.state === 'replied') return { tone: 'step', label: 'Waiting for the agent' };
  return question.held_step
    ? { tone: 'step', label: `One step held up: ${question.held_step}` }
    : { tone: 'whole', label: 'Whole job held up' };
}

// An answer whose result is unknown stays here until it is retried, even once
// the question shows as settled.
const answerSlot = (question: JobQuestion) => JSON.stringify(['question', question.id]);
const unsettled = (question: JobQuestion) => question.state === 'open' || question.state === 'replied';

function AnswerForm({
  question,
  projectId,
  answered,
}: {
  question: JobQuestion;
  projectId: string;
  answered: (receipt: QuestionReceipt) => void;
}) {
  const { session, key } = useWorkspace();
  const queryClient = useQueryClient();
  const [reply, setReply] = useState('');
  const refresh = () =>
    Promise.all([
      queryClient.invalidateQueries({ queryKey: [...key, 'my-questions'] }),
      queryClient.invalidateQueries({ queryKey: [...key, 'job', question.job_id] }),
    ]);
  const action = useBrowserAction<AnswerInput, QuestionReceipt>(
    answerSlot(question),
    async (input, actionKey, signal) => {
      try {
        return await session.api.answerQuestion(input, actionKey, signal);
      } catch (error) {
        if (error instanceof ApiError && error.status === 409) void refresh();
        throw error;
      }
    },
    async (receipt) => {
      setReply('');
      answered(receipt);
      await refresh();
    },
  );
  const target = { projectId, questionId: question.id, expectedRevision: question.revision };
  const submit = (event: FormEvent) => {
    event.preventDefault();
    void action.run({ ...target, reply: reply.trim() });
  };
  const retained = action.retained?.input;
  const outcome = (
    <>
      {action.busy && <p role="status">Sending…</p>}
      {retained && !action.busy && (
        <button type="button" className="primary" onClick={() => void action.run(retained)}>
          Retry exact send
        </button>
      )}
      <QuestionNotice error={action.error} />
    </>
  );
  if (!unsettled(question)) return <div className="question-answer">{outcome}</div>;
  return (
    <div className="question-answer" data-browser-dirty={Boolean(reply)}>
      <div className="question-options">
        {question.options.map((option) => (
          <button
            key={option}
            type="button"
            className={option === question.recommended ? 'primary' : undefined}
            disabled={action.locked}
            onClick={() => void action.run({ ...target, option })}
          >
            {option}
          </button>
        ))}
      </div>
      {question.recommended && (
        <p className="question-recommended">
          {question.worker_name} recommends “{question.recommended}”
        </p>
      )}
      <form data-browser-draft onSubmit={submit}>
        <label>
          {question.state === 'replied'
            ? 'Add to your answer'
            : question.options.length
              ? 'Or say it your own way'
              : 'Your answer'}
          <textarea
            value={retained?.reply ?? reply}
            onChange={(event) => setReply(event.target.value)}
            disabled={action.locked}
            maxLength={4000}
            rows={2}
          />
        </label>
        {!action.locked && reply.trim() && <button type="submit">Send</button>}
      </form>
      {outcome}
    </div>
  );
}

/** One question, on the job page or in the user's inbox (which names its job). */
export function QuestionCard({
  question,
  projectId,
  mine,
  job,
  answered = () => {},
}: {
  question: JobQuestion;
  projectId: string;
  /** Undefined until it is known whose question this is. */
  mine: boolean | undefined;
  job?: { title: string; href: string; project: string };
  answered?: (receipt: QuestionReceipt) => void;
}) {
  const { session } = useWorkspace();
  const { tone, label } = strip(question);
  const unconfirmed = Boolean(session.actions.get(answerSlot(question)));
  return (
    <article className="question-card" aria-label={question.question}>
      <p className={`question-strip question-${tone}`}>{label}</p>
      {job && (
        <h3 className="question-job">
          <Link to={job.href}>{job.title}</Link>
        </h3>
      )}
      <p className="question-text">{question.question}</p>
      {question.detail && <EditorialMarkdown>{question.detail}</EditorialMarkdown>}
      {question.earlier_replies > 0 && (
        <p className="question-meta">
          {question.earlier_replies === 1 ? '1 earlier reply' : `${question.earlier_replies} earlier replies`} not shown
        </p>
      )}
      {question.replies.length > 0 && (
        <ul className="question-replies">
          {question.replies.map((reply, index) => (
            <li key={`${reply.created_at}-${index}`}>
              <p className="question-meta">
                <DetailJoin
                  parts={[
                    <strong>{reply.writer === 'user' && mine ? 'You' : reply.name}</strong>,
                    <RelativeTime value={reply.created_at} />,
                  ]}
                />
              </p>
              <EditorialMarkdown>{reply.body}</EditorialMarkdown>
            </li>
          ))}
        </ul>
      )}
      {question.withdraw_reason && <p className="question-withdrawn">{question.withdraw_reason}</p>}
      {(unconfirmed || (unsettled(question) && mine && session.api.browserCapabilities.allow_writes)) && (
        <AnswerForm question={question} projectId={projectId} answered={answered} />
      )}
      {unsettled(question) && mine === false && (
        <p className="question-recommended">This question is for {question.user_name}.</p>
      )}
      <p className="question-meta">
        <DetailJoin
          parts={[
            question.worker_name,
            ...(job?.project ? [job.project] : []),
            <>
              asked <RelativeTime value={question.created_at} />
            </>,
          ]}
        />
      </p>
    </article>
  );
}

const anyUnconfirmed = ({ session }: Pick<WorkspaceValue, 'session'>, questions: JobQuestion[]) =>
  questions.some((question) => session.actions.get(answerSlot(question)));

/** A job's questions: the unsettled ones first, the settled ones folded away. */
export function JobQuestions({ job }: { job: Pick<Job, 'id' | 'questions'> }) {
  const workspace = useWorkspace();
  const mine = useQuery(myQuestionsQuery(workspace));
  const questions = job.questions ?? [];
  if (!questions.length) return null;
  const own = new Set(
    [...(mine.data?.needs_answer ?? []), ...(mine.data?.waiting_for_agent ?? []), ...(mine.data?.closed ?? [])].map(
      (question) => question.id,
    ),
  );
  const card = (question: JobQuestion) => (
    <QuestionCard
      key={question.id}
      question={question}
      projectId={workspace.session.project.id}
      mine={mine.data && own.has(question.id)}
    />
  );
  const settled = questions.filter((question) => !unsettled(question));
  return (
    <section className="job-questions" aria-label="Questions for the user">
      <ReadState error={mine.error} loading={false} empty={false} retained>
        {questions.filter(unsettled).map(card)}
      </ReadState>
      {settled.length > 0 && (
        <details open={anyUnconfirmed(workspace, settled) || undefined}>
          <summary>
            {settled.length} settled question{settled.length === 1 ? '' : 's'}
          </summary>
          {settled.map(card)}
        </details>
      )}
    </section>
  );
}

function QuestionUserSetup({ value }: { value: MyQuestions }) {
  const { session, key } = useWorkspace();
  const queryClient = useQueryClient();
  const [name, setName] = useState('');
  const action = useBrowserAction<QuestionUserInput, QuestionUser>(
    JSON.stringify(['question-user']),
    (input, actionKey, signal) => session.api.setQuestionUser(input, actionKey, signal),
    async () => {
      setName('');
      await queryClient.invalidateQueries({ queryKey: [...key, 'my-questions'] });
    },
  );
  const { user, project_user: current } = value;
  const manager = session.api.browserCapabilities.can_edit_presentation;
  const retained = action.retained?.input;
  if (user && user.id === current?.id && !retained) return null;
  const submit = (event: FormEvent) => {
    event.preventDefault();
    void action.run({ name: name.trim() });
  };
  return (
    <section className="panel question-setup" aria-label="Who answers questions">
      <p>
        {current
          ? `Agents’ questions in this project go to ${current.name}.`
          : 'Agents can’t ask questions in this project until someone is set to answer them.'}
      </p>
      {!manager && !current && <p>A manager of this project can set this.</p>}
      {manager && retained && !action.busy && (
        <button type="button" className="primary" onClick={() => void action.run(retained)}>
          Retry exact change
        </button>
      )}
      {manager && !retained && !user && current && (
        <button type="button" className="primary" onClick={() => void action.run({ same_person: true })}>
          I’m {current.name}
        </button>
      )}
      {manager && !retained && user && (
        <button type="button" onClick={() => void action.run({})}>
          Send them to me
        </button>
      )}
      {manager && !retained && !user && !current && (
        <form className="browser-action-form" data-browser-draft data-browser-dirty={Boolean(name)} onSubmit={submit}>
          <label>
            Your name, as agents should see it
            <input value={name} onChange={(event) => setName(event.target.value)} required maxLength={40} />
          </label>
          <button className="primary" type="submit" disabled={!name.trim()}>
            Send questions to me
          </button>
        </form>
      )}
      <QuestionNotice error={action.error} />
    </section>
  );
}

function QuestionSection({
  title,
  items,
  answered,
}: {
  title: string;
  items: MyQuestion[];
  answered: (receipt: QuestionReceipt, question: MyQuestion) => void;
}) {
  const { session } = useWorkspace();
  if (!items.length) return null;
  return (
    <section className="question-section" aria-label={title}>
      <h3>{title}</h3>
      {items.map((question) => (
        <QuestionCard
          key={question.id}
          question={question}
          projectId={question.project_id}
          mine
          job={{
            title: question.job_title,
            href: `/projects/${encodeURIComponent(question.project_handle)}/jobs/${encodeURIComponent(question.job_id)}`,
            project: question.project_id === session.project.id ? '' : question.project_name,
          }}
          answered={(receipt) => answered(receipt, question)}
        />
      ))}
    </section>
  );
}

/** The user's own inbox: every question waiting for them, whichever agent asked. */
export function UserInbox() {
  const workspace = useWorkspace();
  const query = useQuery(myQuestionsQuery(workspace));
  const [sent, setSent] = useState('');
  useEffect(() => {
    if (!sent) return;
    const timer = setTimeout(() => setSent(''), 10_000);
    return () => clearTimeout(timer);
  }, [sent]);
  const answered = (receipt: QuestionReceipt, question: MyQuestion) =>
    setSent(
      receipt.outcome === 'delivered'
        ? `Sent to ${question.worker_name}.`
        : 'Saved. Whoever takes this job next will get it.',
    );
  const value = query.data;
  return (
    <ReadState error={query.error} loading={query.isPending} empty={false} retained>
      {value && (
        <div className="user-inbox">
          <QuestionUserSetup value={value} />
          <p className="action-success" role="status" hidden={!sent}>
            {sent}
          </p>
          {value.user && !value.needs_answer.length && !value.elsewhere && (
            <p className="empty">Nothing needs your answer.</p>
          )}
          <QuestionSection title="Needs your answer" items={value.needs_answer} answered={answered} />
          {value.elsewhere > 0 && (
            <p className="notice">
              {value.elsewhere === 1 ? '1 more question needs' : `${value.elsewhere} more questions need`} your answer
              in projects this sign-in doesn’t list. Sign in to those projects to answer.
            </p>
          )}
          <QuestionSection title="Waiting for the agent" items={value.waiting_for_agent} answered={answered} />
          {value.user && <PhoneNotifications user={value.user} />}
          {value.closed.length > 0 && (
            <details open={anyUnconfirmed(workspace, value.closed) || undefined}>
              <summary>Answered and withdrawn</summary>
              <QuestionSection title="Answered and withdrawn" items={value.closed} answered={answered} />
            </details>
          )}
        </div>
      )}
    </ReadState>
  );
}
