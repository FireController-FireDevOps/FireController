import { workerIdentity } from './browser-session';

export type { WorkerContact, WorkerPresence } from './generated/api-types';
export function presenceWorkers(value: unknown): value is string[] {
  return (
    Array.isArray(value) &&
    value.length > 0 &&
    value.length <= 100 &&
    value.every(workerIdentity) &&
    new Set(value).size === value.length
  );
}
// Contact is optional context; larger appended boards never trigger a fleet walk.
export function presenceSelection(workers: string[]): string[] {
  return [...workers].sort().slice(0, 100);
}
