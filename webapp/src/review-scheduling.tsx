import {
  createContext,
  useContext,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
  useSyncExternalStore,
  type FormEvent,
  type MouseEvent,
  type ReactNode,
  type RefObject,
} from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { AuthorizingWorker } from './authorizing-worker';
import { ActionNotice, useBrowserAction } from './browser-actions';
import { signalFor, useWorkspace } from './workspace';
import type { PullScheduling, ReviewScheduling, SchedulingReceipt, ReviewQueuePrioritySettings } from './types';
import { ApiError, type PullMergeInput, type ReviewRoundChange, type ReviewRoundReceipt } from './api';
import type { ReviewPullSummary } from './types';
import { roundProgressStop, roundProgressStopReason, type ReviewRoundProgress } from './review-progress';
import { refreshEvery, retryOverloaded } from './read-retry';
import { DetailGap } from './detail-separator';
import { NumberField } from './number-field';
import './review-scheduling.css';

export const reviewSchedulingKey = (key: readonly string[]) => [...key, 'review-scheduling'];
export const reviewQueuePriorityKey = (key: readonly string[]) => [...key, 'review-queue-priority'];

// Invalidate the existing review family: both queue pages and current next reviews
// must converge to the server's new order, without sorting rows locally.
export async function refreshReviewQueuePriority(client: ReturnType<typeof useQueryClient>, key: readonly string[]) {
  await Promise.all([
    client.invalidateQueries({ queryKey: reviewQueuePriorityKey(key) }),
    client.invalidateQueries({ queryKey: [...key, 'reviews'] }),
  ]);
}

export function ReviewPullPriorityControl({ number }: { number: number }) {
  const { session } = useWorkspace();
  return session.api.browserCapabilities?.allow_writes ? <ReviewPullPriorityEditor number={number} /> : null;
}

function ReviewPullPriorityEditor({ number }: { number: number }) {
  const { session, key } = useWorkspace();
  const client = useQueryClient();
  // Only ReviewSchedulingBar fetches this project inventory. Row observers
  // share its revision and never fetch or poll independently.
  const project = useQuery<ReviewQueuePrioritySettings>({
    queryKey: reviewQueuePriorityKey(key),
    enabled: false,
    staleTime: Infinity,
  });
  const action = useBrowserAction<{ revision: number; priority: boolean }, ReviewQueuePrioritySettings>(
    `queue-priority-${number}`,
    (input, actionKey, signal) =>
      session.api.setReviewQueuePriority(input.revision, [number], input.priority, actionKey, signal),
    async () => {
      await refreshReviewQueuePriority(client, key);
    },
  );
  const priority = project.data?.priority_pulls.includes(number) ?? false;
  const unavailable = !project.data || Boolean(project.error) || project.isFetching;
  return (
    <div className="review-pull-priority">
      <button
        type="button"
        className="review-priority-toggle"
        aria-label={`Priority for PR #${number}`}
        aria-pressed={priority}
        disabled={action.busy || (!action.locked && unavailable)}
        title={
          priority ? 'Remove priority from this PR’s stack in Auto order.' : 'Promote this PR’s stack in Auto order.'
        }
        onClick={() => {
          if (action.retained) void action.run(action.retained.input);
          else if (project.data) void action.run({ revision: project.data.revision, priority: !priority });
        }}
      >
        {action.busy ? 'Saving priority…' : action.locked ? 'Retry exact priority change' : 'Priority'}
      </button>
      {(Boolean(project.error) || (Boolean(action.error) && !action.locked)) && (
        <button
          type="button"
          disabled={project.isFetching}
          onClick={() => {
            action.clearNotice();
            void client.invalidateQueries({ queryKey: reviewQueuePriorityKey(key) });
          }}
        >
          Reload priority settings
        </button>
      )}
      {/* The card shows lasting state only: the pressed button is the confirmation. */}
      <ActionNotice error={action.error} />
    </div>
  );
}

// The PR a row's dialogs belong to, named in each dialog's header the way the
// row heading names it.
const DialogPull = createContext<string | undefined>(undefined);

// Scrollbar locking is shared: only one dialog is normally open, but a quick
// switch between two must not unlock the page under the second.
let pageLocks = 0;
function lockPage() {
  const root = document.documentElement;
  if (pageLocks++ === 0) {
    const gutter = window.innerWidth - root.clientWidth;
    root.classList.add('review-dialog-open');
    if (gutter > 0) root.style.paddingRight = `${gutter}px`;
  }
}
function unlockPage() {
  if (pageLocks === 0) return;
  if (--pageLocks === 0) {
    document.documentElement.classList.remove('review-dialog-open');
    document.documentElement.style.paddingRight = '';
  }
}

/**
 * A summary button whose editor opens as a centered dialog over a dimmed,
 * locked page, so it looks and opens the same wherever the button sits.
 */
