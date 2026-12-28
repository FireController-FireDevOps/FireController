import {
  useEffect,
  useEffectEvent,
  useLayoutEffect,
  useRef,
  useState,
  type CSSProperties,
  type TouchEvent,
} from 'react';
import { closePopup, Popup } from './popup';
import { RelativeTime } from './relative-time';
import type { Job, JobFile } from './types';
import { useWorkspace } from './workspace';
import './job-files.css';

type Entry = { file: JobFile; url: string };

/** A page runs in a frame with no scripts and no access to this website. */
function Contents({
  entry: { file, url },
  preview,
  hidden,
  loaded,
}: {
  entry: Entry;
  preview?: boolean;
  hidden?: boolean;
  loaded?: () => void;
}) {
  const props = { hidden, onLoad: loaded, onError: loaded, loading: preview ? 'lazy' : 'eager' } as const;
  return file.kind === 'page' ? (
    <iframe src={url} title={file.caption} sandbox="" {...props} {...(preview && { tabIndex: -1, inert: true })} />
  ) : (
    <img src={url} alt={preview ? '' : file.caption} width={file.width} height={file.height} {...props} />
  );
}

// Keep a neighbour mounted when it becomes the current file. Even on a slow
// connection the preceding file stays in view until the next one has loaded.
function Slide({ entry, visible, reveal }: { entry: Entry; visible: boolean; reveal?: () => void }) {
  const [ready, setReady] = useState(false);
  useLayoutEffect(() => {
    if (ready && reveal) reveal();
  }, [ready, reveal]);
  return <Contents entry={entry} hidden={!visible} loaded={() => setReady(true)} />;
}

function Viewer({ entries, index, select }: { entries: Entry[]; index: number; select(id: string): void }) {
  const { file } = entries[index];
  const multiple = entries.length > 1;
  const [pending, setPending] = useState('');
  const [large, setLarge] = useState(false);
  const area = useRef<HTMLDivElement>(null);
  const position = useRef({ x: 0, y: 0, zoom: false });
  const touch = useRef<{ x: number; y: number } | null>(null);

  useLayoutEffect(() => {
    const box = area.current;
    if (!box) return;
    const { x, y, zoom } = position.current;
    // Centre the tapped spot after layout. Otherwise copy the exact pixel offsets.
    if (zoom) box.scrollTo(x * box.scrollWidth - box.clientWidth / 2, y * box.scrollHeight - box.clientHeight / 2);
    else box.scrollTo(x, y);
  }, [file.id, large]);

  function zoom(x = 0, y = 0) {
    position.current = large ? { x: 0, y: 0, zoom: false } : { x, y, zoom: true };
    setLarge(!large);
  }
  function reveal(next: JobFile) {
    const same =
      file.kind === 'picture' && next.kind === 'picture' && file.width === next.width && file.height === next.height;
    const box = area.current;
    position.current = { x: same && box ? box.scrollLeft : 0, y: same && box ? box.scrollTop : 0, zoom: false };
    if (!same) setLarge(false);
    setPending('');
    select(next.id);
  }
  function move(step: number) {
    setPending(entries[index + step]?.file.id ?? '');
  }
  const navigate = useEffectEvent((event: KeyboardEvent) => {
    if (event.altKey || event.ctrlKey || event.metaKey || event.shiftKey || event.defaultPrevented) return;
    if (event.key !== 'ArrowLeft' && event.key !== 'ArrowRight') return;
    event.preventDefault();
    move(event.key === 'ArrowLeft' ? -1 : 1);
  });
  useEffect(() => {
    if (!multiple) return;
    const key = (event: KeyboardEvent) => navigate(event);
    document.addEventListener('keydown', key);
    return () => document.removeEventListener('keydown', key);
  }, [multiple]);
  const swipe =
    multiple && !large
      ? {
          onTouchStart(event: TouchEvent) {
            const first = event.touches[0];
            touch.current = event.touches.length === 1 ? { x: first.clientX, y: first.clientY } : null;
          },
          onTouchEnd(event: TouchEvent) {
            const start = touch.current;
            touch.current = null;
            if (!start || event.touches.length) return;
            const end = event.changedTouches[0];
            const dx = end.clientX - start.x;
            if (Math.abs(dx) > 48 && Math.abs(dx) > 1.5 * Math.abs(end.clientY - start.y)) move(dx < 0 ? 1 : -1);
          },
        }
      : undefined;
  const arrow = (step: number, label: string) => (
    <button type="button" aria-label={label} disabled={!entries[index + step]} onClick={() => move(step)}>
      <svg viewBox="0 0 24 24" aria-hidden="true">
        <path d={step < 0 ? 'M15 5l-7 7 7 7' : 'M9 5l7 7-7 7'} />
      </svg>
    </button>
  );
  return (
    <>
      <header className="job-file-heading" {...swipe}>
        <p aria-live="polite" aria-atomic="true">
          <strong key={file.id}>{file.caption}</strong>
          <span>
            <RelativeTime value={file.created_at} />
          </span>
        </p>
        {multiple && (
          <div className="job-file-nav">
            {arrow(-1, 'Previous file')}
            <span aria-live="polite" aria-atomic="true">
              {index + 1} of {entries.length}
            </span>
            {arrow(1, 'Next file')}
          </div>
        )}
        {file.kind === 'picture' && (
          <button type="button" aria-label={large ? 'Zoom out' : 'Zoom in'} onClick={() => zoom()}>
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
        style={{ '--w': file.width, '--h': file.height } as CSSProperties}
        aria-busy={!!pending}
        {...swipe}
        onClick={(event) => {
          if (!(event.target instanceof HTMLImageElement)) return;
          const box = event.target.getBoundingClientRect();
          zoom((event.clientX - box.left) / box.width, (event.clientY - box.top) / box.height);
        }}
      >
        {entries.map(
          (entry, i) =>
            Math.abs(i - index) <= 1 && (
              <Slide
                key={entry.url}
                entry={entry}
                visible={i === index}
                reveal={entry.file.id === pending ? () => reveal(entry.file) : undefined}
              />
            ),
        )}
      </div>
    </>
  );
}

function FileButton({ entry, entries }: { entry: Entry; entries: Entry[] }) {
  const { file, url } = entry;
  const [selected, select] = useState('');
  const current = selected ? entries.findIndex((item) => item.file.id === selected) : -1;
  const index = current < 0 && selected ? entries.indexOf(entry) : current;
  const preview = (
    <>
      <span className="job-file-preview">{url && <Contents entry={entry} preview />}</span>
      <span className="job-file-caption">{file.caption}</span>
    </>
  );
  if (!url) return <div className="job-file">{preview}</div>;
  return (
    <Popup
      label={preview}
      accessibleLabel={entries[index]?.file.caption ?? file.caption}
      className="job-file-popup"
      buttonClassName="job-file"
      onOpen={() => select(file.id)}
      onClose={() => select('')}
    >
      {selected && index >= 0 && <Viewer entries={entries} index={index} select={select} />}
    </Popup>
  );
}

/** Each job or question has its own ordered set. */
export function FileList({ files, projectId }: { files: JobFile[]; projectId: string }) {
  const { session } = useWorkspace();
  if (!files.length) return null;
  const entries = files.map((file) => ({ file, url: session.api.jobFileUrl(projectId, file) ?? '' }));
  const available = entries.filter((entry) => entry.url);
  return (
    <div className="job-files">
      {entries.map((entry) => (
        <FileButton key={entry.file.id} entry={entry} entries={available} />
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
