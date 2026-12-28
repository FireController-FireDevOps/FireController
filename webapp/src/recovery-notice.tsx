import type { ComponentProps } from 'react';
import type { UseQueryResult } from '@tanstack/react-query';
import type { ReactNode } from 'react';

export function TryAgain(props: Omit<ComponentProps<'button'>, 'children' | 'type'>) {
  return (
    <button type="button" {...props}>
      Try again
    </button>
  );
}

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
          <TryAgain className="text-button" disabled={disabled} onClick={retry} />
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
  query: Pick<UseQueryResult, 'error' | 'data' | 'isFetching' | 'refetch'>;
  name: string;
}) {
  if (!query.error || query.data !== undefined) return null;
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