function SchedulingDetails({
  label,
  accessibleLabel,
  help,
  children,
  onOpen,
  onClose,
}: {
  label: string;
  accessibleLabel?: string;
  help?: string;
  children: ReactNode;
  onOpen?(): void;
  onClose?(): void;
}) {
  const ref = useRef<HTMLDetailsElement>(null);
  const editorRef = useRef<HTMLDivElement>(null);
  const locked = useRef(false);
  const pull = useContext(DialogPull);
  useEffect(() => {
    const details = ref.current;
    const editor = editorRef.current;
    if (!details) return;
    const outside = (event: PointerEvent) => {
      if (!details.open || !(event.target instanceof Node)) return;
      // A press on the dimmed backdrop targets the dialog itself.
      if (event.target === editor) {
        const box = editor.getBoundingClientRect();
        const inside =
          event.clientX >= box.left &&
          event.clientX <= box.right &&
          event.clientY >= box.top &&
          event.clientY <= box.bottom;
        if (!inside) details.open = false;
      } else if (!details.contains(event.target)) details.open = false;
    };
    const escape = (event: KeyboardEvent) => {
      if (event.key === 'Escape' && details.open) {
        details.open = false;
        details.querySelector('summary')?.focus();
      }
    };
    document.addEventListener('pointerdown', outside, true);
    document.addEventListener('keydown', escape);
    return () => {
      document.removeEventListener('pointerdown', outside, true);
      document.removeEventListener('keydown', escape);
      if (locked.current) {
        locked.current = false;
        unlockPage();
      }
    };
  }, []);
  // A live refresh can move the row, and the browser hides a dialog whose
  // element moves. Show it again rather than drop what was being entered.
  useLayoutEffect(() => {
    const editor = editorRef.current;
    if (ref.current?.open && editor?.showPopover && !editor.matches(':popover-open')) editor.showPopover();
  });
  return (
    <details
      className="review-scheduling-menu"
      ref={ref}
      onToggle={(event) => {
        const editor = editorRef.current;
        if (event.currentTarget.open) {
          if (editor?.showPopover && !editor.matches(':popover-open')) editor.showPopover();
          if (!locked.current) {
            locked.current = true;
            lockPage();
          }
          onOpen?.();
        } else {
          if (editor?.hidePopover && editor.matches(':popover-open')) editor.hidePopover();
          if (locked.current) {
            locked.current = false;
            unlockPage();
          }
          onClose?.();
        }
      }}
    >
      <summary aria-label={accessibleLabel} title={help}>
        {label}
      </summary>
      <div
        className="review-scheduling-editor"
        ref={editorRef}
        popover="manual"
        role="dialog"
        aria-label={pull ? `${accessibleLabel ?? label}: ${pull}` : (accessibleLabel ?? label)}
      >
        {pull && <header className="review-dialog-pull">{pull}</header>}
        {children}
      </div>
    </details>
  );
}

export function useReviewScheduling(enabled: boolean) {
  const { session, key } = useWorkspace();
  // Scheduling is project-scoped. An authenticated reader may have no inbox.
  return useQuery({
    queryKey: reviewSchedulingKey(key),
    queryFn: ({ signal }) => session.api.reviewScheduling(signalFor(session, signal)),
    enabled,
    staleTime: 30_000,
    refetchInterval: refreshEvery(60_000),
    retry: retryOverloaded,
  });
}

