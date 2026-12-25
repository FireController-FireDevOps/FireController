import { useState } from 'react';
import { retainedJobID, retainedPrimaryID } from './api';
import type { FormEvent, ReactNode } from 'react';
import { Link, useParams, useSearchParams } from 'react-router';
import { useQuery } from '@tanstack/react-query';
import { Pager, ReadState, signalFor, usePaging, useWorkspace } from './workspace';
import { WorkerRoleBriefPanel } from './worker-role-brief';
import { ProjectRolesPanel } from './project-roles';
import type {
  Note,
  NoteHistorySummary,
  NoteOptions,
  NoteRevision,
  NoteSummary,
  WorkerPause,
  WorkerPrimary,
} from './types';
import { useProjectHeading } from './presentation-context';
import { ContextualNotes } from './contextual-notes';
import { EditorialMarkdown } from './editorial-markdown';
import { MessageComposer } from './browser-actions';
import { DetailGap } from './detail-separator';
import { JobTitle, WorkerName } from './record-names';
import { RelativeTime } from './relative-time';
import './coordination.css';
import { WorkerRetirementPanel } from './worker-retirement';
import { WorkerNameEditor } from './worker-name-editor';
import { WorkerWake } from './worker-wake';
import { ApiError } from './api';
import { sessionIdentity, terminalBrowserSession } from './browser-session';

const pageSize = 20;
const workerPath = (home: string, id: string) => `${home}/workers/${encodeURIComponent(id)}`;
const jobPath = (home: string, id: string) => `${home}/jobs/${encodeURIComponent(id)}`;
const notePath = (home: string, id: string) => `${home}/notes/${encodeURIComponent(id)}`;
export function notesPath(home: string, filters: { worker_id?: string; job_id?: string } = {}) {
  const params = new URLSearchParams();
  if (filters.worker_id) params.set('worker_id', filters.worker_id);
  if (filters.job_id) params.set('job_id', filters.job_id);
  return `${home}/notes${params.size ? `?${params}` : ''}`;
}

