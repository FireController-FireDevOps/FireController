// Answers the website's reads from the made-up projects in data/. This stands
// in for the whole service: nothing here reaches a network, and nothing is kept.
import type {
  Job,
  JobLogEntry,
  JobSummary,
  Message,
  NoteSummary,
  ReviewAttemptItem,
  ReviewFinding,
  ReviewPullSummary,
  Worker,
  WorkerInboxes,
} from '../src/types';
import {
  actor,
  ago,
  baseOf,
  days,
  demoNow,
  hours,
  id,
  minutes,
  sha,
  worker as workerOf,
  workerID,
  type DemoJob,
  type DemoMessage,
  type DemoNote,
  type DemoProject,
  type DemoRun,
} from './data/build';
import settings from './data/settings.json';
import workStyles from './data/work-style.json';
import { filesOn, myQuestions, questionsOn } from './data/questions';
import { gallery } from './data/gallery';
import { publicProject, publicSnapshot } from './data/public';
import { projects, switcherProjects } from './data/world';

export type DemoRequest = { method: string; url: string; headers: Headers; body: string };
export type DemoAnswer = { status: number; body?: unknown; stream?: true; readOnly?: true };

const instance = 'instance_demo';
const ok = (body: unknown): DemoAnswer => ({ status: 200, body });
const refuse = (status: number, code: string, message: string): DemoAnswer => ({
  status,
  body: { error: { code, message }, request_id: 'request_demo' },
});
const missing = refuse(404, 'not_found', 'Not in the demo.');
// The website answers a refused save with "not permitted" and stays open.
const readOnly: DemoAnswer = {
  ...refuse(403, 'validation_failed', 'This is a demo, so nothing is saved.'),
  readOnly: true,
};

const handleOf = (at: DemoProject) => at.project.handle!;
export const jobID = (at: DemoProject, key: string) => id('job', `${handleOf(at)}/${key}`);
const noteID = (at: DemoProject, key: string) => id('note', `${handleOf(at)}/${key}`);
const messageID = (at: DemoProject, key: string) => id('message', `${handleOf(at)}/${key}`);
const threadID = (at: DemoProject, key: string) => id('conversation', `${handleOf(at)}/${key}`);
const workerRef = (at: DemoProject, key?: string) => (key ? workerID(handleOf(at), key) : '');
const newestFirst = <T extends { at: number }>(items: T[]) => [...items].sort((a, b) => a.at - b.at);

function paged<T>(items: T[], query: URLSearchParams, fallback = 50, prefix = '') {
  const start = Number(/^page_(\d+)$/u.exec(query.get(`${prefix}cursor`) ?? '')?.[1] ?? 0);
  const end = start + Number(query.get(`${prefix}limit`) ?? fallback);
  const more = end < items.length;
  return { items: items.slice(start, end), has_more: more, ...(more ? { cursor: `page_${end}` } : {}) };
}

function sessionView(at: DemoProject, selector: string) {
  const listed = projects.slice(0, switcherProjects);
  if (!listed.includes(at)) listed.push(at);
  return {
    session_id: selector,
    instance_id: instance,
    project_id: at.project.id,
    expires_at: minutes(30 * days),
    allow_writes: true,
    can_edit_presentation: true,
    projects: listed.map(({ project }) => ({ id: project.id, handle: project.handle!, name: project.name })),
  };
}
const presentationOf = (at: DemoProject) => ({
  project_id: at.project.id,
  revision: 3,
  name: at.project.name,
  brand_name: 'FireController',
  tagline: at.tagline,
  headings: at.headings ?? {},
  theme: {},
  suggested_max_pr_files: 80,
  updated_at: ago(9 * days),
});

// Jobs, notes and messages.
const itemsOf = (job: DemoJob) =>
  (job.checklist ?? []).map(([text, done], index) => ({ id: `item_${index + 1}`, text, done }));
