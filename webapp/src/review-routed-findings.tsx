import { TryAgain } from './recovery-notice';
import { useCallback, useEffect, useId, useLayoutEffect, useRef, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Link } from 'react-router';
import { ApiError } from './api';
import { terminalBrowserSession } from './browser-session';
import { EditorialMarkdown } from './editorial-markdown';
import { CompactReviewFinding } from './review-finding-display';
import { CarriedObligationContent } from './review-obligations';
import { ReviewDeferredFindings, useDeferredTotal } from './review-deferred-findings';
import { errorText, Pager, signalFor, usePaging, useWorkspace } from './workspace';
import type { ReviewFinding } from './types';
import { notifyReadingNavigation } from './reading-position';
import { retryOverloaded } from './read-retry';
import { Chip, chipClass } from './chip';
import './review-routed-findings.css';

export type ReviewRoutedFindingsOptions = { pullNumber?: number; cursor?: string; limit?: number };
export type ReviewRoutedFindingItem = {
  id: string;
  kind: 'native' | 'carried' | 'entry';
  state: 'open' | 'fixed' | 'rejected' | 'deferred' | 'resolved';
  source_pull_numbers: number[];
  target_pull_number?: number;
  target_state: 'open' | 'closed' | 'merged' | 'unknown' | 'unassigned';
  title: string;
  revision: number;
  created_at: string;
  source_evidence_id?: string;
};
export type ReviewRoutedFindingsPage = {
  project_id: string;
  view: 'pull' | 'attention';
  pull_number: number;
  counts: { open: number; open_major?: number; fixed: number; rejected: number; deferred?: number; resolved: number };
  items: ReviewRoutedFindingItem[];
  cursor?: string;
  has_more: boolean;
};
// A route entry is routed work with no review finding behind it.
export type ReviewRouteEntry = {
  id: string;
  project_id: string;
  title: string;
  detail: string;
  origin_pull_number: number;
  target_pull_number: number;
  revision: number;
  disposition: ReviewFinding['disposition'];
  routing_reason: string;
  routing_actor_id: string;
  reason: string;
  actor_id: string;
  decided_at: string;
  fix_sha: string;
  proof_note: string;
  fixed_at: string;
  created_at: string;
  updated_at: string;
};
export type ReviewRoutedFindingDetail = {
  route: {
    severity?: ReviewFinding['severity'];
    severity_reason?: string;
    id: string;
    project_id: string;
    repository_id: number;
    source_evidence_id: string;
    finding: number;
    source_pull_number: number;
    source_head_sha: string;
    target_pull_number: number;
    state: 'active' | 'superseded';
    revision: number;
    disposition: 'unadjudicated' | 'accepted' | 'rejected' | 'deferred';
    routing_reason: string;
    routing_actor_id: string;
    reason: string;
    actor_id: string;
    decided_at: string;
    fix_sha: string;
    proof_note: string;
    fixed_at: string;
    created_at: string;
    updated_at: string;
  };
  source_anchor: {
    repository_id: number;
    repository: string;
    pull_number: number;
    candidate_sha: string;
    base_sha: string;
    parent_sha: string;
    parent_pull_number: number;
    base_ref: string;
    merge_base_sha: string;
    patch_sha256: string;
    observed_at: string;
  };
  source_finding: {
    finding: number;
    title: string;
    detail: string;
    severity: ReviewFinding['severity'];
    path: string;
    start_line: number;
    end_line: number;
  };
};

// A missing count is not a checked-empty list. An active filter must retain its exit
// even when the other list no longer has readable counts.
function deferredFilterVisibility(
  total: number | undefined,
  failed: boolean,
  recoverable: boolean,
  selected: boolean,
  routedCountsVisible: boolean,
) {
  return {
    keepPanel: selected || failed,
    showFilter: selected || (routedCountsVisible && ((total ?? 0) > 0 || recoverable)),
  };
}

function isTerminalReadFailure(error: unknown) {
  return error instanceof ApiError && terminalBrowserSession(error);
}

