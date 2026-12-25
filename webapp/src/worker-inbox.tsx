import { useEffect, useState } from 'react';
import { Link } from 'react-router';
import { queryOptions, useQuery, useQueryClient } from '@tanstack/react-query';
import { MessageComposer } from './browser-actions';
import { EditorialMarkdown } from './editorial-markdown';
import { CoalescedRefresh } from './live-refresh';
import { AskAboutThis } from './page-questions';
import { refreshEventQueries } from './queries';
import { WorkerLink, workerPath } from './record-names';
import { RelativeTime } from './relative-time';
import type { InboxItem, InboxOptions, Message, WorkerInbox } from './types';
import { useWorkerInboxes, workerInboxesQuery } from './worker-inboxes';
import { Pager, ReadState, signalFor, usePaging, useWorkspace, type WorkspaceValue } from './workspace';
import './job-questions.css';

const pageSize = 20;

/** Reads this worker's messages again as they come in. The page works without it. */
export function useInboxFeed(workerId: string): void {
  const workspace = useWorkspace();
  const queryClient = useQueryClient();
  const { session, key } = workspace;
  useEffect(() => {
    const controller = new AbortController();
    const signal = signalFor(session, controller.signal);
    const refresh = new CoalescedRefresh<true>(
      () => true,
      async () => {
        await Promise.allSettled([
          refreshEventQueries(queryClient, [...key, 'inbox', workerId], signal),
          refreshEventQueries(queryClient, [...key, 'thread'], signal),
          refreshEventQueries(queryClient, workerInboxesQuery({ session, key }).queryKey, signal),
        ]);
      },
      () => {},
      signal,
    );
    let first = true;
    void session.api
      .watchMessages(
        workerId,
        { limit: 1 },
        {
          // The page has just read its first messages itself. A later snapshot follows a gap.
          snapshot: () => {
            if (!first) refresh.request(true);
            first = false;
          },
          events: (value) => {
            if (value.items.length) refresh.request(true);
          },
          status: () => {},
        },
        signal,
      )
      .catch(() => {});
    return () => controller.abort();
  }, [session, key, queryClient, workerId]);
}

type Selection = Pick<InboxOptions, 'from' | 'kind' | 'handled' | 'unacknowledged'>;
function useMessages(workerId: string, selection: Selection, enabled = true) {
  const { session, key } = useWorkspace();
  const paging = usePaging();
  const query = useQuery({
    queryKey: [...key, 'inbox', workerId, selection, paging.cursor],
    queryFn: ({ signal }) =>
      session.api.inbox(
        workerId,
        { ...selection, limit: pageSize, newest: true, ...(paging.cursor ? { cursor: paging.cursor } : {}) },
        signalFor(session, signal),
      ),
    enabled,
    staleTime: Infinity,
  });
  return { query, paging };
}

/** Who wrote a message: FireController, a person on the website or a worker. */
function Sender({ message }: { message: Pick<InboxItem, 'origin_kind' | 'sender_worker_id'> }) {
  const people = useWorkerInboxes().data?.people_id;
  if (message.origin_kind === 'controller') return <>FireController</>;
  if (message.sender_worker_id === people) return <>Someone on the website</>;
  return <WorkerLink id={message.sender_worker_id} />;
}

type Notes = Pick<
  InboxItem,
  'kind' | 'question_state' | 'close_reason' | 'historical_import' | 'forwarded_on_retirement'
>;
/** What to know about a message besides its words. */
export function MessageNotes({ message }: { message: Notes }) {
  const forwarded = message.forwarded_on_retirement;
  const settled =
    message.kind !== 'question'
      ? ''
      : message.question_state === 'answered'
        ? 'Question, answered'
        : message.question_state === 'closed'
          ? `Question, closed: ${message.close_reason ?? ''}`
          : '';
  if (!settled && !forwarded && !message.historical_import) return null;
  return (
    <p className="question-meta">
      {settled && <span>{settled}</span>}
      {forwarded && (
        <span>
          Passed on when <WorkerLink id={forwarded.from_worker_id} /> was retired
        </span>
      )}
      {/* An imported message's sender came from the import, not a signed-in send. */}
      {message.historical_import && (
        <span title="The sender was copied in by an import, not confirmed when it was sent.">Imported history</span>
      )}
    </p>
  );
}

function MessageCard({ item, worker, waiting }: { item: InboxItem; worker: WorkerInbox; waiting: boolean }) {
  const { home } = useWorkspace();
  const question = waiting && item.kind === 'question';
  return (
    <li className="question-card">
      {question && (
        <p className="question-strip question-wait">
          <span>Question waiting for {worker.name}</span>{' '}
          <span className="question-when">
            asked <RelativeTime value={item.created_at} />
          </span>
        </p>
      )}
      <div className="question-message">
        <p className="question-meta">
          <strong>
            <Sender message={item} />
          </strong>
          {!question && <RelativeTime value={item.created_at} />}
          <span>{item.kind !== 'question' && item.acknowledged ? 'Acknowledged' : item.seen ? 'Seen' : 'Unread'}</span>
        </p>
        <Link
          className="worker-message-text"
          to={`${workerPath(home, worker.worker_id)}?conversation=${encodeURIComponent(item.conversation_id)}`}
        >
          {item.preview || 'Open the conversation'}
          {item.preview_truncated && '…'}
        </Link>
        <MessageNotes message={item} />
      </div>
    </li>
  );
}

