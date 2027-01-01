import { FormButtons } from './form-actions';
import { useBrowserDraft } from './browser-drafts';
import { useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Link } from 'react-router';
import { ActionNotice, useBrowserAction } from './browser-actions';
import { Chip } from './chip';
import { healthVisible, useHealthBannerIssues } from './health-banner';
import { refreshEvery, retryOverloaded } from './read-retry';
import { signalFor, useWorkspace } from './workspace';

export type ReviewRecordFixOption = { action: string; label: string; effect: string };
export type ReviewRecordHold = {
  project_id: string;
  pull_number: number;
  record: string;
  channel?: string;
  operation_id?: string;
  used?: number;
  problem: string;
  actions: ReviewRecordFixOption[];
  settles_by_itself?: boolean;
  token: string;
};
export type ReviewRecordHolds = { items: ReviewRecordHold[]; coordinator_asked: boolean; can_fix: boolean };
export type ReviewRecordFix = {
  hold: Pick<ReviewRecordHold, 'pull_number' | 'token'>;
  worker: string;
  action: string;
  reason: string;
  reviewsLeft?: number;
};

export function useReviewRecordHolds() {
  const { session, key } = useWorkspace();
  return useQuery({
    queryKey: [...key, 'reviews', 'current', 'record-holds'],
    queryFn: ({ signal }) => session.api.reviewRecordHolds(signalFor(session, signal)),
    staleTime: Infinity,
    refetchInterval: refreshEvery(120_000),
    retry: retryOverloaded,
  }).data;
}

function FixForm({ hold }: { hold: ReviewRecordHold }) {
  const { session, key } = useWorkspace();
  const client = useQueryClient();
  const [picked, setPicked] = useState(hold.actions[0]?.action ?? '');
  const reasonSlot = JSON.stringify(['review-record-fix', hold.pull_number, hold.token]);
  const [reason, setReason] = useBrowserDraft(session.binding, reasonSlot);
  const least = hold.record === 'result' ? 1 : 0;
  const [left, setLeft] = useState('1');
  const [check, setCheck] = useState<string[]>([]);
  const action = useBrowserAction(
    reasonSlot,
    (input: ReviewRecordFix, actionKey, signal) => session.api.fixReviewRecord(input, actionKey, signal),
    async (receipt) => {
      setCheck(receipt.check ?? []);
      setReason('');
      await client.invalidateQueries({ queryKey: [...key, 'reviews'] });
    },
  );
  const option = hold.actions.find((item) => item.action === picked);
  if (!option) return null;
  const counted = option.action === 'set_reviews_left';
  const count = Number(left);
  const valid = !counted || (/^\d{1,4}$/u.test(left) && count >= least && count <= 1000);
  return (
    <form
      className="browser-action-form"
      data-browser-dirty={reason !== ''}
      data-browser-busy={action.busy}
      onSubmit={(event) => {
        event.preventDefault();
        void action.run(
          action.retained?.input ?? {
            hold: { pull_number: hold.pull_number, token: hold.token },
            worker: session.worker?.id ?? '',
            action: option.action,
            // The service asks everyone for a reason; a person may leave it out.
            reason: reason.trim() || 'No reason given.',
            ...(counted ? { reviewsLeft: count } : {}),
          },
        );
      }}
    >
      {hold.actions.length > 1 && (
        <div className="review-record-choices" role="radiogroup" aria-label={hold.problem}>
          {hold.actions.map((item) => (
            <label key={item.action}>
              <input
                type="radio"
                name={`fix-${hold.token}`}
                checked={item.action === option.action}
                disabled={action.locked}
                onChange={() => {
                  action.clearNotice();
                  setPicked(item.action);
                }}
              />
              {item.label}
            </label>
          ))}
        </div>
      )}
      <p className="field-note">{option.effect}</p>
      {counted && (
        <label>
          Reviews left
          <input
            type="number"
            inputMode="numeric"
            min={least}
            max={1000}
            required
            value={left}
            disabled={action.locked}
            onChange={(event) => {
              action.clearNotice();
              setLeft(event.target.value);
            }}
          />
        </label>
      )}
      <label>
        Reason (optional)
        <textarea
          value={action.retained?.input.reason ?? reason}
          maxLength={1024}
          rows={2}
          disabled={action.locked}
          onChange={(event) => {
            action.clearNotice();
            setReason(event.target.value);
          }}
        />
      </label>
      <FormButtons
        notice={
          <ActionNotice action={action} error={action.error} done={action.done}>
            {check.length ? check.join(' ') : 'Saved'}
          </ActionNotice>
        }
      >
        <button className="primary" type="submit" disabled={action.locked || (!action.locked && !valid)}>
          {action.busy ? 'Saving…' : option.label}
        </button>
        <button
          type="button"
          disabled={action.locked}
          onClick={(event) => {
            const box = event.currentTarget.closest('details');
            setReason('');
            if (!box) return;
            box.open = false;
            box.querySelector('summary')?.focus();
          }}
        >
          Cancel
        </button>
      </FormButtons>
    </form>
  );
}

function HoldNotice({ hold, asked, canFix }: { hold: ReviewRecordHold; asked: boolean; canFix: boolean }) {
  const { session } = useWorkspace();
  const act = canFix && session.api.browserCapabilities.allow_writes && !session.worker?.retired;
  const state = hold.settles_by_itself ? 'FireController is checking' : asked ? 'Coordinator asked' : 'Operations told';
  return (
    <div className="review-record-hold" role="status">
      <p>{hold.problem}</p>
      <Chip>{state}</Chip>
      {act && (
        <details>
          <summary>{hold.actions.length === 1 ? hold.actions[0]!.label : 'Choose'}</summary>
          <FixForm hold={hold} />
        </details>
      )}
    </div>
  );
}

// What a PR's row says while a saved record can't be read. Without a known
// cause it still says that the PR waits.
export function ReviewRecordNotice({ number, unreadable }: { number: number; unreadable: boolean }) {
  const { session, home } = useWorkspace();
  const holds = useReviewRecordHolds();
  const health = useHealthBannerIssues(session).data;
  const own = holds?.items.filter((item) => item.pull_number === number) ?? [];
  if (own.length)
    return (
      <>
        {own.map((hold) => (
          <HoldNotice key={hold.token} hold={hold} asked={holds!.coordinator_asked} canFix={holds!.can_fix} />
        ))}
      </>
    );
  if (!unreadable) return null;
  // Only people who can open Health get the link, and only to this PR's issue.
  const issue = healthVisible(health)
    ? health?.issues.find(
        (item) => item.state === 'open' && item.subject === `review_record_unreadable/${session.project.id}/${number}`,
      )
    : undefined;
  return (
    <div className="review-record-hold" role="status">
      <p>
        A saved review of this PR can’t be read, so its reviews are on hold.
        {issue && (
          <>
            {' See '}
            <Link to={`${home}/health/${encodeURIComponent(issue.id)}`}>Health</Link>.
          </>
        )}
      </p>
    </div>
  );
}

// The project's own settings hold every PR, so this shows once, also when the
// queue itself can't be loaded.
export function ProjectRecordNotice() {
  const holds = useReviewRecordHolds();
  return (
    <>
      {holds?.items
        .filter((item) => item.pull_number === 0)
        .map((hold) => (
          <HoldNotice key={hold.token} hold={hold} asked={holds.coordinator_asked} canFix={holds.can_fix} />
        ))}
    </>
  );
}