const progressOf = (job: DemoJob) => ({
  summary: job.summary,
  next: job.next ?? '',
  blocker: job.blocker ?? '',
  evidence: job.evidence ?? [],
});
const jobRow = (at: DemoProject, job: DemoJob): JobSummary => ({
  id: jobID(at, job.key),
  title: job.title,
  worker_id: workerRef(at, job.worker),
  status: job.status,
  revision: 4,
  progress_summary: job.summary,
  blocker: job.blocker ?? '',
  progress_truncated: false,
  blocker_truncated: false,
  ...(workOf(at, job) && { work: workOf(at, job) }),
  ...(job.closed && { closed_as: job.closed.as }),
  ...(job.closed?.as === 'dropped' && { drop_reason: job.closed.reason }),
});
const publishedOf = (at: DemoProject, job: DemoJob) => ({
  job_id: jobID(at, job.key),
  job_revision: 4,
  revision: job.published ? 1 : 0,
  title: job.published ? job.title : '',
  body: job.published ?? '',
});
const finishOf = (at: DemoProject, job: DemoJob): NonNullable<Job['finish']> => {
  const { doneWhen = [], needsCheck = false, result, check } = job.finish ?? {};
  const versions = doneWhen.map(([when, text, by]) => ({ text, worker_id: workerRef(at, by), created_at: ago(when) }));
  return {
    done_when: versions[0]?.text ?? '',
    needs_check: needsCheck,
    check_off_reason: '',
    ...(result && {
      result: {
        delivered: result.delivered,
        how_checked: result.howChecked,
        worker_id: workerRef(at, job.worker),
        created_at: ago(result.at),
      },
    }),
    ...(check && {
      check: {
        matches: check.matches,
        note: check.note,
        worker_id: workerRef(at, check.by),
        same_worker: check.by === job.worker,
        created_at: ago(check.at),
      },
    }),
    done_when_versions: versions,
    ...(job.closed && { closed_as: job.closed.as }),
    ...(job.closed?.as === 'done' && { what_changed: job.closed.pick }),
    ...(job.closed?.as === 'dropped' && {
      dropped: {
        reason: job.closed.reason,
        note: job.closed.note ?? '',
        replaced_by: job.closed.replacedBy ? jobID(at, job.closed.replacedBy) : '',
        worker_id: workerRef(at, job.worker),
        created_at: ago(job.updated),
      },
    }),
  };
};
function workOf(at: DemoProject, job: DemoJob): NonNullable<Job['work']> | undefined {
  if (job.status === 'completed') return undefined;
  const waiting = job.status === 'blocked' && !!job.blockers?.length;
  const reason = waiting
    ? ''
    : job.status === 'parked'
      ? 'parked'
      : !job.worker
        ? 'unassigned'
        : job.updated > 4 * hours
          ? 'quiet'
          : '';
  return {
    state: waiting ? 'waiting' : reason ? 'nobody' : 'working',
    reason,
    approved_work: job.approved ?? '',
    approved_by: job.approved ? workerRef(at, 'coordinator') : '',
    last_moved_at: ago(job.updated),
  };
}
function logOf(at: DemoProject, job: DemoJob): JobLogEntry[] {
  const entry = (when: number, kind: string, extra: Partial<JobLogEntry> = {}) => ({
    when,
    kind,
    worker_id: workerRef(at, job.worker),
    user_name: '',
    body: '',
    detail: '',
    evidence: [] as string[],
    truncated: false,
    ...extra,
  });
  const { doneWhen = [], result, check } = job.finish ?? {};
  return [
    entry(job.updated, 'update', { body: job.summary, detail: job.next ?? '', evidence: job.evidence ?? [] }),
    ...(job.updates ?? []).map(([when, body]) => entry(when, 'update', { body })),
    ...doneWhen.map(([when, body, by]) => entry(when, 'done_when', { body, worker_id: workerRef(at, by) })),
    ...(result ? [entry(result.at, 'result', { body: result.delivered, detail: result.howChecked })] : []),
    ...(check
      ? [
          entry(check.at, check.matches ? 'check_matches' : 'check_differs', {
            body: check.note,
            worker_id: workerRef(at, check.by),
          }),
        ]
      : []),
    ...(job.key === 'offline' ? [entry(22 * hours, 'quiet'), entry(18 * hours, 'no_answer')] : []),
    ...(job.closed?.as === 'dropped'
      ? [entry(job.updated, 'dropped', { body: job.closed.note ?? '', detail: job.closed.reason })]
      : []),
    ...(job.closed?.as === 'done' ? [entry(job.updated, 'status', { body: 'completed' })] : []),
    ...(job.status === 'parked' ? [entry(job.updated, 'status', { body: 'parked' })] : []),
    entry(job.created, 'created', { worker_id: '' }),
  ]
    .sort((a, b) => a.when - b.when)
    .map(({ when, ...rest }, index) => ({ id: `demo-${index}`, created_at: ago(when), ...rest }));
}
function jobDetail(at: DemoProject, job: DemoJob): Job {
  const items = itemsOf(job);
  const notes = notesOf(at).filter((note) => note.job_id === jobID(at, job.key) && note.status === 'pending');
  return {
    id: jobID(at, job.key),
    project_id: at.project.id,
    title: job.title,
    brief: job.brief,
    worker_id: workerRef(at, job.worker),
    status: job.status,
    revision: 4,
    created_at: ago(job.created),
    updated_at: ago(job.updated),
    progress: progressOf(job),
    checklist: {
      revision: items.length ? 2 : 0,
      remaining: items.filter((item) => !item.done),
      completed: items.filter((item) => item.done).length,
      total: items.length,
    },
    notes: { items: notes.slice(0, 5), has_more: false },
    blockers: job.blockers ?? [],
    questions: questionsOn(jobID(at, job.key)),
    files: filesOn(jobID(at, job.key)),
    ...(questionsOn(jobID(at, job.key)).length ? { asked_by: myQuestions.user! } : {}),
    finish: finishOf(at, job),
    ...(workOf(at, job) && { work: workOf(at, job) }),
    quiet_timeout_seconds: 3600,
    ...(job.createdBy ? { created_by: job.createdBy } : {}),
    ...(job.instructionsBy ? { instructions_by: job.instructionsBy } : {}),
  };
}
// Delivery lists open jobs only, in this order.
const openOrder = ['active', 'blocked', 'parked'];
const deliveryJob = (at: DemoProject, job: DemoJob, cards: boolean) => {
  const items = itemsOf(job);
  const name = at.workers.find((item) => item.key === job.worker)?.name ?? '';
  return {
    id: jobID(at, job.key),
    title: job.title,
    worker_id: workerRef(at, job.worker),
    worker_name: name,
    status: job.status,
    revision: 4,
    updated_at: ago(job.updated),
    progress: {
      summary: job.summary,
      next: job.next ?? '',
      blocker: job.blocker ?? '',
      summary_truncated: false,
      next_truncated: false,
      blocker_truncated: false,
    },
    ...(cards && job.status === 'blocked' && job.blockers?.length
      ? {
          waits: job.blockers.map((b) => ({
            kind: b.kind,
            target: b.job_id ?? b.worker_id ?? String(b.pull_number ?? ''),
            label: b.job_id
              ? (at.jobs.find((j) => jobID(at, j.key) === b.job_id)?.title ?? '')
              : b.worker_id
                ? (at.workers.find((w) => workerRef(at, w.key) === b.worker_id)?.name ?? '')
                : '',
          })),
        }
      : {}),
    ...(job.published ? { summary: publishedOf(at, job) } : {}),
    ...(cards
      ? {}
      : {
          brief_preview: job.brief,
          brief_preview_truncated: false,
          checklist: items.length
            ? {
                revision: 2,
                job_revision: 4,
                total: items.length,
                done: items.filter((item) => item.done).length,
                created_at: ago(job.updated),
              }
            : null,
        }),
  };
};
const noteRow = (at: DemoProject, note: DemoNote): NoteSummary => ({
  id: noteID(at, note.key),
  project_id: at.project.id,
  revision: note.status === 'pending' ? 1 : 2,
  worker_id: workerRef(at, note.worker),
  job_id: note.job ? jobID(at, note.job) : '',
  phase: note.phase ?? '',
  kind: note.kind,
  status: note.status,
  created_at: ago(note.at),
  updated_at: ago(note.status === 'pending' ? note.at : note.at / 2),
  body_preview: note.body,
  body_truncated: false,
});
const notesOf = (at: DemoProject) => newestFirst(at.notes).map((note) => noteRow(at, note));
function noteDetail(at: DemoProject, note: DemoNote, revision?: number) {
  const { body_preview: _, body_truncated: __, ...row } = noteRow(at, note);
  const first = revision === 1;
  return {
    ...row,
    body: note.body,
    status_reason: first ? '' : (note.reason ?? ''),
    ...(first ? { revision: 1, status: 'pending', updated_at: row.created_at } : {}),
    ...(revision === undefined
      ? {}
      : { actor_id: actor, actor_worker_id: row.worker_id, recorded_at: first ? row.created_at : row.updated_at }),
  };
}
const questionOf = (message: DemoMessage) => ({
  kind: message.kind ?? 'report',
  ...(message.state ? { question_state: message.state } : {}),
  ...(message.closeReason ? { close_reason: message.closeReason } : {}),
  ...(message.controller ? { origin_kind: 'controller' as const } : {}),
});
const forwardedOf = (at: DemoProject, message: DemoMessage) =>
  message.forwardedFrom
    ? {
        forwarded_on_retirement: {
          from_worker_id: workerRef(at, message.forwardedFrom),
          actor_worker_id: workerRef(at, message.to),
          actor_id: actor,
        },
      }
    : {};
const inboxRow = (at: DemoProject, message: DemoMessage) => ({
  ...questionOf(message),
  id: messageID(at, message.key),
  conversation_id: threadID(at, message.thread),
  sender_worker_id: workerRef(at, message.from),
  recipient_worker_id: workerRef(at, message.to),
  preview: message.body,
  preview_truncated: false,
  seen: !!message.seen,
  acknowledged: !!message.acknowledged,
  created_at: ago(message.at),
  ...(message.attention ? { attention: message.attention } : {}),
  ...forwardedOf(at, message),
});
// Waiting is the server's rule: open questions, unread reports and current notices.
const waitsFor = (message: DemoMessage) =>
  message.kind === 'question'
    ? message.state === 'open'
    : !message.acknowledged && (message.controller ? !message.attention?.inactive : !message.seen);
function workerInboxes(at: DemoProject): WorkerInboxes {
  const rows = at.workers.map((item) => {
    const waiting = at.messages.filter((message) => message.to === item.key && waitsFor(message));
    const from = waiting.filter((message) => !message.controller);
    const questions = from.filter((message) => message.kind === 'question');
    const oldest = Math.max(0, ...(questions.length ? questions : from).map((message) => message.at));
    const active = at.jobs.filter((job) => job.worker === item.key && job.status === 'active');
    return {
      oldest,
      value: {
        worker_id: workerRef(at, item.key),
        name: item.name,
        roles: item.role ? [item.role] : [],
        ...(item.retired ? { retired: true } : {}),
        questions: questions.length,
        messages: from.length - questions.length,
        notices: waiting.length - from.length,
        ...(oldest ? { waiting_since: ago(oldest) } : {}),
        active_jobs: active.length,
        ...(active.length ? { jobs_moved_at: ago(Math.min(...active.map((job) => job.updated))) } : {}),
      },
    };
  });
  const rank = ({ value }: (typeof rows)[number]) => (value.questions ? 0 : value.messages ? 1 : value.retired ? 3 : 2);
  rows.sort((a, b) => rank(a) - rank(b) || b.oldest - a.oldest || a.value.name.localeCompare(b.value.name));
  return { project_id: at.project.id, people_id: 'worker_people', items: rows.map((row) => row.value) };
}
function threadPage(at: DemoProject, thread: string, query: URLSearchParams) {
  const messages = at.messages.filter((item) => threadID(at, item.thread) === thread).sort((a, b) => b.at - a.at);
  if (!messages.length) return missing;
  const root = messageID(at, messages[0].key);
  const items = messages.map((item, index): Message => ({
    ...questionOf(item),
    id: messageID(at, item.key),
    conversation_id: thread,
    sender_worker_id: workerRef(at, item.from),
    recipient_worker_id: workerRef(at, item.to),
    ...(index ? { reply_to_message_id: root } : {}),
    body: item.body,
    created_at: ago(item.at),
    ...forwardedOf(at, item),
  }));
  return ok({ conversation_id: thread, root_message_id: root, ...paged(items, query) });
}

