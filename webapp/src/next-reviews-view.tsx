import { useEffect } from 'react';
import { useQuery } from '@tanstack/react-query';
import { signalFor, useWorkspace } from './workspace';
import './next-reviews.css';

export function useNextReviews(enabled: boolean) {
  const { session, key, fail } = useWorkspace();
  const query = useQuery({
    queryKey: [...key, 'reviews', 'current', 'next'],
    queryFn: ({ signal }) => session.api.nextReviews(signalFor(session, signal)),
    enabled,
    staleTime: Infinity,
  });
  useEffect(() => {
    if (query.error) fail(query.error);
  }, [query.error, fail]);
  return query;
}
