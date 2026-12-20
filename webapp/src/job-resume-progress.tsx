import type { JobProgress } from './types';

export function JobResumeProgress({ progress, revision }: { progress: JobProgress; revision: number }) {
  return <section className="panel" aria-label="Job handoff">
    <div className="section-heading"><div><p className="eyebrow">Revision {revision}</p><h3>Current progress</h3></div></div>
    <dl className="brief">
      <dt>Summary</dt><dd className="full-text">{progress.summary || 'No progress summary yet.'}</dd>
      <dt>Next action</dt><dd className="full-text">{progress.next || 'No next action recorded.'}</dd>
      {progress.blocker && <><dt>Blocker note</dt><dd className="full-text">{progress.blocker}</dd></>}
      {progress.evidence.length > 0 && <><dt>Evidence</dt><dd><ul>{progress.evidence.map((ref, i) => <li key={i} className="full-text">{ref}</li>)}</ul></dd></>}
    </dl>
  </section>;
}