export function PauseContent({ value }: { value: WorkerPause }) {
  return (
    <>
      <p>{value.paused ? 'Paused' : 'Not paused'}</p>
      {value.reason && <EditorialMarkdown>{value.reason}</EditorialMarkdown>}
    </>
  );
}
/** The primary job, or None. A recorded change also says when the job was taken away, not cleared. */
export function PrimaryContent({ value, home }: { value: WorkerPrimary & { reason?: string }; home: string }) {
  return (
    <p>
      {value.job_id ? (
        <Link to={jobPath(home, value.job_id)}>
          <JobTitle id={value.job_id} />
        </Link>
      ) : value.reason === 'job_reassigned' ? (
        'None, because the job was given to someone else or left with nobody'
      ) : (
        'None'
      )}
    </p>
  );
}
/** One line until it is opened. What it holds is read then, and stays, so a draft in it is kept. */
function Fold({ title, open = false, children }: { title: string; open?: boolean; children: ReactNode }) {
  // Only how it starts: a later change must not close it over an answer.
  const [starts] = useState(open);
  const [shown, setShown] = useState(open);
  return (
    <details
      className="panel worker-fold"
      open={starts || undefined}
      onToggle={(event) => event.currentTarget.open && setShown(true)}
    >
      <summary>{title}</summary>
      {shown && <div>{children}</div>}
    </details>
  );
}
/** Who a worker is: what it was told, its notes and roles, its settings, then what is rarely needed, folded. */
export function WorkerDetails({ workerId }: { workerId: string }) {
  const { session, key, home } = useWorkspace();
  const worker = useQuery({
    queryKey: [...key, 'worker', workerId],
    queryFn: ({ signal }) => session.api.worker(workerId, signalFor(session, signal)),
    staleTime: Infinity,
  });
  const pause = useQuery({
    queryKey: [...key, 'worker-pause', workerId],
    queryFn: ({ signal }) => session.api.workerPause(workerId, signalFor(session, signal)),
    staleTime: Infinity,
  });
  const primary = useQuery({
    queryKey: [...key, 'worker-primary', workerId],
    queryFn: ({ signal }) => session.api.workerPrimary(workerId, signalFor(session, signal)),
    staleTime: Infinity,
  });
  // A same-scope retained record can keep unsaved editors mounted while
  // its current read is invalidated, but is never authority for a write.
  const unavailable =
    worker.error instanceof ApiError &&
    (terminalBrowserSession(worker.error) || worker.error.status === 404 || worker.error.status === 410);
  const retained =
    !session.controller.signal.aborted &&
    !session.projectController.signal.aborted &&
    !unavailable &&
    !worker.isPlaceholderData &&
    worker.data?.id === workerId &&
    worker.data.project_id === session.project.id
      ? worker.data
      : undefined;
  const current = Boolean(retained && worker.isSuccess && !worker.isStale && !worker.isFetching);
  const editable = Boolean(
    current && !retained?.retired && session.api.browserCapabilities.allow_writes && !session.worker?.retired,
  );
  // A change whose result is unknown stays in sight, so it can be tried again.
  const unresolved = (...slot: string[]) => Boolean(session.actions.get(JSON.stringify(slot)));
  return (
    <div className="coordination">
      {!worker.data && (
        <ReadState error={worker.error} loading={worker.isPending} empty={false}>
          {null}
        </ReadState>
      )}
      {retained && !current && (
        <p className="notice">
          Worker details are being refreshed. Saving is unavailable until the current details are verified.
        </p>
      )}
      {retained && (
        <WorkerRoleBriefPanel
          key={retained.retired ? 'brief-retired' : 'brief'}
          workerId={workerId}
          editable={editable}
        />
      )}
      {retained && worker.isSuccess && <ContextualNotes workerId={workerId} />}
      {retained && (
        <ProjectRolesPanel
          key={retained.retired ? 'roles-retired' : 'roles'}
          workerId={workerId}
          name={retained.name}
          editable={editable}
        />
      )}
      {retained && (
        <section className="panel" aria-label="Settings">
          <h3>Settings</h3>
          <dl className="worker-settings">
            <div>
              <dt>Name</dt>
              <dd>
                <p>{retained.name}</p>
                {!retained.retired && (
                  <WorkerNameEditor
                    worker={retained}
                    editable={editable && session.api.browserCapabilities.can_edit_presentation}
                  />
                )}
              </dd>
            </div>
            <div>
              <dt>Primary job</dt>
              <dd>
                <ReadState error={primary.error} loading={false} empty={false}>
                  {primary.data && <PrimaryContent value={primary.data} home={home} />}
                </ReadState>
              </dd>
            </div>
            <div>
              <dt>Pause</dt>
              <dd>
                <ReadState error={pause.error} loading={false} empty={false}>
                  {pause.data && <PauseContent value={pause.data} />}
                </ReadState>
                <WorkerWake workerId={workerId} />
              </dd>
            </div>
          </dl>
        </section>
      )}
      {retained && (
        <>
          <Fold title="History and ID">
            <p className="item-meta">{retained.id}</p>
            <p>
              <Link to={`${notesPath(home, { worker_id: workerId })}&status=all`}>All notes</Link>
            </p>
            <PauseHistory workerId={workerId} />
            <PrimaryHistory workerId={workerId} />
          </Fold>
          {!retained.retired && session.api.browserCapabilities.allow_writes && (
            <Fold title={`Send as ${retained.name}`} open={unresolved(workerId, 'send', 'new')}>
              <MessageComposer
                expanded
                worker={{ worker_id: workerId, name: retained.name, retired: retained.retired }}
              />
            </Fold>
          )}
          <Fold
            key={retained.retired ? 'retire-retired' : 'retire'}
            title={retained.retired ? 'Retired' : `Retire ${retained.name}`}
            open={retained.retired || unresolved('retire', workerId)}
          >
            <WorkerRetirementPanel worker={retained} current={current} />
          </Fold>
        </>
      )}
    </div>
  );
}
/** Who made a recorded change and when. */
function RecordedBy({ row }: { row: { actor_id: string; actor_worker_id: string; created_at: string } }) {
  return (
    <p className="item-meta">
      By {row.actor_worker_id ? <WorkerName id={row.actor_worker_id} /> : row.actor_id}
      <DetailGap />
      <RelativeTime value={row.created_at} />
    </p>
  );
}
function PauseHistory({ workerId }: { workerId: string }) {
  const { session, key } = useWorkspace();
  const paging = usePaging();
  const query = useQuery({
    queryKey: [...key, 'worker-pause-history', workerId, paging.cursor],
    queryFn: ({ signal }) =>
      session.api.workerPauseHistory(
        workerId,
        { limit: pageSize, ...(paging.cursor ? { cursor: paging.cursor } : {}) },
        signalFor(session, signal),
      ),
    staleTime: Infinity,
    gcTime: 0,
    refetchOnMount: 'always',
  });
  return (
    <div className="coordination-history">
      <h4>Pause history</h4>
      <ReadState error={query.error} loading={query.isPending} empty={false}>
        {!query.data?.items.length && <p className="empty-line">None</p>}
        <ol>
          {query.data?.items.map((row) => (
            <li key={row.revision}>
              <strong>{row.paused ? 'Paused' : 'Not paused'}</strong>
              {row.reason && <EditorialMarkdown>{row.reason}</EditorialMarkdown>}
              <RecordedBy row={row} />
            </li>
          ))}
        </ol>
      </ReadState>
      {(paging.number > 1 || query.data?.has_more) && (
        <Pager paging={paging} page={query.data} label="pause history" busy={query.isFetching} />
      )}
    </div>
  );
}
function PrimaryHistory({ workerId }: { workerId: string }) {
  const { session, key, home } = useWorkspace();
  const paging = usePaging();
  const query = useQuery({
    queryKey: [...key, 'worker-primary-history', workerId, paging.cursor],
    queryFn: ({ signal }) =>
      session.api.workerPrimaryHistory(
        workerId,
        { limit: pageSize, ...(paging.cursor ? { cursor: paging.cursor } : {}) },
        signalFor(session, signal),
      ),
    staleTime: Infinity,
    gcTime: 0,
    refetchOnMount: 'always',
  });
  return (
    <div className="coordination-history">
      <h4>Primary job history</h4>
      <ReadState error={query.error} loading={query.isPending} empty={false}>
        {!query.data?.items.length && <p className="empty-line">None</p>}
        <ol>
          {query.data?.items.map((row) => (
            <li key={row.revision}>
              <PrimaryContent value={row} home={home} />
              <RecordedBy row={row} />
            </li>
          ))}
        </ol>
      </ReadState>
      {(paging.number > 1 || query.data?.has_more) && (
        <Pager paging={paging} page={query.data} label="primary job history" busy={query.isFetching} />
      )}
    </div>
  );
}

