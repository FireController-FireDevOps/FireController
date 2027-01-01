import { FormButtons } from './form-actions';
import { TryAgain } from './recovery-notice';
import { records, useRecord } from './project-reads';
import { useEffect, useState } from 'react';
import type { FormEvent } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { ApiError } from './api';
import { ActionNotice, useBrowserAction } from './browser-actions';
import { ReadState, useWorkspace } from './workspace';

type EditInput = { actor: string; expectedRevision: number; body: string };

// One free-text "who I am and how I work" per worker; see docs/worker-role.md.
export function WorkerRoleBriefPanel({ workerId, editable }: { workerId: string; editable: boolean }) {
  const { session, key } = useWorkspace();
  const client = useQueryClient();
  const queryKey = [...key, records.brief.key, workerId];
  const [draft, setDraft] = useState<{ expectedRevision: number; body: string }>();
  const action = useBrowserAction<EditInput, { id: string; revision: number; outcome: string }>(
    JSON.stringify(['worker-role-brief', workerId]),
    (input, actionKey, signal) =>
      session.api.replaceWorkerRoleBrief(workerId, input.actor, input.expectedRevision, input.body, actionKey, signal),
    async () => {
      setDraft(undefined);
      await client.invalidateQueries({ queryKey });
    },
  );
  const input = action.retained?.input ?? draft;
  const conflict = action.error instanceof ApiError && action.error.code === 'role_brief_revision_conflict';
  // The conflict effect below already requests a fresh read.
  const brief = useRecord(records.brief, workerId, { refetchOnMount: conflict ? false : 'always' });
  const newer = input && brief.data?.revision !== input.expectedRevision ? brief.data : undefined;
  const unread = !newer && Boolean(brief.error) && !brief.isFetching;
  const refetch = brief.refetch;
  // The save was refused because the text changed, so read it again: the event feed may have missed it.
  useEffect(() => {
    if (conflict) void refetch();
  }, [conflict, action.error, refetch]);
  function submit(event: FormEvent) {
    event.preventDefault();
    if (!input || !editable || (conflict && !action.locked)) return;
    void action.run(action.retained?.input ?? { ...input, actor: session.worker?.id ?? '' });
  }
  const notice = (
    <ActionNotice action={action} error={conflict && !action.locked ? undefined : action.error} done={action.done} />
  );
  const same = input?.body === brief.data?.body;
  const canEdit = Boolean(brief.data && editable && !input);
  return (
    <section className="panel worker-role-brief">
      <h3>Standing instructions</h3>
      <ReadState read={brief} error={brief.error} loading={brief.isPending} empty={false}>
        {brief.data &&
          !input &&
          (brief.data.body ? (
            <Instructions key={brief.data.revision} body={brief.data.body} />
          ) : (
            <p className="muted">
              None yet. A worker reads these at the start of every chat: who it is and how it works.
            </p>
          ))}
        {brief.data && canEdit && (
          <FormButtons notice={notice}>
            <button
              type="button"
              onClick={() => {
                action.clearNotice();
                setDraft({ expectedRevision: brief.data.revision, body: brief.data.body });
              }}
            >
              {brief.data.body ? 'Edit' : 'Write instructions'}
            </button>
          </FormButtons>
        )}
      </ReadState>
      {!input && !canEdit && notice}
      {input && (
        <form
          className="browser-action-form"
          data-browser-draft
          data-browser-dirty={input.body !== brief.data?.body}
          data-browser-busy={action.busy}
          onSubmit={submit}
        >
          <label>
            Who this worker is and how it works
            <textarea
              autoFocus
              rows={10}
              value={input.body}
              disabled={action.locked}
              onChange={(event) => {
                // A refused save stays refused until the newer text is dealt with.
                if (!conflict) action.clearNotice();
                setDraft({ expectedRevision: input.expectedRevision, body: event.target.value });
              }}
            />
          </label>
          {conflict && (
            <p className="notice" role="alert">
              {action.locked
                ? 'The latest retry was refused because the instructions changed.'
                : newer
                  ? 'The instructions changed since you opened them. Keep your draft to save it over the current text below, or cancel to drop it.'
                  : unread
                    ? 'The instructions changed since you opened them, and the current text could not be loaded. Your draft is still here.'
                    : 'The instructions changed since you opened them. Loading the current text…'}
            </p>
          )}
          {conflict && !action.locked && unread && <TryAgain onClick={() => void refetch()} />}
          {conflict && newer && (
            <>
              <p className="field-note">Current text (revision {newer.revision})</p>
              <p className="worker-role-brief-body">{newer.body}</p>
              {editable && !action.locked && !action.busy && !brief.isFetching && (
                <button
                  type="button"
                  onClick={() => {
                    setDraft({ expectedRevision: newer.revision, body: input.body });
                    action.clearNotice();
                  }}
                >
                  Keep my draft instead
                </button>
              )}
            </>
          )}
          {action.retained?.uncertain && (
            <details>
              <summary>Recovery details</summary>
              <code>{action.retained.key}</code>
            </details>
          )}
          <FormButtons reason={!action.locked && !conflict && same && 'No changes yet.'} notice={notice}>
            <button className="primary" type="submit" disabled={!editable || action.locked || conflict || same}>
              {action.busy ? 'Saving…' : 'Save instructions'}
            </button>
            {!action.locked && (
              <button
                type="button"
                onClick={() => {
                  setDraft(undefined);
                  action.clearNotice();
                }}
              >
                Cancel
              </button>
            )}
          </FormButtons>
        </form>
      )}
    </section>
  );
}

const longText = 700;
/** Long instructions start folded, so the rest of the page is in reach. */
function Instructions({ body }: { body: string }) {
  const long = body.length > longText || body.split('\n').length > 12;
  const [all, setAll] = useState(false);
  return (
    <>
      <p className={`worker-role-brief-body${long && !all ? ' worker-role-brief-short' : ''}`}>{body}</p>
      {long && (
        <button type="button" className="text-button" aria-expanded={all} onClick={() => setAll(!all)}>
          {all ? 'Show less' : 'Show all'}
        </button>
      )}
    </>
  );
}
