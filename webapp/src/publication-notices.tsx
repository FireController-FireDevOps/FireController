import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Link } from 'react-router';
import { actionErrorText, useBrowserAction } from './browser-actions';
import { records } from './project-reads';
import { publicTextDue, validPublication } from './publication-model';
import { signalFor, useWorkspace, type Session } from './workspace';

export const publicationQuery = (session: Session, key: readonly unknown[]) => ({
  queryKey: [...key, 'publication'],
  queryFn: ({ signal }: { signal: AbortSignal }) =>
    session.api.publication(validPublication, signalFor(session, signal)),
  staleTime: 300_000,
});

/** On a job's page, whether visitors can see it, for someone who can change that. */
export function JobVisitors({ jobId, shown }: { jobId: string; shown: boolean }) {
  const { session, key } = useWorkspace();
  const manager = session.api.browserCapabilities?.can_edit_presentation === true;
  const { data } = useQuery({ ...publicationQuery(session, key), enabled: manager });
  const visitors = data?.enabled ? data.manifest?.visitors : undefined;
  const cache = useQueryClient();
  const save = useBrowserAction<{ show: boolean }, unknown>(
    `job-visitors-${jobId}`,
    ({ show }, actionKey, signal) => session.api.showJobToVisitors(jobId, show, actionKey, signal),
    () => cache.invalidateQueries({ queryKey: [...key, records.job.key, jobId] }),
  );
  if (!manager || (!save.locked && !(visitors?.jobs || visitors?.workers || visitors?.changes))) return null;
  const show = save.retained?.input.show ?? !shown;
  return (
    <div>
      <dt>Visitors</dt>
      <dd className="job-visitors">
        {shown ? 'Can see its title' : 'Can’t see this job'}
        <button type="button" disabled={save.busy} onClick={() => void save.run({ show })}>
          {save.busy
            ? 'Saving…'
            : save.locked
              ? show
                ? 'Retry showing to visitors'
                : 'Retry hiding from visitors'
              : show
                ? 'Show to visitors'
                : 'Hide from visitors'}
        </button>
        {save.error !== undefined && <span role="alert">{actionErrorText(save.error)}</span>}
      </dd>
    </div>
  );
}

/** Tells someone who manages the project, on its first page, that the public text needs a look. */
export function PublicTextNotice() {
  const { session, key, home } = useWorkspace();
  const manager = session.api.browserCapabilities.can_edit_presentation;
  const { data } = useQuery({ ...publicationQuery(session, key), enabled: manager });
  if (!manager || !data || !publicTextDue(data)) return null;
  return (
    <p className="public-text-notice">
      Nobody has checked the public page’s text for over a month.{' '}
      <Link to={`${home}/settings?section=public-page`}>Check it</Link>
    </p>
  );
}
