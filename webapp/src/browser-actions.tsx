import { SaveFailure } from './recovery-notice';
import { type DraftOwner, draftConfirmation, readDraft, saveDraft, useBrowserDraft } from './browser-drafts';
import { CodexWait } from './codex-wait';
import { useCallback, useEffectEvent, useEffect, useRef, useState, useSyncExternalStore } from 'react';
import type { FormEvent, ReactNode } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { ApiError } from './api';
import { newSessionID } from './browser-session';
import { signalFor, useWorkspace } from './workspace';
import type { Message, WorkerInbox } from './types';
import './browser-actions.css';

export type RetainedAction<T> = {
  key: string;
  input: T;
  running: boolean;
  uncertain: boolean;
  error?: unknown;
  promise?: Promise<unknown>;
};

// A connection's memory holds at most 32 unresolved actions. It survives local
// worker/route remounts, never enters browser storage and never retries itself.
export class BrowserActionMemory {
  private readonly actions = new Map<string, RetainedAction<unknown>>();
  private readonly listeners = new Set<() => void>();
  private currentRevision = 0;
  constructor(private readonly newKey = () => `browser_action_${newSessionID()}`) {}
  subscribe(listener: () => void): () => void {
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  }
  get unresolved(): number {
    return this.actions.size;
  }
  get revision(): number {
    return this.currentRevision;
  }
  private changed(): void {
    this.currentRevision++;
    for (const listener of this.listeners) listener();
  }
  get<T>(slot: string): RetainedAction<T> | undefined {
    return this.actions.get(slot) as RetainedAction<T> | undefined;
  }
  // Only volatile local targets, keys and inputs; never a promise, transport
  // error or credential.
  recoveryEntries(): { slot: string; key: string; input: unknown; running: boolean }[] {
    return [...this.actions.entries()].map(([slot, action]) => ({
      slot,
      key: action.key,
      input: structuredClone(action.input),
      running: action.running,
    }));
  }
  run<T, R>(
    slot: string,
    input: T,
    execute: (input: T, key: string, signal: AbortSignal) => Promise<R>,
    signal: AbortSignal,
    owner?: DraftOwner,
  ): Promise<R> {
    let action = this.get<T>(slot);
    if (action?.running) return action.promise as Promise<R>;
    if (signal.aborted) return Promise.reject(new ApiError('cancelled', 'The action view was closed.'));
    if (!action) {
      if (this.actions.size >= 32)
        return Promise.reject(new ApiError('action_capacity', 'Retry an unresolved action before starting another.'));
      action = { key: this.newKey(), input: structuredClone(input), running: false, uncertain: false };
      this.actions.set(slot, action);
    }
    const retained = action;
    const confirmDraft = draftConfirmation(owner, slot);
    retained.running = true;
    retained.error = undefined;
    this.changed();
    retained.promise = Promise.resolve()
      .then(() => execute(retained.input, retained.key, signal))
      .then(
        (value) => {
          retained.running = false;
          confirmDraft?.();
          this.actions.delete(slot);
          this.changed();
          return value;
        },
        (error) => {
          retained.running = false;
          retained.error = error;
          // A later refusal usually leaves the original write uncertain.
          // The grant check runs after receipt replay. A confirmed change
          // means this exact edit is stale and must not be retried.
          retained.uncertain = retained.uncertain || !(error instanceof ApiError) || error.outcomeUnknown;
          if (!retained.uncertain || credentialAccessChanged(error)) this.actions.delete(slot);
          this.changed();
          throw error;
        },
      );
    return retained.promise as Promise<R>;
  }
}

export type DetachedBrowserActionRecovery = {
  project: { id: string; handle?: string };
  instanceId: string;
  /** The login that made them. Another login neither sees nor retries them. */
  login: string | undefined;
  actions: BrowserActionMemory;
};

// Actions kept for the logins this tab had, at most one entry for each. `shown`
// belongs to the login that lost access last. The others stay out of sight
// until their login signs in again.
export type KeptBrowserActions = {
  shown: DetachedBrowserActionRecovery | null;
  others: DetachedBrowserActionRecovery[];
};
export const nothingKept: KeptBrowserActions = { shown: null, others: [] };

function unresolvedKept(kept: KeptBrowserActions): DetachedBrowserActionRecovery[] {
  return [...(kept.shown ? [kept.shown] : []), ...kept.others].filter((entry) => entry.actions.unresolved > 0);
}

export function keptActionCount(kept: KeptBrowserActions): number {
  return unresolvedKept(kept).reduce((sum, entry) => sum + entry.actions.unresolved, 0);
}

/** A login lost access: show what it left, if anything, and hide the rest. */
export function keepActions(
  kept: KeptBrowserActions,
  login: string | undefined,
  left: DetachedBrowserActionRecovery | null,
): KeptBrowserActions {
  const all = unresolvedKept(kept);
  return {
    shown: left ?? keptActionsOf(kept, login),
    others: all.filter((entry) => !login || entry.login !== login),
  };
}

