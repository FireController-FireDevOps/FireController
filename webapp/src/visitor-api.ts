import { Api, ApiError } from './api';
import { publicRead, validPublicSlug } from './public-site-api';
import type { JobSummary, Worker, WorkerInbox, WorkerInboxes } from './types';

/** What a signed-out visitor may open, as the project's switches say. */
export interface VisitorParts {
  slug: string;
  repository: string;
  project: boolean;
  reviews: boolean;
  hosted_findings: boolean;
  cli_findings: boolean;
  changes: boolean;
  jobs: boolean;
  workers: boolean;
}

const parts = ['project', 'reviews', 'hosted_findings', 'cli_findings', 'changes', 'jobs', 'workers'] as const;
const viewRoute = (slug: string) => `/api/v1/public/projects/${encodeURIComponent(slug)}/view`;

export async function visitorParts(slug: string, signal: AbortSignal): Promise<VisitorParts> {
  const value = await publicRead(viewRoute(slug), signal);
  const read = value as Record<string, unknown> | null;
  if (
    !validPublicSlug(slug) ||
    typeof read !== 'object' ||
    read === null ||
    read.slug !== slug ||
    typeof read.repository !== 'string' ||
    !parts.every((part) => typeof read[part] === 'boolean')
  )
    throw new ApiError('invalid_response', 'The public project response is invalid.');
  return read as unknown as VisitorParts;
}

export const visitorCanLook = (value: VisitorParts): boolean =>
  value.project || value.reviews || value.changes || value.jobs || value.workers;

export const visitorAccessChanged = (before: VisitorParts, after: VisitorParts): boolean =>
  before.slug !== after.slug ||
  before.repository !== after.repository ||
  parts.some((part) => before[part] !== after[part]);

const pageLimit = 20;

/**
 * Reads the public copies of a project's pages, for the same components that
 * signed-in people use. It sends no sign-in, and a route that visitors don't
 * have answers 404.
 */
export class VisitorApi extends Api {
  constructor(private readonly parts: VisitorParts) {
    super('visitor', parts.slug);
    this.verifiedInstanceId = 'visitor';
  }
  protected override projectRoute(suffix: string): string {
    return `${viewRoute(this.parts.slug)}${suffix ? `/${suffix}` : ''}`;
  }
  protected override readHeaders(): Headers {
    return new Headers({ Accept: 'application/json' });
  }

  /** Every active, or every blocked, job that visitors can see. */
  async openJobs(status: 'active' | 'blocked', signal?: AbortSignal): Promise<JobSummary[]> {
    return this.every((cursor) =>
      this.jobs({ limit: 100, status, ...(cursor === undefined ? {} : { cursor }) }, signal),
    );
  }

  /** The signed-in list of workers also counts messages, so visitors get theirs put together here. */
  override async workerInboxes(signal?: AbortSignal): Promise<WorkerInboxes> {
    const [workers, roles, jobs] = await Promise.all([
      this.every<Worker>((cursor) => this.workers({ limit: 100, ...(cursor === undefined ? {} : { cursor }) }, signal)),
      this.parts.workers ? this.projectRoles(signal) : [],
      this.openJobs('active', signal),
    ]);
    const items = workers.map((worker): WorkerInbox => {
      const moved = jobs
        .filter((job) => job.worker_id === worker.id)
        .map((job) => job.work?.last_moved_at ?? '')
        .sort((a, b) => Date.parse(b) - Date.parse(a));
      return {
        worker_id: worker.id,
        name: worker.name,
        roles: roles.filter((role) => role.worker_id === worker.id).map((role) => role.role),
        questions: 0,
        messages: 0,
        notices: 0,
        active_jobs: moved.length,
        ...(moved[0] ? { jobs_moved_at: moved[0] } : {}),
      };
    });
    // The signed-in order for workers with nothing waiting. Who has messages waiting is private.
    const order = (worker: WorkerInbox) => [worker.name.toLowerCase(), worker.worker_id].join('\0');
    items.sort((a, b) => (order(a) < order(b) ? -1 : 1));
    return { project_id: this.projectId, people_id: '', items };
  }

  private async every<T>(
    read: (cursor?: string) => Promise<{ items: T[]; has_more: boolean; cursor?: string }>,
  ): Promise<T[]> {
    const items: T[] = [];
    let cursor: string | undefined;
    for (let page = 0; page < pageLimit; page++) {
      const next = await read(cursor);
      items.push(...next.items);
      if (!next.has_more || !next.cursor) break;
      cursor = next.cursor;
    }
    return items;
  }
}