export function ReviewSchedulingBar() {
  const { session, key } = useWorkspace();
  const query = useReviewScheduling(true);
  const priority = useQuery({
    queryKey: reviewQueuePriorityKey(key),
    queryFn: ({ signal }) => session.api.reviewQueuePriority(signalFor(session, signal)),
    enabled: session.api.browserCapabilities?.allow_writes === true,
    staleTime: 30_000,
    refetchInterval: refreshEvery(60_000),
    retry: retryOverloaded,
  });
  const priorityNotice = priority.error ? (
    <span className="review-scheduling-status" role="status">
      Priority unavailable
    </span>
  ) : null;
  const value = query.data;
  if (!value)
    return (
      <>
        {priorityNotice}
        {query.error ? (
          <span className="review-scheduling-status" title="Refresh to retry loading scheduling settings.">
            Scheduling unavailable
          </span>
        ) : null}
      </>
    );
  const blocked =
    value.reason === 'provider_hold'
      ? 'Provider hold'
      : value.reason === 'authorizer_unavailable'
        ? 'Authorizer unavailable'
        : undefined;
  return (
    <div className="review-scheduling-bar">
      <span className="review-scheduling-status" title="These settings control new automatic requests.">
        Automatic Hosted: {value.automatic_hosted ? 'On' : 'Off'}
        <DetailGap />
        Automatic CLI: {value.automatic_cli ? 'On' : 'Off'}
      </span>
      {!value.automatic_hosted && (
        <span className="review-scheduling-warning">No automatic Hosted reviews will start</span>
      )}
      {blocked && <span className="review-scheduling-warning">{blocked}</span>}
      {priorityNotice}
      {session.api.browserCapabilities?.allow_writes && (
        <ProjectSchedulingEditor
          value={value}
          reload={async () => {
            const result = await query.refetch();
            return result.data;
          }}
        />
      )}
    </div>
  );
}
function ProjectSchedulingEditor({
  value,
  reload,
}: {
  value: ReviewScheduling;
  reload(): Promise<ReviewScheduling | undefined>;
}) {
  const { session, key } = useWorkspace();
  const queryClient = useQueryClient();
  const form = useRef<HTMLFormElement>(null);
  const [choose, setChoose] = useState(false);
  const [worker, setWorker] = useState('');
  const [desired, setDesired] = useState(value.automatic_hosted);
  const [observedRevision, setObservedRevision] = useState(value.revision);
  const [savedDraft, setSavedDraft] = useState({ automatic: value.automatic_hosted, worker: '' });
  const selected = session.worker && !session.worker.retired ? session.worker.id : '';
  const action = useBrowserAction<{ worker: string; automatic: boolean; revision: number }, SchedulingReceipt>(
    'review-scheduling',
    (input, actionKey, signal) =>
      session.api.configureReviewScheduling(input.worker, input.automatic, input.revision, actionKey, signal),
    async () => {
      setSavedDraft({ automatic: desired, worker });
      await queryClient.invalidateQueries({ queryKey: reviewSchedulingKey(key) });
    },
  );
  useCloseOnSuccess(form, action.done);
  const automatic = action.retained?.input.automatic ?? desired;
  const needsAuthorizer = automatic || Boolean(value.automatic_cli);
  const authorizer = action.retained?.input.worker ?? (selected || worker);
  const submit = (event: FormEvent) => {
    event.preventDefault();
    void action.run({ worker: needsAuthorizer ? authorizer : '', automatic, revision: observedRevision });
  };
  const current = () => {
    setDesired(value.automatic_hosted);
    setObservedRevision(value.revision);
    setSavedDraft({ automatic: value.automatic_hosted, worker });
  };
  return (
    <SchedulingDetails
      label="Scheduling"
      onOpen={() => {
        setChoose(true);
        if (!action.locked) {
          current();
          action.clearNotice();
        }
      }}
    >
      <form
        ref={form}
        data-browser-draft
        data-browser-dirty={desired !== savedDraft.automatic || worker !== savedDraft.worker}
        onSubmit={submit}
      >
        <strong>Review scheduling</strong>
        <label className="review-scheduling-checkbox">
          <input
            type="checkbox"
            checked={automatic}
            disabled={action.locked}
            onChange={(event) => setDesired(event.target.checked)}
          />
          Automatic Hosted reviews
        </label>
        <p>
          This control changes Hosted scheduling only. CLI scheduling is preserved; use CLI or MCP to change it.
          Existing grants and review limits still apply.
        </p>
        {needsAuthorizer && !selected && (
          <AuthorizingWorker
            value={action.retained?.input.worker ?? worker}
            change={setWorker}
            disabled={action.locked}
            load={choose}
          />
        )}
        {needsAuthorizer && selected && <p>Authorizing worker: {session.worker?.name}</p>}
        <button
          type="submit"
          disabled={
            action.busy || (needsAuthorizer && !authorizer) || (!action.locked && !automatic && !value.automatic_hosted)
          }
        >
          {action.busy
            ? 'Saving…'
            : action.locked
              ? 'Retry exact scheduling change'
              : automatic === value.automatic_hosted
                ? automatic
                  ? 'Save authorization'
                  : 'Save scheduling'
                : `${automatic ? 'Enable' : 'Disable'} automatic Hosted`}
        </button>
        {Boolean(action.error) && !action.locked && (
          <button
            type="button"
            onClick={() =>
              void reload().then((updated) => {
                if (updated) {
                  setObservedRevision(updated.revision);
                  setDesired(updated.automatic_hosted);
                  setSavedDraft({ automatic: updated.automatic_hosted, worker });
                }
              })
            }
          >
            Reload current settings
          </button>
        )}
        <ActionNotice error={action.error} done={action.done} />
      </form>
    </SchedulingDetails>
  );
}

function useReviewPullScheduling(number: number) {
  const { session, key } = useWorkspace();
  // Rows share the page's project read. The exact query only runs when a
  // scheduling editor requests it.
  const project = useQuery<ReviewScheduling>({
    queryKey: reviewSchedulingKey(key),
    enabled: false,
    staleTime: Infinity,
  });
  const exact = useQuery({
    queryKey: [...key, 'pull-scheduling', number],
    queryFn: ({ signal }) => session.api.pullScheduling(number, signalFor(session, signal)),
    enabled: false,
    staleTime: Infinity,
  });
  const paused = project.data?.paused_pulls.find((item) => item.pull_number === number);
  const freshExact = exact.dataUpdatedAt >= project.dataUpdatedAt ? exact.data : undefined;
  const value = paused && (!freshExact || paused.revision >= freshExact.revision) ? paused : freshExact;
  return { value, exact, projectLoaded: Boolean(project.data), hostedOff: project.data?.automatic_hosted === false };
}

export function useReviewPullPause(number: number) {
  const { value } = useReviewPullScheduling(number);
  return value?.paused ? value.reason : undefined;
}

