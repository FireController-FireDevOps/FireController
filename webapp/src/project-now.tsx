import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Link } from 'react-router';
import { ChangeAge, useChanges } from './changes-page';
import { deliveryReviewQuery } from './delivery-hero';
import { DetailJoin } from './detail-separator';
import { jobFilterSearch } from './job-navigation';
import { JobWorkLine, workRefresh } from './job-work';
import { awaitsReviews, reviewedChannels, reviewQueueBadge, type NextReviews } from './next-reviews';
import { useNextReviews } from './next-reviews-view';
import { JobLink, WorkerLink } from './record-names';
import { useMinuteRefresh } from './relative-time';
import { retainedTimestampMillis } from './retained-timestamp';
import { useReviewProgress } from './review-progress-view';
import { reviewCIDisplay, ReviewMergeStatus, reviewQueueQuery } from './review-workspace';
import type { ReviewProgressItem } from './review-progress';
import type { JobSummary, ReviewPullSummary, ReviewQueue } from './types';
import { ReadState, signalFor, useVisitor, useWorkspace } from './workspace';
import './project-now.css';

const shownChanges = 3;
const shownWork = 5;
const jobPages = 5;

/** The jobs that moved most recently, newest first. */
export function latestMoved(jobs: readonly JobSummary[]): JobSummary[] {
  const moved = (job: JobSummary) => (job.work ? retainedTimestampMillis(job.work.last_moved_at) : -Infinity);
  return [...jobs].sort((a, b) => (moved(a) === moved(b) ? 0 : moved(b) - moved(a))).slice(0, shownWork);
}

function LatestChanges() {
  const { home } = useWorkspace();
  const { read, changes } = useChanges(useQueryClient());
  const items = changes?.items.filter((item) => item.size !== 'small').slice(0, shownChanges) ?? [];
  return (
    <section className="panel project-card" aria-labelledby="project-changes">
      <header>
        <h3 id="project-changes">What changed</h3>
        <Link to={`${home}/changes`}>All changes</Link>
      </header>
      <ReadState read={read} error={read.error} loading={read.isPending} empty={false} retained={!!changes}>
        {items.length ? (
          <ul>
            {items.map((item) => (
              <li key={`${item.job_id}:${item.title}`}>
                <JobLink id={item.job_id}>{item.title}</JobLink>
                <p>
                  <ChangeAge item={item} />
                </p>
              </li>
            ))}
          </ul>
        ) : (
          changes && <p className="project-card-empty">Nothing in the last {changes.days} days.</p>
        )}
      </ReadState>
    </section>
  );
}

function ActiveJobs() {
  const { session, key, home } = useWorkspace();
  const query = useQuery({
    queryKey: [...key, 'jobs', 'active', '', 'latest'],
    queryFn: async ({ signal }) => {
      // The list comes in ID order, so the latest can be on any page.
      const items: JobSummary[] = [];
      let total = 0;
      let cursor: string | undefined;
      for (let page = 0; page < jobPages; page++) {
        const next = await session.api.jobs(
          {
            limit: 100,
            status: 'active',
            ...(!session.visitor ? { latest: true } : {}),
            ...(cursor ? { cursor } : {}),
          },
          signalFor(session, signal),
        );
        total += next.page_count ?? next.items.length;
        items.push(...next.items);
        cursor = next.has_more ? next.cursor : undefined;
        if (!cursor) break;
      }
      return { jobs: latestMoved(items), total: cursor ? undefined : total };
    },
    staleTime: Infinity,
    refetchInterval: workRefresh,
  });
  const { jobs = [], total } = query.data ?? {};
  return (
    <>
      <h4>Jobs</h4>
      <ReadState read={query} error={query.error} loading={query.isPending} empty={false} retained={!!query.data}>
        {jobs.length ? (
          <ul>
            {jobs.map((job) => (
              <li key={job.id}>
                <JobLink id={job.id}>{job.title}</JobLink>
                <p>
                  <JobWorkLine job={job} name={<WorkerLink id={job.worker_id} />} />
                </p>
              </li>
            ))}
            {total !== jobs.length && (
              <li>
                <Link
                  className="project-card-more"
                  to={`${home}/jobs${jobFilterSearch({ status: 'active', workerID: '' })}`}
                >
                  {total ? `All ${total} active jobs` : 'All active jobs'}
                </Link>
              </li>
            )}
          </ul>
        ) : (
          <p className="project-card-empty">No active jobs.</p>
        )}
      </ReadState>
    </>
  );
}

