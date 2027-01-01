import { useBrowserDraft } from './browser-drafts';
import {
  createContext,
  useContext,
  useEffect,
  useId,
  useRef,
  useState,
  useSyncExternalStore,
  type FormEvent,
  type MouseEvent,
  type ReactNode,
  type RefObject,
} from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Link } from 'react-router';
import { AuthorizingWorker } from './authorizing-worker';
import {
  ActionNotice,
  canRetryAction,
  useRefreshOnConflict,
  actionEndsAccess,
  useBrowserAction,
} from './browser-actions';
import { signalFor, useWorkspace } from './workspace';
import type { PullScheduling, ReviewScheduling, SchedulingReceipt, ReviewQueuePrioritySettings } from './types';
import { ApiError, type PullMergeInput, type ReviewRoundChange, type ReviewRoundReceipt } from './api';
import type { ReviewPullSummary } from './types';
import {
  heldReviews,
  queuedInGrant,
  roundProgressAllowance,
  reviewLaneWork,
  roundProgressHasMore,
  roundProgressStop,
  roundProgressStopReason,
  type ReviewRoundProgress,
} from './review-progress';
import { refreshEvery, retryOverloaded } from './read-retry';
import { ReadFailure, SaveFailure, TryAgain } from './recovery-notice';
import { DetailGap, DetailJoin } from './detail-separator';
import { NumberField } from './number-field';
import { exactTime, RelativeTime } from './relative-time';
import { Popup, type PopupProps } from './popup';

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
  // Only the page fetches this project inventory. Row observers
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
    async (saved) => {
      // A replay can return an older receipt. Never replace newer settings with it.
      client.setQueryData<ReviewQueuePrioritySettings>(reviewQueuePriorityKey(key), (current) =>
        current && current.revision > saved.revision ? current : saved,
      );
      await refreshReviewQueuePriority(client, key);
    },
  );
  const [attemptedRevision, setAttemptedRevision] = useState<number>();
  useEffect(() => {
    if (action.error && !action.locked && !actionEndsAccess(action.error))
      void client.invalidateQueries({ queryKey: reviewQueuePriorityKey(key) });
  }, [action.error, action.locked, client, key]);
  const priority = project.data?.priority_pulls.includes(number) ?? false;
  const waiting = !project.data || Boolean(action.error && (project.isFetching || project.error));
  const changed =
    (action.error instanceof ApiError && action.error.code === 'review_conflict') ||
    (attemptedRevision !== undefined && project.data?.revision !== attemptedRevision);
  const save = () => {
    if (action.retained) void action.run(action.retained.input);
    else if (project.data && !waiting) {
      setAttemptedRevision(project.data.revision);
      void action.run({ revision: project.data.revision, priority: !priority });
    }
  };
  return (
    <div className="review-pull-priority">
      <button
        type="button"
        className="review-priority-toggle"
        aria-label={`Priority for PR #${number}`}
        aria-pressed={priority}
        disabled={action.locked || waiting}
        title={
          waiting
            ? 'Waiting for current Priority settings.'
            : action.locked
              ? 'Waiting for confirmation.'
              : priority
                ? 'Remove priority from this PR’s stack in Auto order.'
                : 'Promote this PR’s stack in Auto order.'
        }
        onClick={save}
      >
        Priority
      </button>
      {Boolean(action.error) && (
        <SaveFailure
          name="Priority"
          uncertain={action.locked}
          changed={changed}
          retry={save}
          disabled={action.busy || (!action.locked && waiting)}
        />
      )}
    </div>
  );
}

// The PR a row's dialogs belong to, named in each dialog's header the way the
// row heading names it.
const DialogPull = createContext<string | undefined>(undefined);

