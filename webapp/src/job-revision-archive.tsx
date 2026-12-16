import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { JobResumeProgress } from './job-resume-progress';
import type { Job, JobHistoryEntry, Page } from './types';

type Props = {
  scopeKey: readonly unknown[];
  job: Job;
  loadPage: (cursor: string | undefined, signal: AbortSignal) => Promise<Page<JobHistoryEntry>>;
  loadRevision: (revision: number, signal: AbortSignal) => Promise<JobHistoryEntry>;
};

export function JobRevisionArchive({ scopeKey, job, loadPage, loadRevision }: Props) {
  const [open, setOpen] = useState(false);
  const [cursor, setCursor] = useState<string>();
  const [revision, setRevision] = useState<number>();
  const page = useQuery({ queryKey: [...scopeKey, 'job-revision-archive', job.id, job.revision, cursor], queryFn: ({signal}) => loadPage(cursor, signal), enabled: open, staleTime: Infinity });
  const exact = useQuery({ queryKey: [...scopeKey, 'job-revision-evidence', job.id, revision], queryFn: ({signal}) => loadRevision(revision!, signal), enabled: open && revision !== undefined, staleTime: Infinity });
  return <section className="panel" aria-label="Job revision archive">
    <div className="section-heading"><div><p className="eyebrow">Job progress</p><h3>Revision archive</h3></div><button type="button" aria-expanded={open} onClick={() => setOpen(value => !value)}>{open ? 'Hide revisions' : 'Show revisions'}</button></div>
    {open && <>
      {page.isFetching ? <p role="status">Loading job revisions…</p> : page.error ? <p role="status">Job revisions are unavailable.</p> : page.data?.items.length ? <ol>{page.data.items.map(entry => <li key={entry.revision}>
        <button type="button" aria-pressed={revision === entry.revision} onClick={() => setRevision(entry.revision)}>Revision {entry.revision}</button> <span>{entry.state.status}</span>
      </li>)}</ol> : <p className="empty">No retained job revisions.</p>}
      {cursor && <button type="button" onClick={() => { setCursor(undefined); setRevision(undefined); }}>Newest revisions</button>}
      {page.data?.has_more && <button type="button" disabled={page.isFetching} onClick={() => { setCursor(page.data?.cursor); setRevision(undefined); }}>Older revisions</button>}
      {revision !== undefined && (exact.isFetching ? <p role="status">Loading revision {revision}…</p> : exact.error ? <p role="status">Revision {revision} is unavailable.</p> : exact.data && <article aria-label={`Retained revision ${exact.data.revision}`}>
        <h4>{exact.data.state.title}</h4><p className="full-text">{exact.data.state.brief || 'No brief recorded.'}</p>
        {exact.data.state.progress && <JobResumeProgress progress={exact.data.state.progress} revision={exact.data.revision} />}
      </article>)}
    </>}
  </section>;
}
