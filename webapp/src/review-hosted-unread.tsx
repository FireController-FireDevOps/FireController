import { FormButtons } from './form-actions';
import { useBrowserDraft } from './browser-drafts';
import { useEffect, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { ActionNotice, useBrowserAction } from './browser-actions';
import { errorText, signalFor, useWorkspace } from './workspace';
import { retryOverloaded } from './read-retry';

export type HostedUnreadComment = {
  kind: string;
  comment_id: number;
  review_id?: number;
  path?: string;
  line?: number;
  start_line?: number;
  created_at: string;
  updated_at?: string;
  body: string;
  truncated?: boolean;
};
export type HostedUnreadComments = {
  status: 'couldnt_read';
  attempt_id: string;
  attempt_revision: number;
  operation_id: string;
  pull_number: number;
  round: number;
  head_sha: string;
  released: boolean;
  release_reason?: string;
  comments: HostedUnreadComment[];
  comments_omitted?: number;
  next_action: string;
};

function location(comment: HostedUnreadComment): string {
  if (!comment.path) return comment.kind === 'review' ? 'Review body' : 'PR comment';
  if (!comment.line) return comment.path;
  return comment.start_line && comment.start_line !== comment.line
    ? `${comment.path}:${comment.start_line}-${comment.line}`
    : `${comment.path}:${comment.line}`;
}

// The last step of settling an unread review by hand.
export function ReleaseUnread({ review }: { review: HostedUnreadComments }) {
  const { session, key } = useWorkspace();
  const client = useQueryClient();
  const reasonSlot = JSON.stringify(['hosted-unread-release', review.attempt_id]);
  const [reason, setReason] = useBrowserDraft(session.binding, reasonSlot);
  const worker = session.worker?.id ?? '';
  const action = useBrowserAction(
    reasonSlot,
    (input: { worker: string; reason: string }, actionKey, signal) =>
      session.api.releaseHostedUnread(review, input.worker, input.reason, actionKey, signal),
    async () => {
      setReason('');
      await client.invalidateQueries({ queryKey: [...key, 'reviews'] });
    },
  );
  if (!session.api.browserCapabilities.allow_writes || session.worker?.retired) return null;
  return (
    <form
      className="browser-action-form"
      data-browser-dirty={reason !== ''}
      data-browser-busy={action.busy}
      onSubmit={(event) => {
        event.preventDefault();
        void action.run(action.retained?.input ?? { worker, reason: reason.trim() });
      }}
    >
      <p className="field-note">
        This PR’s Hosted reviews and its merge wait for this review. Record its findings first, then let the PR carry
        on.
      </p>
      <label>
        What was done with the findings
        <textarea
          value={action.retained?.input.reason ?? reason}
          maxLength={1024}
          rows={2}
          required
          disabled={action.locked}
          onChange={(event) => {
            action.clearNotice();
            setReason(event.target.value);
          }}
        />
      </label>
      <FormButtons
        reason={!action.locked && !action.done && !reason.trim() && 'Say what was done first.'}
        notice={
          <ActionNotice action={action} error={action.error} done={action.done}>
            The PR can carry on.
          </ActionNotice>
        }
      >
        <button className="primary" type="submit" disabled={action.locked || !reason.trim()}>
          {action.busy ? 'Saving…' : 'Let the PR carry on'}
        </button>
      </FormButtons>
    </form>
  );
}

function UnreadComments({ attemptID }: { attemptID: string }) {
  const { session, key, fail } = useWorkspace();
  const query = useQuery({
    queryKey: [...key, 'reviews', 'hosted-unread', attemptID],
    queryFn: ({ signal }) => session.api.hostedUnreadComments(attemptID, signalFor(session, signal)),
    staleTime: Infinity,
    retry: retryOverloaded,
  });
  useEffect(() => {
    if (query.error) fail(query.error);
  }, [query.error, fail]);
  if (query.error)
    return (
      <p className="notice" role="status">
        Raw comments could not be loaded: {errorText(query.error)}
      </p>
    );
  const value = query.data;
  if (!value) return <p className="empty-line">Loading raw comments…</p>;
  return (
    <>
      <p className="empty-line">
        Round {value.round} on PR #{value.pull_number}.{' '}
        {value.released
          ? `Hold released: ${value.release_reason ?? 'no reason recorded'}.`
          : 'The review agent records these findings by hand.'}
      </p>
      {value.comments.length === 0 ? (
        <p className="empty-line">No CodeRabbit comments were captured for this review.</p>
      ) : (
        <ol className="review-unread-comments">
          {value.comments.map((comment) => (
            <li key={`${comment.kind}:${comment.comment_id}`}>
              <small>{location(comment)}</small>
              <pre>{comment.body}</pre>
              {comment.truncated && <small>Cut at 64 KiB.</small>}
            </li>
          ))}
        </ol>
      )}
      {value.comments_omitted ? <small>{value.comments_omitted} more comments not shown.</small> : null}
      {!value.released && <ReleaseUnread review={value} />}
    </>
  );
}

// A finished CodeRabbit review FireController couldn't read. Its raw comments
// load only when opened; the review agent records the findings by hand.
export function HostedUnreadReview({ attemptID }: { attemptID: string }) {
  const [open, setOpen] = useState(false);
  return (
    <details
      className="review-unread"
      open={open}
      onToggle={(event) => setOpen((event.target as HTMLDetailsElement).open)}
    >
      <summary>Couldn’t read: show CodeRabbit’s raw comments</summary>
      {open && <UnreadComments attemptID={attemptID} />}
    </details>
  );
}
