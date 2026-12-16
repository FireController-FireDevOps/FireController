import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import type { Job, JobAuthoredSummary } from './types';

type Props = { scopeKey: readonly unknown[]; job: Job; load: (signal: AbortSignal) => Promise<JobAuthoredSummary> };

export function JobAuthoredSummaryPanel({scopeKey, job, load}: Props) {
  const [open, setOpen] = useState(false);
  const summary = useQuery({ queryKey: [...scopeKey, 'job-authored-summary', job.id, job.revision], queryFn: ({signal}) => load(signal), enabled: open, staleTime: Infinity });
  return <section className="panel" aria-label="Authored job summary">
    <div className="section-heading"><div><p className="eyebrow">Separate from the job brief</p><h3>Authored summary</h3></div><button type="button" aria-expanded={open} onClick={() => setOpen(value => !value)}>{open ? 'Hide summary' : 'Show summary'}</button></div>
    {open && (summary.isFetching ? <p role="status">Loading summary…</p> : summary.error ? <p role="status">The summary is unavailable.</p> : summary.data && summary.data.job_revision !== job.revision ? <p role="status">The job changed. Refresh to compare the current summary.</p> : summary.data?.title ? <><h4>{summary.data.title}</h4><p className="full-text">{summary.data.body}</p></> : <p className="empty">No authored summary.</p>)}
  </section>;
}