/** The usual popup, with the PR it belongs to in its header. */
function SchedulingDetails(props: Omit<PopupProps, 'heading' | 'className' | 'buttonClassName'>) {
  return <Popup heading={useContext(DialogPull)} {...props} />;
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

function useReviewPriority() {
  const { session, key } = useWorkspace();
  return useQuery({
    queryKey: reviewQueuePriorityKey(key),
    queryFn: ({ signal }) => session.api.reviewQueuePriority(signalFor(session, signal)),
    enabled: session.api.browserCapabilities?.allow_writes === true,
    staleTime: 30_000,
    refetchInterval: refreshEvery(60_000),
    retry: retryOverloaded,
  });
}

export function ReviewPriorityStatus() {
  const priority = useReviewPriority();
  return <ReadFailure query={priority} name="Priority" />;
}

export function ReviewSchedulingBar() {
  const { session } = useWorkspace();
  const query = useReviewScheduling(true);
  const priority = useReviewPriority();
  const priorityNotice = <ReadFailure query={priority} name="Priority" />;
  const value = query.data;
  if (!value)
    return (
      <>
        {priorityNotice}
        {query.error ? <ReadFailure query={query} name="review settings" /> : null}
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
            return result.error ? undefined : result.data;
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
  const { session, key, home } = useWorkspace();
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
  useRefreshOnConflict(action, () => {
    void reload().then((updated) => {
      if (updated) {
        setObservedRevision(updated.revision);
        setSavedDraft({ automatic: updated.automatic_hosted, worker });
      }
    });
  });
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
        onChangeCapture={action.clearNotice}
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
          This changes Hosted reviews only. Change automatic CLI reviews in{' '}
          <Link to={`${home}/settings?section=reviews`}>Review settings</Link>. Review limits still apply.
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
        <div className="popup-buttons">
          <button
            className="primary"
            type="submit"
            disabled={
              action.locked ||
              (needsAuthorizer && !authorizer) ||
              (!action.locked && !automatic && !value.automatic_hosted)
            }
          >
            {action.busy
              ? 'Saving…'
              : automatic === value.automatic_hosted
                ? automatic
                  ? 'Save Authorization'
                  : 'Save Scheduling'
                : `${automatic ? 'Enable' : 'Disable'} Automatic Hosted`}
          </button>
        </div>
        <ActionNotice action={action} error={action.error} done={action.done} />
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
        <div className="review-scheduling-warning">
          <DetailJoin parts={['Reviews paused', value.updated_at && <RelativeTime value={value.updated_at} />]} />
          {value.reason && <span className="review-pause-reason">{value.reason}</span>}
          {value.actor_id && (
            <details className="review-pause-account">
              <summary>Paused by</summary>
              {value.actor_id}
            </details>
          )}
        </div>
      )}
      {!value?.paused && hostedOff && (
        <span
          className="review-scheduling-warning"
          title="Set for the whole project: new automatic Hosted reviews are paused."
        >
          Hosted paused<span className="review-pause-reason">Project setting</span>
        </span>
      )}
      {writer && (
        <SchedulingDetails
          label={value?.paused ? 'Resume Reviews' : 'Pause Reviews'}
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
              return result.error ? undefined : result.data;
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
  const reasonSlot = `pull-scheduling-${number}`;
  const [reason, setReason] = useBrowserDraft(session.binding, reasonSlot);
  const form = useRef<HTMLFormElement>(null);
  const [observed, setObserved] = useState(value);
  useEffect(() => {
    if (!observed && value) setObserved(value);
  }, [observed, value]);
  const action = useBrowserAction<{ paused: boolean; reason: string; revision: number }, SchedulingReceipt>(
    reasonSlot,
    (input, actionKey, signal) =>
      session.api.configurePullScheduling(number, input.paused, input.reason, input.revision, actionKey, signal),
    async () => {
      setReason('');
      await changed();
    },
  );
  useCloseOnSuccess(form, action.done);
  const input = action.retained?.input;
  useRefreshOnConflict(action, () => {
    void reload().then((updated) => {
      if (updated) setObserved(updated);
    });
  });
  const paused = input?.paused ?? !observed?.paused;
  const submit = (event: FormEvent) => {
    event.preventDefault();
    if (observed) void action.run({ paused, reason: paused ? reason : '', revision: observed.revision });
  };
  return (
    <form
      onChangeCapture={action.clearNotice}
      ref={form}
      data-browser-draft
      data-browser-dirty={Boolean(reason)}
      onSubmit={submit}
    >
      <strong>{paused ? 'Pause New Reviews' : 'Resume Reviews'}</strong>
      <p>Applies to Hosted and CLI. Issued reviews keep collecting.</p>
      {loading && !value && <small>Loading current settings…</small>}
      {Boolean(error) && !value && (
        <p role="alert">
          Couldn’t load review settings.{' '}
          <TryAgain
            disabled={loading}
            onClick={() =>
              void reload().then((updated) => {
                if (updated) setObserved(updated);
              })
            }
          />
        </p>
      )}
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
      <div className="popup-buttons">
        <button
          className="primary"
          type="submit"
          disabled={action.locked || !observed || new TextEncoder().encode(input?.reason ?? reason).byteLength > 256}
        >
          {action.busy ? 'Saving…' : paused ? 'Pause Reviews' : 'Resume Reviews'}
        </button>
      </div>
      <ActionNotice action={action} error={action.error} done={action.done} />
    </form>
  );
}

type RoundChannel = 'hosted' | 'cli';
/** Everything one Save sends, in order: a limit and an early stop are separate changes to the service. */
type RoundInput = { revision: number; changes: ReviewRoundChange[] };
type RoundsSaved = { revision: number; sent: ReviewRoundChange['action'][]; refused?: unknown };

/**
 * Sends the changes one after the other, each on the revision the last one
 * made. A retry sends them all again under their own keys, so none counts
 * twice. A later refusal still reports what was saved before it.
 */
export async function sendRoundChanges(
  { revision, changes }: RoundInput,
  actionKey: string,
  send: (revision: number, change: ReviewRoundChange, key: string) => Promise<ReviewRoundReceipt>,
): Promise<RoundsSaved> {
  const saved: RoundsSaved = { revision, sent: [] };
  for (const change of changes) {
    try {
      const key = saved.sent.length ? `${actionKey}_${change.action}` : actionKey;
      saved.revision = (await send(saved.revision, change, key)).revision;
      saved.sent.push(change.action);
    } catch (error) {
      if (!saved.sent.length || !(error instanceof ApiError) || error.outcomeUnknown || actionEndsAccess(error))
        throw error;
      return { ...saved, refused: error };
    }
  }
  return saved;
}

const reviewCount = (count: number) => (count === 1 ? '1 review' : `${count} reviews`);

/** Where the lane stands, without the limit: the boxes below show that. */
export function roundsStatusText(progress: ReviewRoundProgress, runs?: number) {
  const work = reviewLaneWork(progress);
  const awaiting = work.decisions ?? work.pending - (work.execution ?? 0);
  // Runs that hold no round, such as reviews from before the limit was set.
  const uncounted = runs === undefined ? 0 : runs - progress.used - awaiting;
  const parts = [`${progress.used} done`, ...heldReviews(progress, work)];
  if (queuedInGrant(progress)) parts.push('1 queued');
  const { reply } = work;
  if (reply && 'count' in reply) parts.push(reply.count);
  if (uncounted > 0) parts.push(`${uncounted} earlier not counted`);
  if (progress.maximum_unbounded) parts.push('no limit');
  const stop = progress.configured ? roundProgressStopReason(progress) : 'No limit set yet';
  const status = `${stop ? `${stop}. ` : ''}${parts.join(', ')}.`;
  return reply && 'notice' in reply ? `${status} ${reply.notice}` : status;
}

/**
 * The editor grants reviews beyond actual pending work. A place by itself
 * or a request still waiting to be allowed is included in that number.
 */
export function moreReviewsLabel(progress?: ReviewRoundProgress) {
  if (!progress) return 'More reviews';
  const work = reviewLaneWork(progress);
  const held = heldReviews(progress, work);
  const after = !held.length ? '' : ` after ${held.length === 1 ? `the ${held[0]}` : `those ${progress.pending}`}`;
  const included =
    work.reply && 'count' in work.reply && roundProgressHasMore(progress)
      ? work.reply.count
      : queuedInGrant(progress)
        ? '1 queued'
        : undefined;
  return `More reviews${after}${included ? `, including the ${included}` : ''}`;
}

/** The early stop in one line, for its closed bar. */
export function earlyStopText(streak: number, atLeast: number) {
  const first = atLeast > 0 ? `, but not before ${atLeast} more` : '';
  return streak === 1
    ? `Stops early after 1 clean review${first}`
    : `Stops early after ${streak} clean in a row${first}`;
}

/** What saving would lead to. Only said when it isn't what already happens. */
export function roundsOutcomeText(
  progress: ReviewRoundProgress,
  change: { maximum?: number; streak?: number },
): string | undefined {
  const taken = progress.used + progress.pending;
  const stop = roundProgressStop(progress);
  if (change.maximum !== undefined) {
    if (change.maximum === 0) {
      if (!progress.pending && !queuedInGrant(progress)) return 'Nothing queued to keep. Use Close to stop reviews.';
      return `Keep the current work. Up to ${reviewCount(taken + Number(queuedInGrant(progress)))} in total.`;
    }
    const total = reviewCount(taken + change.maximum);
    return stop ? `Reviews can start again, up to ${total} in total.` : `Up to ${total} in total.`;
  }
  // A longer streak lets a lane that stopped early use the rest of its limit.
  if (stop === 'tapered' && !progress.closed && (change.streak ?? 0) > progress.dry && progress.maximum > taken)
    return `Reviews can start again, up to ${reviewCount(progress.maximum)} in total.`;
  // The lane may already have the shorter streak. One that was given more
  // reviews and hasn't finished any since runs one first. A lane still at its
  // minimum could be that one, and the progress doesn't say.
  if (!stop && change.streak !== undefined && progress.dry >= change.streak && progress.used >= progress.minimum)
    return `Saving ${progress.used > progress.minimum ? 'stops' : 'may stop'} new reviews: already ${progress.dry} clean in a row.`;
}

/** Double-click selects the whole number, wherever in the box it lands. */
const selectNumber = (event: MouseEvent<HTMLInputElement>) => event.currentTarget.select();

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

/** What the lane still allows beyond the rounds done or pending: the numbers the boxes open with. */
export function remainingGrant(progress?: ReviewRoundProgress) {
  if (progress?.configured && progress.maximum_unbounded && !roundProgressStop(progress))
    return { maximum: '', minimum: '0' };
  if (!progress?.configured || !roundProgressHasMore(progress)) return { maximum: '0', minimum: '0' };
  const taken = progress.used + progress.pending;
  const maximum = Math.min(progress.maximum - taken, 1000);
  return {
    maximum: String(maximum),
    minimum: String(Math.min(Math.max(progress.minimum - taken, 0), maximum)),
  };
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

/** Hosted or CLI review limits for one PR: how many more may run, when to stop early, and closing the lane. */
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
  const current = remainingGrant(progress);
  const placed = progress?.configured && !!progress.place && !roundProgressStop(progress);
  const includesQueued = queuedInGrant(progress);
  // Until a number is changed, the boxes follow the lane's own limit.
  const [edit, setEdit] = useState<GrantDraft>();
  const grant: GrantDraft = edit ?? { ...current, edited: 'maximum' };
  const { maximum, minimum } = agreedGrant(grant);
  const [taper, setTaper] = useState<string>();
  const currentTaper = String(progress?.taper || 2);
  const streakText = taper ?? currentTaper;
  const [editEpoch, setEditEpoch] = useState(0);
  const [savedRevision, setSavedRevision] = useState(0);
  const [refused, setRefused] = useState<unknown>();
  const [open, setOpen] = useState(false);
  const grantChanged = maximum !== current.maximum || minimum !== current.minimum;
  const taperChanged = streakText !== currentTaper;
  const action = useBrowserAction<RoundInput, RoundsSaved>(
    `review-rounds-${number}-${channel}`,
    (input, actionKey, signal) =>
      sendRoundChanges(input, actionKey, (revision, change, changeKey) =>
        session.api.configureReviewRounds(number, channel, revision, change, changeKey, signal),
      ),
    async (saved) => {
      setSavedRevision(saved.revision);
      setRefused(saved.refused);
      // What was saved follows the lane again. A number that wasn't sent, or
      // was changed again while this was saving, stays.
      if (saved.sent.some((sent) => sent !== 'taper')) setEdit((latest) => (latest === edit ? undefined : latest));
      if (saved.sent.some((sent) => sent !== 'grant')) setTaper((latest) => (latest === taper ? undefined : latest));
      await client.invalidateQueries({ queryKey: [...key, 'reviews'] });
    },
    // A redrawn queue must not cancel a save that is on its way.
    { outlivesView: true },
  );
  useRefreshOnConflict(action, () => void client.invalidateQueries({ queryKey: [...key, 'reviews'] }));
  const retained = action.retained?.input;
  const revision = progress?.revision;
  const run = (changes: ReviewRoundChange[]) => {
    setRefused(undefined);
    if (retained) void action.run(retained);
    else if (revision !== undefined) void action.run({ revision, changes });
  };
  const max = Number(maximum),
    min = Number(minimum),
    streak = Number(streakText);
  const whole = (value: number, from: number, to: number) =>
    Number.isSafeInteger(value) && value >= from && value <= to;
  const canKeep = progress?.configured && !roundProgressStop(progress) && (progress.pending > 0 || includesQueued);
  const grantValid = maximum !== '' && minimum !== '' && whole(max, 0, 1000) && whole(min, 0, max);
  const taperValid = whole(streak, 1, 1000);
  // Only a changed setting is sent: setting a limit also reopens a stopped lane.
  const changes: ReviewRoundChange[] = [
    ...(grantChanged ? [{ action: 'grant', minimum: min, maximum: max } as const] : []),
    ...(taperChanged ? [{ action: 'taper', taper: streak } as const] : []),
  ];
  const valid = (!grantChanged || (grantValid && (max > 0 || canKeep))) && (!taperChanged || taperValid);
  const blocked = action.busy || revision === undefined;
  // The service keeps an early stop only for a lane that has a limit.
  const savable = !blocked && changes.length > 0 && valid && (progress?.configured || grantChanged);
  const outcome =
    progress && (valid || (grantChanged && grantValid && max === 0))
      ? roundsOutcomeText(progress, {
          maximum: grantChanged ? max : undefined,
          streak: taperChanged ? streak : undefined,
        })
      : undefined;
  const editor = useRef<HTMLDivElement>(null);
  useCloseOnSuccess(editor, action.done && !refused);
  const error = action.error ?? refused;
  return (
    <>
      <SchedulingDetails
        label={name}
        accessibleLabel={`${name} rounds`}
        help={`Set how many more ${name} reviews this PR can get.`}
        onOpen={() => {
          setEditEpoch((epoch) => epoch + 1);
          setOpen(true);
          setRefused(undefined);
          action.clearNotice();
        }}
        onClose={() => setOpen(false)}
      >
        <div className="review-rounds-editor" key={editEpoch} ref={editor}>
          <div>
            <strong>{name} reviews</strong>
            <p>
              {progress ? roundsStatusText(progress, runs) : 'Loading…'}
              {placed && ` ${roundProgressAllowance(progress)}.`}
            </p>
          </div>
          {retained ? (
            <div className="popup-buttons">
              <TryAgain className="primary" disabled={action.busy} onClick={action.retry} />
            </div>
          ) : (
            <form
              onChangeCapture={action.clearNotice}
              onSubmit={(event) => {
                event.preventDefault();
                if (savable) run(changes);
              }}
            >
              {/* One explicit Save beside the main number also applies early-stop edits. */}
              <div className="popup-buttons">
                <NumberField
                  label={
                    includesQueued && maximum === '0' ? 'More reviews after the 1 queued' : moreReviewsLabel(progress)
                  }
                  inputMode="numeric"
                  onDoubleClick={selectNumber}
                  min={current.maximum === '0' || canKeep ? 0 : 1}
                  max={1000}
                  allowEmpty={current.maximum === ''}
                  value={maximum}
                  onChange={(value) => setEdit({ maximum: value, minimum: grant.minimum, edited: 'maximum' })}
                  shown={editEpoch > 0}
                />
                <button className="primary" type="submit" disabled={!savable}>
                  Save
                </button>
              </div>
              {/* Always there, so its text doesn't move the buttons between two clicks. */}
              <p role="status">{outcome}</p>
              <details>
                <summary>
                  {taperValid ? earlyStopText(streak, includesQueued ? Math.max(0, min - 1) : min) : 'Stops early'}
                </summary>
                <div>
                  <NumberField
                    label="Clean reviews in a row"
                    inputMode="numeric"
                    onDoubleClick={selectNumber}
                    min={1}
                    max={1000}
                    value={streakText}
                    onChange={setTaper}
                    shown={editEpoch > 0}
                  />
                  <NumberField
                    label={
                      includesQueued && min > 0
                        ? 'But first, at least this many more, including the 1 queued'
                        : 'But first, at least this many more'
                    }
                    inputMode="numeric"
                    onDoubleClick={selectNumber}
                    min={0}
                    max={1000}
                    value={minimum}
                    onChange={(value) => setEdit({ maximum: grant.maximum, minimum: value, edited: 'minimum' })}
                    shown={editEpoch > 0}
                  />
                </div>
              </details>
              {!progress?.closed && (
                <button
                  className="text-button"
                  type="button"
                  disabled={blocked}
                  onClick={() => run([{ action: 'close' }])}
                >
                  Close {name} Reviews
                </button>
              )}
            </form>
          )}
          {Boolean(refused) && <p>The number of reviews was saved. The early stop wasn’t.</p>}
          <ActionNotice action={retained || refused ? undefined : action} error={error} />
        </div>
      </SchedulingDetails>
      <RoundSaveStatus
        name={name}
        busy={action.busy}
        error={error}
        // The row still shows the old limit until its next read arrives.
        saved={revision !== undefined && revision < savedRevision}
        dropped={!open && ((Boolean(edit) && grantChanged) || (taper !== undefined && taperChanged))}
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
  useRefreshOnConflict(hosted, refresh);
  useRefreshOnConflict(cli, refresh);
  const states = [
    progress?.find((item) => item.channel === 'hosted'),
    progress?.find((item) => item.channel === 'cli'),
  ];
  const actions = [hosted, cli];
  const retries = actions.some((action) => action.locked);
  // A lane can already have closed while the other failed. Never send the
  // successful half again. Unknown replies still need their original receipts.
  const failed = actions.filter((action, i) => action.error && (action.locked || !states[i]?.closed));
  const retryable = failed.filter(canRetryAction);
  const first = retryable[0] ?? failed[0];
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
          if (busy || retries || closed || unavailable) return;
          actions.forEach((action, i) => {
            const state = states[i];
            if (!action.done && !state?.closed && state?.revision !== undefined) void action.run(state.revision);
          });
        }}
      >
        <strong>Close reviews for PR #{number}?</strong>
        <p>No new Hosted or CLI reviews will start. Reviews already running can finish.</p>
        <div className="popup-buttons">
          <button className="primary" type="submit" disabled={busy || retries || closed || unavailable}>
            {busy ? 'Closing…' : closed ? 'Reviews Closed' : 'Close Both Lanes'}
          </button>
        </div>
      </form>
      {first && (
        <>
          <strong>{failed.length === 2 ? 'Hosted and CLI' : first === hosted ? 'Hosted' : 'CLI'}</strong>
          <ActionNotice
            action={{
              error: first.error,
              busy,
              locked: retries,
              retry: () => retryable.forEach((action) => action.retry()),
            }}
            error={first.error}
          />
        </>
      )}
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
  const request = pull.merge_status?.merge_request;
  const pressed = request && `Merge pressed ${exactTime(Date.parse(request.requested_at)) ?? 'earlier'}.`;
  const rechecking = pull.merge_status?.reason === 'gate_rechecking';
  const mergeableNow = githubMergeableNow(pull.merge_status) || rechecking;
  const intent = request?.state === 'waiting' ? 'cancel' : armed ? 'disable' : mergeableNow ? 'merge' : 'enable';
  const unavailableReason =
    !action.retained && intent !== 'cancel' && pull.merge_status?.unavailable_action === intent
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
  const label = { cancel: 'Cancel Merge', disable: 'Auto-Merge On', merge: 'Merge', enable: 'Auto-Merge' }[intent];
  const helpID = useId();
  const help = {
    enable: reviewClosed
      ? 'Let GitHub merge this PR when its requirements are met.'
      : 'Let GitHub merge this PR once reviews finish and its other requirements are met.',
    disable: 'Turn off GitHub auto-merge for this PR.',
    merge: rechecking ? 'Merge this PR once the recheck passes.' : 'Merge this PR on GitHub now.',
    cancel: 'Don’t merge this PR when the recheck passes.',
  }[intent];
  const button = (
    <button
      type="button"
      className="review-priority-toggle review-merge-toggle"
      aria-pressed={intent === 'enable' || intent === 'disable' ? armed : undefined}
      aria-describedby={reason ? helpID : undefined}
      title={reason ? undefined : help}
      disabled={Boolean(reason) || action.locked}
      onClick={() =>
        void action.run(action.retained?.input ?? { action: intent, head_sha: pull.head_sha, base_ref: pull.base_ref })
      }
    >
      {action.busy ? 'Saving…' : label}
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
      {request?.state === 'waiting' && (
        <p className="review-merge-note" role="status" title={pressed}>
          Merge is waiting for the recheck, then happens by itself.
        </p>
      )}
      {request?.state === 'dropped' && !action.error && !action.busy && (
        <p className="review-merge-note" role="status" title={pressed}>
          {request.message}
        </p>
      )}
      {action.error instanceof ApiError &&
      !action.error.outcomeUnknown &&
      (action.error.status === 403 || action.error.code.startsWith('github_merge_')) ? (
        <p className="notice" role="alert">
          {action.error.message}
        </p>
      ) : (
        <ActionNotice action={action} error={action.error} />
      )}
    </>
  );
}

/**
 * The per-card Scheduling block: Priority, Pause Reviews and merge under "Queue",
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