export function ReviewPullSchedulingControl({ number }: { number: number }) {
  const { session, key } = useWorkspace();
  const queryClient = useQueryClient();
  const { value, exact, projectLoaded, hostedOff } = useReviewPullScheduling(number);
  const writer = session.api.browserCapabilities?.allow_writes === true;
  const [editEpoch, setEditEpoch] = useState(0);
  if (!projectLoaded && !value) return null;
  return (
    <div className="review-pull-scheduling">
      {value?.paused && (
        <span
          className="review-scheduling-warning"
          title={value.reason || 'New Hosted and CLI reviews are paused; issued reviews keep collecting.'}
        >
          Reviews paused{value.reason && <span className="review-pause-reason">: {value.reason}</span>}
        </span>
      )}
      {!value?.paused && hostedOff && (
        <span
          className="review-scheduling-warning"
          title="Set for the whole project: new automatic Hosted reviews are paused."
        >
          Hosted paused<span className="review-pause-reason">: project setting</span>
        </span>
      )}
      {writer && (
        <SchedulingDetails
          label={value?.paused ? 'Resume reviews' : 'Pause reviews'}
          help={
            value?.paused
              ? 'Allow new Hosted and CLI reviews to start again.'
              : 'Pause new Hosted and CLI reviews. Reviews already running can finish.'
          }
          onOpen={() => {
            setEditEpoch((epoch) => epoch + 1);
            if (!value) void exact.refetch();
          }}
        >
          <PullSchedulingEditor
            key={editEpoch}
            number={number}
            value={value}
            loading={exact.isFetching}
            error={exact.error}
            reload={async () => {
              const result = await exact.refetch();
              return result.data;
            }}
            changed={async () => {
              await queryClient.invalidateQueries({ queryKey: reviewSchedulingKey(key) });
              await exact.refetch();
            }}
          />
        </SchedulingDetails>
      )}
    </div>
  );
}
function PullSchedulingEditor({
  number,
  value,
  loading,
  error,
  reload,
  changed,
}: {
  number: number;
  value?: PullScheduling;
  loading: boolean;
  error: unknown;
  reload(): Promise<PullScheduling | undefined>;
  changed(): Promise<void>;
}) {
  const { session } = useWorkspace();
  const [reason, setReason] = useState('');
  const form = useRef<HTMLFormElement>(null);
  const [observed, setObserved] = useState(value);
  useEffect(() => {
    if (!observed && value) setObserved(value);
  }, [observed, value]);
  const action = useBrowserAction<{ paused: boolean; reason: string; revision: number }, SchedulingReceipt>(
    `pull-scheduling-${number}`,
    (input, actionKey, signal) =>
      session.api.configurePullScheduling(number, input.paused, input.reason, input.revision, actionKey, signal),
    async () => {
      setReason('');
      await changed();
    },
  );
  useCloseOnSuccess(form, action.done);
  const input = action.retained?.input;
  const paused = input?.paused ?? !observed?.paused;
  const submit = (event: FormEvent) => {
    event.preventDefault();
    if (observed) void action.run({ paused, reason: paused ? reason : '', revision: observed.revision });
  };
  return (
    <form ref={form} data-browser-draft data-browser-dirty={Boolean(reason)} onSubmit={submit}>
      <strong>{paused ? 'Pause new reviews' : 'Resume reviews'}</strong>
      <p>Applies to Hosted and CLI. Issued reviews keep collecting.</p>
      {loading && !value && <small>Loading current settings…</small>}
      {Boolean(error) && <p role="alert">PR scheduling could not be loaded.</p>}
      {paused && (
        <label>
          Reason (optional)
          <input
            value={input?.reason ?? reason}
            disabled={action.locked}
            maxLength={256}
            onChange={(event) => setReason(event.target.value)}
          />
        </label>
      )}
      <button
        type="submit"
        disabled={action.busy || !observed || new TextEncoder().encode(input?.reason ?? reason).byteLength > 256}
      >
        {action.busy
          ? 'Saving…'
          : action.locked
            ? 'Retry exact pause change'
            : paused
              ? 'Pause reviews'
              : 'Resume reviews'}
      </button>
      {(Boolean(error) || (Boolean(action.error) && !action.locked)) && (
        <button
          type="button"
          onClick={() =>
            void reload().then((updated) => {
              if (updated) setObserved(updated);
            })
          }
        >
          Reload current settings
        </button>
      )}
      <ActionNotice error={action.error} done={action.done} />
    </form>
  );
}

type RoundChannel = 'hosted' | 'cli';
type RoundInput = { revision: number; change: ReviewRoundChange };

/**
 * Rounds taken, as the scheduler counts them: decided rounds plus review work
 * still holding a slot (running, or complete and awaiting adjudication).
 */
function roundsTakenText(progress: ReviewRoundProgress, stop: unknown) {
  // Execution counts every request holding a round, including one still
  // queued behind a retry or rate-limit wait, so it is not always running.
  const requested = progress.pending_execution ?? 0;
  const awaiting = progress.pending_adjudication ?? progress.pending - requested;
  const taken = progress.used + requested + awaiting;
  const limit = progress.maximum_unbounded ? '' : ` of ${progress.maximum}`;
  const parts = [`${progress.used} decided`, `${awaiting} awaiting adjudication`];
  if (requested > 0) parts.push(`${requested} ${progress.wait ? 'queued' : 'queued or running'}`);
  return `${taken}${limit} rounds taken: ${parts.join(', ')}${stop ? ` · ${roundProgressStopReason(progress)}` : ''}. Clean-streak target ${progress.taper}.`;
}