// The server's rule: the agent with the job, or whoever takes it next. A PR or
// a finished job without an agent goes to the coordinator.
function messageGoesTo(at: DemoProject, page?: string) {
  const agents = at.workers.filter((worker) => !worker.retired);
  const job = page && at.jobs.find((item) => jobID(at, item.key) === page);
  const holder = job && agents.find((worker) => worker.key === job.worker);
  if (holder) return { kind: 'holder', worker_name: holder.name };
  if (job && job.status !== 'completed') return { kind: 'next_holder' };
  const coordinator = agents.find((worker) => worker.role === 'coordinator');
  return coordinator ? { kind: 'coordinator', worker_name: coordinator.name } : { kind: 'nobody' };
}

function workerGoesTo(at: DemoProject, page: string) {
  const worker = at.workers.find((item) => workerRef(at, item.key) === page && !item.retired);
  return worker ? { kind: 'holder', worker_name: worker.name } : { kind: 'nobody' };
}

function jobAnswer(at: DemoProject, [selected, ...rest]: string[], query: URLSearchParams): DemoAnswer {
  if (!selected) {
    const worker = query.get('worker_id');
    const status = query.get('status');
    const rows = [...at.jobs]
      .sort((a, b) => a.updated - b.updated)
      .map((job) => jobRow(at, job))
      .filter(
        (row) =>
          (!worker || row.worker_id === worker) &&
          (!status || status === row.status || (status === 'open' && row.status !== 'completed')),
      );
    const page = paged(rows, query);
    // Project shows the five most recently moved jobs but counts the full page.
    if (query.get('view') === 'latest')
      return ok({ ...page, page_count: page.items.length, items: page.items.slice(0, 5) });
    return ok(page);
  }
  const job = at.jobs.find((item) => jobID(at, item.key) === selected);
  if (!job) return missing;
  const own = { project_id: at.project.id, job_id: selected };
  const by = { actor_id: actor, worker_id: workerRef(at, job.worker) };
  const items = itemsOf(job);
  const updates = job.updates ?? [];
  const checkpoints = updates.slice(0, 1).map(([when, body]) => ({
    id: id('checkpoint', selected),
    ...own,
    job_revision: 4,
    sequence: 1,
    ...by,
    done: body,
    next: job.next ?? '',
    blocker: job.blocker ?? '',
    evidence: job.evidence ?? [],
    created_at: ago(when),
  }));
  const stream = at.map.find((entry) => entry.id === id('map_entry', `${handleOf(at)}/${job.workstream}`));
  const workstream = {
    workstream_id: stream?.id ?? '',
    workstream_title: stream?.title ?? '',
    revision: stream ? 1 : 0,
  };
  switch (rest.join('/')) {
    case '':
      return ok(jobDetail(at, job));
    case 'summary':
      return ok(publishedOf(at, job));
    case 'checkpoints/latest':
      return ok({ job_id: selected, job_revision: 4, checkpoint: checkpoints[0] ?? null });
    case 'checkpoints':
      return ok(paged(checkpoints, query));
    case 'updates':
      return ok(
        paged(
          updates.map(([when, body], index) => ({
            id: id('job_update', `${selected}/${index}`),
            ...own,
            job_revision: 4 - index,
            sequence: updates.length - index,
            ...by,
            body,
            evidence: index ? [] : (job.evidence ?? []),
            created_at: ago(when),
          })),
          query,
        ),
      );
    case 'log':
      return ok(paged(logOf(at, job), query));
    case 'checklist':
      return ok({ job_id: selected, job_revision: 4, revision: items.length ? 2 : 0, items });
    case 'checklist/history':
      return ok(
        paged(
          items.length
            ? [
                { revision: 2, job_revision: 4, ...by, items, created_at: ago(job.updated) },
                {
                  revision: 1,
                  job_revision: 1,
                  ...by,
                  items: items.map((item) => ({ ...item, done: false })),
                  created_at: ago(job.created),
                },
              ]
            : [],
          query,
        ),
      );
    case 'workstream':
      return ok({ job_id: selected, ...workstream });
    case 'workstream/history':
      return ok(
        paged(stream ? [{ ...workstream, job_revision: 1, actor_id: actor, created_at: ago(job.created) }] : [], query),
      );
  }
  return missing;
}

function noteAnswer(at: DemoProject, [selected, section, revision]: string[], query: URLSearchParams): DemoAnswer {
  if (!selected) {
    const worker = query.get('worker_id');
    const assigned = query.get('include_assigned_jobs') === 'true';
    const status = query.get('status') ?? 'pending';
    const jobs = new Set(
      at.jobs.filter((job) => workerRef(at, job.worker) === worker).map((job) => jobID(at, job.key)),
    );
    const same = (field: 'job_id' | 'phase' | 'kind', row: NoteSummary) =>
      !query.has(field) || query.get(field) === row[field];
    return ok(
      paged(
        notesOf(at).filter(
          (row) =>
            (status === 'all' || row.status === status) &&
            same('job_id', row) &&
            same('phase', row) &&
            same('kind', row) &&
            (!worker || row.worker_id === worker || (assigned && jobs.has(row.job_id))),
        ),
        query,
        20,
      ),
    );
  }
  const note = at.notes.find((item) => noteID(at, item.key) === selected);
  if (!note) return missing;
  if (!section) return ok(noteDetail(at, note));
  const latest = noteRow(at, note).revision;
  if (revision) return Number(revision) <= latest ? ok(noteDetail(at, note, Number(revision))) : missing;
  const history = Array.from({ length: latest }, (_, index) => {
    const { body, status_reason: _reason, ...row } = noteDetail(at, note, latest - index);
    return { ...row, body_preview: body, body_truncated: false };
  });
  return ok(paged(history, query));
}

function mapAnswer(at: DemoProject, [area, selected, history, revision]: string[], query: URLSearchParams): DemoAnswer {
  const current = at.map.filter((entry) => !entry.archived);
  if (area === 'overview') {
    const placed = (place: string) => current.filter((entry) => entry.placement === place);
    const updated = current.filter((entry) => entry.placement).map((entry) => entry.updated_at);
    return ok({
      project_id: at.project.id,
      ...(placed('goal')[0] ? { goal: placed('goal')[0] } : {}),
      areas: placed('area'),
      pieces: placed('piece'),
      ...(updated.length ? { updated_at: updated.sort().at(-1) } : {}),
      active_jobs: at.jobs.filter((job) => job.status === 'active').length,
      ...(at.pullCounts ? { pulls: at.pullCounts } : {}),
    });
  }
  if (area === 'editorial')
    return ok(
      paged(
        current.filter((entry) => !entry.placement),
        query,
        5,
      ),
    );
  if (!selected) {
    const archived = query.get('archived') === 'true';
    const kind = query.get('kind');
    const rows = at.map
      .filter((entry) => entry.archived === archived && (!kind || entry.kind === kind))
      .map(({ id: entry, kind, title, state, archived, revision }) => ({
        id: entry,
        kind,
        title,
        state,
        archived,
        revision,
      }));
    return ok(paged(rows, query, 25));
  }
  const entry = at.map.find((item) => item.id === selected);
  if (!entry) return missing;
  if (!history) return ok(entry);
  const changes = [
    { revision: 2, actor_id: actor, created_at: entry.updated_at },
    { revision: 1, actor_id: actor, created_at: entry.created_at },
  ];
  if (revision) {
    const row = changes.find((item) => item.revision === Number(revision));
    if (!row) return missing;
    return ok({ ...row, state: { ...entry, revision: row.revision, updated_at: row.created_at } });
  }
  return ok(paged(changes, query, 25));
}

