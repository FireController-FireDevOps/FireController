import { useEffect, useRef, useState } from 'react';
import { useQuery, useQueryClient, type QueryKey, type UseQueryOptions } from '@tanstack/react-query';
import { ApiError } from './api';
import { terminalBrowserSession } from './browser-session';
import { notifyReadingNavigation } from './reading-position';
import { TryAgain } from './recovery-notice';
import type { Page } from './types';

type PagedOptions<P> = Pick<
  UseQueryOptions<P>,
  'enabled' | 'staleTime' | 'gcTime' | 'refetchInterval' | 'refetchOnMount' | 'refetchOnWindowFocus' | 'retry'
> & {
  queryKey: QueryKey;
  /** Reads one page; the first has an empty cursor. */
  read: (cursor: string, signal: AbortSignal) => Promise<P>;
  /** A first page that came with another record, so it isn't read again. */
  first?: P;
};

/** How many pages are open, for a list that keeps its depth across a reload. */
export type PagesOpen = { depth: number; setDepth: (depth: number) => void; retained: boolean };

/** Reads `depth` pages into one, or only the last when the ones `before` it are still good. */
export async function readPages<P extends Page<unknown>>(
  read: (cursor: string) => Promise<P>,
  depth: number,
  before?: P,
): Promise<P> {
  let value = before;
  let restarted = false;
  for (let page = value ? depth : 1; page <= depth; page++) {
    if (value && (!value.has_more || !value.cursor)) break;
    const cursor: string = value?.cursor ?? '';
    let next: P;
    try {
      next = await read(cursor);
    } catch (error) {
      // The list moved on between its pages: read it again from the top, once.
      const moved = cursor && error instanceof ApiError && (error.status === 400 || error.status === 404);
      if (!moved || restarted) throw error;
      restarted = true;
      value = undefined;
      page = 0;
      continue;
    }
    if (cursor && next.has_more && next.cursor === cursor)
      throw new ApiError('invalid_response', 'The list returned a repeated continuation.');
    value = value
      ? { ...value, items: [...value.items, ...next.items], has_more: next.has_more, cursor: next.cursor }
      : next;
  }
  return value as P;
}

/**
 * Reads a list as far as the reader has opened it: one result that holds every
 * loaded page. A refresh reads them all again, so rows never go missing or show
 * twice where two pages meet. The first page alone keeps the key it always had.
 */
export function usePages<P extends Page<unknown>>(
  { queryKey, read, first, ...options }: PagedOptions<P>,
  open?: PagesOpen,
) {
  const client = useQueryClient();
  const scope = JSON.stringify(queryKey);
  const [own, setOwn] = useState({ scope, depth: 1 });
  const depth = open?.depth ?? (own.scope === scope ? own.depth : 1);
  const keyAt = (pages: number) => [...queryKey, pages === 1 ? '' : `${pages} pages`];
  const given = depth === 1 ? first : undefined;
  const query = useQuery<P>({
    ...options,
    ...(given ? { enabled: false } : {}),
    queryKey: keyAt(depth),
    queryFn: ({ signal }) => {
      // The next page alone is enough, unless what it continues may have changed.
      const before = depth > 1 ? client.getQueryState<P>(keyAt(depth - 1)) : undefined;
      const self = client.getQueryState<P>(keyAt(depth));
      const fresh = before?.data && !before.isInvalidated && !self?.data && !self?.errorUpdateCount;
      return readPages((cursor) => read(cursor, signal), depth, fresh ? before.data : undefined);
    },
  });
  // What was loaded stays while the next page is read, and if that fails.
  const loaded = given ?? query.data;
  const last = useRef<{ scope: string; data: P } | undefined>(undefined);
  useEffect(() => {
    if (loaded) last.current = { scope, data: loaded };
  }, [scope, loaded]);
  const kept = !loaded && depth > 1 && last.current?.scope === scope ? last.current.data : undefined;
  const ended = query.error instanceof ApiError && terminalBrowserSession(query.error);
  const data = loaded ?? kept;
  return {
    ...query,
    data,
    isPending: query.isPending && !data,
    error: given || (kept && !ended) ? null : query.error,
    depth,
    moreError: kept && !ended ? query.error : null,
    loadingMore: query.isFetching && Boolean(kept),
    retained: open?.retained ?? false,
    /** Folds the list back to its first page. */
    reset: () => (open ? open.setDepth(1) : setOwn({ scope, depth: 1 })),
    more: () => {
      if (query.isFetching || !loaded?.has_more || !loaded.cursor) return;
      if (open) open.setDepth(depth + 1);
      else setOwn({ scope, depth: depth + 1 });
    },
  };
}

type PagesRead = Pick<
  ReturnType<typeof usePages>,
  'data' | 'depth' | 'retained' | 'isFetching' | 'loadingMore' | 'moreError' | 'more' | 'refetch'
>;

/** A reload would fold this list back to its first page. */
export const pagesUnsafe = ({ depth, retained }: Pick<PagesRead, 'depth' | 'retained'>) => depth > 1 && !retained;

/** The button under a list that has more to show. A list that fits has none. */
export function LoadMore({ read, label }: { read: PagesRead; label: string }) {
  const more = Boolean(read.data?.has_more && read.data.cursor);
  if (!more && !read.moreError && !pagesUnsafe(read)) return null;
  return (
    <div className="load-more" data-browser-window-unsafe={pagesUnsafe(read)}>
      {read.moreError && !read.loadingMore ? (
        <p className="notice" role="alert">
          Couldn’t load more {label}. <TryAgain className="text-button" onClick={() => void read.refetch()} />
        </p>
      ) : (
        more && (
          <button
            type="button"
            aria-disabled={read.isFetching}
            onClick={() => {
              // A link may still be holding its target in place. The reader has moved on.
              notifyReadingNavigation();
              read.more();
            }}
          >
            {read.loadingMore ? 'Loading more…' : `Load more ${label}`}
          </button>
        )
      )}
    </div>
  );
}
