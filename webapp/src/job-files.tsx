import { useLayoutEffect, useRef, useState, type CSSProperties } from 'react';
import { closePopup, Popup } from './popup';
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

/** One file in the usual popup. A tap on a picture, or the button, makes it larger for small text. */
function Viewer({ file, url }: { file: JobFile; url: string }) {
  const [large, setLarge] = useState(false);
  const area = useRef<HTMLDivElement>(null);
  const spot = useRef({ x: 0, y: 0 });
  useLayoutEffect(() => {
    const box = area.current;
    if (!large || !box) return;
    // Keep what was tapped in view.
    box.scrollLeft = spot.current.x * box.scrollWidth - box.clientWidth / 2;
    box.scrollTop = spot.current.y * box.scrollHeight - box.clientHeight / 2;
  }, [large]);
  const { width = 0, height = 0 } = file;
  return (
    <>
      <header className="job-file-heading">
        <p>
          <strong>{file.caption}</strong>
          <span>
            <RelativeTime value={file.created_at} />
          </span>
        </p>
        {file.kind === 'picture' && (
          <button
            type="button"
            aria-label={large ? 'Zoom out' : 'Zoom in'}
            onClick={() => {
              spot.current = { x: 0, y: 0 };
              setLarge(!large);
            }}
          >
            <svg viewBox="0 0 24 24" aria-hidden="true">
              <path d={`M16 16l5 5M7.5 10.5h6${large ? '' : 'M10.5 7.5v6'}`} />
              <circle cx="10.5" cy="10.5" r="7" />
            </svg>
          </button>
        )}
        <button type="button" onClick={(event) => closePopup(event.currentTarget)}>
          Close
        </button>
      </header>
      <div
        ref={area}
        className={`job-file-${file.kind}${large ? ' job-file-large' : ''}`}
        style={{ '--w': width, '--h': height } as CSSProperties}
        onClick={(event) => {
          if (!(event.target instanceof HTMLImageElement)) return;
          const box = event.target.getBoundingClientRect();
          spot.current = { x: (event.clientX - box.left) / box.width, y: (event.clientY - box.top) / box.height };
          setLarge(!large);
        }}
      >
        <Contents file={file} url={url} />
      </div>
    </>
  );
}

function FileButton({ file, url }: { file: JobFile; url: string }) {
  const [open, setOpen] = useState(false);
  const preview = (
    <>
      <span className="job-file-preview">{url && <Contents file={file} url={url} preview />}</span>
      <span className="job-file-caption">{file.caption}</span>
    </>
  );
  if (!url) return <div className="job-file">{preview}</div>;
  return (
    <Popup
      label={preview}
      accessibleLabel={file.caption}
      className="job-file-popup"
      buttonClassName="job-file"
      onOpen={() => setOpen(true)}
      onClose={() => setOpen(false)}
    >
      {open && <Viewer file={file} url={url} />}
    </Popup>
  );
}

/** Pictures and pages as small previews. A tap opens one in a popup. */
export function FileList({ files, projectId }: { files: JobFile[]; projectId: string }) {
  const { session } = useWorkspace();
  if (!files.length) return null;
  return (
    <div className="job-files">
      {files.map((file) => (
        <FileButton key={file.id} file={file} url={session.api.jobFileUrl(projectId, file) ?? ''} />
      ))}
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