// Ref detachment runs before the focused node is removed. Restore after the
// DOM commit only if the user has not focused something else in the meantime.
export function focusAfterRoutedControlRemoval(previous: HTMLButtonElement | null, fallback: () => HTMLElement | null) {
  if (!previous || previous.isConnected) return;
  const { activeElement, body } = previous.ownerDocument;
  if (activeElement === body || activeElement === previous) fallback()?.focus();
}

function useReplacementFocus(fallback: () => HTMLElement | null) {
  const control = useRef<HTMLButtonElement>(null);
  const retiring = useRef<HTMLButtonElement>(null);
  const ref = useCallback((next: HTMLButtonElement | null) => {
    const previous = control.current;
    if (!next && previous && previous.ownerDocument.activeElement === previous) retiring.current = previous;
    control.current = next;
  }, []);
  useLayoutEffect(() => {
    const previous = retiring.current;
    retiring.current = null;
    focusAfterRoutedControlRemoval(previous, () => fallback() ?? control.current);
  });
  return ref;
}

function ReadFailure({
  error,
  retry,
  busy,
  detail = false,
  controlRef,
}: {
  error: unknown;
  retry: () => void;
  busy: boolean;
  detail?: boolean;
  controlRef: (node: HTMLButtonElement | null) => void;
}) {
  const terminal = isTerminalReadFailure(error);
  return (
    <div className="review-routed-error small-buttons" role="alert">
      <p>
        {detail ? 'Routed finding details could not be loaded.' : 'Routed findings could not be checked.'}{' '}
        {errorText(error)}
      </p>
      {!terminal && (
        <TryAgain
          ref={controlRef}

          aria-disabled={busy}
          onClick={() => {
            if (!busy) retry();
          }}
        />
      )}
    </div>
  );
}

export function RouteEntryContent({ value }: { value: ReviewRouteEntry }) {
  const finding: ReviewFinding = {
    source_finding_id: value.id,
    title: value.title,
    detail: value.detail,
    severity: 'unknown',
    disposition: value.disposition,
    decision_reason: value.reason,
    actor: value.actor_id,
    decided_at: value.decided_at,
    fix_sha: value.fix_sha,
    proof_note: value.proof_note,
    resolved_at: value.fixed_at,
  };
  return (
    <div className="review-routed-detail">
      <section className="review-routed-reason">
        <h4>Routing reason</h4>
        <EditorialMarkdown compact>{value.routing_reason}</EditorialMarkdown>
      </section>
      <ul className="review-routed-finding-content">
        <CompactReviewFinding finding={finding} />
      </ul>
    </div>
  );
}

export function NativeRoutedFindingContent({ value }: { value: ReviewRoutedFindingDetail }) {
  const { route, source_finding: source } = value;
  const finding: ReviewFinding = {
    source_finding_id: '',
    title: source.title,
    detail: source.detail,
    severity: route.severity ?? source.severity,
    original_severity: route.severity ? source.severity : undefined,
    severity_reason: route.severity_reason,
    disposition: route.disposition,
    decision_reason: route.reason,
    actor: route.actor_id,
    decided_at: route.decided_at,
    fix_sha: route.fix_sha,
    proof_note: route.proof_note,
    resolved_at: route.fixed_at,
  };
  return (
    <div className="review-routed-detail">
      <section className="review-routed-reason">
        <h4>Routing reason</h4>
        <EditorialMarkdown compact>{route.routing_reason}</EditorialMarkdown>
      </section>
      <ul className="review-routed-finding-content">
        <CompactReviewFinding finding={finding} originalSource={source} />
      </ul>
      <details className="review-routed-source">
        <summary>Original comparison</summary>
        <dl>
          <div>
            <dt>Repository</dt>
            <dd>{value.source_anchor.repository}</dd>
          </div>
          <div>
            <dt>Source head</dt>
            <dd>
              <code>{value.source_anchor.candidate_sha}</code>
            </dd>
          </div>
          <div>
            <dt>Source base</dt>
            <dd>
              <code>{value.source_anchor.base_sha}</code>
            </dd>
          </div>
          {source.path && (
            <div>
              <dt>Location</dt>
              <dd>
                {source.path}
                {source.start_line > 0 &&
                  `:${source.start_line}${source.end_line > source.start_line ? `–${source.end_line}` : ''}`}
              </dd>
            </div>
          )}
        </dl>
      </details>
    </div>
  );
}

