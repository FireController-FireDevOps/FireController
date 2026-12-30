import { TryAgain } from './recovery-notice';
import { useEffect, useMemo, useState, type FormEvent } from 'react';
import { useQuery, useQueryClient, type QueryClient } from '@tanstack/react-query';
import { Link, useSearchParams } from 'react-router';
import { ApiError } from './api';
import { terminalBrowserSession } from './browser-session';
import { DetailJoin } from './detail-separator';
import { RelativeTime } from './relative-time';
import { findingSourceAnchor, severityLabels } from './review-finding-display';
import { highlightParts, searchTerms } from './search-words';
import type { SearchItem, SearchResults } from './types';
import { errorText, Pager, ReadState, signalFor, usePaging, useWorkspace } from './workspace';
import { isRecoverableRead, retryOverloaded } from './read-retry';
import './search-page.css';

export type SearchKind = SearchItem['kind'];
const kinds: { kind: SearchKind; label: string }[] = [
  { kind: 'job', label: 'Jobs' },
  { kind: 'note', label: 'Notes' },
  { kind: 'finding', label: 'Findings' },
];
const maxWords = 12;
const maxBytes = 200;

function searchPath(query: string, kind?: SearchKind): string {
  return `?${new URLSearchParams({ ...(query ? { q: query } : {}), ...(kind ? { kind } : {}) })}`;
}

function searchQueryScope(key: readonly string[], query: string, kind?: SearchKind) {
  return [...key, 'search', query, kind ?? ''];
}

// An explicit repeat of the current valid search refreshes its active page,
// including when the cached result is still fresh but indexing is incomplete.
// Leave its URL and paging state alone, and do not restart an in-flight read.
export function refreshSameSearch(
  client: QueryClient,
  key: readonly string[],
  query: string,
  next: string,
  kind: SearchKind | undefined,
  valid: boolean,
) {
  if (!valid || !query || next !== query) return;
  return client.invalidateQueries(
    { queryKey: searchQueryScope(key, query, kind), refetchType: 'active' },
    { cancelRefetch: false },
  );
}

// Invalidate the cached first page without retrying the expired cursor,
// then reset the paging trail so the next read starts a fresh ranking.
export function restartSearch(
  client: QueryClient,
  key: readonly string[],
  query: string,
  kind: SearchKind | undefined,
  reset: () => void,
) {
  void client.invalidateQueries({
    queryKey: [...searchQueryScope(key, query, kind), ''],
    exact: true,
    refetchType: 'none',
  });
  reset();
}

function itemPath(home: string, item: SearchItem): string {
  const id = encodeURIComponent(item.id);
  if (item.kind === 'job') return `${home}/jobs/${id}`;
  if (item.kind === 'note') return `${home}/notes/${id}`;
  return `${home}/reviews/runs/${id}#${findingSourceAnchor(item.source_finding_id ?? '')}`;
}

function Highlighted({ text, query }: { text: string; query: string }) {
  return highlightParts(text, query).map((part, index) =>
    part.match ? <mark key={index}>{part.text}</mark> : <span key={index}>{part.text}</span>,
  );
}

function SearchRow({ item, query }: { item: SearchItem; query: string }) {
  const { home } = useWorkspace();
  const severity = item.kind === 'finding' && item.severity ? item.severity : undefined;
  return (
    <li>
      <div>
        <span className="search-badges">
          {severity && (
            <span className={`badge review-severity-${severity}`}>
              {severityLabels[severity as keyof typeof severityLabels] ?? severity}
            </span>
          )}
          <span
            className={`badge ${item.kind === 'job' ? `status-${item.status}` : item.status === 'deferred' ? 'review-disposition-deferred' : 'neutral'}`}
          >
            {item.status}
          </span>
        </span>
        <Link className="job-title" to={itemPath(home, item)}>
          <Highlighted text={item.title || item.id} query={query} />
        </Link>
        {item.snippet && (
          <p className="search-snippet">
            <Highlighted text={item.snippet} query={query} />
          </p>
        )}
        <p className="search-detail">
          <DetailJoin
            parts={[
              item.pull_number ? (
                <Link to={`${home}/reviews/pulls/${item.pull_number}`}>PR #{item.pull_number}</Link>
              ) : undefined,
              item.field === 'earlier_progress' ? 'Earlier progress' : undefined,
              <RelativeTime value={item.at} />,
            ]}
          />
        </p>
      </div>
    </li>
  );
}

function SearchGroup({ kind, label, results }: { kind: SearchKind; label: string; results: SearchResults }) {
  const items = results.items.filter((item) => item.kind === kind);
  const total = results.counts[kind];
  if (!total) return null;
  return (
    <section className="panel search-group" aria-label={label}>
      <div className="section-heading">
        <h3>{label}</h3>
        {total > items.length && !results.kind && (
          <Link to={searchPath(results.query, kind)}>
            Show all {total.toLocaleString('en-US')} <span aria-hidden="true">→</span>
          </Link>
        )}
      </div>
      <ul className="job-list">
        {items.map((item) => (
          <SearchRow
            key={`${item.id}:${item.source_finding_id ?? ''}:${item.field}:${item.at}`}
            item={item}
            query={results.query}
          />
        ))}
      </ul>
    </section>
  );
}