/** The resulting limit, in the same terms as "rounds taken". */
// "More" counts beyond every round already taken, done or pending, so spell
// out the lifetime totals before saving:
// "13 more beyond 19 done and 1 pending: cap 33 total, minimum 19 total (unchanged)".
// A zero minimum requires nothing beyond the rounds done.
export function grantPreviewText(used: number, held: number, max: number, min: number, previousMinimum: number) {
  const minimum = min > 0 ? used + held + min : used;
  const change = minimum === previousMinimum ? 'unchanged' : `was ${previousMinimum}`;
  return `${max} more beyond ${takenText(used, held)}: cap ${used + held + max} total, minimum ${minimum} total (${change}).`;
}

function takenText(used: number, held: number) {
  return held > 0 ? `${used} done and ${held} pending` : `${used} done`;
}

function newLimitText(limit: number, open: number, held: number) {
  if (held === 0) {
    const start = open === 0 ? 'no new review' : open === 1 ? '1 new review' : `${open} new reviews`;
    return `New limit: ${limit} total, so ${start} can start.`;
  }
  // Queued or unadjudicated reviews already hold rounds inside the limit.
  const holding =
    held === 1
      ? 'the 1 review already holding a round keeps it'
      : `the ${held} reviews already holding a round keep them`;
  const more = open === 1 ? '1 more review' : `${open} more reviews`;
  return `New limit: ${limit} total: ${holding}, and ${more} can start after ${held === 1 ? 'it' : 'them'}.`;
}

/** Double-click selects the whole number, wherever in the box it lands. */
const selectNumber = (event: MouseEvent<HTMLInputElement>) => event.currentTarget.select();

/** Lane runs that hold no round, such as reviews from before the limit was set. */
function uncountedRunsText(progress: ReviewRoundProgress, runs?: number) {
  if (runs === undefined) return undefined;
  const awaiting = progress.pending_adjudication ?? progress.pending - (progress.pending_execution ?? 0);
  const uncounted = runs - progress.used - awaiting;
  return uncounted > 0 ? `${uncounted} ${uncounted === 1 ? 'run' : 'runs'} not counted` : undefined;
}

/** Closes the dialog holding `inside` once its change has succeeded; an error keeps it open. */
function useCloseOnSuccess(inside: RefObject<HTMLElement | null>, succeeded: boolean) {
  useEffect(() => {
    if (!succeeded) return;
    const details = inside.current?.closest('details');
    if (details) details.open = false;
  }, [inside, succeeded]);
}

type GrantDraft = { maximum: string; minimum: string; edited: 'maximum' | 'minimum' };
/**
 * "At least" can't be more than "up to", so the number not being edited follows
 * the other. The entered number is kept, so passing through 1 on the way to 15
 * doesn't lose it.
 */
export function agreedGrant({ maximum, minimum, edited }: GrantDraft) {
  if (maximum === '' || minimum === '' || !(Number(minimum) > Number(maximum))) return { maximum, minimum };
  return edited === 'minimum' ? { maximum: minimum, minimum } : { maximum, minimum: maximum };
}

/**
 * How a round change is going, on the PR's own row: the dialog may be closed,
 * or gone, before the save ends.
 */
export function RoundSaveStatus({
  name,
  busy,
  error,
  saved,
  dropped,
}: {
  name: string;
  busy: boolean;
  error: unknown;
  saved: boolean;
  /** Numbers were changed, then the dialog was closed without saving them. */
  dropped: boolean;
}) {
  if (!busy && !error && !saved && !dropped) return null;
  return (
    <div className="review-rounds-status">
      <strong>{name}</strong>
      {busy ? (
        <p role="status">Saving…</p>
      ) : dropped && !error ? (
        <p role="status">Not saved</p>
      ) : (
        <ActionNotice error={error} done={saved}>
          Round change saved.
        </ActionNotice>
      )}
    </div>
  );
}

