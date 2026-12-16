import { useEffect, useMemo, useSyncExternalStore } from 'react';
import { ReviewArchive, type ReviewArchivePage } from './review-archive';

export function useReviewArchive<T>(
  read: (cursor: string, signal: AbortSignal) => Promise<ReviewArchivePage<T>>,
  identity: (value: T) => string,
  first: ReviewArchivePage<T> | undefined,
) {
  const archive = useMemo(() => new ReviewArchive(read, identity), [read, identity]);
  const state = useSyncExternalStore(archive.subscribe, archive.snapshot, archive.snapshot);
  useEffect(() => {
    archive.reset(first);
    return () => archive.cancel();
  }, [archive, first]);
  return {
    ...(state.snapshot === first?.snapshot_id ? state : { items: first?.items ?? [], busy: false, hasMore: false, error: undefined }),
    more: () => { void archive.more(); },
  };
}

export function ReviewArchiveMore({ busy, error, hasMore, more, label }: {
  busy: boolean; error: unknown; hasMore: boolean; more(): void; label: string;
}) {
  if (!hasMore && !error) return null;
  return <div className="review-archive-continuation">
    {Boolean(error) && <p role="status">Older entries could not be loaded. Already loaded entries are unchanged.</p>}
    <button type="button" disabled={busy} onClick={more}>{busy ? 'Loading…' : error ? 'Retry older ' + label : 'Load older ' + label}</button>
  </div>;
}