function SearchResultsView({ query, kind }: { query: string; kind?: SearchKind }) {
  const { session, key } = useWorkspace();
  const client = useQueryClient();
  const [restart, setRestart] = useState(0);
  const paging = usePaging(JSON.stringify([key, kind, query, restart]));
  const read = useQuery({
    queryKey: [...searchQueryScope(key, query, kind), paging.cursor],
    queryFn: ({ signal }) =>
      session.api.search(
        { query, ...(kind ? { kind } : {}), ...(paging.cursor ? { cursor: paging.cursor } : {}) },
        AbortSignal.any([signalFor(session, signal), session.projectController.signal]),
      ),
    staleTime: 30_000,
    retry: retryOverloaded,
  });
  const results =
    read.data?.project_id === session.project.id && read.data.query === query && read.data.kind === kind
      ? read.data
      : undefined;
  if (read.error instanceof ApiError && read.error.code === 'search_cursor_changed')
    return (
      <div className="notice" role="alert">
        <p>Search results changed. Restart the search from the first page.</p>
        <button
          type="button"
          disabled={read.isFetching}
          onClick={() => restartSearch(client, key, query, kind, () => setRestart((value) => value + 1))}
        >
          Restart search
        </button>
      </div>
    );
  if (
    read.error &&
    (!results || !isRecoverableRead(read.error)) &&
    !(read.error instanceof ApiError && terminalBrowserSession(read.error))
  )
    return (
      <>
        <div className="notice" role="alert">
          <p>
            {read.error instanceof ApiError && read.error.code === 'search_unavailable'
              ? 'Search is starting up. Try again in a minute.'
              : read.error instanceof ApiError && read.error.code === 'search_too_broad'
                ? 'Too many matching documents. Narrow the query.'
                : errorText(read.error)}
          </p>
          {!(read.error instanceof ApiError && read.error.code === 'search_too_broad') && (
            <TryAgain disabled={read.isFetching} onClick={() => void read.refetch({ cancelRefetch: false })} />
          )}
        </div>
        {kind && paging.number > 1 && <Pager paging={paging} label="matches" busy={read.isFetching} />}
      </>
    );
  const found = results ? results.counts.job + results.counts.note + results.counts.finding : 0;
  return (
    <ReadState read={read} error={read.error} loading={read.isPending} empty={false}>
      {results && (
        <>
          {results.indexing && (
            <p className="notice" role="status">
              Search is still reading older records, so some matches may be missing.
            </p>
          )}
          {found > 0 && (
            <nav className="search-kinds" aria-label="Kinds of record">
              <Link to={searchPath(query)} replace aria-current={kind ? undefined : 'true'}>
                All
              </Link>
              {kinds.map((entry) => (
                <Link
                  key={entry.kind}
                  to={searchPath(query, entry.kind)}
                  replace
                  aria-current={kind === entry.kind ? 'true' : undefined}
                >
                  {entry.label} <span>{results.counts[entry.kind].toLocaleString('en-US')}</span>
                </Link>
              ))}
            </nav>
          )}
          {kinds
            .filter((entry) => !kind || entry.kind === kind)
            .map((entry) => (
              <SearchGroup key={entry.kind} {...entry} results={results} />
            ))}
          {!results.has_more && !(kind ? results.counts[kind] : found) && (
            <section className="panel">
              <p className="empty">Nothing matches these words.</p>
            </section>
          )}
          {!results.has_more && (kind ? results.counts[kind] : found) > 0 && results.items.length === 0 && (
            <section className="panel">
              <p className="empty">
                No current matches on this page. The indexed count may include records that have changed.
              </p>
            </section>
          )}
          {kind && (paging.number > 1 || results.has_more) && (
            <Pager paging={paging} page={results} label="matches" busy={read.isFetching} />
          )}
        </>
      )}
    </ReadState>
  );
}

export function SearchPage() {
  const { key } = useWorkspace();
  const client = useQueryClient();
  const [params, setParams] = useSearchParams();
  const query = (params.get('q') ?? '').trim();
  const kind = kinds.find((entry) => entry.kind === params.get('kind'))?.kind;
  const [draft, setDraft] = useState(query);
  useEffect(() => setDraft(query), [query]);
  const terms = useMemo(() => searchTerms(query), [query]);
  const tooManyBytes = new TextEncoder().encode(query).length > maxBytes;
  const invalidWords = terms.length === 0 || terms.length > maxWords;
  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    const next = draft.trim();
    setDraft(next);
    const refresh = refreshSameSearch(client, key, query, next, kind, !tooManyBytes && !invalidWords);
    if (refresh) {
      void refresh;
      return;
    }
    setParams({ ...(next ? { q: next } : {}), ...(kind && next ? { kind } : {}) });
  };
  return (
    <>
      <div className="page-heading tab-heading">
        <h2>Search</h2>
      </div>
      <form
        className="search-form"
        role="search"
        data-browser-draft
        data-browser-dirty={draft !== query}
        onSubmit={submit}
      >
        <input
          type="search"
          name="q"
          aria-label="Search jobs, notes and findings"
          placeholder="Search jobs, notes and findings"
          enterKeyHint="search"
          autoComplete="off"
          autoCapitalize="none"
          maxLength={maxBytes}
          autoFocus={!query}
          value={draft}
          onChange={(event) => setDraft(event.target.value)}
        />
        <button type="submit" className="primary">
          Search
        </button>
      </form>
      {query &&
        (tooManyBytes || invalidWords ? (
          <p className="notice" role="status">
            {tooManyBytes
              ? `Search text must be at most ${maxBytes} UTF-8 bytes.`
              : `Search for 1 to ${maxWords} words.`}
          </p>
        ) : (
          <SearchResultsView key={`${kind ?? ''}/${query}`} query={query} kind={kind} />
        ))}
    </>
  );
}