function managementNotes(at: DemoProject, key: string) {
  const jobs = new Set(at.jobs.filter((job) => job.worker === key).map((job) => job.key));
  return at.notes
    .filter(
      (note) =>
        note.status === 'pending' &&
        note.phase !== 'friction' &&
        (note.worker === key || (!!note.job && jobs.has(note.job))),
    )
    .map((note) => noteID(at, note.key));
}
function managementWorker(at: DemoProject, item: DemoProject['workers'][number]): Worker {
  const all = at.jobs.filter((job) => job.worker === item.key);
  const jobs = all.filter((job) => job.status !== 'completed');
  const notes = managementNotes(at, item.key);
  const waits = jobs.flatMap((job) => job.blockers?.map((blocker) => blocker.kind) ?? []);
  const active = jobs.filter((job) => job.status === 'active');
  const quiet = active.filter((job) => !job.blockers?.length && job.updated >= 4 * hours).length;
  let group = item.role ? 'assigned' : 'free';
  if (jobs.length) group = waits.length ? 'waiting' : 'stopped';
  if (active.length) group = quiet ? 'quiet' : 'working';
  if (item.paused) group = 'paused';
  return {
    ...workerOf(at, item),
    management: {
      group,
      active: active.length,
      blocked: jobs.filter((job) => job.status === 'blocked').length,
      parked: jobs.filter((job) => job.status === 'parked').length,
      quiet,
      paused: !!item.paused,
      connection: item.seen === null ? 'unknown' : item.seen === 0 ? 'connected' : 'disconnected',
      ...(item.seen === null ? {} : { last_contact: ago(item.seen) }),
      ...(all.length ? { last_job_change: ago(Math.min(...all.map((job) => job.updated))) } : {}),
      roles: item.role ? [item.role] : [],
      waiting_on: waits,
      job_ids: jobs.slice(0, 5).map((job) => jobID(at, job.key)),
      note_ids: notes.slice(0, 5),
      pending_notes: notes.length,
      messages_to_forward: at.messages.filter((message) => message.to === item.key && waitsFor(message)).length,
      can_retire: !jobs.length && !notes.length,
      retirement_blockers: [...(jobs.length ? ['jobs'] : []), ...(notes.length ? ['notes'] : [])],
      chat_archive:
        item.seen === null || item.role === 'coordinator' ? 'none' : item.role ? 'coordinator_notice' : 'wake_helper',
    },
  };
}

function workerAnswer(at: DemoProject, [selected, ...rest]: string[], query: URLSearchParams): DemoAnswer {
  if (!selected) {
    const view = query.get('view');
    if (view)
      return ok(
        paged(
          at.workers
            .filter((item) => !item.retired)
            .map((item) => managementWorker(at, item))
            .filter((item) => view === 'management' || item.management?.group === view),
          query,
        ),
      );
    const retired = query.get('include_retired') === 'true';
    return ok(
      paged(
        at.workers.filter((item) => retired || !item.retired).map((item): Worker => workerOf(at, item)),
        query,
      ),
    );
  }
  if (selected === 'presence') {
    const asked = (query.get('worker_ids') ?? '').split(',');
    return ok({
      project_id: at.project.id,
      evaluated_at: demoNow,
      observed_since: ago(30 * days),
      complete: true,
      items: asked.map((worker) => {
        const seen = at.workers.find((item) => workerRef(at, item.key) === worker)?.seen ?? null;
        return { worker_id: worker, attached: seen === 0, last_seen_at: seen === null ? null : ago(seen) };
      }),
    });
  }
  const found = at.workers.find((item) => workerRef(at, item.key) === selected);
  if (!found) return missing;
  const by = { actor_id: actor, actor_worker_id: workerRef(at, at.workers[0].key) };
  const primary = found.primary ? jobID(at, found.primary) : '';
  switch (rest.join('/')) {
    case '':
      return ok(workerOf(at, found));
    case 'primary-job':
      return ok({ worker_id: selected, revision: primary ? 3 : 0, job_id: primary });
    case 'primary-job/history':
      return ok(
        paged(
          primary
            ? (['selected', 'cleared', 'job_reassigned'] as const).map((reason, index) => ({
                worker_id: selected,
                revision: 3 - index,
                job_id: reason === 'selected' ? primary : '',
                ...by,
                reason,
                created_at: ago((index + 1) * days),
              }))
            : [],
          query,
        ),
      );
    case 'pause':
      return ok({
        worker_id: selected,
        revision: found.paused ? 1 : 0,
        paused: !!found.paused,
        reason: found.paused ?? '',
      });
    case 'wake-location':
      return ok(
        found.retired || found.seen === null
          ? { worker_id: selected, revision: 0 }
          : {
              worker_id: selected,
              revision: 1,
              ...(found.role === 'coordinator'
                ? { kind: 'routine', target: id('trig', found.key) }
                : { kind: found.role ? 'claude' : 'codex', host: 'workstation', target: id('chat', found.key) }),
              claimed_at: ago(2 * days),
            },
      );
    case 'pause/history':
      return ok(
        paged(
          found.paused
            ? [
                {
                  worker_id: selected,
                  revision: 1,
                  paused: true,
                  reason: found.paused,
                  ...by,
                  created_at: ago(3 * hours),
                },
              ]
            : [],
          query,
        ),
      );
    case 'role-brief':
      return ok({
        worker_id: selected,
        revision: found.brief ? 1 : 0,
        body: found.brief ?? '',
        ...(found.brief ? { updated_at: ago(9 * days) } : {}),
      });
    case 'retirement': {
      const jobs = at.jobs
        .filter((job) => job.worker === found.key && job.status !== 'completed')
        .map((job) => jobID(at, job.key));
      const notes = managementNotes(at, found.key);
      const messages = at.messages.filter((item) => item.to === found.key && !item.acknowledged);
      const list = (ids: string[]) => ({ count: ids.length, ids });
      return ok({
        worker_id: selected,
        retired: !!found.retired,
        can_retire: !found.retired && !jobs.length && !notes.length,
        blockers: { jobs: list(jobs), notes: list(notes) },
        messages_to_forward: list(messages.map((item) => messageID(at, item.key))),
      });
    }
  }
  return missing;
}

// Reviews.
const snapshotOf = (at: DemoProject) => id('review_snapshot', handleOf(at));
const frame = (at: DemoProject) => ({
  project_id: at.project.id,
  revision: 12,
  snapshot_id: snapshotOf(at),
  source: 'native',
  observed_at: ago(1),
  recorded_at: ago(1),
});
const done = (pull: ReviewPullSummary) => pull.state === 'merged' || pull.state === 'closed';
const finishedAt = (pull: ReviewPullSummary) => pull.merged_at ?? pull.closed_at ?? '';
const queueOf = (at: DemoProject) =>
  at.pulls.map(({ pull }) => pull).sort((a, b) => (a.queue_position ?? 0) - (b.queue_position ?? 0));
const openPulls = (at: DemoProject) => queueOf(at).filter((pull) => !done(pull));