export function ReviewRoutedFindingDetails({ item }: { item: ReviewRoutedFindingItem }) {
  const { session, key, fail } = useWorkspace();
  const content = useRef<HTMLParagraphElement>(null);
  const retryRef = useReplacementFocus(() => content.current);
  const query = useQuery({
    queryKey: [...key, 'reviews', 'current', 'routed-findings', 'detail', item.kind, item.id, item.revision],
    queryFn: async ({ signal }) => {
      if (item.kind === 'entry') {
        const value = await session.api.reviewRouteEntry(item.id, signalFor(session, signal));
        if (value.revision < item.revision || value.target_pull_number !== (item.target_pull_number ?? 0))
          throw new ApiError('invalid_response', 'The route entry did not match the selected record.');
        return { kind: 'entry' as const, value };
      }
      if (item.kind === 'carried') {
        const value = await session.api.reviewObligation(item.id, signalFor(session, signal));
        if (
          value.id !== item.id ||
          value.project_id !== session.project.id ||
          value.original.kind !== 'route' ||
          value.revision < item.revision ||
          (value.revision === item.revision &&
            (value.status !== item.state ||
              (value.retarget && value.retarget.target_pull_number !== (item.target_pull_number ?? 0))))
        )
          throw new ApiError('invalid_response', 'The routed obligation detail did not match the selected record.');
        return { kind: 'carried' as const, value };
      }
      const value = await session.api.reviewRoute(item.id, signalFor(session, signal));
      if (
        value.route.id !== item.id ||
        value.route.project_id !== session.project.id ||
        value.route.revision < item.revision ||
        (value.route.revision === item.revision && value.route.target_pull_number !== (item.target_pull_number ?? 0)) ||
        !item.source_pull_numbers.includes(value.route.source_pull_number) ||
        (item.source_evidence_id && value.route.source_evidence_id !== item.source_evidence_id)
      )
        throw new ApiError('invalid_response', 'The route detail did not match the selected record.');
      return { kind: 'native' as const, value };
    },
    staleTime: Infinity,
    gcTime: 5 * 60 * 1000,
    retry: retryOverloaded,
  });
  useEffect(() => {
    if (query.error) fail(query.error);
  }, [query.error, fail]);
  const data = query.data;
  const detailRevision = data?.kind === 'native' ? data.value.route.revision : data?.value.revision;
  const staleDetail = data && detailRevision !== item.revision;
  return (
    <>
      <div ref={content} tabIndex={-1} role="group" aria-label="Routed finding details">
        {query.error ? (
          <ReadFailure
            error={query.error}
            retry={() => void query.refetch()}
            busy={query.isFetching}
            controlRef={retryRef}
            detail
          />
        ) : !data ? (
          <p className="empty-line" role="status">
            Loading finding details…
          </p>
        ) : staleDetail ? (
          <p className="review-routed-error" role="status">
            This summary is out of date. Refresh routed findings to check the current receiver and details.
          </p>
        ) : (
          <p className="item-meta">This assignment reflects the last loaded snapshot.</p>
        )}
      </div>
      {!query.error &&
        data &&
        !staleDetail &&
        (data.kind === 'entry' ? (
          <RouteEntryContent value={data.value} />
        ) : data.kind === 'native' ? (
          <NativeRoutedFindingContent value={data.value} />
        ) : (
          <CarriedObligationContent value={data.value} receiverSnapshot />
        ))}
    </>
  );
}

