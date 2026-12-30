import { Link } from 'react-router';
import { DetailJoin } from './detail-separator';
import { EditorialMarkdown } from './editorial-markdown';
import { JobTitle, WorkerName } from './record-names';
import { RelativeTime } from './relative-time';
import type { Job, JobDrop, JobFinish as Finish } from './types';
import { useWorkspace } from './workspace';
import './job-finish.css';

export const dropReasons: Record<JobDrop['reason'], string> = {
  redundant: 'Redundant',
  replaced: 'Replaced by another job',
  not_worth_it: 'Not worth it',
  not_needed: 'No longer needed',
  other: 'Another reason',
};
const picks: Record<NonNullable<Finish['what_changed']>, string> = {
  big: 'Shown in full',
  small: 'Under Smaller changes',
  none: 'Nothing to see',
};

const Who = ({ id }: { id: string }) => (id ? <WorkerName id={id} /> : <>Someone</>);

function Written({ worker, at }: { worker: string; at: string }) {
  return (
    <p className="question-meta">
      <DetailJoin parts={[<Who id={worker} />, <RelativeTime value={at} />]} />
    </p>
  );
}

function Replacement({ id }: { id: string }) {
  const { home } = useWorkspace();
  return (
    <Link to={`${home}/jobs/${encodeURIComponent(id)}`}>
      <JobTitle id={id} />
    </Link>
  );
}

function Dropped({ drop }: { drop: JobDrop }) {
  return (
    <section className="job-result job-dropped" aria-label="Dropped">
      <h3>Dropped</h3>
      <p>
        {drop.replaced_by ? (
          <>
            Replaced by <Replacement id={drop.replaced_by} />
          </>
        ) : (
          dropReasons[drop.reason]
        )}
      </p>
      {drop.note && <EditorialMarkdown>{drop.note}</EditorialMarkdown>}
      <Written worker={drop.worker_id} at={drop.created_at} />
    </section>
  );
}

function Checked({ finish, completed }: { finish: Finish; completed: boolean }) {
  const { check, needs_check: needed } = finish;
  if (check)
    return (
      <div className={`job-check status-${check.matches ? 'completed' : 'blocked'}`}>
        <p>
          <strong>
            Checked by <Who id={check.worker_id} />
            {check.same_worker && ', the same agent name that built it'}
            {check.matches ? ': it matches “Done when”' : ': it doesn’t match “Done when” yet'}
          </strong>
        </p>
        <EditorialMarkdown>{check.note}</EditorialMarkdown>
      </div>
    );
  if (!needed && finish.check_off_reason)
    return (
      <div className="job-check status-parked">
        <p>
          <strong>Check switched off</strong>
        </p>
        <EditorialMarkdown>{finish.check_off_reason}</EditorialMarkdown>
      </div>
    );
  if (!needed || completed) return null;
  return (
    <p className="job-check status-parked">
      <strong>{finish.result ? 'Waiting for a check' : 'The result has to be checked before this can finish'}</strong>
    </p>
  );
}

function Result({ finish, completed }: { finish: Finish; completed: boolean }) {
  const { result } = finish;
  if (!result && !completed) return null;
  return (
    <section className={`job-result${completed ? ' job-result-done' : ''}`} aria-label="Result">
      <h3>Result</h3>
      <EditorialMarkdown>{result?.delivered || 'No result recorded.'}</EditorialMarkdown>
      <h3>How it was checked</h3>
      <EditorialMarkdown>{result?.how_checked || 'No check recorded.'}</EditorialMarkdown>
      {finish.what_changed && (
        <>
          <h3>On What changed</h3>
          <p>{picks[finish.what_changed]}</p>
        </>
      )}
      {result && <Written worker={result.worker_id} at={result.created_at} />}
    </section>
  );
}

/** What done means, and once there is one, the result and how it was checked. */
export function JobFinish({ job }: { job: Pick<Job, 'status' | 'finish'> }) {
  const { finish } = job;
  if (!finish) return null;
  const completed = job.status === 'completed';
  const [latest, ...earlier] = finish.done_when_versions;
  return (
    <div className="job-finish">
      {finish.dropped && <Dropped drop={finish.dropped} />}
      <Result finish={finish} completed={completed && !finish.dropped} />
      <Checked finish={finish} completed={completed} />
      {(!completed || finish.done_when || earlier.length > 0) && (
        <section aria-label="Done when">
          <h3>Done when</h3>
          <EditorialMarkdown>{finish.done_when || 'Not agreed yet.'}</EditorialMarkdown>
          {latest && earlier.length > 0 && (
            <details>
              <summary>
                Changed <RelativeTime value={latest.created_at} /> by <Who id={latest.worker_id} />
              </summary>
              <ul className="question-replies">
                {earlier.map((version) => (
                  <li key={version.created_at}>
                    <EditorialMarkdown>{version.text || 'Nothing written.'}</EditorialMarkdown>
                    <Written worker={version.worker_id} at={version.created_at} />
                  </li>
                ))}
              </ul>
            </details>
          )}
        </section>
      )}
    </div>
  );
}