function PullLine({
  pull,
  progress,
  progressFailed,
  nextReviews,
}: {
  pull: ReviewPullSummary;
  progress?: ReviewProgressItem;
  progressFailed: boolean;
  nextReviews?: NextReviews;
}) {
  const visitor = useVisitor();
  if (pull.is_draft) return <>Draft</>;
  const channels = nextReviews?.configured
    ? nextReviews.channels.map(({ channel }) => channel)
    : visitor && reviewedChannels(progress);
  const badge = progress && reviewQueueBadge(pull, progress, channels);
  const queued = visitor
    ? awaitsReviews(progress)
    : !!progress && !!nextReviews?.configured && nextReviews.queue.includes(pull.number);
  return (
    <DetailJoin
      parts={[
        badge?.text,
        reviewCIDisplay(pull).label,
        <ReviewMergeStatus
          pull={pull}
          reviewClosed={badge ? badge.kind === 'closed' : queued ? false : undefined}
          reviewsMissing={progress ? undefined : progressFailed ? 'failed' : 'loading'}
        />,
      ]}
    />
  );
}

function OpenPulls() {
  const { session, key, home } = useWorkspace();
  const client = useQueryClient();
  const query = useQuery({
    ...deliveryReviewQuery(session, key, 'project'),
    placeholderData: () => client.getQueryData<ReviewQueue>(reviewQueueQuery(session, key, 'recent').queryKey),
  });
  const visitor = useVisitor();
  const nextReviews = useNextReviews(!visitor && !!query.data?.configured).data;
  const progress = useReviewProgress(query.data?.items ?? []);
  if (query.data && !query.data.configured) return null;
  const open = query.data?.items.filter((pull) => pull.state === 'open') ?? [];
  const more = open.length > shownWork || !!query.data?.has_more;
  return (
    <>
      <h4>Pull requests</h4>
      <ReadState read={query} error={query.error} loading={query.isPending} empty={false} retained={!!query.data}>
        {open.length || more ? (
          <ul>
            {open.slice(0, shownWork).map((pull) => (
              <li key={pull.number}>
                <Link to={`${home}/reviews/pulls/${pull.number}`}>
                  #{pull.number} {pull.title}
                </Link>
                <p>
                  <PullLine
                    pull={pull}
                    progress={progress.data?.items.find((item) => item.pull_number === pull.number)}
                    progressFailed={!!progress.error}
                    nextReviews={nextReviews}
                  />
                </p>
              </li>
            ))}
            {more && (
              <li>
                <Link className="project-card-more" to={`${home}/reviews`}>
                  Whole review queue
                </Link>
              </li>
            )}
          </ul>
        ) : (
          <p className="project-card-empty">No open pull requests.</p>
        )}
      </ReadState>
    </>
  );
}

/** What was finished lately and what is under way, read from the project's own records. */
export function ProjectNow() {
  useMinuteRefresh(true);
  const { changes, jobs, reviews } = useVisitor() ?? { changes: true, jobs: true, reviews: true };
  return (
    <div className="project-now">
      {changes && <LatestChanges />}
      {(jobs || reviews) && (
        <section className="panel project-card" aria-labelledby="project-working">
          <header>
            <h3 id="project-working">Working on now</h3>
          </header>
          {jobs && <ActiveJobs />}
          {reviews && <OpenPulls />}
        </section>
      )}
    </div>
  );
}
