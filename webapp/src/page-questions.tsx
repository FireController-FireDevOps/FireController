import { readDraft, useBrowserDraft, type DraftOwner } from './browser-drafts';
import { CodexWait } from './codex-wait';
import { useState } from 'react';
import type { FormEvent, ReactNode } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import type { BrowserMessageReceipt } from './api';
import { ActionNotice, useActionRevision, useBrowserAction } from './browser-actions';
import { EditorialMarkdown } from './editorial-markdown';
import { JobBar, Message } from './question-zones';
import { WorkerLink } from './record-names';
import { RelativeTime } from './relative-time';
import type { PageConversation, PageQuestion, PageRecipient, PersonReply } from './types';
import { ReadState, signalFor, useWorkspace } from './workspace';
import './page-questions.css';

export type QuestionPage = { page: PageQuestionKind; pageId: string };
export type PageQuestionKind = 'pull' | 'job' | 'worker';
export type AskInput = QuestionPage & {
  question: string;
  conversationId: string;
  /** The new replies on screen, which writing back marks as read. */
  readReplyIds?: string[];
  /** Set when writing from the inbox, which covers every project. */
  projectId?: string;
};
export type ReadRepliesInput = { projectId: string; conversationId: string; replyIds: string[] };

const visible = 'Visible to everyone who can read this project.';
const noCoordinator = 'This project has no coordinator to answer. Set the coordinator role on a worker’s page first.';

/** Who gets a message sent from this page, said before it is sent. */
function goesTo(to: PageRecipient, page: PageQuestionKind): string {
  switch (to.kind) {
    case 'holder':
      return page === 'worker'
        ? `${to.worker_name}’s reply comes to your Inbox. ${visible}`
        : `Goes to ${to.worker_name}, who has this job. ${visible}`;
    case 'next_holder':
      return `Nobody has this job. Whoever takes it next gets your message. ${visible}`;
    case 'coordinator':
      return page === 'job'
        ? `This job is finished, so it goes to ${to.worker_name}, the project’s coordinator. ${visible}`
        : `Goes to ${to.worker_name}, the project’s coordinator. ${visible}`;
    case 'nobody':
      return page === 'worker' ? 'This worker is retired, so nobody would read a message.' : noCoordinator;
  }
}

const allReplies = (questions: PageQuestion[]) => questions.flatMap((question) => question.replies);
/** The newest reply shown. IDs carry no order, so this goes by time. */
export const newestReply = (questions: PageQuestion[]) =>
  allReplies(questions).reduce<PageQuestion['replies'][number] | undefined>(
    (newest, reply) => (!newest || Date.parse(reply.created_at) >= Date.parse(newest.created_at) ? reply : newest),
    undefined,
  );
/** The new replies on screen. Only these count as read afterwards. */
const unreadReplies = (questions: PageQuestion[]) =>
  allReplies(questions)
    .filter((reply) => reply.unread)
    .map((reply) => reply.id);

function useRefresh({ page, pageId }: QuestionPage) {
  const { key } = useWorkspace();
  const queryClient = useQueryClient();
  return async () => {
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: [...key, 'page-questions', page, pageId] }),
      queryClient.invalidateQueries({ queryKey: [...key, 'my-questions'] }),
    ]);
  };
}

const askSlot = ({ page, pageId }: QuestionPage, conversationId: string) =>
  JSON.stringify(['ask', page, pageId, conversationId]);

function Compose({
  target,
  conversationId = '',
  readReplyIds,
  projectId,
  to,
  focus,
  onSent,
}: {
  target: QuestionPage;
  conversationId?: string;
  readReplyIds?: string[];
  projectId?: string;
  to?: PageRecipient;
  focus?: boolean;
  onSent: (notice: string) => void;
}) {
  const { session } = useWorkspace();
  const refresh = useRefresh(target);
  const slot = askSlot(target, conversationId);
  const draftOwner: DraftOwner = session.binding;
  const [text, write] = useBrowserDraft(draftOwner, slot);
  const action = useBrowserAction<AskInput, BrowserMessageReceipt>(
    slot,
    (input, actionKey, signal) => session.api.askPageQuestion(input, actionKey, signal),
    async (receipt) => {
      onSent(receipt.worker_notice?.message ?? '');
      if (!draftOwner?.login) write('');
      await refresh();
    },
    draftOwner,
  );
  const retained = action.retained?.input;
  const submit = (event: FormEvent) => {
    event.preventDefault();
    void action.run(retained ?? { ...target, question: text, conversationId, readReplyIds, projectId });
  };
  const nobody = to?.kind === 'nobody';
  return (
    <form
      onChangeCapture={action.clearNotice}
      className="question-answer"
      data-browser-draft
      data-browser-dirty={Boolean(text)}
      onSubmit={submit}
    >
      <label>
        Message
        <textarea
          value={retained?.question ?? text}
          onChange={(event) => write(event.target.value)}
          disabled={action.locked || nobody}
          required
          autoFocus={focus}
          maxLength={2000}
          rows={2}
        />
      </label>
      {to && <p className="question-recommended">{goesTo(to, target.page)}</p>}
      <button
        className="primary"
        type="submit"
        disabled={action.locked || (!action.locked && (nobody || !text.trim()))}
      >
        {action.busy ? 'Sending…' : 'Send'}
      </button>
      <ActionNotice action={action} error={action.error} />
    </form>
  );
}

