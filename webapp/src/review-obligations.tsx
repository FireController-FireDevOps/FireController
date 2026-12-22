import { DetailGap } from './detail-separator';
import { useEffect, useRef, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { ApiError } from './api';
import { terminalBrowserSession } from './browser-session';
import { EditorialMarkdown } from './editorial-markdown';
import { PageSkeleton } from './loading';
import { reviewMarkdownNeedsLiteral } from './review-provider-text';
import { errorText, Pager, signalFor, usePaging, useWorkspace } from './workspace';
import { retryOverloaded } from './read-retry';

export type AdoptionObligationKind = 'finding' | 'route' | 'result';
export type AdoptionObligationItem = {
  id: string;
  namespace: string;
  source_key: string;
  kind: AdoptionObligationKind;
  status: 'open' | 'resolved';
  revision: number;
  affected_pull_numbers: number[];
};
export type AdoptionObligationPage = { items: AdoptionObligationItem[]; next_cursor?: string };
export type AdoptionObligationDetail = {
  id: string;
  project_id: string;
  source: { namespace: string; repository_id: number; snapshot_sha256: string };
  source_revision: number;
  affected_pull_numbers: number[];
  retarget?: {
    revision: number;
    target_pull_number: number;
    reason: string;
    actor_id: string;
    worker_id: string;
    changed_at: string;
  };
  original: {
    source_key: string;
    kind: AdoptionObligationKind;
    affected_pull_numbers: number[];
    summary: string;
    evidence: string[];
    original_status: 'pending' | 'open';
  };
  status: 'open' | 'resolved';
  revision: number;
  actor_id: string;
  worker_id: string;
  created_at: string;
  resolution: null | {
    revision: number;
    reason: string;
    evidence: string[];
    actor_id: string;
    worker_id: string;
    resolved_at: string;
  };
};

const kindLabel: Record<AdoptionObligationKind, string> = {
  finding: 'Finding',
  route: 'Routed finding',
  result: 'Unsettled result',
};

function Evidence({ items, emptyMessage }: { items: string[]; emptyMessage: string }) {
  return items.length ? (
    <ul>
      {items.map((item, index) => (
        <li key={index}>
          <code className="full-text">{item}</code>
        </li>
      ))}
    </ul>
  ) : (
    <p className="muted">{emptyMessage}</p>
  );
}

function CarriedObligationMarkdown({ value, passiveLinks }: { value: string; passiveLinks: boolean }) {
  return reviewMarkdownNeedsLiteral(value) ? (
    <pre className="full-text" style={{ whiteSpace: 'pre-wrap', overflowWrap: 'anywhere' }}>
      {value}
    </pre>
  ) : (
    <EditorialMarkdown passiveLinks={passiveLinks} className="full-text">
      {value}
    </EditorialMarkdown>
  );
}

export function CarriedObligationContent({
  value,
  receiverSnapshot = false,
}: {
  value: AdoptionObligationDetail;
  receiverSnapshot?: boolean;
}) {
  return (
    <div className="review-history-findings">
      <p className="item-meta">
        {value.status === 'resolved' ? 'Resolved after cutover' : 'Open carried work'}
        <DetailGap />
        originally {value.original.original_status}
      </p>
      <CarriedObligationMarkdown value={value.original.summary} passiveLinks={receiverSnapshot} />
      {value.retarget && (
        <section aria-label="Routed work reassignment">
          <h4>{receiverSnapshot ? 'Receiver in this snapshot' : 'Current receiver'}</h4>
          <p>{value.retarget.target_pull_number ? `PR #${value.retarget.target_pull_number}` : 'Unassigned'}</p>
          <CarriedObligationMarkdown value={value.retarget.reason} passiveLinks={receiverSnapshot} />
        </section>
      )}
      <p className="item-meta">
        Affected PRs:{' '}
        {value.affected_pull_numbers.length
          ? value.affected_pull_numbers.map((number) => `#${number}`).join(', ')
          : 'None assigned'}
      </p>
      <h4>Original evidence</h4>
      <Evidence items={value.original.evidence} emptyMessage="No original evidence pointers were retained." />
      {value.resolution && (
        <section aria-label="Carried work resolution">
          <h4>Resolution</h4>
          <CarriedObligationMarkdown value={value.resolution.reason} passiveLinks={receiverSnapshot} />
          <Evidence
            items={value.resolution.evidence}
            emptyMessage="No evidence pointers were recorded for this resolution."
          />
        </section>
      )}
      <details>
        <summary>Source details</summary>
        <dl>
          <div>
            <dt>Source</dt>
            <dd>{value.source.namespace}</dd>
          </div>
          <div>
            <dt>Original key</dt>
            <dd>
              <code>{value.original.source_key}</code>
            </dd>
          </div>
          <div>
            <dt>Original affected PRs</dt>
            <dd>{value.original.affected_pull_numbers.map((number) => `#${number}`).join(', ')}</dd>
          </div>
          <div>
            <dt>Source snapshot</dt>
            <dd>
              <code className="full-text">{value.source.snapshot_sha256}</code>
            </dd>
          </div>
        </dl>
      </details>
    </div>
  );
}

export function CarriedObligationDetail({
  item,
  receiver,
  onRetireFocus,
}: {
  item: AdoptionObligationItem;
  receiver?: number;
  onRetireFocus?: () => void;
}) {
  const { session, key, fail } = useWorkspace();
  const client = useQueryClient();
  const query = useQuery({
    queryKey: [...key, 'reviews', 'current', 'adoption-obligation', item.id, item.revision],
    queryFn: async ({ signal }) => {
      const readSignal = signalFor(session, signal);
      const detail = await session.api.reviewObligation(item.id, readSignal);
      const resolved = detail.status === 'resolved';
      const retargeted =
        detail.status === 'open' &&
        detail.revision > item.revision &&
        (item.affected_pull_numbers.some((number) => !detail.affected_pull_numbers.includes(number)) ||
          detail.affected_pull_numbers.some((number) => !item.affected_pull_numbers.includes(number)));
      if (!readSignal.aborted && detail.id === item.id && (resolved || retargeted)) {
        const prefix = [...key, 'reviews', 'current', 'adoption-obligations'];
        const pages = client.getQueriesData<AdoptionObligationPage>({
          queryKey: prefix,
          predicate: ({ queryKey }) => queryKey.length === prefix.length + 2,
        });
        if (
          (resolved && item.revision <= detail.revision) ||
          (retargeted && receiver !== undefined && !detail.affected_pull_numbers.includes(receiver))
        ) {
          onRetireFocus?.();
        }
        for (const [pageKey, page] of pages) {
          if (retargeted) {
            const pull = pageKey[prefix.length];
            const staleRow = page?.items.some(
              (current) => current.id === detail.id && current.revision < detail.revision,
            );
            if (
              staleRow ||
              (typeof pull === 'number' &&
                (item.affected_pull_numbers.includes(pull) || detail.affected_pull_numbers.includes(pull)))
            ) {
              // Refetch both receivers' cached pages; only the server can place a row in a cursor page.
              void client.invalidateQueries({ queryKey: pageKey, exact: true });
            }
            continue;
          }
          if (!page?.items.some((current) => current.id === detail.id && current.revision <= detail.revision)) continue;
          // Retire stale rows immediately; refresh just the changed pages to reconcile their cursors.
          client.setQueryData<AdoptionObligationPage>(pageKey, {
            ...page,
            items: page.items.filter((current) => current.id !== detail.id || current.revision > detail.revision),
          });
          void client.invalidateQueries({ queryKey: pageKey, exact: true });
        }
      }
      return detail;
    },
    staleTime: Infinity,
    gcTime: 0,
    retry: retryOverloaded,
  });
  useEffect(() => {
    if (query.error) fail(query.error);
  }, [query.error, fail]);
  if (query.error)
    return (
      <div role="alert" className="notice">
        <p>Carried review work could not be loaded. {errorText(query.error)}</p>
        <button
          type="button"
          disabled={query.isFetching}
          onClick={() => {
            void query.refetch();
          }}
        >
          Retry carried detail
        </button>
      </div>
    );
  if (!query.data) return <PageSkeleton rows={2} label="Loading carried review work" />;
  if (query.data.status !== item.status) return <p role="status">Checking the current carried work list…</p>;
  return <CarriedObligationContent value={query.data} />;
}

export function handOffCarriedRowFocus(row: HTMLLIElement | null, focusRetirement: () => void) {
  if (row?.contains(row.ownerDocument.activeElement)) focusRetirement();
}

function CarriedObligationRow({
  item,
  receiver,
  focusRetirement,
}: {
  item: AdoptionObligationItem;
  receiver: number;
  focusRetirement: () => void;
}) {
  const [open, setOpen] = useState(false);
  const row = useRef<HTMLLIElement>(null);
  const onRetireFocus = () => handOffCarriedRowFocus(row.current, focusRetirement);
  return (
    <li className="review-history-row" ref={row}>
      <details open={open} onToggle={(event) => setOpen(event.currentTarget.open)}>
        <summary aria-label={`Read carried ${kindLabel[item.kind].toLowerCase()} ${item.source_key}`}>
          <strong>{kindLabel[item.kind]}</strong>
          <DetailGap />
          <code>{item.source_key}</code>
        </summary>
        {open && <CarriedObligationDetail item={item} receiver={receiver} onRetireFocus={onRetireFocus} />}
      </details>
    </li>
  );
}

function ReviewObligationList({ number, excludeRoutes }: { number: number; excludeRoutes: boolean }) {
  const { session, key, fail } = useWorkspace();
  const paging = usePaging();
  const [hasNavigated, setHasNavigated] = useState(false);
  const heading = useRef<HTMLHeadingElement>(null);
  const [keepVisible, setKeepVisible] = useState(false);
  const focusRetirement = () => {
    heading.current?.focus();
    // The heading remains a valid destination even when its last row retires.
    setKeepVisible(true);
  };
  const movePage = (move: () => void) => {
    // The pager can disappear on an uncached read. Focus the persistent
    // section heading before changing the cursor, not after the async read.
    heading.current?.focus();
    setHasNavigated(true);
    move();
  };
  const pageKey = [...key, 'reviews', 'current', 'adoption-obligations', number, paging.cursor];
  const query = useQuery({
    queryKey: pageKey,
    queryFn: ({ signal }) =>
      session.api.reviewObligations(
        number,
        { status: 'open', limit: 20, ...(paging.cursor ? { cursor: paging.cursor } : {}) },
        signalFor(session, signal),
      ),
    staleTime: Infinity,
    retry: retryOverloaded,
  });
  useEffect(() => {
    if (query.error) fail(query.error);
  }, [query.error, fail]);
  const page =
    query.data &&
    (excludeRoutes ? { ...query.data, items: query.data.items.filter((item) => item.kind !== 'route') } : query.data);
  const terminal = query.error instanceof ApiError && terminalBrowserSession(query.error);
  if (
    page &&
    !page.items.length &&
    paging.number === 1 &&
    !page.next_cursor &&
    !query.error &&
    !hasNavigated &&
    !keepVisible
  )
    return null;
  return (
    <section
      className="panel review-history"
      aria-label={`PR #${number} carried review work`}
      data-browser-window-unsafe={paging.number > 1 && !paging.reloadRetained}
    >
      <h3 ref={heading} tabIndex={-1}>
        Carried review work
      </h3>
      {query.error ? (
        <>
          <div role="alert" className="notice">
            <p>Carried review work could not be checked. {errorText(query.error)}</p>
            {!terminal && (
              <button
                type="button"
                disabled={query.isFetching}
                onClick={() => {
                  void query.refetch();
                }}
              >
                Retry carried work
              </button>
            )}
          </div>
          {paging.number > 1 && !terminal && (
            <Pager
              paging={{ ...paging, previous: () => movePage(paging.previous) }}
              label="carried obligations"
              busy={query.isFetching}
            />
          )}
        </>
      ) : !page ? (
        <PageSkeleton rows={2} label="Loading carried review work" />
      ) : (
        <>
          {page.items.length ? (
            <>
              <p>
                <strong>
                  {page.items.length} open {page.items.length === 1 ? 'item' : 'items'}
                  {paging.number > 1 || page.next_cursor ? ' shown' : ''}
                </strong>{' '}
                carried over at cutover. These hold new reviews until resolved. Check the original evidence against
                current code.
              </p>
              <ul className="review-history-run-list">
                {page.items.map((item) => (
                  <CarriedObligationRow key={item.id} item={item} receiver={number} focusRetirement={focusRetirement} />
                ))}
              </ul>
            </>
          ) : (
            <p className="review-empty">
              {page.next_cursor
                ? 'No open carried items on this page. Use Next to continue.'
                : paging.number === 1
                  ? 'No open carried review work for this PR.'
                  : 'No more open carried review work on this page.'}
            </p>
          )}
          {(paging.number > 1 || page.next_cursor) && (
            <div className="pager">
              <span>Page {paging.number}</span>
              <div>
                <button
                  type="button"
                  aria-label="Previous carried obligations"
                  disabled={paging.number === 1 || query.isFetching}
                  onClick={() => movePage(paging.previous)}
                >
                  Previous
                </button>
                <button
                  type="button"
                  aria-label="Next carried obligations"
                  disabled={!page.next_cursor || query.isFetching}
                  onClick={() => {
                    const cursor = page.next_cursor;
                    if (cursor) movePage(() => paging.next(cursor));
                  }}
                >
                  Next
                </button>
              </div>
            </div>
          )}
        </>
      )}
    </section>
  );
}

export function ReviewObligations({ number, excludeRoutes = false }: { number: number; excludeRoutes?: boolean }) {
  return <ReviewObligationList key={number} number={number} excludeRoutes={excludeRoutes} />;
}