export function keptActionsOf(
  kept: KeptBrowserActions,
  login: string | undefined,
): DetachedBrowserActionRecovery | null {
  if (!login) return null;
  return unresolvedKept(kept).find((entry) => entry.login === login) ?? null;
}

/** A login signed in and took its own actions back. */
export function takeKeptActions(kept: KeptBrowserActions, login: string | undefined): KeptBrowserActions {
  return { shown: null, others: unresolvedKept(kept).filter((entry) => !login || entry.login !== login) };
}

// When access ends, pending or uncertain actions stay in this tab so they can
// be retried with their original keys. The old connection and its
// authorization are never kept.
export function detachBrowserActions(session: DetachedBrowserActionRecovery): DetachedBrowserActionRecovery | null {
  return session.actions.unresolved > 0
    ? {
        project: { id: session.project.id, handle: session.project.handle },
        instanceId: session.instanceId,
        login: session.login,
        actions: session.actions,
      }
    : null;
}

// A new connection adopts its own login's retained actions only for the same
// project and service, and only with changes enabled.
export function recoverBrowserActions(
  recovery: DetachedBrowserActionRecovery | null,
  projectID: string,
  instanceID: string,
  allowWrites: boolean,
): BrowserActionMemory | undefined {
  if (!recovery?.actions.unresolved) return undefined;
  if (recovery.project.id !== projectID || recovery.instanceId !== instanceID)
    throw new ApiError(
      'action_recovery_binding',
      'Connect to the original project and service to recover the pending actions, or discard them.',
    );
  if (!allowWrites)
    throw new ApiError(
      'action_recovery_permission',
      'Connect with changes enabled to recover the pending actions, or discard them.',
    );
  return recovery.actions;
}

/** Render again when a retained action starts, settles or goes away. */
export function useActionRevision(actions: BrowserActionMemory): void {
  useSyncExternalStore(
    useCallback((listener: () => void) => actions.subscribe(listener), [actions]),
    () => actions.revision,
    () => actions.revision,
  );
}

export function ActionRecoveryDetails({
  actions,
  projectID,
  instanceID,
}: {
  actions: BrowserActionMemory;
  projectID: string;
  instanceID: string;
}) {
  useActionRevision(actions);
  if (!actions.unresolved) return null;
  return (
    <details>
      <summary>Show what is waiting</summary>
      <p>
        Project: <code>{projectID}</code>. Service: <code>{instanceID}</code>.
      </p>
      {actions.recoveryEntries().map((entry) => (
        <div key={entry.slot}>
          <p>
            Action: <code>{entry.slot}</code>; key: <code>{entry.key}</code>
            {entry.running ? ' (still running)' : ' (result unknown)'}
          </p>
          <pre>{JSON.stringify(entry.input, null, 2)}</pre>
        </div>
      ))}
    </details>
  );
}

export function DetachedActionNotice({
  recovery,
  discard,
}: {
  recovery: DetachedBrowserActionRecovery;
  discard(): void;
}) {
  const actions = recovery.actions;
  useActionRevision(actions);
  if (!actions.unresolved) return null;
  return (
    <section className="notice" role="status" aria-label="Actions waiting after access ended">
      <p>
        Access ended, but {actions.unresolved} action{actions.unresolved === 1 ? ' is' : 's are'} still running or
        {actions.unresolved === 1 ? ' has' : ' have'} an unknown result in this tab. Sign in to the same project with
        the same login and changes enabled, then retry from the original view. Nothing is sent automatically.
      </p>
      <button type="button" onClick={discard}>
        Discard these actions
      </button>
    </section>
  );
}

/** Tells the login that is signed in that another one left something, never what. */
export function OtherLoginActionNotice({ kept, discard }: { kept: KeptBrowserActions; discard(): void }) {
  if (!keptActionCount(kept)) return null;
  return (
    <section className="notice" role="status" aria-label="Actions waiting for another login">
      <p>Another login left a change with an unknown result in this tab. Sign in with that login to finish it.</p>
      <button type="button" onClick={discard}>
        Discard it
      </button>
    </section>
  );
}

export function credentialAccessChanged(error: unknown): boolean {
  return (
    error instanceof ApiError &&
    !error.outcomeUnknown &&
    error.status === 409 &&
    error.code === 'credential_permissions_changed'
  );
}

