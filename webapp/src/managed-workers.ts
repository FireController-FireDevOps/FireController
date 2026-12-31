import type { Worker, WorkerManagement } from './types';
import { conforms } from './shape';
export type ManagedWorker = Worker & { management: WorkerManagement };
const groups = new Set(['quiet', 'blocked', 'finished', 'waiting', 'working', 'stopped', 'paused', 'assigned', 'free']);
export const managementView = (view: string) => view === 'management' || groups.has(view);
export function validManagement(value: unknown, view: string): value is WorkerManagement {
  if (
    !conforms(value, 'WorkerManagement') ||
    !groups.has(value.group) ||
    (view !== 'management' && view !== value.group)
  )
    return false;
  const jobs = value.active + value.blocked + value.parked;
  return (
    Math.min(value.active, value.blocked, value.parked, value.quiet, value.pending_notes, value.messages_to_forward) >=
      0 &&
    value.quiet <= value.active &&
    (value.job_ids?.length ?? 0) === Math.min(5, jobs) &&
    (value.note_ids?.length ?? 0) === Math.min(5, value.pending_notes) &&
    ['unknown', 'connected', 'disconnected'].includes(value.connection) &&
    ['none', 'wake_helper', 'coordinator_notice'].includes(value.chat_archive) &&
    value.can_retire === !value.retirement_blockers?.length &&
    (!value.can_retire || (!jobs && !value.pending_notes)) &&
    (value.group !== 'finished' || (value.can_retire && !value.paused && !value.roles?.length)) &&
    (value.group !== 'blocked' || !value.can_retire)
  );
}
