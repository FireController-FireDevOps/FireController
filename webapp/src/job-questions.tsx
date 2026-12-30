import { useBrowserDraft } from './browser-drafts';
import { CodexWait, CodexWaitText } from './codex-wait';
import { records } from './project-reads';
import { useEffect, useRef, useState } from 'react';
import type { FormEvent, ReactNode } from 'react';
import { queryOptions, useQuery, useQueryClient } from '@tanstack/react-query';
import { ApiError } from './api';
import { AnswerSent, isAnswered, useAnswered, type Answered } from './answered-questions';
import { useBrowserAction } from './browser-actions';
import { QuestionConversation } from './question-conversation';
import { EarlierQuestions } from './earlier-questions';
import { useLinkedQuestion } from './linked-question';
import { ReplyCard } from './page-questions';
import {
  clearSettledNotifications,
  needsNotificationDetails,
  PhoneNotifications,
  showIconNumber,
} from './phone-notifications';
import { JobBar, questionJob, QuestionNotice } from './question-zones';
import { WorkerLink } from './record-names';
import { RelativeTime } from './relative-time';
import type {
  AgentProblem,
  Job,
  JobFile,
  JobQuestion,
  MyQuestion,
  MyQuestions,
  QuestionReceipt,
  QuestionUser,
} from './types';
import { ReadState, signalFor, useWorkspace, type WorkspaceValue } from './workspace';
import './job-questions.css';

export type AnswerInput = {
  projectId: string;
  questionId: string;
  expectedRevision: number;
  option?: string;
  reply?: string;
};
export type ProfileInput = { name: string };

/**
 * The user's questions in every project this login can change. Only the open
 * project has a live feed, so the others are read once a minute.
 */
const questionRefresh = {
  staleTime: 60_000,
  refetchInterval: 60_000,
  // A phone reopens the app where it was, with the number it last showed.
  refetchOnWindowFocus: 'always',
} as const;

export function myQuestionsQuery({ session, key }: Pick<WorkspaceValue, 'session' | 'key'>) {
  return queryOptions({
    queryKey: [...key, 'my-questions'],
    queryFn: ({ signal }) => session.api.myQuestions(signalFor(session, signal)),
    ...questionRefresh,
  });
}

export function deliveryQuestionsQuery({ session, key }: Pick<WorkspaceValue, 'session' | 'key'>) {
  return {
    queryKey: [...key, 'my-questions', 'delivery'],
    queryFn: ({ signal }: { signal: AbortSignal }) => session.api.deliveryQuestions(signalFor(session, signal)),
    ...questionRefresh,
  };
}