const noteFilterFields = ['worker_id', 'job_id', 'phase', 'kind', 'status'] as const;
function validNoteFilters(options: NoteOptions): boolean {
  // Match Api.notes admission before either URL reads or form navigation.
  if (
    (options.worker_id !== undefined && !retainedPrimaryID(options.worker_id)) ||
    (options.job_id !== undefined && !retainedJobID(options.job_id))
  )
    return false;
  if (
    options.phase !== undefined &&
    (!options.phase ||
      /[\uD800-\uDFFF\p{Cc}]/u.test(options.phase) ||
      /^\p{White_Space}*$/u.test(options.phase) ||
      new TextEncoder().encode(options.phase).byteLength > 200)
  )
    return false;
  if (options.kind !== undefined && options.kind !== 'reminder' && options.kind !== 'source') return false;
  if (options.status !== undefined && !['pending', 'consumed', 'dismissed', 'all'].includes(options.status))
    return false;
  return (
    options.include_assigned_jobs === undefined ||
    (typeof options.include_assigned_jobs === 'boolean' &&
      (!options.include_assigned_jobs || options.worker_id !== undefined))
  );
}
export function parseNoteFilters(params: URLSearchParams): NoteOptions | undefined {
  if (
    [...noteFilterFields, 'include_assigned_jobs'].some((field) => params.getAll(field).length > 1) ||
    (params.has('include_assigned_jobs') && !['true', 'false'].includes(params.get('include_assigned_jobs') ?? ''))
  )
    return undefined;
  const options: NoteOptions = {};
  for (const field of noteFilterFields) if (params.has(field)) Object.assign(options, { [field]: params.get(field) });
  if (params.has('include_assigned_jobs'))
    options.include_assigned_jobs = params.get('include_assigned_jobs') === 'true';
  return validNoteFilters(options) ? options : undefined;
}
type FilterValues = {
  worker_id: string;
  job_id: string;
  phase: string;
  kind: string;
  status: string;
  include_assigned_jobs: boolean;
};
export function noteFilterDraftChanged(applied: FilterValues, draft: FilterValues): boolean {
  return (
    noteFilterFields.some((field) => draft[field] !== applied[field]) ||
    draft.include_assigned_jobs !== applied.include_assigned_jobs
  );
}

