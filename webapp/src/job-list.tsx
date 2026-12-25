import type { ReactNode } from 'react';
import { useQuery } from '@tanstack/react-query';
import { EditorialMarkdown } from './editorial-markdown';
import { dropReasons } from './job-finish';
import { jobFilterSearch, type JobFilters } from './job-navigation';
import { useProjectQuestions } from './job-questions';
import { ApprovedWork, JobWorkLine, workRefresh } from './job-work';
import { JobLink, WorkerLink } from './record-names';
import type { JobSummary } from './types';
import { Pager, ReadState, signalFor, usePaging, useWorkspace } from './workspace';
import './job-list.css';

const pageSize = 20;

/** Jobs grouped by status, on the Jobs tab and on a worker's page. */
export function JobList({ filters }: { filters: JobFilters }) {
  const { session, key } = useWorkspace();
  const { status, workerID } = filters;
  const search = jobFilterSearch(filters);
  const paging = usePaging();
  const query = useQuery({
    queryKey: [...key, 'jobs', status, workerID, paging.cursor],
    queryFn: ({ signal }) =>
      session.api.jobs(
        {
          limit: pageSize,
          ...(paging.cursor ? { cursor: paging.cursor } : {}),
          ...(status ? { status } : {}),
          ...(workerID ? { worker_id: workerID } : {}),
        },
        signalFor(session, signal),
      ),
    staleTime: Infinity,
    refetchInterval: workRefresh,
  });
  const questions = useProjectQuestions();
  // Questions holding a whole job lead the default list, whichever page their job is on.
  const leading = status === 'open' && !workerID ? questions.filter((question) => !question.held_step) : [];
  const waiting = leading.filter(
    (question, index) => leading.findIndex((other) => other.job_id === question.job_id) === index,
  );
  const jobs = query.data?.items.filter((job) => !leading.some((question) => question.job_id === job.id)) ?? [];
  return (
    <>
      <ReadState
        error={query.error}
        loading={query.isPending}
        empty={!jobs.length && !(waiting.length && !paging.cursor)}
      >
        {waiting.length > 0 && !paging.cursor && (
          <JobGroup title="Needs you" hot>
            {waiting.map((question) => (
              <li key={question.job_id}>
                <JobLink className="job-title" id={question.job_id} search={search}>
                  {question.job_title}
                </JobLink>
                {leading
                  .filter((other) => other.job_id === question.job_id)
                  .map((other) => (
                    <p key={other.id} className="job-row-text">
                      {other.question}
                    </p>
                  ))}
                <p className="question-meta">
                  <WorkerLink id={question.worker_id} name={question.worker_name} />
                </p>
              </li>
            ))}
          </JobGroup>
        )}
        {jobGroups(jobs).map((group) => (
          <JobGroup key={group} title={group}>
            {jobs
              .filter((job) => jobStateLabel(job) === group)
              .map((job) => (
                <JobRow
                  key={job.id}
                  job={job}
                  search={search}
                  questions={questions.filter((question) => question.job_id === job.id).length}
                />
              ))}
          </JobGroup>
        ))}
      </ReadState>
      <Pager paging={paging} page={query.data} label="jobs" busy={query.isFetching} />
    </>
  );
}
const jobStatusLabels: Record<JobSummary['status'], string> = {
  active: 'Active',
  blocked: 'Blocked',
  parked: 'Parked',
  completed: 'Completed',
};
/** Jobs closed before they said how keep the plain "Completed". */
export function jobStateLabel({ status, closed_as }: Pick<JobSummary, 'status' | 'closed_as'>) {
  if (closed_as) return closed_as === 'done' ? 'Done' : 'Dropped';
  return jobStatusLabels[status];
}
/** The groups in the order the jobs came, with how closed jobs ended last. */
function jobGroups(jobs: JobSummary[]) {
  const closed = ['Done', 'Dropped', 'Completed'];
  const groups = [...new Set(jobs.map(jobStateLabel))];
  return [...groups.filter((group) => !closed.includes(group)), ...closed.filter((group) => groups.includes(group))];
}
export function JobGroup({ title, hot = false, children }: { title: string; hot?: boolean; children: ReactNode }) {
  return (
    <section className={`job-group${hot ? ' job-group-hot' : ''}`} aria-label={title}>
      <h3>{title}</h3>
      <ul className="job-rows">{children}</ul>
    </section>
  );
}
export function JobRow({ job, search = '', questions = 0 }: { job: JobSummary; search?: string; questions?: number }) {
  const reason = job.status === 'parked' ? 'Parked reason' : 'Blocker';
  return (
    <li>
      <JobLink className="job-title" id={job.id} search={search}>
        {job.title}
      </JobLink>
      {questions > 0 && (
        <p className="job-flag">
          {questions === 1 ? '1 question' : `${questions} questions`} for you
          {job.status === 'active' && ', the rest carries on'}
        </p>
      )}
      {job.drop_reason && (
        <p className="job-reason status-parked">
          <strong>Why</strong> {dropReasons[job.drop_reason]}
        </p>
      )}
      {job.blocker && (
        <p className={`job-reason status-${job.status === 'parked' ? 'parked' : 'blocked'}`}>
          <strong>{reason}</strong> {job.blocker}
          {job.blocker_truncated && <span aria-label={`${reason} preview truncated`}>…</span>}
        </p>
      )}
      {job.progress_summary && (
        <div className="job-row-text">
          <EditorialMarkdown compact>{job.progress_summary}</EditorialMarkdown>
          {job.progress_truncated && <span aria-label="Progress preview truncated">…</span>}
        </div>
      )}
      <ApprovedWork job={job} />
      <p className="question-meta">
        <JobWorkLine job={job} name={<WorkerLink id={job.worker_id} />} />
      </p>
    </li>
  );
}