function MarkRead({ target, input }: { target: QuestionPage; input: ReadRepliesInput }) {
  const { session } = useWorkspace();
  const refresh = useRefresh(target);
  const action = useBrowserAction<ReadRepliesInput, unknown>(
    JSON.stringify(['read-replies', input.conversationId]),
    (value, actionKey, signal) => session.api.markRepliesRead(value, actionKey, signal),
    refresh,
  );
  return (
    <>
      <button type="button" disabled={action.locked} onClick={() => void action.run(action.retained?.input ?? input)}>
        Mark as read
      </button>
      <ActionNotice action={action} error={action.error} />
    </>
  );
}

function Messages({
  questions,
  author,
  own,
  project,
}: {
  questions: PageQuestion[];
  author: string;
  own: boolean;
  /** Set when they are from another project than the open one. */
  project?: string;
}) {
  return questions.map((question) => (
    <div key={question.id} className="page-message">
      <Message name={author} at={question.created_at} own={own}>
        <p className="page-question-text">{question.question}</p>
        {question.waiting && <p className="question-meta">Saved for whoever takes this job next</p>}
      </Message>
      {question.replies.map((reply) => (
        <Message
          key={reply.id}
          name={<WorkerLink id={reply.worker_id} name={reply.worker_name} project={project} />}
          at={reply.created_at}
        >
          {reply.late && <p className="question-meta">{reply.worker_name} no longer has this job</p>}
          <EditorialMarkdown>{reply.body}</EditorialMarkdown>
        </Message>
      ))}
      {question.close_reason && <p className="question-message question-withdrawn">{question.close_reason}</p>}
    </div>
  ));
}

function standing(questions: PageQuestion[]): string {
  if (allReplies(questions).some((reply) => reply.unread)) return 'New reply';
  return questions.some((question) => question.state === 'open') ? 'Waiting for the agent' : '';
}

function ConversationCard({ value, children }: { value?: PageConversation; children?: ReactNode }) {
  const questions = value?.questions ?? [];
  const label = standing(questions);
  const title = value?.user_name && !value.mine ? `Messages from ${value.user_name}` : 'Messages';
  return (
    <article className="question-card" aria-label={title}>
      <p className="question-strip question-news">
        <span>{title}</span> {label && <span className="question-when">{label}</span>}
      </p>
      <Messages
        questions={questions}
        author={value?.mine ? 'You' : value?.user_name || 'Question'}
        own={Boolean(value?.mine)}
      />
      {children}
    </article>
  );
}