/** Hosted or CLI round controls for one PR: set the remaining rounds, close the lane or change the clean-streak target. */
export function ReviewRoundsControl({
  number,
  channel,
  progress,
  runs,
}: {
  number: number;
  channel: RoundChannel;
  progress?: ReviewRoundProgress;
  /** Review runs shown as pills for this lane, when known. */
  runs?: number;
}) {
  const { session, key } = useWorkspace();
  const client = useQueryClient();
  const name = channel === 'cli' ? 'CLI' : 'Hosted';
  const [grant, setGrant] = useState<GrantDraft>({ maximum: '1', minimum: '0', edited: 'maximum' });
  const { maximum, minimum } = agreedGrant(grant);
  const [taper, setTaper] = useState('');
  const [editEpoch, setEditEpoch] = useState(0);
  const [savedRevision, setSavedRevision] = useState(0);
  const [open, setOpen] = useState(false);
  const draft = [maximum, minimum, taper].join();
  const [savedDraft, setSavedDraft] = useState(draft);
  const action = useBrowserAction<RoundInput, ReviewRoundReceipt>(
    `review-rounds-${number}-${channel}`,
    (input, actionKey, signal) =>
      session.api.configureReviewRounds(number, channel, input.revision, input.change, actionKey, signal),
    async (receipt) => {
      setSavedRevision(receipt.revision);
      setSavedDraft(draft);
      await client.invalidateQueries({ queryKey: [...key, 'reviews'] });
    },
    // A redrawn queue must not cancel a save that is on its way.
    { outlivesView: true },
  );
  const retained = action.retained?.input;
  const revision = progress?.revision;
  const stop = progress ? roundProgressStop(progress) : undefined;
  const run = (change: ReviewRoundChange) => {
    if (retained) void action.run(retained);
    else if (revision !== undefined) void action.run({ revision, change });
  };
  const max = Number(maximum),
    min = Number(minimum),
    streak = Number(taper || progress?.taper || 2);
  // Work queued, running or awaiting adjudication keeps its round, and the
  // service counts a grant beyond it.
  const held = progress?.pending ?? 0;
  const grantValid =
    Number.isSafeInteger(max) && max >= 1 && max <= 1000 && Number.isSafeInteger(min) && min >= 0 && min <= max;
  const taperValid = Number.isSafeInteger(streak) && streak >= 1 && streak <= 1000;
  const blocked = action.busy || revision === undefined;
  const editor = useRef<HTMLDivElement>(null);
  useCloseOnSuccess(editor, action.done);
  return (
    <>
      <SchedulingDetails
        label={name}
        accessibleLabel={`${name} rounds`}
        help={`Manage ${name} round limits and the clean-streak target.`}
        onOpen={() => {
          setEditEpoch((epoch) => epoch + 1);
          setOpen(true);
          action.clearNotice();
        }}
        onClose={() => setOpen(false)}
      >
        <div className="review-rounds-editor" key={editEpoch} ref={editor}>
          <strong>
            {name} rounds for PR #{number}
          </strong>
          <p>{progress?.configured ? roundsTakenText(progress, stop) : 'No round limit is set for this lane yet.'}</p>
          {progress?.configured && uncountedRunsText(progress, runs) && <p>{uncountedRunsText(progress, runs)}</p>}
          <p>
            Setting rounds replaces the current limit, counted beyond reviews already done or pending, so it can raise
            or lower it.
          </p>
          {revision === undefined && <p role="alert">Current round limits are still loading.</p>}
          {retained ? (
            <button type="button" disabled={action.busy} onClick={() => void action.run(retained)}>
              {action.busy ? 'Saving…' : 'Retry exact round change'}
            </button>
          ) : (
            <>
              <form
                className="review-rounds-form"
                onSubmit={(event) => {
                  event.preventDefault();
                  if (grantValid) run({ action: 'grant', minimum: min, maximum: max });
                }}
              >
                <span className="review-rounds-form-title">Set remaining rounds</span>
                <NumberField
                  label={`More rounds beyond the ${takenText(progress?.used ?? 0, held)}, up to`}
                  inputMode="numeric"
                  onDoubleClick={selectNumber}
                  min={1}
                  max={1000}
                  value={maximum}
                  onChange={(value) => setGrant({ maximum: value, minimum: grant.minimum, edited: 'maximum' })}
                  shown={editEpoch > 0}
                />
                <NumberField
                  label="At least this many more"
                  inputMode="numeric"
                  onDoubleClick={selectNumber}
                  min={0}
                  max={1000}
                  value={minimum}
                  onChange={(value) => setGrant({ maximum: grant.maximum, minimum: value, edited: 'minimum' })}
                  shown={editEpoch > 0}
                />
                <button type="submit" disabled={blocked || !grantValid}>
                  Set rounds
                </button>
              </form>
              {grantValid && progress && (
                <p>
                  {grantPreviewText(progress.used, held, max, min, progress.minimum)}{' '}
                  {newLimitText(progress.used + held + max, max, held)}
                </p>
              )}
              <form
                className="review-rounds-form"
                onSubmit={(event) => {
                  event.preventDefault();
                  if (taperValid) run({ action: 'taper', taper: streak });
                }}
              >
                <span className="review-rounds-form-title">Clean-streak target</span>
                <NumberField
                  label="Clean reviews in a row"
                  inputMode="numeric"
                  onDoubleClick={selectNumber}
                  min={1}
                  max={1000}
                  value={taper || String(progress?.taper ?? '')}
                  onChange={setTaper}
                  shown={editEpoch > 0}
                />
                <button type="submit" disabled={blocked || !taperValid || !progress?.configured}>
                  Set target
                </button>
              </form>
              <button
                type="button"
                className="review-rounds-close"
                disabled={blocked || progress?.closed === true}
                onClick={() => run({ action: 'close' })}
              >
                {progress?.closed ? 'Lane closed' : `Close ${name} lane`}
              </button>
            </>
          )}
          <ActionNotice error={action.error} done={action.done}>
            Round change saved.
          </ActionNotice>
        </div>
      </SchedulingDetails>
      <RoundSaveStatus
        name={name}
        busy={action.busy}
        error={action.error}
        // The row still shows the old limit until its next read arrives.
        saved={revision !== undefined && revision < savedRevision}
        dropped={!open && draft !== savedDraft}
      />
    </>
  );
}