function nextOf(at: DemoProject) {
  const open = openPulls(at);
  const [first] = open;
  const place = (pull: ReviewPullSummary) => ({
    pull_number: pull.number,
    head_sha: pull.head_sha,
    base_sha: pull.base_sha,
    base_ref: pull.base_ref,
  });
  return {
    project_id: at.project.id,
    configured: true,
    repository_id: 1,
    configuration_revision: 2,
    policy_revision: 2,
    snapshot_id: snapshotOf(at),
    queue: open.map((pull) => pull.number),
    channels: (['hosted', 'cli'] as const).map((channel) => {
      const next = { state: 'complete', ...at.next?.[channel] };
      const pull = open.find((item) => item.number === next.pull_number);
      return {
        channel,
        ...(first ? { queued_priority: place(first) } : {}),
        ...(pull ? place(pull) : {}),
        ...next,
      };
    }),
  };
}
function progressAnswer(at: DemoProject, query: URLSearchParams): DemoAnswer {
  const items = (query.get('pull_numbers') ?? '').split(',').map((number) => {
    const found = at.pulls.find((item) => item.pull.number === Number(number));
    return (
      found && {
        pull_number: found.pull.number,
        channels: found.unreadable ? [] : [found.hosted, found.cli],
        ...(found.unreadable ? { unreadable: true } : {}),
        ...(found.incoming === undefined ? {} : { incoming_routes_pending: found.incoming }),
        ...(found.fullCIWaits ? { full_ci_stack_wait: true } : {}),
      }
    );
  });
  if (items.includes(undefined)) return missing;
  return ok({
    project_id: at.project.id,
    evaluated_at: demoNow,
    items,
    ...(at.hostedHold ? { hosted_lane_hold: at.hostedHold } : {}),
    ...(at.hostedCooldownUntil ? { hosted_cooldown_until: at.hostedCooldownUntil } : {}),
  });
}
function recordHoldsAnswer(at: DemoProject): DemoAnswer {
  return ok({
    items: at.pulls.flatMap((item) => item.recordHolds ?? []),
    coordinator_asked: true,
    can_fix: true,
  });
}
const pausedPull = (at: DemoProject, number: number) => {
  const reason = at.pausedPulls?.[number];
  return {
    project_id: at.project.id,
    pull_number: number,
    revision: reason === undefined ? 0 : 1,
    paused: reason !== undefined,
    reason: reason ?? '',
    ...(reason === undefined ? {} : { actor_id: actor, updated_at: ago(6 * hours) }),
  };
};
type RouteItem = {
  id: string;
  kind: string;
  state: string;
  title: string;
  source_pull_numbers: number[];
  target_pull_number?: number;
};
const routeItems = (at: DemoProject) =>
  ((at.reads['reviews/routed-findings'] as { items: RouteItem[] } | undefined)?.items ?? []) as RouteItem[];
