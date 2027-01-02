import { TryAgain } from './recovery-notice';
import { useEffect } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link } from 'react-router';
import { ApiError } from './api';
import { terminalBrowserSession } from './browser-session';
import { EditorialMarkdown } from './editorial-markdown';
import { RelativeTime } from './relative-time';
import { errorText, Pager, signalFor, usePaging, useWorkspace } from './workspace';
import { retryOverloaded } from './read-retry';
import { Chip } from './chip';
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
            <Chip tone="later">Deferred</Chip>
          </span>
        </summary>
        <div className="review-routed-expanded">
          <EditorialMarkdown compact>{item.reason || 'No reason recorded.'}</EditorialMarkdown>
          <p className="review-routed-direction">
            <span>
              Source:{' '}
              {item.pull_number === 0 ? (
                'Project'
              ) : (
                <Link to={`${home}/reviews/pulls/${item.pull_number}`}>PR #{item.pull_number}</Link>
              )}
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

function deferredQueryKey(key: readonly unknown[], number: number | undefined) {
  return [...key, 'reviews', 'current', 'deferred-findings', number ?? 'all'];
}

// The Deferred count in the routed findings heading. One row is enough: the
// page carries the total.
export function useDeferredTotal(number?: number, enabled = true) {
  const { session, key, fail } = useWorkspace();
  const query = useQuery({
    queryKey: [...deferredQueryKey(key, number), 'total'],
    queryFn: ({ signal }) =>
      session.api.reviewDeferredFindings(
        { ...(number === undefined ? {} : { pullNumber: number }), limit: 1 },
        signalFor(session, signal),
      ),
    enabled,
    staleTime: Infinity,
    retry: retryOverloaded,
  });
  useEffect(() => {
    if (query.error) fail(query.error);
  }, [query.error, fail]);
  return {
    total: query.error ? undefined : query.data?.total,
    error: enabled ? query.error : null,
    busy: query.isFetching,
    retry: () => void query.refetch({ cancelRefetch: false }),
  };
}

// Deferred findings, shown as the Deferred status of the routed findings
// list: real findings left for later. They never block a PR.
function DeferredList({ number }: { number?: number }) {
  const { session, key, fail } = useWorkspace();
  const paging = usePaging(JSON.stringify([key, 'deferred', number ?? 'all']));
  const query = useQuery({
    queryKey: [...deferredQueryKey(key, number), paging.cursor],
    queryFn: ({ signal }) =>
      session.api.reviewDeferredFindings(
        {
          ...(number === undefined ? {} : { pullNumber: number }),
          limit: 20,
          ...(paging.cursor ? { cursor: paging.cursor } : {}),
        },
        signalFor(session, signal),
      ),
    staleTime: Infinity,
    retry: retryOverloaded,
  });
  useEffect(() => {
    if (query.error) fail(query.error);
  }, [query.error, fail]);
  const page = query.data;
  const terminal = query.error instanceof ApiError && terminalBrowserSession(query.error);
  const notice = query.error && (
    <p
      className="notice"
      role="status"
      data-browser-window-unsafe={terminal ? paging.number > 1 && !paging.reloadRetained : undefined}
    >
      Deferred findings could not be loaded: {errorText(query.error)}
    </p>
  );
  if (terminal) return notice;
  return (
    <>
      <p className="empty-line">
        Real findings left for later. They never block a PR. To revisit a native decision, change it to accepted in its
        review workflow. To revisit an imported decision, update its source observation instead.
      </p>
      {notice}
      {query.error ? (
        <TryAgain
          aria-label="Try again to load deferred findings"
          disabled={query.isFetching}
          onClick={() => void query.refetch({ cancelRefetch: false })}
        />
      ) : page ? (
        <button type="button" disabled={query.isFetching} onClick={() => void query.refetch({ cancelRefetch: false })}>
          Refresh deferred findings
        </button>
      ) : null}
      {page ? (
        page.items.length ? (
          <ul className="review-routed-list">
            {page.items.map((item) => (
              <DeferredRow key={`${item.run_id}:${item.finding}:${item.route_id ?? ''}`} item={item} />
            ))}
          </ul>
        ) : (
          <p className="empty-line">No deferred findings.</p>
        )
      ) : query.error ? null : (
        <p className="empty-line" role="status">
          Loading deferred findings…
        </p>
      )}
      {(paging.number > 1 || page?.has_more) && (
        <Pager
          paging={paging}
          page={query.error ? undefined : page}
          label="deferred findings"
          busy={query.isFetching}
        />
      )}
    </>
  );
}

export function ReviewDeferredFindings({ number }: { number?: number }) {
  return <DeferredList key={number ?? 'all'} number={number} />;
}
