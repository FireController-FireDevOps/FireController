import type { UseQueryResult } from '@tanstack/react-query';
import type { ReactNode } from 'react';

function RecoveryNotice({
  children,
  retry,
  disabled,
}: {
  children: ReactNode;
  retry?: () => void;
  disabled?: boolean;
}) {
  return (
    <span role="status" className="empty-line">
      {children}
      {retry && (
        <>
          {' '}
          <button type="button" className="text-button" disabled={disabled} onClick={retry}>
            Try again
          </button>
        </>
      )}
    </span>
  );
}

// A single notice by the owner of the read, even if many rows use the result.
export function ReadFailure({
  query,
  name,
}: {
  query: Pick<UseQueryResult, 'error' | 'data' | 'dataUpdatedAt' | 'errorUpdatedAt' | 'isFetching' | 'refetch'>;
  name: string;
}) {
  if (!query.error) return null;
  if (query.data !== undefined)
    return query.errorUpdatedAt - query.dataUpdatedAt >= 120_000 ? (
      <RecoveryNotice>{name} may be out of date.</RecoveryNotice>
    ) : null;
  return (
    <RecoveryNotice retry={() => void query.refetch()} disabled={query.isFetching}>
      Couldn’t load {name}.
    </RecoveryNotice>
  );
}

export function SaveFailure({
  name,
  uncertain,
  changed,
  retry,
  disabled,
}: {
  name: string;
  uncertain: boolean;
  changed: boolean;
  retry: () => void;
  disabled: boolean;
}) {
  if (!uncertain && changed) return <RecoveryNotice>{name} changed. Your change wasn’t saved.</RecoveryNotice>;
  return (
    <RecoveryNotice retry={retry} disabled={disabled}>
      {uncertain ? 'We can’t tell if this saved.' : 'Your change wasn’t saved.'}
    </RecoveryNotice>
  );
}