function MessageList({
  read: { query, paging },
  worker,
  waiting = false,
  label,
  empty,
}: {
  read: ReturnType<typeof useMessages>;
  worker: WorkerInbox;
  waiting?: boolean;
  label: string;
  empty: string;
}) {
  return (
    <ReadState
      error={query.error}
      loading={query.isPending}
      empty={!query.data?.items.length}
      emptyText={empty}
      retained
    >
      <ul className="worker-messages">
        {query.data?.items.map((item) => (
          <MessageCard key={item.id} item={item} worker={worker} waiting={waiting} />
        ))}
      </ul>
      {(paging.number > 1 || query.data?.has_more) && (
        <Pager paging={paging} page={query.data} label={label} busy={query.isFetching} />
      )}
    </ReadState>
  );
}

/** FireController's own notices, folded into one line and read once opened. */
function Notices({ worker }: { worker: WorkerInbox }) {
  const [open, setOpen] = useState(false);
  const read = useMessages(worker.worker_id, { from: 'controller', unacknowledged: true }, open);
  if (!worker.notices && !open) return null;
  return (
    <details className="worker-notices" onToggle={(event) => setOpen(event.currentTarget.open)}>
      <summary>
        {worker.notices} automatic notice{worker.notices === 1 ? '' : 's'} from FireController
      </summary>
      {open && <MessageList read={read} worker={worker} waiting label="notices" empty="No notices are waiting" />}
    </details>
  );
}

/** A worker's inbox: what waits for it first, then what it has handled. */
export function WorkerMessages({ worker }: { worker: WorkerInbox }) {
  const id = worker.worker_id;
  const questions = useMessages(id, { from: 'workers', kind: 'question', unacknowledged: true });
  const messages = useMessages(id, { from: 'workers', kind: 'report', unacknowledged: true });
  const handled = useMessages(id, { from: 'workers', handled: true });
  const nothing = questions.query.data?.items.length === 0 && messages.query.data?.items.length === 0;
  const some = (read: ReturnType<typeof useMessages>) => !read.query.data || read.query.data.items.length > 0;
  return (
    <div className="worker-inbox">
      {!worker.retired && <AskAboutThis page="worker" pageId={id} name={worker.name} />}
      <section className="question-section" aria-label="Waiting">
        <h3>Waiting</h3>
        {nothing && questions.paging.number + messages.paging.number === 2 ? (
          <p className="empty">Nothing is waiting</p>
        ) : (
          <>
            {some(questions) && (
              <MessageList read={questions} worker={worker} waiting label="questions" empty="No more questions" />
            )}
            {some(messages) && questions.query.data && (
              <MessageList read={messages} worker={worker} waiting label="waiting messages" empty="No more messages" />
            )}
          </>
        )}
        <Notices worker={worker} />
      </section>
      <section className="question-section" aria-label="Handled">
        <h3>Handled, newest first</h3>
        <MessageList read={handled} worker={worker} label="handled messages" empty="Nothing yet" />
      </section>
    </div>
  );
}

export function conversationQuery({ session, key }: Pick<WorkspaceValue, 'session' | 'key'>, id: string, cursor = '') {
  return queryOptions({
    queryKey: [...key, 'thread', id, cursor],
    queryFn: ({ signal }) =>
      session.api.thread(id, { limit: pageSize, ...(cursor ? { cursor } : {}) }, signalFor(session, signal)),
    staleTime: Infinity,
  });
}

/** One conversation, opened from a worker's inbox. */
export function WorkerConversation({
  id,
  worker,
}: {
  id: string;
  worker: Pick<WorkerInbox, 'worker_id' | 'name' | 'retired'>;
}) {
  const workspace = useWorkspace();
  const people = useWorkerInboxes().data?.people_id;
  const paging = usePaging();
  const query = useQuery(conversationQuery(workspace, id, paging.cursor));
  const to = (message: Message) =>
    message.recipient_worker_id === people ? 'Someone on the website' : <WorkerLink id={message.recipient_worker_id} />;
  return (
    <section aria-label="Conversation">
      <ReadState error={query.error} loading={query.isPending} empty={!query.data?.items.length}>
        <ol className="worker-messages">
          {query.data?.items.map((message) => (
            <li key={message.id} className="question-card">
              <div
                className={`question-message${message.sender_worker_id === worker.worker_id ? ' question-own' : ''}`}
              >
                <p className="question-meta">
                  <span>
                    <strong>
                      <Sender message={message} />
                    </strong>{' '}
                    to {to(message)}
                  </span>
                  <RelativeTime value={message.created_at} />
                </p>
                <EditorialMarkdown>{message.body}</EditorialMarkdown>
                {message.kind === 'question' && message.question_state === 'open' && (
                  <p className="question-meta">Question, not answered yet</p>
                )}
                <MessageNotes message={message} />
                <MessageComposer reply={message} worker={worker} />
              </div>
            </li>
          ))}
        </ol>
      </ReadState>
      {(paging.number > 1 || query.data?.has_more) && (
        <Pager paging={paging} page={query.data} label="messages" busy={query.isFetching} />
      )}
    </section>
  );
}