export function actionEndsAccess(error: unknown): boolean {
  return (
    error instanceof ApiError &&
    (error.status === 401 ||
      ['unauthorized', 'instance_mismatch', 'browser_session_expired', 'credential_revoked'].includes(error.code))
  );
}
export function actionErrorText(error: unknown): string {
  if (error instanceof ApiError) {
    if (error.outcomeUnknown) return 'We can’t tell if this saved.';
    if (error.status === 403)
      return 'This login isn’t allowed to do that, so nothing changed. Sign in with one that is, or ask someone who manages the project.';
    if (error.code === 'no_role_holder')
      return 'This role has no active holder. Choose a worker directly or assign the role before sending.';
    if (error.code === 'job_unassigned') return 'This job has no assigned worker. Choose a worker or role instead.';
    if (error.code === 'role_limit')
      return 'This project already has the most role names it can hold. Reuse an existing role name; vacating a role does not free its name.';
    if (error.code === 'worker_already_configured')
      return 'An active worker already uses this name. Choose a different name.';
    if (error.code === 'worker_retired')
      return 'This worker is retired. Select an active worker for new coordination work.';
    if (error.status === 409) return 'The record changed. Your change wasn’t saved.';
    if (error.code === 'invalid_request') return 'Your change wasn’t saved. Check the values you entered.';
    if (error.code === 'login_worker_required')
      return 'Say which worker this login acts as, or choose every worker, then try again.';
    if (error.code === 'action_capacity') return 'Retry an unresolved action before starting another.';
    if (actionEndsAccess(error)) return 'Access ended. Connect again to verify this project.';
  }
  return 'Your change wasn’t saved.';
}

export function useBrowserAction<T, R>(
  slot: string,
  execute: (input: T, key: string, signal: AbortSignal) => Promise<R>,
  success: (result: R) => void | Promise<void>,
  /** Let a sent change finish when its view goes away; ending the session still cancels it. */
  { outlivesView = false } = {},
) {
  const { session, fail } = useWorkspace();
  const controller = useRef(new AbortController());
  const active = useRef(true);
  useSyncExternalStore(
    useCallback((listener) => session.actions.subscribe(listener), [session.actions]),
    () => session.actions.revision,
    () => session.actions.revision,
  );
  // Known refusals can be tried again only from this view and until the next edit.
  const [failure, setFailure] = useState<{ error: unknown; slot: string; actions: BrowserActionMemory; input: T }>();
  const attempted = failure?.slot === slot && failure.actions === session.actions ? failure : undefined;
  const [done, setDone] = useState(false);
  useEffect(() => {
    active.current = true;
    controller.current = new AbortController();
    return () => {
      active.current = false;
      controller.current.abort();
    };
  }, []);
  const retained = session.actions.get<T>(slot);
  const run = async (input: T) => {
    if (session.actions.get<T>(slot)?.running) return;
    setDone(false);
    setFailure(undefined);
    const pending = session.actions.run(
      slot,
      input,
      execute,
      outlivesView ? session.controller.signal : signalFor(session, controller.current.signal),
      session.binding,
    );
    let result: R;
    try {
      result = await pending;
    } catch (error) {
      if (!active.current || controller.current.signal.aborted || session.controller.signal.aborted) return;
      // The retained action owns its own error, including after a remount.
      if (!session.actions.get(slot)) setFailure({ error, slot, actions: session.actions, input });
      if (actionEndsAccess(error)) fail(error);
      return;
    }
    // A failed refresh after a confirmed write must never offer to send it again.
    if (session.controller.signal.aborted || (!outlivesView && (!active.current || controller.current.signal.aborted)))
      return;
    if (active.current) setDone(true);
    try {
      await success(result);
    } catch (error) {
      if (active.current && actionEndsAccess(error)) fail(error);
    }
  };
  return {
    run,
    retained,
    retry: () => {
      // Unknown writes always use the original input and key, including after remount.
      const previous = session.actions.get<T>(slot) ?? attempted;
      if (previous) void run(previous.input);
    },
    error: retained ? retained.error : attempted?.error,
    done,
    busy: retained?.running ?? false,
    locked: Boolean(retained),
    clearNotice: () => {
      setFailure(undefined);
      setDone(false);
    },
  };
}

export type ActionRecovery = { error: unknown; busy: boolean; locked: boolean; retry: () => void };

export function useRefreshOnConflict(action: ActionRecovery, refresh: () => void) {
  const reload = useEffectEvent(refresh);
  const conflict = !action.locked && action.error instanceof ApiError && action.error.status === 409;
  useEffect(() => {
    if (conflict) reload();
  }, [action.error, conflict]);
  return conflict;
}

export function canRetryAction({ error, locked }: ActionRecovery) {
  return (
    Boolean(error) &&
    (locked ||
      !(error instanceof ApiError && (error.status === 403 || error.status === 409 || actionEndsAccess(error))))
  );
}