/** Messages the agent that has this job, or the coordinator from a PR, and shows the replies here. */
export function AskAboutThis({
  name,
  page,
  pageId,
}: QuestionPage & {
  /** The worker's name, on its own page. */
  name?: string;
}) {
  const target = { page, pageId };
  // Kept here because the form can go away once its message is sent.
  const [notice, setNotice] = useState('');
  const { session, key } = useWorkspace();
  const [open, setOpen] = useState(() => Boolean(readDraft(session.binding, askSlot(target, ''))));
  const read = useQuery({
    queryKey: [...key, 'page-questions', target.page, target.pageId],
    queryFn: ({ signal }) => session.api.pageQuestions(target.page, target.pageId, signalFor(session, signal)),
    staleTime: Infinity,
  });
  const canAsk = session.api.browserCapabilities.allow_writes;
  const items = read.data?.items ?? [];
  // Someone writing here goes on with their own newest conversation.
  const own = items.find((item) => item.mine);
  useActionRevision(session.actions);
  // A first message still being confirmed keeps its form when its conversation
  // shows up, because only that form can finish or repeat the exact send.
  const first = Boolean(session.actions.get(askSlot(target, '')));
  const conversationId = first ? undefined : own?.conversation_id;
  const unconfirmed = Boolean(read.data && session.actions.get(askSlot(target, conversationId ?? '')));
  const composing = canAsk && read.data && (own || open || unconfirmed);
  const unread = own ? unreadReplies(own.questions) : [];
  return (
    <section className="job-questions page-questions" aria-label="Messages">
      {canAsk && !own && (
        <button
          type="button"
          className="page-question-open"
          aria-expanded={Boolean(composing)}
          disabled={unconfirmed}
          onClick={() => setOpen((value) => !value)}
        >
          {name ? `Message ${name}` : page === 'job' ? 'Message the agent' : 'Ask about this'}
        </button>
      )}
      {page !== 'worker' && read.data?.to.worker_id && (own || composing) && (
        <CodexWait worker={read.data.to.worker_id} />
      )}
      {notice && (
        <ActionNotice error={null} done>
          Message sent. {notice}
        </ActionNotice>
      )}
      <ReadState read={read} error={read.error} loading={false} empty={false}>
        {(own || composing) && (
          <ConversationCard value={own}>
            {own && canAsk && unread.length > 0 && (
              <div className="question-answer page-question-actions">
                <MarkRead
                  target={target}
                  input={{
                    projectId: session.project.id,
                    conversationId: own.conversation_id,
                    replyIds: unread,
                  }}
                />
              </div>
            )}
            {composing && (
              <Compose
                key={conversationId ?? ''}
                target={target}
                conversationId={conversationId}
                readReplyIds={unread}
                to={read.data.to}
                focus={open && !own}
                onSent={(value) => {
                  setNotice(value);
                  setOpen(false);
                }}
              />
            )}
          </ConversationCard>
        )}
        {items
          .filter((item) => item !== own)
          .map((item) => (
            <ConversationCard key={item.conversation_id} value={item} />
          ))}
        {read.data?.truncated && <p className="notice">Older messages are left out.</p>}
      </ReadState>
    </section>
  );
}

const pagePaths: Record<PageQuestionKind, string> = { pull: 'reviews/pulls', job: 'jobs', worker: 'workers' };
function about(value: PersonReply): { kind: string; title: string } {
  if (value.page === 'pull') return { kind: 'PR', title: `#${value.page_id}` };
  if (value.page === 'job') return { kind: 'Job', title: value.job_title || value.page_id };
  return { kind: 'Worker', title: value.to.worker_name ?? newestReply(value.questions)?.worker_name ?? value.page_id };
}

/** A reply the person signed in has not read, in their inbox. */
export function ReplyCard({ value, onSent }: { value: PersonReply; onSent: (notice: string) => void }) {
  const { session } = useWorkspace();
  const target = { page: value.page, pageId: value.page_id };
  const [open, setOpen] = useState(() => Boolean(readDraft(session.binding, askSlot(target, value.conversation_id))));
  const refresh = useRefresh(target);
  const newest = newestReply(value.questions);
  const unread = unreadReplies(value.questions);
  const canAsk = session.api.browserCapabilities.allow_writes;
  const composing = open || Boolean(session.actions.get(askSlot(target, value.conversation_id)));
  const project = `/projects/${encodeURIComponent(value.project_handle)}`;
  return (
    <article id={value.conversation_id} className="question-card" aria-label="New reply">
      <p className="question-strip question-news">
        <span>New reply</span>{' '}
        {newest && (
          <span className="question-when">
            <RelativeTime value={newest.created_at} />
          </span>
        )}
      </p>
      <JobBar
        {...about(value)}
        href={`${project}/${pagePaths[value.page]}/${encodeURIComponent(value.page_id)}`}
        project={value.project_id === session.project.id ? '' : value.project_name}
      />
      <Messages
        questions={value.questions}
        author="You"
        own
        project={value.project_id === session.project.id ? undefined : value.project_id}
      />
      {canAsk && newest && (
        <div className="question-answer page-question-actions">
          {!composing && (
            <button
              type="button"
              onClick={() => {
                setOpen(true);
                // Who has the job may have changed since this was read.
                void refresh();
              }}
            >
              Reply
            </button>
          )}
          <MarkRead
            target={target}
            input={{ projectId: value.project_id, conversationId: value.conversation_id, replyIds: unread }}
          />
        </div>
      )}
      {canAsk && composing && (
        <Compose
          target={target}
          conversationId={value.conversation_id}
          readReplyIds={unread}
          projectId={value.project_id}
          to={value.to}
          focus={open}
          onSent={onSent}
        />
      )}
    </article>
  );
}
