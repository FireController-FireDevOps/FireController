import type { ReactNode } from 'react';
import { Link } from 'react-router';
import { useQuery } from '@tanstack/react-query';
import { EditorialMarkdown } from './editorial-markdown';
import { jobFilterSearch, type JobFilters } from './job-navigation';
import { useProjectQuestions } from './job-questions';
import { ApprovedWork, JobWorkLine, workRefresh } from './job-work';
import { WorkerLink } from './record-names';
import type { JobSummary } from './types';
import { Pager, ReadState, signalFor, usePaging, useWorkspace } from './workspace';
import './job-list.css';

const pageSize = 20;

/** Jobs grouped by status, on the Jobs tab and on a worker's page. */
export function JobList({ filters }: { filters: JobFilters }) {
  const { session, key, home } = useWorkspace();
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
  const href = (id: string) => `${home}/jobs/${encodeURIComponent(id)}${search}`;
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
                <Link className="job-title" to={href(question.job_id)}>
                  {question.job_title}
                </Link>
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
        {[...new Set(jobs.map((job) => job.status))].map((group) => (
          <JobGroup key={group} title={jobStatusLabels[group]}>
            {jobs
              .filter((job) => job.status === group)
              .map((job) => (
                <JobRow
                  key={job.id}
                  job={job}
                  href={href(job.id)}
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
export const jobStatusLabels: Record<JobSummary['status'], string> = {
  active: 'Active',
  blocked: 'Blocked',
  parked: 'Parked',
  completed: 'Completed',
};
function JobGroup({ title, hot = false, children }: { title: string; hot?: boolean; children: ReactNode }) {
  return (
    <section className={`job-group${hot ? ' job-group-hot' : ''}`} aria-label={title}>
      <h3>{title}</h3>
      <ul className="job-rows">{children}</ul>
    </section>
  );
}
function JobRow({ job, href, questions }: { job: JobSummary; href: string; questions: number }) {
  const reason = job.status === 'parked' ? 'Parked reason' : 'Blocker';
  return (
    <li>
      <Link className="job-title" to={href}>
        {job.title}
      </Link>
      {questions > 0 && (
        <p className="job-flag">
          {questions === 1 ? '1 question' : `${questions} questions`} for you
          {job.status === 'active' && ', the rest carries on'}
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