const allRuns = (at: DemoProject) => at.pulls.flatMap((item) => item.runs);
const anchorOf = (at: DemoProject, number: number, head: string) => ({
  repository_id: 1,
  repository: at.project.repository,
  pull_number: number,
  candidate_sha: head,
  base_sha: baseOf(handleOf(at)),
  parent_sha: baseOf(handleOf(at)),
  parent_pull_number: 0,
  base_ref: 'main',
  merge_base_sha: baseOf(handleOf(at)),
  patch_sha256: sha('patch').padEnd(64, '0'),
  observed_at: ago(6 * hours),
});
function routeAnswer(at: DemoProject, selected: string): DemoAnswer {
  const listed = routeItems(at).find((item) => item.id === selected && item.kind !== 'carried');
  let source: { run?: DemoRun; finding: number; value?: ReviewFinding } | undefined;
  for (const run of allRuns(at)) {
    const finding = run.findings.findIndex((item) => item.route?.id === selected);
    if (finding >= 0) source = { run, finding, value: run.findings[finding] };
  }
  if (!listed && !source) return missing;
  const known = source?.value?.route;
  const state = listed?.state ?? 'open';
  const fixed = state === 'fixed';
  const disposition =
    known?.disposition ?? (fixed ? 'accepted' : state === 'rejected' || state === 'deferred' ? state : 'unadjudicated');
  const decided = disposition !== 'unadjudicated';
  const target = known?.target_pull_number ?? listed?.target_pull_number ?? 0;
  const from = source?.run?.pull_number ?? listed?.source_pull_numbers[0] ?? 0;
  const head = source?.run?.head_sha ?? sha('route');
  const title = source?.value?.title ?? listed!.title;
  const detail = source?.value?.detail ?? 'Found while reviewing the earlier PR, but it belongs with the later one.';
  const shared = {
    id: selected,
    project_id: at.project.id,
    target_pull_number: target,
    revision: 1,
    disposition,
    routing_reason: 'Belongs with the later work.',
    routing_actor_id: actor,
    reason: decided ? (known?.reason ?? 'Looked at in the receiving PR.') : '',
    actor_id: decided ? actor : '',
    decided_at: decided ? ago(4 * hours) : '',
    fix_sha: fixed ? sha('route/fix') : '',
    proof_note: fixed ? 'Covered by a new test.' : '',
    fixed_at: fixed ? ago(3 * hours) : '',
    created_at: ago(5 * hours),
    updated_at: ago(3 * hours),
  };
  if (listed?.kind === 'entry') return ok({ entry: { ...shared, title, detail, origin_pull_number: from } });
  return ok({
    route: {
      ...shared,
      repository_id: 1,
      source_evidence_id: source?.run?.source_run_id ?? id('review_evidence', selected),
      finding: source?.finding ?? 0,
      source_pull_number: from,
      source_head_sha: head,
      state: known?.state ?? 'active',
    },
    source_anchor: anchorOf(at, from, head),
    source_finding: {
      finding: source?.finding ?? 0,
      title,
      detail,
      severity: source?.value?.severity ?? 'medium',
      path: 'src/reader/position.ts',
      start_line: 41,
      end_line: 48,
    },
  });
}
function obligationAnswer(at: DemoProject, selected: string | undefined, query: URLSearchParams): DemoAnswer {
  const carried = routeItems(at).filter((item) => item.kind === 'carried');
  const status = (item: RouteItem) => (item.state === 'resolved' ? 'resolved' : 'open');
  if (!selected) {
    const number = Number(query.get('pull_number'));
    return ok({
      items: carried
        .filter((item) => status(item) === query.get('status') && item.source_pull_numbers.includes(number))
        .map((item, index) => ({
          id: item.id,
          namespace: 'old-review-tool',
          source_key: `finding-${index + 1}`,
          kind: 'finding',
          status: status(item),
          revision: 1,
          affected_pull_numbers: item.source_pull_numbers,
        })),
    });
  }
  const item = carried.find((entry) => entry.id === selected);
  if (!item) return missing;
  return ok({
    id: selected,
    project_id: at.project.id,
    source: { namespace: 'old-review-tool', repository_id: 1, snapshot_sha256: 'b'.repeat(64) },
    source_revision: 1,
    affected_pull_numbers: item.source_pull_numbers,
    original: {
      source_key: 'finding-1',
      kind: 'finding',
      affected_pull_numbers: item.source_pull_numbers,
      summary: item.title,
      evidence: ['Copied from the old review tool.'],
      original_status: 'open',
    },
    status: status(item),
    revision: 1,
    actor_id: actor,
    worker_id: '',
    created_at: ago(20 * days),
    resolution:
      status(item) === 'open'
        ? null
        : {
            revision: 2,
            reason: 'Fixed in the later PR.',
            evidence: ['Covered by a new test.'],
            actor_id: actor,
            worker_id: '',
            resolved_at: ago(2 * days),
          },
  });
}
function unreadAnswer(at: DemoProject, selected: string): DemoAnswer {
  const owner = at.pulls.find((item) =>
    item.attempts.some(
      (attempt) => attempt.source_attempt_id === selected && attempt.reason === 'hosted_finished_incomplete',
    ),
  );
  if (!owner) return missing;
  return ok({
    status: 'couldnt_read',
    attempt_id: selected,
    attempt_revision: 3,
    operation_id: id('review_operation', selected),
    pull_number: owner.pull.number,
    round: 1,
    head_sha: owner.pull.head_sha,
    released: false,
    comments: [
      { kind: 'review', comment_id: 1, review_id: 1, created_at: ago(82), body: '**Actionable comments posted: 1**' },
      {
        kind: 'review_comment',
        comment_id: 2,
        path: 'src/reader/position.ts',
        start_line: 41,
        line: 48,
        created_at: ago(81),
        body: 'The saved position is read before the page is laid out.',
      },
      { kind: 'issue_comment', comment_id: 3, created_at: ago(80), body: 'Review finished.', truncated: true },
    ],
    comments_omitted: 2,
    next_action: 'Record the findings by hand.',
  });
}
const diagnostics = [
  'check_observed',
  'not_observed',
  'check_evidence_unavailable',
  'result_unavailable',
  'abandoned_locally',
  'closed_by_administrator',
];
function diagnosticAnswer(at: DemoProject, number: number, selected: string): DemoAnswer {
  const hosted = at.pulls.flatMap((item) =>
    item.attempts.filter((attempt) => attempt.channel === 'hosted' && !attempt.source_run_id),
  );
  const index = hosted.findIndex((attempt) => attempt.source_attempt_id === selected);
  if (index < 0) return missing;
  const state = diagnostics[index % diagnostics.length];
  return ok({
    attempt_id: selected,
    pull_number: number,
    head_sha: hosted[index].head_sha,
    state,
    ...(state === 'check_observed' ? { observed_at: ago(7) } : {}),
  });
}
function policyAnswer(at: DemoProject, evidence: string): DemoAnswer {
  const owner = at.pulls.find((item) => item.runs.some((run) => run.source_run_id === evidence));
  if (!owner) return missing;
  const lanes = [owner.hosted, owner.cli];
  const configured = lanes.some((lane) => lane.configured);
  const held = lanes.some((lane) => lane.pending > 0 || lane.fixes_pending);
  return ok({
    project_id: at.project.id,
    evidence_id: evidence,
    anchor: anchorOf(at, owner.pull.number, owner.pull.head_sha),
    source: 'captured_comparison',
    policy_revision: 2,
    evaluated_at: ago(2),
    state: !configured ? 'unconfigured' : held ? 'held' : 'sufficient',
    channels: configured
      ? lanes.map((lane) => ({ channel: lane.channel, covered: lane.used > 0, pending: lane.pending > 0 }))
      : [],
  });
}
// Only PRs with fixes due keep open GitHub threads in the demo.
function threadsAnswer(at: DemoProject, number: number): DemoAnswer {
  const found = at.pulls.find((item) => item.pull.number === number);
  if (!found?.hosted.fixes_pending) return refuse(409, 'reviews_readiness_unavailable', 'No GitHub facts are kept.');
  const { pull } = found;
  return ok({
    project_id: at.project.id,
    refresh_id: id('review_refresh', String(number)),
    source: 'observed_comparison',
    configuration_revision: 2,
    policy_revision: 2,
    source_observed_at: ago(3),
    evaluated_at: ago(2),
    target: {
      repository_id: 1,
      repository_name: at.project.repository,
      pull_number: number,
      head_sha: pull.head_sha,
      base_sha: pull.base_sha,
      base_ref: pull.base_ref,
      parent_pull_number: 0,
      parent_sha: '',
      observed_at: ago(3),
    },
    state: 'held',
    reasons: ['review_threads_unresolved'],
    channels: [found.hosted, found.cli].map((lane) => ({
      channel: lane.channel,
      covered: lane.used > 0,
      pending: lane.pending > 0,
    })),
    ci: {
      state: 'success',
      reason: '',
      selection: 'head',
      selected_commit_sha: pull.head_sha,
      merge_state: 'clean',
      observed_at: ago(3),
      required: 4,
      satisfied: 4,
      failed: 0,
      pending: 0,
      unproven: 0,
    },
    review_state: {
      state: 'complete',
      reason: '',
      observed_at: ago(3),
      pull_state: 'OPEN',
      draft: false,
      mergeable: 'MERGEABLE',
      merge_state_status: 'CLEAN',
      review_decision: null,
      total_threads: 3,
      unresolved_current: 2,
      unresolved_outdated: 0,
    },
  });
}
function pullAnswer(at: DemoProject, [number, section, selected]: string[], query: URLSearchParams): DemoAnswer {
  const found = at.pulls.find((item) => item.pull.number === Number(number));
  if (!found) return missing;
  const recent = <T extends { started_at: string }>(items: T[]) =>
    [...items].sort((a, b) => b.started_at.localeCompare(a.started_at));
  switch (section) {
    case undefined:
      return ok({ ...frame(at), pull: found.pull });
    case 'runs': {
      const channel = query.get('channel');
      const runs = recent(found.runs).filter((run) => !channel || run.channel === channel);
      return ok({
        ...frame(at),
        ...paged(
          runs.map(({ findings: _, ...run }) => run),
          query,
          20,
        ),
      });
    }
    case 'attempts':
      return ok({ ...frame(at), ...paged(recent<ReviewAttemptItem>(found.attempts), query, 20) });
    case 'scheduling':
      return ok(pausedPull(at, found.pull.number));
    case 'hosted-attempt':
      return diagnosticAnswer(at, found.pull.number, selected);
  }
  return missing;
}
function reviewAnswer(at: DemoProject, path: string[], query: URLSearchParams): DemoAnswer {
  const [area, selected, section] = path;
  const queue = queueOf(at);
  const project_id = at.project.id;
  switch (area) {
    case 'queue': {
      const view = query.get('view');
      const history = view === 'merged' || view === 'finished';
      const items = history
        ? queue
            .filter((pull) => pull.state === 'merged' || (view === 'finished' && pull.state === 'closed'))
            .sort((a, b) => finishedAt(b).localeCompare(finishedAt(a)))
        : queue.filter((pull) => view !== 'active' || !done(pull));
      const head = queue.find((pull) => !done(pull));
      return ok({
        ...frame(at),
        observer: at.observer ? { state: at.observer } : { state: 'running', started_at: ago(2 * days) },
        ...(!history && head?.state === 'open' ? { head_position: head.queue_position } : {}),
        configured: true,
        ...paged(items, query, 20),
      });
    }
    case 'next':
      return ok(nextOf(at));
    case 'rounds':
      return progressAnswer(at, query);
    case 'record-holds':
      return recordHoldsAnswer(at);
    case 'scheduling':
      return ok({
        paused_pulls: Object.keys(at.pausedPulls ?? {}).map((number) => pausedPull(at, Number(number))),
        project_id,
        revision: 2,
        automatic_hosted: at.automatic?.hosted ?? false,
        automatic_cli: at.automatic?.cli ?? false,
        ...(at.automatic?.reason ? { reason: at.automatic.reason } : {}),
        updated_at: ago(8 * days),
      });
    case 'queue-priority':
      return ok({
        project_id,
        revision: 1,
        priority_pulls: queue.filter((pull) => pull.priority).map((pull) => pull.number),
      });
    case 'queue-sorting':
      return ok({ project_id, revision: 1, mode: 'auto', writable: true });
    case 'routed-findings': {
      const number = Number(query.get('pull_number') ?? 0);
      const listed = at.reads['reviews/routed-findings'] as { counts?: { open_major?: number } } | undefined;
      const items = routeItems(at).filter(
        (item) => !number || item.source_pull_numbers.includes(number) || item.target_pull_number === number,
      );
      const count = (state: string) => items.filter((item) => item.state === state).length;
      return ok({
        ...listed,
        project_id,
        view: number ? 'pull' : 'attention',
        pull_number: number,
        counts: {
          open: count('open'),
          open_major: number ? 0 : (listed?.counts?.open_major ?? 0),
          fixed: count('fixed'),
          rejected: count('rejected'),
          deferred: count('deferred'),
          resolved: count('resolved'),
        },
        ...paged(items, query),
      });
    }
    case 'deferred': {
      const number = Number(query.get('pull_number') ?? 0);
      const listed = at.reads['reviews/deferred'] as { items: { pull_number: number }[] } | undefined;
      const items = (listed?.items ?? []).filter((item) => !number || item.pull_number === number);
      return ok({
        project_id,
        ...(number ? { pull_number: number } : {}),
        total: items.length,
        ...paged(items, query),
      });
    }
    case 'adoption-obligations':
      return obligationAnswer(at, selected, query);
    case 'routes':
      return routeAnswer(at, selected);
    case 'attempts':
      return unreadAnswer(at, selected);
    case 'evidence':
      return policyAnswer(at, selected);
    case 'source':
      return threadsAnswer(at, Number(selected));
    case 'pulls':
      return pullAnswer(at, [selected, section, ...path.slice(3)], query);
    case 'runs': {
      const run = allRuns(at).find((item) => item.id === selected);
      if (!run) return missing;
      const { findings, ...summary } = run;
      const round =
        run.outcome === 'completed'
          ? allRuns(at).filter(
              (item) =>
                item.pull_number === run.pull_number &&
                item.channel === run.channel &&
                item.outcome === 'completed' &&
                item.started_at <= run.started_at,
            ).length
          : undefined;
      return ok({ ...frame(at), pull_number: run.pull_number, run: summary, findings, ...(round ? { round } : {}) });
    }
  }
  return missing;
}

