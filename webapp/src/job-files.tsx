import { useEffect, useRef, useState } from 'react';
import { RelativeTime } from './relative-time';
import type { Job, JobFile } from './types';
import { useWorkspace } from './workspace';
import './job-files.css';

/**
 * What an agent made, shown as it is. A page runs in a frame with no scripts and
 * no access to this website; the service's own headers hold it to that too.
 */
function Contents({ file, url, preview }: { file: JobFile; url: string; preview?: boolean }) {
  return file.kind === 'page' ? (
    <iframe src={url} title={file.caption} sandbox="" loading="lazy" {...(preview && { tabIndex: -1, inert: true })} />
  ) : (
    <img
      src={url}
      alt={preview ? '' : file.caption}
      width={file.width}
      height={file.height}
      loading={preview ? 'lazy' : undefined}
    />
  );
}

function Viewer({ file, url, close }: { file: JobFile; url: string; close: () => void }) {
  const dialog = useRef<HTMLDialogElement>(null);
  useEffect(() => dialog.current?.showModal(), []);
  return (
    <dialog ref={dialog} className="job-file-viewer" aria-label={file.caption} onClose={close}>
      <header>
        <p>
          {file.caption}{' '}
          <span>
            <RelativeTime value={file.created_at} />
          </span>
        </p>
        <button type="button" onClick={() => dialog.current?.close()}>
          Close
        </button>
      </header>
      <div className={`job-file-${file.kind}`}>
        <Contents file={file} url={url} />
      </div>
    </dialog>
  );
}

/** Pictures and pages as small previews. A tap opens one at full size. */
export function FileList({ files, projectId }: { files: JobFile[]; projectId: string }) {
  const { session } = useWorkspace();
  const [open, setOpen] = useState('');
  if (!files.length) return null;
  const viewed = files.find((file) => file.id === open);
  const viewedURL = viewed && session.api.jobFileUrl(projectId, viewed);
  return (
    <div className="job-files">
      {files.map((file) => {
        const url = session.api.jobFileUrl(projectId, file);
        return (
          <button key={file.id} type="button" className="job-file" disabled={!url} onClick={() => setOpen(file.id)}>
            <span className="job-file-preview">{url && <Contents file={file} url={url} preview />}</span>
            <span className="job-file-caption">{file.caption}</span>
          </button>
        );
      })}
      {viewed && viewedURL && <Viewer key={viewed.id} file={viewed} url={viewedURL} close={() => setOpen('')} />}
    </div>
  );
}

/** The job's own files, and those of older questions the page no longer lists. */
export function JobFiles({ job }: { job: Pick<Job, 'files' | 'questions'> }) {
  const { session } = useWorkspace();
  const files = (job.files ?? []).filter(
    (file) => !job.questions?.some((question) => question.id === file.question_id),
  );
  if (!files.length) return null;
  return (
    <section className="panel job-files-panel" aria-label="Pictures and pages">
      <div className="section-heading">
        <h3>Pictures and pages</h3>
      </div>
      <FileList files={files} projectId={session.project.id} />
    </section>
  );
}
