import { CodexWait } from './codex-wait';
import { useEffect, useRef, useState, useSyncExternalStore, type ReactNode } from 'react';
import { Link, Navigate, useParams, useSearchParams } from 'react-router';
import { lazyPage } from './lazy-page';
import { JobList } from './job-list';
import { workerPath } from './record-names';
import { scrollPaddingTop } from './header-edge';
import { scrollToReadingTarget } from './reading-position';
import { RelativeTime } from './relative-time';
import type { WorkerInbox } from './types';
import { conversationQuery, WorkerConversation, WorkerMessages, useInboxFeed } from './worker-inbox';
import { rolesLine, useWorkerInboxes } from './worker-inboxes';
import { WorkerChooser } from './worker-list';
import { ReadState, useWorkspace } from './workspace';
import { useQuery } from '@tanstack/react-query';
import './worker-page.css';

const WorkerDetails = lazyPage(() => import('./coordination').then((page) => page.WorkerDetails));

const sections = { inbox: 'Inbox', jobs: 'Jobs', about: 'About' } as const;
type Section = keyof typeof sections;
const readSection = (params: URLSearchParams): Section => {
  const value = params.get('section');
  return value === 'jobs' || value === 'about' ? value : 'inbox';
};
const sectionSearch = (section: Section) => (section === 'inbox' ? '' : `?section=${section}`);

const wideQuery = '(min-width: 901px)';
const wideMedia = () =>
  typeof window === 'undefined' || typeof window.matchMedia !== 'function' ? undefined : window.matchMedia(wideQuery);
/** On a wide screen the list of workers stays open beside the page. */
function useWide(): boolean {
  return useSyncExternalStore(
    (changed) => {
      const media = wideMedia();
      media?.addEventListener('change', changed);
      return () => media?.removeEventListener('change', changed);
    },
    () => wideMedia()?.matches ?? false,
    () => false,
  );
}

/** On a phone, the worker's name opens the list of workers over the whole screen. */
export function WorkerSwitch({ worker, search }: { worker: WorkerInbox; search: string }) {
  const dialog = useRef<HTMLDialogElement>(null);
  const [open, setOpen] = useState(false);
  useEffect(() => {
    if (open) dialog.current?.showModal();
  }, [open]);
  return (
    <>
      <h2>
        <button type="button" className="worker-switch" aria-haspopup="dialog" onClick={() => setOpen(true)}>
          <span>{worker.name}</span>
          <span className="worker-switch-arrow" aria-hidden="true">
            ▾
          </span>
          <span className="visually-hidden">Switch worker</span>
        </button>
      </h2>
      {open && (
        <dialog ref={dialog} className="worker-picker" aria-label="Switch worker" onClose={() => setOpen(false)}>
          <div className="worker-picker-top">
            <h2>Switch worker</h2>
            {/* First, so the keyboard doesn't open by itself. */}
            <button type="button" autoFocus onClick={() => setOpen(false)}>
              Close
            </button>
          </div>
          <WorkerChooser search={search} selected={worker.worker_id} onPick={() => setOpen(false)} />
        </dialog>
      )}
    </>
  );
}

function JobsLine({ worker, home }: { worker: WorkerInbox; home: string }) {
  const jobs = `${workerPath(home, worker.worker_id)}${sectionSearch('jobs')}`;
  if (!worker.active_jobs)
    return (
      <p className="worker-jobs-line">
        <Link to={jobs}>No active jobs</Link>
      </p>
    );
  return (
    <p className="worker-jobs-line">
      <Link to={jobs}>
        {worker.active_jobs} active job{worker.active_jobs === 1 ? '' : 's'}
      </Link>
      {worker.jobs_moved_at && (
        <>
          , last moved <RelativeTime value={worker.jobs_moved_at} />
        </>
      )}
    </p>
  );
}

