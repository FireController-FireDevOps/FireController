import { useState } from 'react';
import type { FormEvent } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { ApiError } from './api';
import { ActionNotice, useBrowserAction } from './browser-actions';
import { DetailJoin } from './detail-separator';
import { EditorialMarkdown } from './editorial-markdown';
import { RelativeTime } from './relative-time';
import type { PageConversation, PageQuestion, PageQuestions } from './types';
import { ReadState, signalFor, useWorkspace } from './workspace';
import './page-questions.css';

export type QuestionPage = { page: PageQuestionKind; pageId: string };
export type PageQuestionKind = 'pull' | 'job';
type AskInput = QuestionPage & { question: string; conversationId: string };

const stateLabels: Record<PageQuestion['state'], string> = { open: 'Open', answered: 'Answered', closed: 'Closed' };

function AskForm({
  page,
  pageId,
  conversationId = '',
  label,
  onSent,
}: QuestionPage & { conversationId?: string; label: string; onSent: (notice: string) => void }) {
  const { session, key } = useWorkspace();
  const queryClient = useQueryClient();
  const [open, setOpen] = useState(false);
  const [question, setQuestion] = useState('');
  const action = useBrowserAction<AskInput, Awaited<ReturnType<typeof session.api.askPageQuestion>>>(
    JSON.stringify(['ask', page, pageId, conversationId]),
    (input, actionKey, signal) => session.api.askPageQuestion(input, actionKey, signal),
    async (receipt) => {
      onSent(receipt.worker_notice?.message ?? '');
      setQuestion('');
      setOpen(false);
      await queryClient.invalidateQueries({ queryKey: [...key, 'page-questions', page, pageId] });
    },
  );
  const shown = open || action.locked;
  const submit = (event: FormEvent) => {
    event.preventDefault();
    void action.run({ page, pageId, question, conversationId });
  };
  return (
    <div className="page-question-ask" data-browser-dirty={Boolean(question)}>
      <button type="button" aria-expanded={shown} disabled={action.locked} onClick={() => setOpen((value) => !value)}>
        {label}
      </button>
      {shown && (
        <form className="browser-action-form" data-browser-draft onSubmit={submit}>
          <label>
            Question
            <textarea
              value={action.retained?.input.question ?? question}
              onChange={(event) => setQuestion(event.target.value)}
              disabled={action.locked}
              required
              autoFocus
              maxLength={2000}
              rows={3}
            />
          </label>
          <button className="primary" type="submit" disabled={action.busy || (!action.locked && !question.trim())}>
            {action.busy ? 'Sending…' : action.locked ? 'Retry exact send' : 'Send'}
          </button>
          {action.error instanceof ApiError && action.error.code === 'no_role_holder' ? (
            <p className="notice" role="alert">
              This project has no coordinator to answer. Set the coordinator role on a worker’s page first.
            </p>
          ) : (
            <ActionNotice error={action.error} />
          )}
        </form>
      )}
    </div>
  );
}

type OnSent = { onSent: (notice: string) => void };
function Conversation({
  value,
  target,
  canAsk,
  onSent,
}: OnSent & { value: PageConversation; target: QuestionPage; canAsk: boolean }) {
  return (
    <li>
      {value.questions.map((question) => (
        <div key={question.id} className="page-question">
          <p className="page-question-text">{question.question}</p>
          <p className="page-question-detail">
            <span className={`badge ${question.state === 'open' ? 'status-active' : 'neutral'}`}>
              {stateLabels[question.state]}
            </span>
            <RelativeTime value={question.created_at} />
          </p>
          {question.close_reason && <p className="page-question-reply">{question.close_reason}</p>}
          {question.replies.map((reply) => (
            <div key={reply.id} className="page-question-reply">
              <p className="page-question-detail">
                <DetailJoin parts={[<strong>{reply.worker_name}</strong>, <RelativeTime value={reply.created_at} />]} />
              </p>
              <EditorialMarkdown>{reply.body}</EditorialMarkdown>
            </div>
          ))}
        </div>
      ))}
      {canAsk && value.questions.at(-1)?.state !== 'open' && (
        <AskForm {...target} conversationId={value.conversation_id} label="Reply" onSent={onSent} />
      )}
    </li>
  );
}

function PageQuestionList({
  value,
  target,
  canAsk,
  onSent,
}: OnSent & {
  value: PageQuestions;
  target: QuestionPage;
  canAsk: boolean;
}) {
  if (!value.items.length) return null;
  return (
    <section className="panel page-questions" aria-label="Questions">
      <div className="section-heading">
        <h3>Questions</h3>
      </div>
      <ul>
        {value.items.map((item) => (
          <Conversation key={item.conversation_id} value={item} target={target} canAsk={canAsk} onSent={onSent} />
        ))}
      </ul>
      {value.truncated && <p className="notice">Older questions are left out.</p>}
    </section>
  );
}

/** Asks the project's coordinator about this page and shows the replies here. */
export function AskAboutThis(target: QuestionPage) {
  const { session, key } = useWorkspace();
  // Kept here because a reply's own form goes away once it is sent.
  const [notice, setNotice] = useState('');
  const read = useQuery({
    queryKey: [...key, 'page-questions', target.page, target.pageId],
    queryFn: ({ signal }) => session.api.pageQuestions(target.page, target.pageId, signalFor(session, signal)),
    staleTime: Infinity,
  });
  const canAsk = session.api.browserCapabilities.allow_writes;
  return (
    <>
      {canAsk && <AskForm {...target} label="Ask about this" onSent={setNotice} />}
      {notice && (
        <ActionNotice error={null} done>
          Question sent. {notice}
        </ActionNotice>
      )}
      <ReadState error={read.error} loading={false} empty={false} retained>
        {read.data && <PageQuestionList value={read.data} target={target} canAsk={canAsk} onSent={setNotice} />}
      </ReadState>
    </>
  );
}