/** How many questions need the user's answer, shown on the inbox tab. */
export function QuestionCount({ countOnly = false, delivery = false }: { countOnly?: boolean; delivery?: boolean }) {
  const workspace = useWorkspace();
  const { session } = workspace;
  const client = useQueryClient();
  const compact = countOnly && !needsNotificationDetails();
  const fullKey = myQuestionsQuery(workspace).queryKey;
  const preview = delivery && session.api.browserCapabilities?.allow_writes ? deliveryQuestionsQuery(workspace) : null;
  const countKey = [...fullKey, 'count'];
  const deliveryKey = [...fullKey, 'delivery'];
  type Badge = Pick<MyQuestions, 'needs_answer_count'>;
  // All three views share an invalidation prefix. Keep the newest badge in
  // this workspace while switching, without putting a preview into Inbox.
  const latest = [fullKey, countKey, deliveryKey]
    .map((key) => client.getQueryState<Badge>(key))
    .sort((a, b) => (b?.dataUpdatedAt ?? 0) - (a?.dataUpdatedAt ?? 0))[0];
  const query = useQuery<Badge | MyQuestions>({
    ...questionRefresh,
    queryKey: compact ? (preview?.queryKey ?? countKey) : fullKey,
    // A count from another project may have changed since the last full read.
    staleTime: (current) =>
      latest && latest.dataUpdatedAt > current.state.dataUpdatedAt ? 0 : questionRefresh.staleTime,
    queryFn: ({ signal }) =>
      compact
        ? preview
          ? preview.queryFn({ signal })
          : session.api.questionCount(signalFor(session, signal))
        : session.api.myQuestions(signalFor(session, signal)),
  });
  const count = (latest && latest.dataUpdatedAt > query.dataUpdatedAt ? latest.data : query.data)?.needs_answer_count;
  useEffect(() => {
    if (count !== undefined) showIconNumber(count);
    if (query.data && 'replies' in query.data) void clearSettledNotifications(query.data, query.dataUpdatedAt);
  }, [count, query.data, query.dataUpdatedAt]);
  if (!count) return null;
  return (
    <span className="count-bubble question-count">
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
  const query = useQuery({ ...myQuestionsQuery(workspace), enabled: !workspace.session.visitor });
  return (query.data?.needs_answer ?? []).filter((question) => question.project_id === workspace.session.project.id);
}

const refusals: Record<string, string> = {
  question_revision_conflict: 'This question changed while you were answering. Read it again, then answer.',
  question_settled: 'This question is already settled.',
  not_your_question: 'This question is for someone else.',
  too_many_replies: 'This question has no room for more replies. Pick an option, or message the agent instead.',
  job_completed: 'This job is finished, so its questions are closed.',
  name_taken: 'Someone else already has this name. Pick another.',
};
export const undelivered = (question: JobQuestion) =>
  question.replies.some((reply) => reply.writer === 'user' && !reply.delivered);

function strip(question: JobQuestion): { tone: string; label: ReactNode } {
  if (question.state === 'withdrawn') return { tone: 'done', label: 'Withdrawn' };
  if (question.state !== 'open' && undelivered(question))
    return { tone: 'wait', label: 'Saved for whoever takes this job next' };
  if (question.state === 'answered') return { tone: 'done', label: 'Answered' };
  if (question.state === 'replied') return { tone: 'agent', label: 'Waiting for the agent' };
  return question.held_step
    ? { tone: 'step', label: `Needed before: ${question.held_step}` }
    : { tone: 'whole', label: 'The whole job is waiting for this' };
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
  answered: (receipt: QuestionReceipt, answer: string) => void;
}) {
  const { session, key } = useWorkspace();
  const queryClient = useQueryClient();
  const [reply, setReply] = useBrowserDraft(session.binding, answerSlot(question));
  const refresh = () =>
    Promise.all([
      queryClient.invalidateQueries({ queryKey: [...key, 'my-questions'] }),
      queryClient.invalidateQueries({ queryKey: [...key, records.job.key, question.job_id] }),
    ]);
  const answer = useRef('');
  const action = useBrowserAction<AnswerInput, QuestionReceipt>(
    answerSlot(question),
    async (input, actionKey, signal) => {
      answer.current = input.option ?? input.reply ?? '';
      try {
        return await session.api.answerQuestion(input, actionKey, signal);
      } catch (error) {
        if (error instanceof ApiError && error.status === 409) void refresh();
        throw error;
      }
    },
    async (receipt) => {
      setReply('');
      answered(receipt, answer.current);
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

      <QuestionNotice action={action} texts={refusals} />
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
            onChange={(event) => {
              action.clearNotice();
              setReply(event.target.value);
            }}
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
  usage,
  question,
  projectId,
  mine,
  job,
  files = [],
  answered = () => {},
}: {
  question: JobQuestion;
  projectId: string;
  usage?: ReactNode;
  /** Undefined until it is known whose question this is. */
  mine: boolean | undefined;
  job?: { title: string; href: string; project: string };
  /** Files on the job. The card shows the ones asked with this question. */
  files?: JobFile[];
  answered?: (receipt: QuestionReceipt, answer: string) => void;
}) {
  const { session } = useWorkspace();
  // Someone else may have answered before the question came to this person.
  const me = useQuery(myQuestionsQuery(useWorkspace())).data?.user?.id;
  const { tone, label } = strip(question);
  const worker = (
    <WorkerLink
      id={question.worker_id}
      name={question.worker_name}
      project={projectId === session.project.id ? undefined : projectId}
    />
  );
  const unconfirmed = Boolean(session.actions.get(answerSlot(question)));
  const open = question.state === 'open';
  const answerable = unsettled(question) && mine && session.api.browserCapabilities.allow_writes;
  const form = (unconfirmed || answerable) && (
    <AnswerForm question={question} projectId={projectId} answered={answered} />
  );
  const addressee = !question.user_name
    ? 'For everyone on the project'
    : mine
      ? 'For you'
      : `For ${question.user_name}`;
  return (
    <article id={question.id} className="question-card" aria-label={question.question}>
      <p className={`question-strip question-${tone}`}>
        {open && mine && session.api.browserCapabilities.allow_writes && <strong>Your turn</strong>}
        <span>{label}</span>{' '}
        <span className="question-when">
          {open && 'asked '}
          <RelativeTime value={open ? question.created_at : question.updated_at} />
        </span>
      </p>
      {job && <JobBar {...job} />}
      {unsettled(question) && usage}
      <QuestionConversation question={question} files={files} projectId={projectId} me={me} />
      {question.withdraw_reason && <p className="question-message question-withdrawn">{question.withdraw_reason}</p>}
      {/* Nothing needs doing while the agent has the answer, so the form stays folded. */}
      {form && question.state === 'replied' ? (
        <details className="question-add" open={unconfirmed || undefined}>
          <summary>Add to your answer</summary>
          {form}
        </details>
      ) : (
        form
      )}
      <p className="question-meta question-foot">
        <span>{worker}</span> {unsettled(question) && mine !== undefined && <strong>{addressee}</strong>}
      </p>
    </article>
  );
}

const anyUnconfirmed = ({ session }: Pick<WorkspaceValue, 'session'>, questions: JobQuestion[]) =>
  questions.some((question) => session.actions.get(answerSlot(question)));

/** A job's questions: the unsettled ones first, the settled ones folded away. */
export function JobQuestions({ job }: { job: Pick<Job, 'id' | 'questions' | 'files'> & { worker_id?: string } }) {
  const workspace = useWorkspace();
  const mine = useQuery(myQuestionsQuery(workspace));
  const questions = job.questions ?? [];
  const waiting = useAnswered(questions.filter(unsettled), questions);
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
      usage={job.worker_id && <CodexWait worker={job.worker_id} />}
      projectId={workspace.session.project.id}
      mine={mine.data && own.has(question.id)}
      files={job.files}
      answered={(receipt, answer) => waiting.answered(receipt, question, answer)}
    />
  );
  const settled = questions.filter((question) => !unsettled(question) && !waiting.has(question.id));
  return (
    <section className="job-questions" aria-label="Questions for the user">
      <ReadState read={mine} error={mine.error} loading={false} empty={false}>
        {waiting.rows.map((row) =>
          isAnswered(row) ? (
            <AnswerSent
              key={row.question.id}
              item={row}
              files={job.files}
              me={mine.data?.user?.id}
              later={row.receipt.state === 'answered' ? 'settled questions' : 'questions on this job'}
            />
          ) : (
            card(row)
          ),
        )}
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

/**
 * The name agents see for whoever is signed in. Until they have said what it is,
 * the page asks.
 */
function OwnName({ user, ask }: { user: QuestionUser | null; ask: boolean }) {
  const { session, key } = useWorkspace();
  const queryClient = useQueryClient();
  const [name, setName] = useState<string>();
  const action = useBrowserAction<ProfileInput, QuestionUser>(
    JSON.stringify(['my-profile']),
    (input, actionKey, signal) => session.api.changeName(input, actionKey, signal),
    async () => {
      await queryClient.invalidateQueries({ queryKey: [...key, 'my-questions'] });
      setName(undefined);
    },
  );
  const retained = action.retained?.input;
  const writes = session.api.browserCapabilities.allow_writes;
  const asking = ask && writes;
  const editing = !retained && (asking || name !== undefined);
  const typed = name?.trim() ?? '';
  const submit = (event: FormEvent) => {
    event.preventDefault();
    if (typed) void action.run({ name: typed });
  };
  // Typing replaces the old name; a second tap places the cursor. An iPhone drops
  // a selection made while the box opens, so it is made again just after.
  const selectAll = (input: HTMLInputElement) => {
    input.select();
    setTimeout(() => document.activeElement === input && input.setSelectionRange(0, input.value.length));
  };
  return (
    <section className="question-name" aria-label="Your name">
      {user && !editing && (
        <p className="question-meta">
          <span>
            Signed in as <strong>{retained?.name ?? user.name}</strong>
          </span>{' '}
          {!retained && writes && (
            <button type="button" className="question-link" onClick={() => setName(user.name)}>
              Change name
            </button>
          )}
        </p>
      )}

      {editing && (
        <form
          className="browser-action-form"
          data-browser-draft
          data-browser-dirty={asking ? Boolean(typed) : name !== user?.name}
          onSubmit={submit}
        >
          <label>
            What should agents call you?
            <input
              value={name ?? ''}
              onChange={(event) => {
                action.clearNotice();
                setName(event.target.value);
              }}
              onFocus={(event) => selectAll(event.currentTarget)}
              autoFocus={!asking}
              autoComplete="name"
              required
              maxLength={40}
            />
          </label>
          <div className="question-options">
            <button className="primary" type="submit" disabled={!typed || typed === user?.name || action.locked}>
              Save
            </button>
            {!asking && (
              <button type="button" onClick={() => setName(undefined)}>
                Cancel
              </button>
            )}
          </div>
        </form>
      )}
      <QuestionNotice action={action} texts={refusals} />
    </section>
  );
}

type Answer = (receipt: QuestionReceipt, question: MyQuestion, answer: string) => void;

const earlier = 'Earlier questions';

function QuestionSection({
  title,
  items,
  me,
  files,
  answered,
}: {
  title: string;
  me?: string;
  items: (MyQuestion | Answered<MyQuestion>)[];
  files?: JobFile[];
  answered: Answer;
}) {
  const { session } = useWorkspace();
  if (!items.length) return null;
  const job = (question: MyQuestion) => questionJob(question, session.project.id);
  return (
    <section className="question-section" aria-label={title}>
      <h3>{title}</h3>
      {items.map((item) =>
        isAnswered(item) ? (
          <AnswerSent
            key={item.question.id}
            item={item}
            files={files}
            me={me}
            project={item.question.project_id === session.project.id ? undefined : item.question.project_id}
            job={job(item.question)}
            later={
              item.receipt.state === 'answered' && item.receipt.outcome === 'delivered'
                ? earlier
                : 'Waiting for the agent'
            }
          />
        ) : (
          <QuestionCard
            key={item.id}
            question={item}
            usage={<CodexWaitText until={item.hold_until} expected={item.expected} />}
            projectId={item.project_id}
            mine
            job={job(item)}
            files={files}
            answered={(receipt, answer) => answered(receipt, item, answer)}
          />
        ),
      )}
    </section>
  );
}

/** Jobs whose agent FireController asked for news in vain, until the job moves. */
function AgentProblems({ items }: { items: AgentProblem[] }) {
  const { session } = useWorkspace();
  return items.map((item) => {
    const problem = item.reason === 'unreachable' ? 'FireController couldn’t reach' : 'No answer from';
    const other = item.project_id === session.project.id ? undefined : item.project_id;
    return (
      <article
        key={`${item.project_id}/${item.job_id}`}
        className="question-card"
        aria-label={`${problem} ${item.worker_name}`}
      >
        <p className="question-strip question-wait">
          <span>
            {problem} <WorkerLink id={item.worker_id} name={item.worker_name} project={other} />
          </span>
        </p>
        <JobBar
          title={item.job_title}
          href={`/projects/${encodeURIComponent(item.project_handle)}/jobs/${encodeURIComponent(item.job_id)}`}
          project={other ? item.project_name : ''}
        />
        <p className="question-meta question-message">
          <span>
            last moved <RelativeTime value={item.last_moved_at} />
          </span>
        </p>
      </article>
    );
  });
}

/** The user's own inbox: every question waiting for them, whichever agent asked. */
export function UserInbox() {
  const workspace = useWorkspace();
  const query = useQuery(myQuestionsQuery(workspace));
  const [sent, setSent] = useState('');
  const value = query.data;
  const current = [...(value?.needs_answer ?? []), ...(value?.waiting_for_agent ?? []), ...(value?.closed ?? [])];
  const needs = useAnswered(value?.needs_answer ?? [], current);
  const waiting = useAnswered(
    (value?.waiting_for_agent ?? []).filter((q) => !needs.has(q.id)),
    current,
  );
  const closed = (value?.closed ?? []).filter((q) => !needs.has(q.id) && !waiting.has(q.id));
  const linked = useLinkedQuestion({
    ids: [
      ...[...needs.rows, ...waiting.rows, ...closed].map((item) => (isAnswered(item) ? item.question.id : item.id)),
      ...(value?.replies ?? []).map((reply) => reply.conversation_id),
    ],
    updatedAt: query.dataUpdatedAt,
    refetch: query.refetch,
  });

  return (
    <ReadState read={query} error={query.error} loading={query.isPending} empty={false}>
      {value && (
        <div className="user-inbox">
          <OwnName user={value.user} ask={value.needs_name} />
          {!value.user && !workspace.session.api.browserCapabilities.allow_writes && (
            <p className="notice">This login can only look, so agents can’t ask you anything here.</p>
          )}
          {linked.missing && (
            <p className="notice" role="status">
              {linked.id.startsWith('conv_')
                ? 'You’ve already read that reply. It’s still on the page you wrote from.'
                : 'That question isn’t in your inbox any more.'}
            </p>
          )}
          <QuestionSection
            me={value.user?.id}
            title={needs.rows.some(isAnswered) ? 'Questions' : 'Needs your answer'}
            items={needs.rows}
            files={value.files}
            answered={needs.answered}
          />
          {!needs.rows.length && <p className="empty">Nothing needs your answer</p>}
          {value.needs_answer_count > value.needs_answer.length && (
            <p className="notice">Showing the oldest {value.needs_answer.length}. Answer some to see the rest.</p>
          )}
          {sent && (
            <p className="question-sent-note" role="status">
              {sent}
            </p>
          )}
          {value.replies.length > 0 && (
            <section className="question-section" aria-label="Replies to you">
              <h3>Replies to you</h3>
              {value.replies.map((reply) => (
                <ReplyCard
                  key={reply.conversation_id}
                  value={reply}
                  onSent={(notice) => setSent(`Message sent. ${notice}`.trim())}
                />
              ))}
              {value.replies_more && <p className="notice">Showing the newest {value.replies.length} replies.</p>}
            </section>
          )}
          {value.agent_problems.length > 0 && (
            <section className="question-section" aria-label="Agents not answering">
              <h3>Agents not answering</h3>
              <AgentProblems items={value.agent_problems} />
            </section>
          )}
          <QuestionSection
            title={
              waiting.rows.some((row) => isAnswered(row) && row.receipt.state === 'answered')
                ? 'Recent replies'
                : 'Waiting for the agent'
            }
            items={waiting.rows}
            me={value.user?.id}
            files={value.files}
            answered={waiting.answered}
          />
          <PhoneNotifications user={value.user} />
          <EarlierQuestions
            title={earlier}
            closed={closed}
            files={value.files}
            me={value.user?.id}
            forced={anyUnconfirmed(workspace, closed) || closed.some((item) => item.id === linked.id)}
            elsewhere={(id) => needs.has(id) || waiting.has(id)}
            unconfirmed={(item, files) =>
              anyUnconfirmed(workspace, [item]) && (
                <QuestionCard
                  key={item.id}
                  question={item}
                  projectId={item.project_id}
                  mine
                  job={questionJob(item, workspace.session.project.id)}
                  files={files}
                  answered={(receipt, answer) => needs.answered(receipt, item, answer)}
                />
              )
            }
          />
        </div>
      )}
    </ReadState>
  );
}