function RoutedFindingRow({ item, number }: { item: ReviewRoutedFindingItem; number?: number }) {
  const { home } = useWorkspace();
  const [open, setOpen] = useState(false);
  const detailsID = useId();
  const attentionID = `${detailsID}-attention`;
  const direction =
    number === undefined
      ? ''
      : item.target_pull_number === number
        ? 'Incoming'
        : item.source_pull_numbers.includes(number)
          ? 'Outgoing'
          : 'Carried route';
  const states = { open: 'Open', fixed: 'Fixed', rejected: 'Rejected', deferred: 'Deferred', resolved: 'Resolved' };
  const stateTones = { open: 'due', fixed: 'good', rejected: 'plain', deferred: 'later', resolved: 'good' } as const;
  const issue =
    item.target_state === 'closed'
      ? 'Receiving PR is closed; this route remains open.'
      : item.target_state === 'merged'
        ? 'Receiving PR is merged; this route remains open.'
        : item.target_state === 'unassigned'
          ? 'Unassigned work remains unresolved and trackable. It does not block source reviews; merging still requires manual approval.'
          : item.target_state === 'unknown'
            ? 'Receiving PR status is unknown.'
            : '';
  const attention = item.state === 'open' && issue;
  return (
    <li className={`review-routed-item review-routed-${item.state}`}>
      <div
        className="review-routed-row"
        onClick={(event) => {
          if (!(event.target as HTMLElement).closest('a,button')) setOpen((value) => !value);
        }}
      >
        <div className="review-routed-item-heading">
          <h4>
            <button
              type="button"
              className="review-routed-toggle"
              aria-expanded={open}
              aria-controls={detailsID}
              aria-describedby={attention ? attentionID : undefined}
              onClick={() => setOpen((value) => !value)}
            >
              {item.title || (item.kind === 'carried' ? 'Carried routed finding' : 'Routed finding')}
            </button>
          </h4>
          <Chip tone={stateTones[item.state]}>{states[item.state]}</Chip>
        </div>
        <div className="review-routed-direction">
          {direction && <strong>{direction}</strong>}
          <span>
            Source:{' '}
            {item.source_pull_numbers.length
              ? item.source_pull_numbers.map((pull, index) => (
                  <span key={pull}>
                    {index > 0 && ', '}
                    <Link to={`${home}/reviews/pulls/${pull}`}>PR #{pull}</Link>
                  </span>
                ))
              : 'PR unknown'}
          </span>
          <span>
            {item.kind === 'native' ? 'Receiving in this snapshot:' : 'Receiving:'}{' '}
            {item.target_pull_number ? (
              <Link to={`${home}/reviews/pulls/${item.target_pull_number}`}>PR #{item.target_pull_number}</Link>
            ) : item.target_state === 'unassigned' ? (
              'Unassigned'
            ) : (
              'Unknown receiving PR'
            )}
          </span>
        </div>
      </div>
      {attention && (
        <p id={attentionID} className="review-routed-attention-reason">
          {attention}
        </p>
      )}
      <div id={detailsID} hidden={!open} className="review-routed-expanded">
        {open && <ReviewRoutedFindingDetails item={item} />}
      </div>
    </li>
  );
}

