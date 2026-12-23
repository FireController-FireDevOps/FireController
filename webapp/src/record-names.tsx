import { useQuery } from '@tanstack/react-query';
import { signalFor, useWorkspace } from './workspace';

/** A worker's name; the ID shows until the name is read. */
export function WorkerName({ id }: { id: string }) {
  const { session, key } = useWorkspace();
  const query = useQuery({
    queryKey: [...key, 'worker', id],
    queryFn: ({ signal }) => session.api.worker(id, signalFor(session, signal)),
    staleTime: Infinity,
  });
  return <>{query.data?.name ?? id}</>;
}

/** A job's title; the ID shows until the title is read. */
export function JobTitle({ id }: { id: string }) {
  const { session, key } = useWorkspace();
  const query = useQuery({
    queryKey: [...key, 'job', id],
    queryFn: ({ signal }) => session.api.job(id, signalFor(session, signal)),
    staleTime: Infinity,
  });
  return <>{query.data?.title ?? id}</>;
}
