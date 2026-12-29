import { records, useRecord } from './project-reads';
import { useEffect, useState } from 'react';
import type { FormEvent } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { ApiError } from './api';
import { ActionNotice, useBrowserAction } from './browser-actions';
import { ReadState, useWorkspace } from './workspace';
import type { WorkerRoleBrief } from './generated/api-types';

type EditInput = { actor: string; expectedRevision: number; body: string };
type BriefDraft = Omit<EditInput, 'actor'>;

// One free-text "who I am and how I work" per worker; see docs/worker-role.md.
export function WorkerRoleBriefPanel({ workerId, editable }: { workerId: string; editable: boolean }) {
  const { session, key } = useWorkspace();
  const client = useQueryClient();
  const queryKey = [...key, 'worker-role-brief', workerId];
  const brief = useRecord(records.brief, workerId);
  const [draft, setDraft] = useState<BriefDraft>();
  const slot = JSON.stringify(['worker-role-brief', workerId]);
  const action = useBrowserAction<EditInput, { id: string; revision: number; outcome: string }>(
    slot,
    (input, actionKey, signal) =>
      session.api.replaceWorkerRoleBrief(workerId, input.actor, input.expectedRevision, input.body, actionKey, signal),
    async () => {
      setDraft(undefined);
      await client.invalidateQueries({ queryKey });
    },
  );
  const input = action.retained?.input ?? draft;
  const conflict =
    action.error instanceof ApiError &&
    action.error.status === 409 &&
    !action.error.outcomeUnknown &&
    action.error.code === 'role_brief_revision_conflict';
  // An independent metadata read may also have advanced while editing. Keep
  // the conflict visible when the draft text changes, not merely the notice.
  const needsReconcile =
    conflict || (!action.locked && Boolean(draft && brief.data && draft.expectedRevision !== brief.data.revision));
  const current =
    brief.isSuccess &&
    !brief.isFetching &&
    !brief.isStale &&
    !brief.isPlaceholderData &&
    brief.data?.worker_id === workerId &&
    brief.data.revision !== input?.expectedRevision
      ? brief.data
      : undefined;
  const canReconcile = editable && !action.locked && !action.busy && needsReconcile && draft && current;
  const refetchBrief = brief.refetch;
  // A known stale revision is useful even when the event feed was offline.
  // Refresh the read independently; never replace a draft or retained action.
  useEffect(() => {
    if (conflict) void refetchBrief();
  }, [conflict, action.error, refetchBrief]);
  function submit(event: FormEvent) {
    event.preventDefault();
    if (!input || !editable || action.busy || (!action.locked && needsReconcile)) return;
    void action.run(
      action.retained?.input ?? {
        expectedRevision: input.expectedRevision,
        body: input.body,
        actor: session.worker?.id ?? '',
      },
    );
  }
  function reconcile() {
    if (!canReconcile || !draft || !current || session.controller.signal.aborted || session.actions.get(slot)) return;
    // Adopt only the read that the user actually compared. A newer cache
    // update or an invalidation between render and click requires another look.
    const state = client.getQueryState<WorkerRoleBrief>(queryKey);
    if (state?.status !== 'success' || state.fetchStatus !== 'idle' || state.isInvalidated || state.data !== current)
      return;
    setDraft({ expectedRevision: current.revision, body: draft.body });
    action.clearNotice();
  }
  return (
    <section className="panel worker-role-brief">
      <p className="eyebrow">Role brief</p>
      <ReadState error={brief.error} loading={brief.isPending} empty={false}>
        {brief.data &&
          !input &&
          (brief.data.body ? (
            <p className="worker-role-brief-body">{brief.data.body}</p>
          ) : (
            <p className="muted">
              No role brief yet. It holds who this worker is and how it works, and the worker reads it explicitly after
              starting a chat.
            </p>
          ))}
        {brief.data && editable && !input && !brief.isFetching && !brief.isError && (
          <button
            type="button"
            onClick={() => {
              action.clearNotice();
              setDraft({ expectedRevision: brief.data.revision, body: brief.data.body });
            }}
          >
            {brief.data.body ? 'Edit role brief' : 'Write role brief'}
          </button>
        )}
      </ReadState>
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
                if (!needsReconcile) action.clearNotice();
                setDraft({ expectedRevision: input.expectedRevision, body: event.target.value });
              }}
            />
          </label>
          {needsReconcile && (
            <p className="notice" role="alert">
              {action.locked
                ? 'The latest retry was refused because the role brief changed.'
                : 'The role brief changed since you opened it. Reload the current text before editing again.'}
            </p>
          )}
          {needsReconcile && (
            <div>
              {brief.isFetching ? (
                <p role="status">Reading the current role brief…</p>
              ) : (
                current && (
                  <div>
                    <p className="field-note">Current role brief (revision {current.revision})</p>
                    <p className="worker-role-brief-body">{current.body}</p>
                  </div>
                )
              )}
              <button type="button" disabled={brief.isFetching} onClick={() => void refetchBrief()}>
                Reload current text
              </button>
              {canReconcile && (
                <button type="button" onClick={reconcile}>
                  Use revision {current.revision} and keep my draft
                </button>
              )}
            </div>
          )}
          {action.retained?.uncertain && (
            <p className="notice" role="alert">
              The earlier role brief save result is unknown. Retry only the retained text and recovery key:{' '}
              <code>{action.retained.key}</code>.
            </p>
          )}
          <div className="action-buttons">
            <button
              className="primary"
              type="submit"
              disabled={
                !editable || action.busy || (!action.locked && (needsReconcile || input.body === brief.data?.body))
              }
            >
              {action.busy ? 'Saving…' : action.locked ? 'Retry save' : 'Save role brief'}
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
          </div>
        </form>
      )}
      <ActionNotice error={conflict ? undefined : action.error} done={action.done}>
        Role brief saved.
      </ActionNotice>
    </section>
  );
}
