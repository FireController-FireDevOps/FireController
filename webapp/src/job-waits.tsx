import { Link } from 'react-router';
import type { JobWait } from './types';

type Props = { open: boolean; onToggle: () => void; waits?: JobWait[]; loading: boolean; error: boolean; home: string; revisionChanged: boolean };

export function CurrentJobWaits({ open, onToggle, waits, loading, error, home, revisionChanged }: Props) {
  return <section className="panel" aria-label="Current job waits">
    <div className="section-heading"><div><p className="eyebrow">Job progress</p><h3>Current waits</h3></div><button type="button" aria-expanded={open} onClick={onToggle}>{open ? 'Hide waits' : 'Show waits'}</button></div>
    {open && (loading ? <p role="status">Loading current waits…</p> : error ? <p role="status">Current waits are unavailable.</p> : revisionChanged ? <p role="status">This job changed. Refresh to see the waits with the matching job revision.</p> : waits?.length ? <ul>{waits.map(wait => <li key={wait.id}>
      {wait.kind === 'job' && <Link to={`${home}/jobs/${encodeURIComponent(wait.job_id!)}`}>Job {wait.job_id}</Link>}
      {wait.kind === 'person' && <><Link to={`${home}/workers/${encodeURIComponent(wait.worker_id!)}`}>{wait.worker_id}</Link><p className="full-text">{wait.text}</p></>}
      {wait.kind === 'text' && <p className="full-text">{wait.text}</p>}
      {wait.kind === 'ci' && <span>CI for PR #{wait.pull_number}</span>}
      {wait.kind === 'pr_merged' && <span>Merge of PR #{wait.pull_number}</span>}
    </li>)}</ul> : <p className="empty">No current waits.</p>)}
  </section>;
}
