import { useEffect, useRef, useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { Link } from 'react-router';
import { ApiError } from './api';
import { terminalBrowserSession } from './browser-session';
import { EditorialMarkdown } from './editorial-markdown';
import { RelativeTime } from './relative-time';
import { errorText, Pager, signalFor, usePaging, useWorkspace } from './workspace';
import './review-deferred-findings.css';

export type ReviewDeferredOptions = { pullNumber?: number; cursor?: string; limit?: number };
export type ReviewDeferredFinding = {
  pull_number: number;
  run_id: string;
  source_run_id: string;
  source: string;
  channel: string;
  finding: number;
  source_finding_id: string;
  title: string;
  severity: string;
  reason: string;
  actor: string;
  decided_at: string;
  route_id?: string;
  target_pull_number?: number;
};
export type ReviewDeferredPage = {
  project_id: string;
  pull_number?: number;
  total: number;
  items: ReviewDeferredFinding[];
  cursor?: string;
  has_more: boolean;
};

function DeferredRow({ item }: { item: ReviewDeferredFinding }) {
  const { home } = useWorkspace();
  return (
    <li className="review-routed-item review-routed-deferred">
      <details>
        <summary className="review-routed-row">
          <span className="review-routed-item-heading">
            <span className="review-deferred-title">{item.title || 'Deferred finding'}</span>
            <span className="review-routed-state">Deferred</span>
          </span>
        </summary>
        <div className="review-routed-expanded">
          <EditorialMarkdown passiveLinks headingBase={4}>{item.reason || 'No reason recorded.'}</EditorialMarkdown>
          <p className="review-routed-direction">
            <span>
              Source: <Link to={`${home}/reviews/pulls/${item.pull_number}`}>PR #{item.pull_number}</Link>
            </span>
            {item.route_id && item.target_pull_number ? (
              <span>
                Deferred by receiving{' '}
                <Link to={`${home}/reviews/pulls/${item.target_pull_number}`}>PR #{item.target_pull_number}</Link>
              </span>
            ) : null}
            <span>{item.actor || 'Unknown actor'}</span>
            {item.decided_at && (
              <span>
                <RelativeTime value={item.decided_at} />
              </span>
            )}
          </p>
        </div>
      </details>
    </li>
  );
}

// Valid findings decided as not worth fixing now. They never block a PR; this
// panel is where they are collected later. Hidden while none exist.
function DeferredList({ number }: { number?: number }) {
  const { session, key, fail } = useWorkspace();
  const paging = usePaging();
  const [open, setOpen] = useState(false);
  const queryClient = useQueryClient();
  const prefix = [...key, 'reviews', 'current', 'deferred-findings', number ?? 'all'];
  const pageOptions = (cursor: string) => ({
    queryKey: [...prefix, cursor],
    queryFn: ({ signal }: { signal: AbortSignal }) =>
      session.api.reviewDeferredFindings(
        {
          ...(number === undefined ? {} : { pullNumber: number }),
          limit: 20,
          ...(cursor ? { cursor } : {}),
        },
        signalFor(session, signal),
      ),
    retry: false as const,
  });
  const query = useQuery({ ...pageOptions(paging.cursor), staleTime: Infinity });
  const failedRefreshUpdate = useRef<{ cursor: string; count: number } | undefined>(undefined);
  const refresh = useMutation({
    mutationFn: () => queryClient.fetchQuery({ ...pageOptions(''), staleTime: 0 }),
    onError: () => {
      failedRefreshUpdate.current = {
        cursor: paging.cursor,
        count: queryClient.getQueryState(pageOptions(paging.cursor).queryKey)?.dataUpdateCount ?? 0,
      };
    },
    onSuccess: async () => {
      await queryClient.invalidateQueries({
        queryKey: prefix,
        predicate: ({ queryKey }) => queryKey.length === prefix.length + 1 && queryKey.at(-1) !== '',
        refetchType: 'none',
      });
      paging.reset();
    },
  });
  const terminal = [refresh.error, query.error].find(
    (candidate) => candidate instanceof ApiError && terminalBrowserSession(candidate),
  );
  const dataUpdateCount = queryClient.getQueryState(pageOptions(paging.cursor).queryKey)?.dataUpdateCount ?? 0;
  const staleRefreshError = !terminal && refresh.isError && query.isSuccess &&
    failedRefreshUpdate.current?.cursor === paging.cursor && dataUpdateCount > failedRefreshUpdate.current.count;
  const error = terminal ?? (staleRefreshError ? null : refresh.error) ?? query.error;
  useEffect(() => {
    if (staleRefreshError) refresh.reset();
  }, [staleRefreshError, refresh]);
  useEffect(() => {
    if (error) fail(error);
  }, [error, fail]);
  const page = query.data;
  const busy = query.isFetching || refresh.isPending;
  const notice = error && (
    <p className="notice" role="status" data-fc-read-error="true" data-browser-window-unsafe={terminal ? paging.number > 1 : undefined}>
      Deferred findings could not be loaded: {errorText(error)}
    </p>
  );
  const reload = (
    <button type="button" disabled={busy} onClick={() => refresh.mutate()}>
      Refresh deferred findings
    </button>
  );
  const retry = (
    <button
      type="button"
      aria-label="Retry loading deferred findings"
      disabled={busy}
      onClick={() => {
        refresh.reset();
        void query.refetch({ cancelRefetch: false });
      }}
    >
      Retry
    </button>
  );
  if (terminal) return notice;
  if (query.error && paging.number === 1 && !page) return <>{notice}{retry}</>;
  if (paging.number === 1 && (!page || page.total === 0)) return <>{notice}{reload}</>;
  return (
    <>
    {reload}
    {!open && notice}
    <details
      className="panel review-routed-findings review-deferred-findings"
      data-browser-window-unsafe={paging.number > 1}
      open={open}
      onToggle={(event) => {
        if (event.target === event.currentTarget) setOpen(event.currentTarget.open);
      }}
    >
      <summary className="review-routed-heading">
        <h3>Deferred Findings</h3>
        {page && <span className="review-routed-counts">
          <span className="review-routed-count review-routed-count-deferred">
            Deferred: <strong>{page.total}</strong>
          </span>
        </span>}
      </summary>
      {open && (
        <>
          <p className="review-routed-empty">
            Valid findings decided as not worth fixing now. They never block a PR. To revisit a native decision, change
            it to accepted in its review workflow. To revisit an imported decision, update its source observation
            instead.
          </p>
          {notice}
          {query.error && !page ? (
            retry
          ) : page ? (
            <ul className="review-routed-list">
              {page.items.map((item) => (
                <DeferredRow key={`${item.run_id}:${item.finding}:${item.route_id ?? ''}`} item={item} />
              ))}
            </ul>
          ) : (
            <p role="status">Loading deferred findings…</p>
          )}
          {(paging.number > 1 || page?.has_more) && (
            <Pager paging={paging} page={page} label="deferred findings" busy={busy} />
          )}
        </>
      )}
    </details>
    </>
  );
}

export function ReviewDeferredFindings({ number }: { number?: number }) {
  return <DeferredList key={number ?? 'all'} number={number} />;
}