function searchAnswer(at: DemoProject, query: URLSearchParams): DemoAnswer {
  const words = (query.get('q') ?? '').toLowerCase().split(/\s+/u).filter(Boolean);
  const kind = query.get('kind') ?? undefined;
  const matches = (...texts: string[]) => words.every((word) => texts.join(' ').toLowerCase().includes(word));
  const every = [
    ...at.jobs
      .filter((job) => matches(job.title, job.brief, job.summary))
      .map((job) => ({
        kind: 'job',
        id: jobID(at, job.key),
        title: job.title,
        snippet: job.summary,
        field: 'progress',
        status: job.status,
        worker_id: workerRef(at, job.worker),
        at: ago(job.updated),
      })),
    ...at.notes
      .filter((note) => matches(note.body))
      .map((note) => ({
        kind: 'note',
        id: noteID(at, note.key),
        title: note.body,
        snippet: '',
        field: 'body',
        status: note.status,
        ...(note.job ? { job_id: jobID(at, note.job) } : {}),
        at: ago(note.at),
      })),
    ...allRuns(at).flatMap((run) =>
      run.findings.flatMap((finding, index) =>
        matches(finding.title, finding.detail)
          ? [
              {
                kind: 'finding',
                id: run.id,
                finding: index,
                source_finding_id: finding.source_finding_id,
                title: finding.title,
                snippet: finding.detail,
                field: 'detail',
                status: finding.disposition,
                severity: finding.severity,
                pull_number: run.pull_number,
                channel: run.channel,
                at: run.finished_at,
              },
            ]
          : [],
      ),
    ),
  ];
  const count = (value: string) => every.filter((item) => item.kind === value).length;
  return ok({
    project_id: at.project.id,
    query: query.get('q') ?? '',
    ...(kind ? { kind } : {}),
    counts: { job: count('job'), note: count('note'), finding: count('finding') },
    // Without a kind, the answer has the first few of each and no next page.
    ...(kind
      ? paged(
          every.filter((item) => item.kind === kind),
          query,
          20,
        )
      : {
          items: ['job', 'note', 'finding'].flatMap((value) =>
            every.filter((item) => item.kind === value).slice(0, Number(query.get('limit') ?? 5)),
          ),
          has_more: false,
        }),
  });
}

// The demo projects work develop first with the standard amount of review.
const workStyleSettings: Record<string, string | undefined> = Object.fromEntries(
  Object.entries(workStyles.styles.find(({ id }) => id === 'develop')!.values).filter(
    ([key, value]) => value !== settings.find((item) => item.key === key)?.default,
  ),
);
function workStyleAnswer(): DemoAnswer {
  const values = Object.fromEntries(
    ['develop', 'standard'].flatMap((id) =>
      [...workStyles.styles, ...workStyles.amounts]
        .filter((item) => item.id === id)
        .flatMap(({ values }) => Object.entries(values)),
    ),
  );
  return ok({
    ...workStyles,
    current: { style: 'develop', amount: 'standard', values },
    reviews: 'ready',
    main_branch: 'main',
    branch: 'develop',
    suggested: {
      style: 'develop',
      reason: "This repository has a develop branch with work that isn't in main yet.",
    },
    basis: '0'.repeat(64),
  });
}

function settingAnswer(at: DemoProject, [selected, section]: string[], query: URLSearchParams): DemoAnswer {
  if (!selected) return ok({ settings });
  const descriptor = settings.find((item) => item.key === selected);
  if (!descriptor) return missing;
  // Most set values are the project's own and one is the whole instance's, so each source shows.
  const own = workStyleSettings[selected];
  const set = own ?? (selected === 'settings.review.summary_posts' ? 'on' : undefined);
  const scope = set === undefined ? 'default' : own ? 'project' : 'instance';
  if (section) {
    const items =
      scope === query.get('scope')
        ? [{ revision: 1, set: true, value: set, actor_id: actor, created_at: ago(9 * days) }]
        : [];
    return ok(paged(items, query));
  }
  const at1 = (name: string) => (scope === name ? { value: set, revision: 1 } : { revision: 0 });
  return ok({
    descriptor,
    value: set ?? descriptor.default,
    scope,
    vetoed: false,
    instance: at1('instance'),
    project: at1('project'),
  });
}

const quietHealth = (at: DemoProject) => ({
  visible: true,
  operators_configured: true,
  operations_home_project_id: projects[0].project.id,
  issues: [],
  stuck_work: [],
  page: { has_more: false },
  ...(at.reads['health/issues'] as object | undefined),
});
type Listed = { id: string; state: string };

