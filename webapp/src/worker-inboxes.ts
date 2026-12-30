import { queryOptions, useQuery } from '@tanstack/react-query';
import type { WorkerInbox } from './types';
import { signalFor, useWorkspace, type WorkspaceValue } from './workspace';

/** Every worker with its name, its roles and what waits for it, in one read. */
export function workerInboxesQuery({ session, key }: Pick<WorkspaceValue, 'session' | 'key'>) {
  return queryOptions({
    queryKey: [...key, 'worker-inboxes'],
    queryFn: ({ signal }) => session.api.workerInboxes(signalFor(session, signal)),
    staleTime: 60_000,
    refetchInterval: 60_000,
  });
}
export const useWorkerInboxes = () => useQuery(workerInboxesQuery(useWorkspace()));

/** A role's name as words: review-queue-owner is "review queue owner". */
export const roleWords = (role: string) => role.replaceAll('-', ' ');

/** A worker's roles on one line, without one that only repeats its name. */
export const rolesLine = (worker: WorkerInbox) =>
  worker.roles
    .map(roleWords)
    .filter((role) => role !== worker.name.toLowerCase())
    .join(', ');

/** The workers whose name or role holds every word typed, the best match first. */
export function findWorkers(workers: WorkerInbox[], typed: string): WorkerInbox[] {
  const words = typed.toLowerCase().split(/\s+/u).filter(Boolean);
  if (!words.length) return workers;
  const score = (worker: WorkerInbox) => {
    const name = worker.name.toLowerCase();
    const roles = worker.roles.map(roleWords).join(' ').toLowerCase();
    let total = 0;
    for (const word of words) {
      if (name.startsWith(word)) continue;
      else if (name.split(/[^\p{L}\p{N}]+/u).some((part) => part.startsWith(word))) total += 1;
      else if (name.includes(word)) total += 2;
      else if (roles.includes(word)) total += 3;
      else return Infinity;
    }
    return total;
  };
  return workers
    .map((worker) => ({ worker, score: score(worker) }))
    .filter((item) => item.score < Infinity)
    .sort((a, b) => a.score - b.score)
    .map((item) => item.worker);
}

/** Remember first appearances across refreshes, including temporarily absent workers. */
export function rememberWorkers(ids: string[], workers: WorkerInbox[]): string[] {
  const known = new Set(ids);
  for (const worker of workers) known.add(worker.worker_id);
  return known.size === ids.length ? ids : [...known];
}

/** Keeps the order a list opened with, so nothing moves under a finger. New workers go last. */
export function inOrder(workers: WorkerInbox[], ids: string[]): WorkerInbox[] {
  const positions = new Map<string, number>();
  ids.forEach((id, index) => {
    if (!positions.has(id)) positions.set(id, index);
  });
  const place = (worker: WorkerInbox) => positions.get(worker.worker_id) ?? ids.length;
  return [...workers].sort((a, b) => place(a) - place(b));
}