function RoutedFindingsList({ number, ready }: { number?: number; ready: boolean }) {
  const { session, key, fail } = useWorkspace();
  const paging = usePaging(JSON.stringify([key, number ?? 'attention']));
  const [hasNavigated, setHasNavigated] = useState(false);
  const heading = useRef<HTMLHeadingElement>(null);
  const refreshRef = useReplacementFocus(() => heading.current);
  const deferredRetryRef = useReplacementFocus(() => heading.current);
  const movePage = (move: () => void) => {
    // The pager can disappear on an uncached read. Focus the persistent
    // section heading before changing the cursor, not after the async read.
    heading.current?.focus();
    setHasNavigated(true);
    move();
  };
  const queryClient = useQueryClient();
  const viewKey = [...key, 'reviews', 'current', 'routed-findings', number ?? 'attention'];
  const query = useQuery({
    queryKey: [...viewKey, paging.cursor],
    queryFn: ({ signal }) =>
      session.api.reviewRoutedFindings(
        {
          ...(number === undefined ? {} : { pullNumber: number }),
          limit: 20,
          ...(paging.cursor ? { cursor: paging.cursor } : {}),
        },
        signalFor(session, signal),
      ),
    enabled: ready,
    staleTime: Infinity,
    retry: retryOverloaded,
  });
  useEffect(() => {
    if (query.error) fail(query.error);
  }, [query.error, fail]);
  const pagerPaging = {
    ...paging,
    previous: () => movePage(paging.previous),
    next: (cursor: string) => movePage(() => paging.next(cursor)),
  };
  const page = query.data;
  const deferred = useDeferredTotal(number, ready && !query.isPending);
  const deferredTotal = deferred.total;
  const [showDeferred, setShowDeferred] = useState(false);
  const deferredRecoverable = Boolean(deferred.error) && !isTerminalReadFailure(deferred.error);
  const deferredVisibility = deferredFilterVisibility(
    deferredTotal,
    Boolean(deferred.error),
    deferredRecoverable,
    showDeferred,
    Boolean(page && !query.error),
  );
  const deferredFilter = deferredVisibility.showFilter && (
    <button
      type="button"
      className={chipClass('later', 'review-routed-filter')}
      aria-pressed={showDeferred}
      onClick={() => {
        setHasNavigated(true);
        setShowDeferred((shown) => !shown);
      }}
    >
      {deferredTotal === undefined ? (
        'Deferred'
      ) : (
        <>
          Deferred: <strong>{deferredTotal}</strong>
        </>
      )}
    </button>
  );
  // Above the queue the list folds to one line, so the queue comes first.
  const folds = number === undefined;
  const [unfolded, setUnfolded] = useState(false);
  const folded = folds && !unfolded;
  const unfold = useRef<HTMLButtonElement>(null);
  const toggled = useRef(false);
  const unfoldFocus = useReplacementFocus(() => (toggled.current ? null : heading.current));
  const unfoldRef = useCallback(
    (node: HTMLButtonElement | null) => {
      unfold.current = node;
      unfoldFocus(node);
    },
    [unfoldFocus],
  );
  const fold = (open: boolean) => {
    // Opens and closes in place: the page must not follow the queue below it.
    notifyReadingNavigation();
    toggled.current = true;
    setUnfolded(open);
  };
  // The button just used is gone, so keep keyboard focus on its counterpart.
  useLayoutEffect(() => {
    if (!toggled.current) return;
    toggled.current = false;
    (unfolded ? heading : unfold).current?.focus({ preventScroll: true });
  }, [unfolded]);
  // Refresh drops every other cached page of this view, so Previous loads a
  // fresh page instead of showing the old snapshot; the current cursor
  // reloads in place and keeps its rows until the new read arrives.
  const refresh = () => {
    if (query.isFetching) return;
    setHasNavigated(true);
    queryClient.removeQueries({
      queryKey: viewKey,
      predicate: (cached) => cached.queryKey[viewKey.length] !== paging.cursor,
    });
    void query.refetch();
  };
  // A checked-empty list is hidden, until the reader pages within it or
  // refreshes it. After an error the retry focus target must also stay
  // mounted while fetching and after settlement.
  if (
    !query.error &&
    !deferredVisibility.keepPanel &&
    !hasNavigated &&
    query.errorUpdateCount === 0 &&
    (!page ||
      (paging.number === 1 &&
        !page.items.length &&
        !page.has_more &&
        Object.values(page.counts).every((count) => count === 0) &&
        !deferredTotal))
  )
    return null;
  const major = page?.counts.open_major ?? 0;
  if (folded && page && !query.error)
    return (
      <section
        className={`fold review-routed-folded${major ? ' review-routed-folded-major' : ''}`}
        aria-label="Routed findings requiring attention"
      >
        <button ref={unfoldRef} type="button" aria-expanded={false} onClick={() => fold(true)}>
          <strong>Routed Findings</strong>
          {page.counts.open === 0 && deferredTotal ? (
            <Chip tone="later">
              Deferred: <strong>{deferredTotal}</strong>
            </Chip>
          ) : (
            <Chip tone="due" className="review-routed-count-open">
              Open: <strong>{page.counts.open}</strong>
            </Chip>
          )}
          {deferred.error && <Chip tone="later">Deferred count unavailable</Chip>}
          {major > 0 && (
            <Chip tone="bad">
              Major: <strong>{major}</strong>
            </Chip>
          )}
        </button>
      </section>
    );
  return (
    <section
      className="panel review-routed-findings"
      aria-label={number === undefined ? 'Routed findings requiring attention' : `PR #${number} routed findings`}
    >
      <div className="review-routed-heading">
        <h3 ref={heading} tabIndex={-1}>
          Routed Findings
        </h3>
        {((!query.error && page) || deferredVisibility.showFilter) && (
          <div
            className="review-routed-counts"
            aria-label={!query.error && page ? 'All matching routed finding counts' : undefined}
          >
            {!query.error && page && (
              <>
                <Chip tone="due" className="review-routed-count-open">
                  Open: <strong>{page.counts.open}</strong>
                </Chip>
                <Chip tone="good">
                  Fixed: <strong>{page.counts.fixed}</strong>
                </Chip>
                <Chip tone="plain">
                  Rejected: <strong>{page.counts.rejected}</strong>
                </Chip>
              </>
            )}
            {deferredFilter}
            {!query.error && page && page.counts.resolved > 0 && (
              <Chip tone="good">
                Resolved: <strong>{page.counts.resolved}</strong>
              </Chip>
            )}
          </div>
        )}
        {!query.error && page && (
          <button ref={refreshRef} type="button" aria-disabled={query.isFetching} onClick={refresh}>
            Refresh routed findings
          </button>
        )}
        {folds && !query.error && (
          <button type="button" aria-expanded onClick={() => fold(false)}>
            Close
          </button>
        )}
      </div>
      {deferred.error && !query.error && (
        <div className="review-routed-error small-buttons" role="alert">
          <p>Deferred finding count could not be checked.</p>
          {deferredRecoverable && (
            <TryAgain
              ref={deferredRetryRef}
              aria-label="Retry deferred count"
              aria-disabled={deferred.busy}
              onClick={() => {
                if (deferred.busy) return;
                setHasNavigated(true);
                setUnfolded(true);
                deferred.retry();
              }}
            />
          )}
        </div>
      )}
      {showDeferred ? (
        <ReviewDeferredFindings number={number} />
      ) : query.error ? (
        <>
          <ReadFailure
            error={query.error}
            retry={() => {
              // Whoever retries here sees the list, not the folded line.
              setUnfolded(true);
              void query.refetch();
            }}
            busy={query.isFetching}
            controlRef={refreshRef}
          />
          {paging.number > 1 && !isTerminalReadFailure(query.error) && (
            <Pager paging={pagerPaging} label="routed findings" busy={query.isFetching} />
          )}
        </>
      ) : !page ? (
        <p className="empty-line" role="status">
          Checking routed findings…
        </p>
      ) : (
        <>
          {page.items.length ? (
            <ul className="review-routed-list">
              {page.items.map((item) => (
                <RoutedFindingRow key={`${item.kind}:${item.id}`} item={item} number={number} />
              ))}
            </ul>
          ) : (
            <p className="empty-line">{paging.number > 1 ? 'No more routes on this page.' : 'No routes recorded.'}</p>
          )}
          {(paging.number > 1 || page.has_more) && (
            <Pager paging={pagerPaging} page={page} label="routed findings" busy={query.isFetching} />
          )}
        </>
      )}
    </section>
  );
}

// ready holds this secondary list back until the page's own rows are loaded.
export function ReviewRoutedFindings({ number, ready = true }: { number?: number; ready?: boolean }) {
  return <RoutedFindingsList key={number ?? 'attention'} number={number} ready={ready} />;
}