/** Use the existing revision-checked close path with an independent retry receipt for each lane. */
function CloseReviewRounds({ number, progress }: { number: number; progress?: ReviewRoundProgress[] }) {
  const { session, key } = useWorkspace();
  const client = useQueryClient();
  const refresh = () => client.invalidateQueries({ queryKey: [...key, 'reviews'] });
  const close = (channel: RoundChannel) => (revision: number, actionKey: string, signal: AbortSignal) =>
    session.api.configureReviewRounds(number, channel, revision, { action: 'close' }, actionKey, signal);
  const hosted = useBrowserAction<number, ReviewRoundReceipt>(
    `review-close-both-${number}-hosted`,
    close('hosted'),
    refresh,
  );
  const cli = useBrowserAction<number, ReviewRoundReceipt>(`review-close-both-${number}-cli`, close('cli'), refresh);
  const states = [
    progress?.find((item) => item.channel === 'hosted'),
    progress?.find((item) => item.channel === 'cli'),
  ];
  const actions = [hosted, cli];
  const retries = actions.some((action) => action.locked);
  const busy = actions.some((action) => action.busy);
  const closed = states.every((state, i) => state?.closed || actions[i].done);
  const unavailable = states.some((state) => state?.revision === undefined);
  const form = useRef<HTMLFormElement>(null);
  useCloseOnSuccess(
    form,
    closed && !busy && actions.some((action) => action.done) && !actions.some((action) => action.error),
  );
  return (
    <SchedulingDetails
      label="Close"
      accessibleLabel="Close reviews"
      help="Close both review lanes. Reviews already running can finish."
      onOpen={() => actions.forEach((action) => action.clearNotice())}
    >
      <form
        ref={form}
        onSubmit={(event) => {
          event.preventDefault();
          if (busy || (!retries && (closed || unavailable))) return;
          actions.forEach((action, i) => {
            const state = states[i];
            if (action.retained) void action.run(action.retained.input);
            else if (!retries && !action.done && !state?.closed && state?.revision !== undefined)
              void action.run(state.revision);
          });
        }}
      >
        <strong>Close reviews for PR #{number}?</strong>
        <p>No new Hosted or CLI reviews will start. Reviews already running can finish.</p>
        <button type="submit" disabled={busy || (!retries && (closed || unavailable))}>
          {busy ? 'Closing…' : retries ? 'Retry exact close' : closed ? 'Reviews closed' : 'Close both lanes'}
        </button>
      </form>
      {Boolean(hosted.error) && <strong>Hosted</strong>}
      <ActionNotice error={hosted.error} />
      {Boolean(cli.error) && <strong>CLI</strong>}
      <ActionNotice error={cli.error} />
    </SchedulingDetails>
  );
}

/**
 * GitHub treats Optional checks (UNSTABLE) and Hooks as mergeable now and
 * refuses to arm auto-merge there, so those states offer Merge. The merge pill
 * reads the same test, so it says Ready whenever the control offers Merge.
 */
export function githubMergeableNow(status: ReviewPullSummary['merge_status']): boolean {
  return status?.state === 'ready' || status?.reason === 'github_unstable' || status?.reason === 'github_has_hooks';
}
/**
 * Merging waits until the PR's review closes. Auto-merge can be turned on
 * earlier where GitHub waits for FireController's review check, and off any time.
 */
export const reviewsOpenMergeHold = 'Reviews must be closed before using this control.';
const reviewsOpenNotRequired =
  'GitHub isn’t known to require FireController’s review check on this PR’s base branch, so auto-merge could merge it before reviews finish.';

type PullMergeControl = {
  pull: Pick<
    ReviewPullSummary,
    'number' | 'state' | 'is_draft' | 'head_sha' | 'base_ref' | 'merge_status' | 'observation'
  >;
  reviewClosed: boolean;
};

