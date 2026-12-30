import { useQuery } from '@tanstack/react-query';
import { Link } from 'react-router';
import { ApiError } from './api';
import { signalFor, useWorkspace } from './workspace';

export const hostedDispatch = 'settings.review.hosted_dispatch';
export const cliDispatch = 'settings.review.cli_dispatch';
export function useReviewSetting(name: string) {
  const { session, key } = useWorkspace();
  return useQuery({
    queryKey: [...key, 'operator-settings', name],
    queryFn: ({ signal }) => session.api.setting(name, signalFor(session, signal)),
    staleTime: 30_000,
    refetchInterval: 60_000,
  });
}

export function collision(error: unknown) {
  return error instanceof ApiError && error.code === 'setting_key_collision';
}

export function DispatchHoldNotice() {
  const { home } = useWorkspace();
  const hosted = useReviewSetting(hostedDispatch);
  const cli = useReviewSetting(cliDispatch);
  const held = [
    { label: 'Hosted', query: hosted },
    { label: 'CLI', query: cli },
  ].filter(({ query }) => query.data?.value === 'hold' || collision(query.error));
  if (!held.length) return null;
  return (
    <p className="notice" role="status">
      {held
        .map(({ label, query }) =>
          collision(query.error)
            ? `${label} dispatch held by a legacy configuration conflict.`
            : `${label} dispatch on hold (${query.data?.scope}).`,
        )
        .join(' ')}{' '}
      <Link to={`${home}/settings?section=reviews`}>Review settings</Link>
    </p>
  );
}