function Page({ worker, wide }: { worker: WorkerInbox; wide: boolean }) {
  const { home } = useWorkspace();
  const [params] = useSearchParams();
  const section = readSection(params);
  const conversation = section === 'inbox' ? (params.get('conversation') ?? '') : '';
  const own = workerPath(home, worker.worker_id);
  const waiting = worker.questions + worker.messages;
  const roles = rolesLine(worker);
  useInboxFeed(worker.worker_id);
  return (
    <>
      <header className="worker-heading">
        {wide ? <h2>{worker.name}</h2> : <WorkerSwitch worker={worker} search={sectionSearch(section)} />}
        {worker.retired && <span className="badge">Retired</span>}
      </header>
      <div className="worker-standing">
        {roles && <p>{roles}</p>}
        <JobsLine worker={worker} home={home} />
      </div>
      <CodexWait worker={worker.worker_id} />
      <nav className="worker-sections" aria-label={`${worker.name}’s page`}>
        {(Object.keys(sections) as Section[]).map((item) => (
          <Link key={item} to={own + sectionSearch(item)} aria-current={item === section ? 'page' : undefined}>
            {sections[item]}
            {item === 'inbox' && waiting > 0 && (
              <span className="worker-section-count">
                {waiting}
                <span className="visually-hidden"> waiting</span>
              </span>
            )}
          </Link>
        ))}
      </nav>
      <div className="worker-section">
        {section === 'jobs' ? (
          <JobList filters={{ status: 'open', workerID: worker.worker_id }} />
        ) : section === 'about' ? (
          <WorkerDetails workerId={worker.worker_id} />
        ) : conversation ? (
          <>
            <Link className="back-link" to={own}>
              ← {worker.name}’s inbox
            </Link>
            <WorkerConversation key={conversation} id={conversation} worker={worker} />
          </>
        ) : (
          <WorkerMessages worker={worker} />
        )}
      </div>
    </>
  );
}

/** One worker: its inbox, its jobs and who it is, with a quick way to the next worker. */
export function WorkerPage({ render }: { render?: (worker: WorkerInbox, wide: boolean) => ReactNode }) {
  const { workerId = '' } = useParams();
  const { key } = useWorkspace();
  const [params] = useSearchParams();
  const query = useWorkerInboxes();
  const wide = useWide();
  const top = useRef<HTMLDivElement>(null);
  const shown = useRef('');
  const place = `${workerId}?${params}`;
  // Another worker or conversation starts at its top, not where the last one was scrolled to.
  useEffect(() => {
    const page = top.current;
    if (shown.current && shown.current !== place && page && page.getBoundingClientRect().top < scrollPaddingTop())
      scrollToReadingTarget(page);
    shown.current = place;
  }, [place]);
  const worker = query.data?.items.find((item) => item.worker_id === workerId);
  return (
    <div ref={top} className={wide ? 'worker-page worker-page-wide' : 'worker-page'}>
      {wide && (
        <WorkerChooser
          search={sectionSearch(readSection(params))}
          selected={workerId}
          className="worker-chooser-side"
        />
      )}
      <div className="worker-page-main">
        <ReadState read={query} error={query.error} loading={query.isPending} empty={false}>
          {worker ? (
            (render?.(worker, wide) ?? <Page key={JSON.stringify([key, workerId])} worker={worker} wide={wide} />)
          ) : (
            <p className="empty">This worker isn’t in this project</p>
          )}
        </ReadState>
      </div>
    </div>
  );
}

/** An older link to a conversation, which didn't say whose inbox it was in. */
export function ConversationLink() {
  const { conversationId = '' } = useParams();
  const workspace = useWorkspace();
  const workers = useWorkerInboxes();
  const query = useQuery(conversationQuery(workspace, conversationId));
  const first = query.data?.items[0];
  const people = workers.data?.people_id;
  const worker = first && (first.recipient_worker_id === people ? first.sender_worker_id : first.recipient_worker_id);
  return (
    <ReadState error={query.error ?? workers.error} loading={query.isPending || workers.isPending} empty={!worker}>
      {worker && (
        <Navigate
          replace
          to={`${workerPath(workspace.home, worker)}?conversation=${encodeURIComponent(conversationId)}`}
        />
      )}
    </ReadState>
  );
}