function ReviewPullMergeControl({ pull, reviewClosed }: PullMergeControl) {
  const { session, key } = useWorkspace();
  const client = useQueryClient();
  const refresh = () => client.invalidateQueries({ queryKey: [...key, 'reviews'] });
  const action = useBrowserAction(
    `pull-merge-${pull.number}`,
    async (input: PullMergeInput, actionKey, signal) => {
      try {
        return await session.api.changePullMerge(pull.number, input, actionKey, signal);
      } catch (error) {
        if (!signal.aborted) void refresh();
        throw error;
      }
    },
    refresh,
  );
  const armed = Boolean(pull.merge_status?.auto_merge);
  const mergeableNow = githubMergeableNow(pull.merge_status);
  const intent = armed ? 'disable' : mergeableNow ? 'merge' : 'enable';
  const unavailableReason =
    !action.retained && pull.merge_status?.unavailable_action === intent
      ? {
          enable: 'GitHub does not allow the configured credential to turn on auto-merge for this PR.',
          disable: 'GitHub does not allow the configured credential to turn off auto-merge for this PR.',
          merge: 'GitHub does not allow the configured credential to merge this PR.',
        }[intent]
      : undefined;
  const reason =
    pull.is_draft && intent === 'enable'
      ? 'Draft PRs can’t auto-merge.'
      : !reviewClosed && intent === 'merge'
        ? reviewsOpenMergeHold
        : !reviewClosed && intent === 'enable' && !pull.observation?.ci_review_check
          ? reviewsOpenNotRequired
          : !/^[0-9a-f]{40}$/u.test(pull.head_sha) || !pull.base_ref
            ? 'The current PR head or base is unavailable.'
            : unavailableReason;
  const label = armed ? 'Auto-merge on' : intent === 'merge' ? 'Merge' : 'Auto-merge';
  const helpID = useId();
  const help = {
    enable: reviewClosed
      ? 'Let GitHub merge this PR when its requirements are met.'
      : 'Let GitHub merge this PR once reviews finish and its other requirements are met.',
    disable: 'Turn off GitHub auto-merge for this PR.',
    merge: 'Merge this PR on GitHub now.',
  }[intent];
  const button = (
    <button
      type="button"
      className="review-priority-toggle review-merge-toggle"
      aria-pressed={intent !== 'merge' ? armed : undefined}
      aria-describedby={reason ? helpID : undefined}
      title={reason ? undefined : help}
      disabled={Boolean(reason) || action.busy}
      onClick={() =>
        void action.run(action.retained?.input ?? { action: intent, head_sha: pull.head_sha, base_ref: pull.base_ref })
      }
    >
      {action.busy ? 'Saving…' : action.locked ? 'Retry action' : label}
    </button>
  );
  return (
    <>
      {reason ? (
        <span
          className="review-merge-help-anchor"
          role="group"
          tabIndex={0}
          aria-label={label}
          aria-describedby={helpID}
          title={reason}
        >
          {button}
          <span id={helpID} className="review-merge-help" role="tooltip">
            {reason}
          </span>
        </span>
      ) : (
        button
      )}
      {action.error instanceof ApiError &&
      !action.error.outcomeUnknown &&
      (action.error.status === 403 || action.error.code.startsWith('github_merge_')) ? (
        <p className="notice" role="alert">
          {action.error.message}
        </p>
      ) : (
        <ActionNotice error={action.error} />
      )}
    </>
  );
}

/**
 * The per-card Scheduling block: Priority, Pause reviews and merge under "Queue",
 * Close, Hosted and CLI under "Review rounds". Read-only viewers see the
 * pause state only.
 */
export function ReviewPullScheduleBlock({
  number,
  title,
  channels,
  progress,
  runCounts,
  merge,
}: {
  number: number;
  /** The PR title, named with its number in each dialog's header. */
  title?: string;
  merge?: PullMergeControl;
  channels: RoundChannel[];
  progress?: ReviewRoundProgress[];
  /** Completed review runs per lane, as shown in its pills. */
  runCounts?: Partial<Record<RoundChannel, number>>;
}) {
  const { session } = useWorkspace();
  const writer = session.api.browserCapabilities?.allow_writes === true;
  if (merge?.pull.state === 'merged') return null;
  // Read-only viewers have no controls; the pause state still shows.
  if (!writer)
    return (
      <section
        className="review-pull-schedule review-pull-schedule-readonly"
        aria-label={`Scheduling for PR #${number}`}
      >
        <ReviewPullSchedulingControl number={number} />
      </section>
    );
  return (
    <DialogPull.Provider value={title ? `#${number} ${title}` : `#${number}`}>
      <section className="review-pull-schedule" aria-label={`Scheduling for PR #${number}`}>
        <h4 className="review-pull-schedule-title">Scheduling</h4>
        <div className="review-pull-schedule-box">
          {/* Subheadings keep each pair together now that the buttons stand apart; a lone pair needs none. */}
          {channels.length > 0 && <p className="review-pull-schedule-group">Queue</p>}
          <div className={merge ? 'review-split review-queue-controls' : 'review-split'}>
            <ReviewPullPriorityControl number={number} />
            <ReviewPullSchedulingControl number={number} />
            {merge && <ReviewPullMergeControl {...merge} />}
          </div>
          {channels.length > 0 && <p className="review-pull-schedule-group">Review rounds</p>}
          {channels.length > 0 && (
            <div className={channels.length === 2 ? 'review-split review-rounds-split' : 'review-split'}>
              {channels.length === 2 && <CloseReviewRounds number={number} progress={progress} />}
              {channels.map((channel) => (
                <ReviewRoundsControl
                  key={channel}
                  number={number}
                  channel={channel}
                  progress={progress?.find((item) => item.channel === channel)}
                  runs={runCounts?.[channel]}
                />
              ))}
            </div>
          )}
        </div>
      </section>
    </DialogPull.Provider>
  );
}

// Same breakpoint as the queue-card CSS that stacks the Scheduling column.
const inCardScheduleQuery = '(max-width: 900px)';
function subscribeInCardSchedule(change: () => void) {
  if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return () => {};
  const media = window.matchMedia(inCardScheduleQuery);
  media.addEventListener('change', change);
  return () => media.removeEventListener('change', change);
}
/** True at 900px or less, where queue cards hold their own Scheduling controls. */
export function useInCardSchedule() {
  return useSyncExternalStore(
    subscribeInCardSchedule,
    () =>
      typeof window !== 'undefined' &&
      typeof window.matchMedia === 'function' &&
      window.matchMedia(inCardScheduleQuery).matches,
    () => false,
  );
}