export function NotesView() {
  const [params, setParams] = useSearchParams();
  return <NotesBrowser key={params.toString()} params={params} change={setParams} />;
}
function NotesBrowser({ params, change }: { params: URLSearchParams; change: (value: URLSearchParams) => void }) {
  const label = useProjectHeading('notes');
  const applied: FilterValues = {
    worker_id: params.get('worker_id') ?? '',
    job_id: params.get('job_id') ?? '',
    phase: params.get('phase') ?? '',
    kind: params.get('kind') ?? '',
    status: params.get('status') ?? 'pending',
    include_assigned_jobs: params.get('include_assigned_jobs') === 'true',
  };
  const [values, setValues] = useState(applied);
  const [formError, setFormError] = useState('');
  const options = parseNoteFilters(params);
  const update = (field: keyof FilterValues, value: string | boolean) =>
    setValues((current) => ({ ...current, [field]: value }));
  function apply(event: FormEvent) {
    event.preventDefault();
    const selected: NoteOptions = { include_assigned_jobs: values.include_assigned_jobs };
    for (const field of noteFilterFields) if (values[field]) Object.assign(selected, { [field]: values[field] });
    if (!validNoteFilters(selected)) {
      setFormError(
        values.include_assigned_jobs && !values.worker_id
          ? 'Choose a worker before including assigned jobs.'
          : 'The note filters are invalid. Enter valid filters to continue.',
      );
      return;
    }
    setFormError('');
    const next = new URLSearchParams();
    for (const field of noteFilterFields) if (values[field]) next.set(field, values[field]);
    if (values.include_assigned_jobs) next.set('include_assigned_jobs', 'true');
    change(next);
  }
  return (
    <div className="coordination">
      <div className="page-heading tab-heading">
        <p className="eyebrow">Project coordination</p>
        <h2>{label}</h2>
        <p>Project reminders and source notes. Reading leaves their status unchanged.</p>
      </div>
      <form
        className="coordination-filters"
        onSubmit={apply}
        aria-label="Note filters"
        data-browser-draft
        data-browser-dirty={noteFilterDraftChanged(applied, values)}
      >
        <p>Job ID selects all notes attached to that job. Worker and assignment filters apply when Job ID is empty.</p>
        <label>
          Worker ID
          <input value={values.worker_id} onChange={(event) => update('worker_id', event.target.value)} />
        </label>
        <label>
          Job ID
          <input value={values.job_id} onChange={(event) => update('job_id', event.target.value)} />
        </label>
        <label>
          Phase
          <input value={values.phase} onChange={(event) => update('phase', event.target.value)} />
        </label>
        <label>
          Kind
          <select value={values.kind} onChange={(event) => update('kind', event.target.value)}>
            <option value="">All kinds</option>
            <option value="reminder">Reminder</option>
            <option value="source">Source</option>
          </select>
        </label>
        <label>
          Status
          <select value={values.status} onChange={(event) => update('status', event.target.value)}>
            <option value="pending">Pending</option>
            <option value="consumed">Consumed</option>
            <option value="dismissed">Dismissed</option>
            <option value="all">All statuses</option>
          </select>
        </label>
        <label className="checkbox-label">
          <input
            type="checkbox"
            checked={values.include_assigned_jobs}
            onChange={(event) => update('include_assigned_jobs', event.target.checked)}
          />
          Include this worker’s assigned jobs
        </label>
        <button type="submit">Apply note filters</button>
        {formError && (
          <p className="notice" role="alert">
            {formError}
          </p>
        )}
      </form>
      {options === undefined ? (
        <p className="notice" role="alert">
          The note filters are invalid. Apply valid filters to continue.
        </p>
      ) : (
        <NotesList options={options} />
      )}
    </div>
  );
}
function NotesList({ options }: { options: NoteOptions }) {
  const { session, key, home } = useWorkspace();
  const paging = usePaging();
  const query = useQuery({
    queryKey: [...key, 'notes', options, paging.cursor],
    queryFn: ({ signal }) =>
      session.api.notes(
        { ...options, limit: pageSize, ...(paging.cursor ? { cursor: paging.cursor } : {}) },
        signalFor(session, signal),
      ),
    staleTime: Infinity,
  });
  return (
    <section className="panel">
      <ReadState error={query.error} loading={query.isPending} empty={!query.data?.items.length}>
        <NoteSummaryRows rows={query.data?.items ?? []} home={home} />
      </ReadState>
      <Pager paging={paging} page={query.data} label="notes" busy={query.isFetching} />
    </section>
  );
}
function NoteScope({ value, home }: { value: Pick<NoteSummary, 'worker_id' | 'job_id' | 'phase'>; home: string }) {
  if (!value.worker_id && !value.job_id && !value.phase) return null;
  return (
    <dl className="coordination-scope">
      {value.worker_id && (
        <div>
          <dt>Worker</dt>
          <dd>
            {sessionIdentity(value.worker_id) ? (
              <Link to={workerPath(home, value.worker_id)}>
                <WorkerName id={value.worker_id} />
              </Link>
            ) : (
              value.worker_id
            )}
          </dd>
        </div>
      )}
      {value.job_id && (
        <div>
          <dt>Job</dt>
          <dd>
            <Link to={jobPath(home, value.job_id)}>
              <JobTitle id={value.job_id} />
            </Link>
          </dd>
        </div>
      )}
      {value.phase && (
        <div>
          <dt>Phase</dt>
          <dd className="full-text">{value.phase}</dd>
        </div>
      )}
    </dl>
  );
}
export function NoteSummaryRows({ rows, home }: { rows: NoteSummary[]; home: string }) {
  return (
    <ul className="coordination-notes">
      {rows.map((note) => (
        <li key={note.id}>
          <p>
            <span className="badge neutral">
              {note.kind}
              <DetailGap />
              {note.status}
            </span>{' '}
            Revision {note.revision}
          </p>
          <NoteScope value={note} home={home} />
          <p className="full-text">{note.body_preview}</p>
          <p className="item-meta">
            {note.body_truncated ? 'Truncated preview.' : 'Preview.'} Open the note to read its full body.
          </p>
          <Link to={notePath(home, note.id)} aria-label={`Read note ${note.id}`}>
            Read note
          </Link>
        </li>
      ))}
    </ul>
  );
}
export function NoteContent({ value, home }: { value: Note; home: string }) {
  return (
    <section className="panel brief">
      <h2>Note</h2>
      <p>
        <span className="badge neutral">
          {value.kind}
          <DetailGap />
          {value.status}
        </span>{' '}
        Revision {value.revision}
      </p>
      <NoteScope value={value} home={home} />
      <h3>Full body</h3>
      <EditorialMarkdown>{value.body}</EditorialMarkdown>
      <h3>{value.status === 'dismissed' ? 'Dismissal reason' : 'Status reason'}</h3>
      <EditorialMarkdown>{value.status_reason || 'No status reason recorded.'}</EditorialMarkdown>
      <dl className="metadata">
        <div>
          <dt>Note ID</dt>
          <dd>{value.id}</dd>
        </div>
        <div>
          <dt>Created</dt>
          <dd>
            <RelativeTime value={value.created_at} />
          </dd>
        </div>
        <div>
          <dt>Updated</dt>
          <dd>
            <RelativeTime value={value.updated_at} />
          </dd>
        </div>
      </dl>
    </section>
  );
}
export function NoteView() {
  const { noteId = '' } = useParams();
  return <CurrentNote key={noteId} noteId={noteId} />;
}
function CurrentNote({ noteId }: { noteId: string }) {
  const { session, key, home } = useWorkspace();
  const [history, setHistory] = useState(false);
  const query = useQuery({
    queryKey: [...key, 'note', noteId],
    queryFn: ({ signal }) => session.api.note(noteId, signalFor(session, signal)),
    staleTime: Infinity,
  });
  return (
    <div className="coordination">
      <ReadState error={query.error} loading={query.isPending} empty={false}>
        {query.data && <NoteContent value={query.data} home={home} />}
      </ReadState>
      <section className="panel">
        <button type="button" aria-expanded={history} onClick={() => setHistory((value) => !value)}>
          {history ? 'Hide note history' : 'Show note history'}
        </button>
        {history && <NoteHistory noteId={noteId} />}
      </section>
    </div>
  );
}
export function NoteHistoryRows({ rows, home, noteId }: { rows: NoteHistorySummary[]; home: string; noteId: string }) {
  return (
    <ol className="coordination-notes">
      {rows.map((row) => (
        <li key={row.revision}>
          <p>
            <Link to={`${notePath(home, noteId)}/history/${row.revision}`}>Read revision {row.revision}</Link>
            <DetailGap />
            {row.kind}
            <DetailGap />
            {row.status}
          </p>
          <NoteScope value={row} home={home} />
          <p className="full-text">{row.body_preview}</p>
          <p className="item-meta">
            {row.body_truncated ? 'Truncated preview.' : 'Preview.'} Open the captured revision to read its full body.
          </p>
          <p className="item-meta">
            Recorded by {row.actor_id}
            <DetailGap />
            Worker {row.actor_worker_id ? <WorkerName id={row.actor_worker_id} /> : 'not bound'}
            <DetailGap />
            <RelativeTime value={row.recorded_at} />
          </p>
        </li>
      ))}
    </ol>
  );
}
function NoteHistory({ noteId }: { noteId: string }) {
  const { session, key, home } = useWorkspace();
  const paging = usePaging();
  const query = useQuery({
    queryKey: [...key, 'note-history', noteId, paging.cursor],
    queryFn: ({ signal }) =>
      session.api.noteHistory(
        noteId,
        { limit: pageSize, ...(paging.cursor ? { cursor: paging.cursor } : {}) },
        signalFor(session, signal),
      ),
    staleTime: Infinity,
    gcTime: 0,
    refetchOnMount: 'always',
  });
  return (
    <div className="coordination-history">
      <h3>Note history</h3>
      <ReadState error={query.error} loading={query.isPending} empty={!query.data?.items.length}>
        <NoteHistoryRows rows={query.data?.items ?? []} home={home} noteId={noteId} />
      </ReadState>
      <Pager paging={paging} page={query.data} label="note history" busy={query.isFetching} />
    </div>
  );
}
export function NoteRevisionContent({ value, home }: { value: NoteRevision; home: string }) {
  return (
    <>
      <section className="panel">
        <h2>Captured note revision {value.revision}</h2>
        <p>This immutable snapshot does not describe current state.</p>
        <p className="item-meta">
          Recorded by {value.actor_id}
          <DetailGap />
          Worker {value.actor_worker_id ? <WorkerName id={value.actor_worker_id} /> : 'not bound'}
          <DetailGap />
          <RelativeTime value={value.recorded_at} />
        </p>
        <Link to={notePath(home, value.id)}>Read current note</Link>
      </section>
      <NoteContent value={value} home={home} />
    </>
  );
}
export function NoteRevisionView() {
  const { noteId = '', revision = '' } = useParams();
  const { session, key, home } = useWorkspace();
  const number = /^\d+$/u.test(revision) ? Number(revision) : NaN;
  const query = useQuery({
    queryKey: [...key, 'note-revision', noteId, revision],
    queryFn: ({ signal }) => session.api.noteRevision(noteId, number, signalFor(session, signal)),
    staleTime: Infinity,
    gcTime: 0,
    refetchOnMount: 'always',
  });
  return (
    <div className="coordination">
      <ReadState error={query.error} loading={query.isPending} empty={false}>
        {query.data && <NoteRevisionContent value={query.data} home={home} />}
      </ReadState>
    </div>
  );
}