function read(at: DemoProject, path: string, query: URLSearchParams): DemoAnswer {
  const [area, ...rest] = path.split('/');
  switch (area) {
    case '':
      return ok(at.project);
    case 'presentation':
      return rest.length
        ? ok({
            revision: Number(rest[1]),
            actor_id: actor,
            created_at: ago(9 * days),
            state: { ...presentationOf(at), revision: Number(rest[1]) },
          })
        : ok({ presentation: presentationOf(at), event_cursor: 'demo' });
    case 'delivery': {
      const cards = query.get('view') === 'cards';
      const rows = at.workers
        .filter((item) => !item.retired)
        .map((item) => ({
          id: workerRef(at, item.key),
          project_id: at.project.id,
          name: item.name,
          primary_job_id: item.primary ? jobID(at, item.primary) : '',
          paused: !!item.paused,
          pause_reason: item.paused ?? '',
          pause_reason_truncated: false,
        }));
      const jobs = at.jobs
        .filter((job) => job.status !== 'completed')
        .sort((a, b) => openOrder.indexOf(a.status) - openOrder.indexOf(b.status) || a.updated - b.updated)
        .map((job) => deliveryJob(at, job, cards));
      return ok({ workers: paged(rows, query, 50, 'worker_'), jobs: paged(jobs, query, 50, 'job_') });
    }
    case 'jobs':
      return jobAnswer(at, rest, query);
    case 'notes':
      return noteAnswer(at, rest, query);
    case 'map':
      return mapAnswer(at, rest, query);
    case 'workers':
      return workerAnswer(at, rest, query);
    case 'reviews':
      return reviewAnswer(at, rest, query);
    case 'search':
      return searchAnswer(at, query);
    case 'work-style':
      return workStyleAnswer();
    case 'settings':
      return settingAnswer(at, rest, query);
    case 'roles':
      if (rest[1] === 'history') {
        const holder = at.workers.find((item) => item.role === rest[0]);
        return ok({
          role: rest[0],
          items: holder
            ? [
                {
                  revision: 1,
                  worker_id: workerRef(at, holder.key),
                  actor_id: actor,
                  actor_worker_id: '',
                  created_at: ago(9 * days),
                },
              ]
            : [],
          cursor: '',
          has_more: false,
        });
      }
      return ok({
        items:
          at.reads.roles ??
          at.workers
            .filter((item) => item.role)
            .map((item) => ({
              role: item.role!,
              worker_id: workerRef(at, item.key),
              state: 'held',
              revision: 1,
              updated_at: ago(9 * days),
            })),
      });
    case 'inbox': {
      const [from, kind] = [query.get('from'), query.get('kind')];
      const rows = newestFirst(at.messages)
        .filter(
          (message) =>
            workerRef(at, message.to) === rest[0] &&
            (!from || (from === 'controller') === !!message.controller) &&
            (!kind || kind === (message.kind ?? 'report')) &&
            (query.get('unread') !== 'true' || !message.seen) &&
            (query.get('unacknowledged') !== 'true' || waitsFor(message)) &&
            (query.get('handled') !== 'true' || !waitsFor(message)),
        )
        .map((message) => inboxRow(at, message));
      const inbox = paged(rows, query);
      return ok(rest[1] === 'snapshot' ? { inbox, event_cursor: 'demo' } : inbox);
    }
    case 'worker-inboxes':
      return ok(workerInboxes(at));
    case 'conversations':
      return threadPage(at, rest[0], query);
    case 'my-questions':
      if (query.get('view') === 'delivery') {
        const mine = myQuestions.needs_answer.filter((q) => q.project_id === at.project.id);
        return ok({
          needs_answer_count: myQuestions.needs_answer_count,
          project_count: mine.length,
          items: mine.slice(0, 3).map(({ id, question, job_title }) => ({ id, question, title: job_title })),
        });
      }
      if (query.get('view') === 'history')
        return ok({ items: myQuestions.closed, files: myQuestions.files, has_more: false });
      return ok(query.get('view') === 'count' ? { needs_answer_count: myQuestions.needs_answer_count } : myQuestions);
    case 'question-devices':
      return ok({ key: '', devices: [] });
    case 'page-questions': {
      const page = query.get('page');
      const pageID = query.get('page_id') ?? '';
      return ok({
        project_id: at.project.id,
        items: [],
        truncated: false,
        ...(at.reads[`page-questions/${page}/${pageID}`] as object | undefined),
        to: page === 'worker' ? workerGoesTo(at, pageID) : messageGoesTo(at, page === 'job' ? pageID : undefined),
      });
    }
    case 'changes':
      return ok(at.reads.changes ?? { project_id: at.project.id, days: 14, items: [] });
    case 'publication':
      return ok(publicationOf(at));
    case 'credentials':
      return ok(at.reads.credentials ?? { items: [] });
    case 'backup-health':
      return ok(
        at.reads['backup-health'] ?? {
          version: 1,
          checked_at: ago(1),
          local: { state: 'healthy', last_success_at: ago(35) },
          offsite: [],
        },
      );
    case 'health': {
      if (path === 'health/phone-alerts') return ok(at.reads[path] ?? { items: [] });
      if (path === 'health/computers') return ok(at.reads[path] ?? { project_id: at.project.id, items: [] });
      const list = quietHealth(at);
      const issues = list.issues as Listed[];
      if (rest[1]) {
        const issue = at.reads[path] ?? issues.find((item) => item.id === rest[1]);
        return issue ? ok(issue) : missing;
      }
      return ok({
        ...list,
        issues: query.get('state') === 'all' ? issues : issues.filter((item) => item.state === 'open'),
      });
    }
  }
  return missing;
}

export function respond(request: DemoRequest): DemoAnswer {
  const url = new URL(request.url);
  const query = url.searchParams;
  const parts = url.pathname
    .replace(/^\/api\/v1\//u, '')
    .split('/')
    .filter(Boolean)
    .map(decodeURIComponent);
  const sent = () => JSON.parse(request.body || '{}') as Record<string, string>;
  if (parts[0] === 'instance') return ok({ instance_id: instance });
  if (parts[0] === 'browser-session' && parts[1] === 'adopt') return ok(sessionView(projects[0], sent().session_id));
  if (parts[0] === 'public') return publicAnswer(parts.slice(1));
  if (parts[0] !== 'projects') return missing;
  if (!parts[1]) return ok({ items: projects.map((item) => item.project), has_more: false });
  const at = projects.find((item) => item.project.id === parts[1] || item.project.handle === parts[1]);
  if (!at) return missing;
  if (parts[2] === 'browser-session') {
    const selector = request.headers.get('X-FC-Browser-Session') ?? '';
    if (parts[3] === 'switch') {
      const target = projects.find((item) => item.project.id === sent().project_id);
      return target ? ok(sessionView(target, sent().session_id)) : missing;
    }
    if (request.method === 'DELETE') return ok({ session_id: selector, logged_out: true });
    return ok(sessionView(at, sent().session_id ?? selector));
  }
  if (request.method === 'POST' && parts[2] === 'publication' && parts[3] === 'preview') {
    const input = JSON.parse(request.body || '{}') as { manifest: object };
    return ok({ ...input, content: { ...input.manifest, reviews: [] }, preview_sha256: '0'.repeat(64) });
  }
  if (request.method !== 'GET') return readOnly;
  if (parts.at(-1) === 'stream') return { status: 200, stream: true };
  const path = parts.slice(2).join('/');
  if (at.failing?.test(path)) return refuse(500, 'internal_error', 'This read fails on purpose.');
  return read(at, path, query);
}
// Lantern's page is fresh, the gallery's text is overdue a look, and the rest are private.
function publicationOf(at: DemoProject) {
  const shared = at.project.handle === publicProject;
  if (!shared && at !== gallery)
    return { revision: 0, enabled: false, manifest: null, refresh_error: '', confirmed_at: '' };
  const { content } = publicSnapshot(2);
  return {
    revision: 2,
    enabled: true,
    refresh_error: '',
    confirmed_at: ago(shared ? 3 * hours : 40 * days),
    manifest: {
      ...content,
      slug: at.project.handle,
      presentation: { ...content.presentation, name: at.project.name, headings: at.headings ?? {} },
      reviews: content.reviews.map(({ number, title, url }) => ({ number, title, url })),
    },
  };
}
function publicAnswer([area, address, section, revision]: string[]): DemoAnswer {
  if (address !== publicProject) return missing;
  if (area === 'project-locations') return ok({ slug: publicProject });
  if (section === 'events') return { status: 200, stream: true };
  // The demo opens signed in, so its public side stays the short page.
  if (section === 'view') {
    if (revision) return missing;
    const off = {
      project: false,
      reviews: false,
      hosted_findings: false,
      cli_findings: false,
      changes: false,
      jobs: false,
      workers: false,
    };
    return ok({ slug: publicProject, repository: '', ...off });
  }
  const latest = publicSnapshot(2);
  if (!section) return ok(latest);
  if (revision) return Number(revision) <= 2 ? ok(publicSnapshot(Number(revision))) : missing;
  return ok({
    slug: publicProject,
    generation: latest.generation,
    items: [2, 1].map((item) => ({ revision: item, published_at: publicSnapshot(item).published_at })),
    has_more: false,
  });
}
