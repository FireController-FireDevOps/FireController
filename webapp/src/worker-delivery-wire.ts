export const workerDeliveryLimit = 12;
const statuses = ['active', 'blocked', 'parked'] as const;
const kinds = ['focus_selected', 'focus_cleared', 'focus_reassigned', 'paused', 'resumed'] as const;

type DeliveryStatus = typeof statuses[number];
type DeliveryActivityKind = typeof kinds[number];
export type WorkerDeliveryJob = { id: string; title: string; status: DeliveryStatus; blocker: string; blocker_truncated: boolean };
export type WorkerDeliveryActivity = { kind: DeliveryActivityKind; revision: number; recorded_at: string };
export type WorkerDeliverySnapshot = {
  project_id: string;
  worker_id: string;
  primary_job_id: string;
  paused: boolean;
  jobs: WorkerDeliveryJob[];
  jobs_have_more: boolean;
  activity: WorkerDeliveryActivity[];
  activity_has_more: boolean;
};

function record(value: unknown): value is Record<string, unknown> {
  return !!value && typeof value === 'object' && !Array.isArray(value);
}
function exact(value: Record<string, unknown>, fields: readonly string[]): boolean {
  return Object.keys(value).length === fields.length && fields.every(field => Object.hasOwn(value, field));
}
const encoder = new TextEncoder();
function bounded(value: unknown, max: number): value is string {
  return typeof value === 'string' && encoder.encode(value).length <= max;
}
function jobTitle(value: unknown): value is string {
  // Go strings.TrimSpace uses Unicode White_Space, not the JS trim set.
  return bounded(value, 4096) && /\P{White_Space}/u.test(value);
}
function jobID(value: unknown): value is string {
  // In Unicode mode Cs matches isolated surrogate code units, not valid pairs.
  return bounded(value, 128) && value !== '' && value !== '.' && value !== '..' && !/[\s\p{Cc}\p{Cs}/\\%?#]/u.test(value);
}
function isKnown<T extends readonly string[]>(values: T, value: unknown): value is T[number] {
  return typeof value === 'string' && values.includes(value);
}
function validTime(value: unknown): value is string {
  return typeof value === 'string' && /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?(?:Z|[+-]\d{2}:\d{2})$/u.test(value) && Number.isFinite(Date.parse(value));
}

export function validWorkerDeliverySnapshot(value: unknown, project: string, worker: string): value is WorkerDeliverySnapshot {
  if (!record(value) || !exact(value, ['project_id', 'worker_id', 'primary_job_id', 'paused', 'jobs', 'jobs_have_more', 'activity', 'activity_has_more']) ||
    value.project_id !== project || value.worker_id !== worker || value.primary_job_id !== '' && !jobID(value.primary_job_id) ||
    typeof value.paused !== 'boolean' || typeof value.jobs_have_more !== 'boolean' || typeof value.activity_has_more !== 'boolean' ||
    !Array.isArray(value.jobs) || value.jobs.length > workerDeliveryLimit || value.jobs_have_more && value.jobs.length !== workerDeliveryLimit ||
    !Array.isArray(value.activity) || value.activity.length > workerDeliveryLimit || value.activity_has_more && value.activity.length !== workerDeliveryLimit) return false;
  const jobs = new Set<string>();
  for (const job of value.jobs) {
    if (!record(job) || !exact(job, ['id', 'title', 'status', 'blocker', 'blocker_truncated']) || !jobID(job.id) ||
      jobs.has(job.id) || !jobTitle(job.title) || !isKnown(statuses, job.status) ||
      !bounded(job.blocker, 240) || typeof job.blocker_truncated !== 'boolean') return false;
    jobs.add(job.id);
  }
  const activities = new Set<string>();
  for (const activity of value.activity) {
    if (!record(activity) || !exact(activity, ['kind', 'revision', 'recorded_at']) || !isKnown(kinds, activity.kind) ||
      typeof activity.revision !== 'number' || !Number.isSafeInteger(activity.revision) || activity.revision < 1 || !validTime(activity.recorded_at)) return false;
    const key = (activity.kind.startsWith('focus_') ? 'focus' : 'pause') + ':' + activity.revision;
    if (activities.has(key)) return false;
    activities.add(key);
  }
  return true;
}