export function ActionNotice({
  error,
  done,
  children,
  action,
}: {
  error: unknown;
  done?: boolean;
  children?: ReactNode;
  action?: ActionRecovery;
}) {
  if (error && action && canRetryAction(action))
    return (
      <SaveFailure name="This" uncertain={action.locked} changed={false} retry={action.retry} disabled={action.busy} />
    );

  if (error)
    return (
      <p className="notice" role="alert">
        {actionErrorText(error)}
      </p>
    );
  return done ? (
    <p className="action-success" role="status">
      {children ?? 'Action recorded.'}
    </p>
  ) : null;
}

type SendInput = { worker: string; recipient: string; body: string; replyTo: string };
/** The older way to step in: writing as the worker itself. */
export function MessageComposer({
  reply,
  worker: sender,
  expanded = false,
}: {
  reply?: Message;
  /** The form without its button, for a place that is opened already. */
  expanded?: boolean;
  worker: Pick<WorkerInbox, 'worker_id' | 'name' | 'retired'>;
}) {
  const { session, key } = useWorkspace();
  const queryClient = useQueryClient();
  const worker = sender.worker_id;
  const slot = JSON.stringify([worker, 'send', reply?.id ?? 'new']);
  const [open, setOpen] = useState(() => Boolean(readDraft(session.binding, slot)));
  const [recipient, setRecipient] = useState(() => readDraft(session.binding, slot + '-recipient'));
  const [body, setBody] = useBrowserDraft(session.binding, slot);
  const [savedRecipient, setSavedRecipient] = useState('');
  const [workerNotice, setWorkerNotice] = useState('');
  const replyRecipient =
    reply && reply.origin_kind !== 'controller'
      ? reply.sender_worker_id === worker
        ? reply.recipient_worker_id
        : reply.sender_worker_id
      : '';
  const action = useBrowserAction<SendInput, Awaited<ReturnType<typeof session.api.sendMessage>>>(
    slot,
    (input, actionKey, signal) =>
      session.api.sendMessage(input.worker, input.recipient, input.body, input.replyTo, actionKey, signal),
    async (receipt) => {
      setOpen(true);
      setBody('');
      setSavedRecipient(recipient);
      setWorkerNotice(receipt.worker_notice?.state === 'out_of_usage' ? '' : (receipt.worker_notice?.message ?? ''));
      await queryClient.invalidateQueries({ queryKey: [...key, 'inbox'] });
      if (reply) await queryClient.invalidateQueries({ queryKey: [...key, 'thread', reply.conversation_id] });
    },
  );
  if (
    sender.retired ||
    !session.api.browserCapabilities.allow_writes ||
    reply?.origin_kind === 'controller' ||
    (reply && reply.sender_worker_id !== worker && reply.recipient_worker_id !== worker)
  )
    return null;
  const input = action.retained?.input;
  const destination = input?.recipient ?? (replyRecipient || recipient);
  const submit = (event: FormEvent) => {
    event.preventDefault();
    void action.run({ worker, recipient: replyRecipient || recipient, body, replyTo: reply?.id ?? '' });
  };
  return (
    <section
      className="browser-composer"
      data-browser-dirty={Boolean(body || recipient !== savedRecipient)}
      aria-label={reply ? 'Reply composer' : 'New message composer'}
    >
      {!expanded && (
        <button type="button" aria-expanded={open || action.locked} onClick={() => setOpen((value) => !value)}>
          {reply ? `Reply as ${sender.name}` : `Send as ${sender.name}`}
        </button>
      )}
      {(expanded || open || action.locked) && (
        <form onChangeCapture={action.clearNotice} className="browser-action-form" data-browser-draft onSubmit={submit}>
          {destination && <CodexWait worker={destination} />}
          <p className="field-note">The worker who gets this sees it as {sender.name}’s own words.</p>
          {!reply && (
            <label>
              Recipient worker ID
              <input
                value={input?.recipient ?? recipient}
                onChange={(event) => {
                  setRecipient(event.target.value);
                  saveDraft(session.binding, slot + '-recipient', event.target.value);
                }}
                disabled={action.locked}
                required
                maxLength={128}
                spellCheck={false}
              />
            </label>
          )}
          {reply && <p>To {input?.recipient ?? replyRecipient}</p>}
          <label>
            {reply ? 'Reply message' : 'Message'}
            <textarea
              value={input?.body ?? body}
              onChange={(event) => {
                setBody(event.target.value);
                saveDraft(
                  session.binding,
                  slot + '-recipient',
                  event.target.value || recipient !== savedRecipient ? recipient : '',
                );
              }}
              disabled={action.locked}
              required
              maxLength={16384}
              rows={4}
            />
          </label>
          <button className="primary" type="submit" disabled={action.locked}>
            {action.busy ? 'Sending…' : reply ? 'Send reply' : 'Send message'}
          </button>
          <ActionNotice action={action} error={action.error} done={action.done}>
            Message sent.{workerNotice && ` ${workerNotice}`}
          </ActionNotice>
        </form>
      )}
    </section>
  );
}
