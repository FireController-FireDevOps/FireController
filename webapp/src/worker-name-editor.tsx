import { FormButtons } from './form-actions';
import { records } from './project-reads';
import { useRef, useState } from 'react';
import type { FormEvent } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import type { QueryClient, QueryKey } from '@tanstack/react-query';
import { ApiError } from './api';
import { ActionNotice, useRefreshOnConflict, useBrowserAction } from './browser-actions';
import { useWorkspace } from './workspace';
import type { Worker } from './types';

type NameDraft = { expectedName: string; name: string };

// A reload is scoped to the exact draft that requested it. Cancel, editing,
// reopening, or another completed reload invalidates the pending result.
export async function reloadWorkerNameDraft(
  draft: NameDraft,
  read: () => Promise<string | undefined>,
  currentDraft: () => NameDraft | undefined,
  apply: (draft: NameDraft) => void,
) {
  const name = await read();
  if (name !== undefined && currentDraft() === draft) apply({ expectedName: name, name: draft.name });
}

export async function readCurrentWorkerName(client: QueryClient, detailKey: QueryKey) {
  try {
    await client.invalidateQueries({ queryKey: detailKey, exact: true }, { throwOnError: true });
  } catch {
    return undefined;
  }
  // Inactive or paused reads can finish invalidation without fetching fresh data.
  const state = client.getQueryState<Worker>(detailKey);
  return state?.status === 'success' && !state.isInvalidated && state.fetchStatus === 'idle'
    ? state.data?.name
    : undefined;
}

type RenameInput = { actor: string; expectedName: string; name: string };

export function WorkerNameEditor({ worker, editable = true }: { worker: Worker; editable?: boolean }) {
  const { session, key } = useWorkspace();
  const client = useQueryClient();
  const [draft, storeDraft] = useState<NameDraft>();
  const currentDraft = useRef(draft);
  function setDraft(next: NameDraft | undefined) {
    currentDraft.current = next;
    storeDraft(next);
  }
  const detailKey = [...key, records.worker.key, worker.id];
  const action = useBrowserAction<RenameInput, Pick<Worker, 'id' | 'name'>>(
    JSON.stringify(['rename-worker', worker.id]),
    (input, actionKey, signal) =>
      session.api.renameWorker(worker.id, input.actor, input.expectedName, input.name, actionKey, signal),
    async () => {
      setDraft(undefined);
      await Promise.all([
        client.invalidateQueries({ queryKey: detailKey }),
        client.invalidateQueries({ queryKey: [...key, 'workers'] }),
        client.invalidateQueries({ queryKey: [...key, 'delivery'] }),
      ]);
    },
  );
  const input = action.retained?.input ?? draft;
  const allowed =
    editable &&
    session.api.browserCapabilities.allow_writes &&
    session.api.browserCapabilities.can_edit_presentation &&
    !worker.retired &&
    !session.worker?.retired;
  const refusal = action.error instanceof ApiError && !action.error.outcomeUnknown ? action.error.code : '';
  const stale = Boolean(draft && draft.expectedName !== worker.name);
  function submit(event: FormEvent) {
    event.preventDefault();
    if (!input || !allowed || action.locked) return;
    void action.run(
      action.retained?.input ?? {
        ...input,
        expectedName: input.expectedName,
        name: input.name.trim(),
        actor: session.worker?.id ?? '',
      },
    );
  }
  useRefreshOnConflict(action, () => {
    if (refusal === 'worker_name_changed') void useCurrentName();
  });
  async function useCurrentName() {
    if (!allowed || !draft || action.locked) return;
    await reloadWorkerNameDraft(
      draft,
      () => readCurrentWorkerName(client, detailKey),
      () => currentDraft.current,
      (next) => {
        setDraft(next);
      },
    );
  }

  const notice = (
    <ActionNotice
      action={action}
      error={
        !action.locked && (stale || refusal === 'worker_name_changed' || refusal === 'worker_already_configured')
          ? undefined
          : action.error
      }
      done={action.done}
    />
  );
  const same = input?.name.trim() === input?.expectedName;
  return (
    <>
      {!input && !allowed && notice}
      {!input && allowed && (
        <FormButtons notice={notice}>
          <button
            type="button"
            onClick={() => {
              action.clearNotice();
              setDraft({ expectedName: worker.name, name: worker.name });
            }}
          >
            Rename
          </button>
        </FormButtons>
      )}
      {input && (
        <form
          className="browser-action-form"
          data-browser-draft
          data-browser-dirty={input.name !== input.expectedName}
          data-browser-busy={action.busy}
          onSubmit={submit}
        >
          <label>
            Display name
            <input
              autoFocus
              value={input.name}
              disabled={action.locked}
              required
              maxLength={200}
              onChange={(event) => {
                action.clearNotice();
                setDraft({ expectedName: worker.name, name: event.target.value });
              }}
            />
          </label>
          {(stale || refusal === 'worker_name_changed') && !action.locked && (
            <p className="notice" role="alert">
              The worker name changed to {worker.name}. Your edit is still here.
            </p>
          )}
          {refusal === 'worker_already_configured' && !action.locked && (
            <p className="notice" role="alert">
              An active worker already uses this name.
            </p>
          )}
          {refusal === 'worker_name_changed' && action.locked && (
            <p className="notice" role="alert">
              The latest retry was refused because the worker name changed.
            </p>
          )}
          {refusal === 'worker_already_configured' && action.locked && (
            <p className="notice" role="alert">
              The latest retry was refused because an active worker already uses this name.
            </p>
          )}
          {action.retained?.uncertain && (
            <details>
              <summary>Recovery details</summary>
              <code>{action.retained.key}</code>
            </details>
          )}
          <FormButtons
            reason={
              !action.locked && !stale && (!input.name.trim() ? 'Enter a name first.' : same && 'No changes yet.')
            }
            notice={notice}
          >
            <button
              className="primary"
              type="submit"
              disabled={stale || !allowed || action.locked || !input.name.trim() || same}
            >
              {action.busy ? 'Saving…' : 'Save name'}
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
    </>
  );
}
