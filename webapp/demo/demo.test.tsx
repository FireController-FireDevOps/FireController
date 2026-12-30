// Two promises: the website accepts every made-up answer, and every state the
// website knows has an example. A new status fails here until the demo shows it.
import { readFileSync } from 'node:fs';
import type { ReactNode } from 'react';
import { afterAll, beforeAll, describe, expect, it, vi } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter, Route, Routes } from 'react-router';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { Api } from '../src/api';
import { BrowserActionMemory } from '../src/browser-actions';
import { Delivery } from '../src/delivery';
import { JobDetail, Jobs } from '../src/App';
import { apiShapes } from '../src/generated/api-types';
import { healthIssueLabel } from '../src/health-banner';
import { reviewChannelPosition, reviewQueueBadge, type NextReviews } from '../src/next-reviews';
import { validPublication } from '../src/publication-model';
import { validatePublicSnapshot } from '../src/public-site-api';
import { reviewAttemptStatus } from '../src/review-attempt-status';
import type { ReviewProgress } from '../src/review-progress';
import { ReviewQueueView, reviewQueueQuery } from '../src/review-workspace';
import { reviewProgressQuery } from '../src/review-progress-view';
import type { ReviewPullSummary } from '../src/types';
import { WorkspaceContext, type Session } from '../src/workspace';
import { demoNow, type DemoProject } from './data/build';
import { publicProject, publicSnapshot } from './data/public';
import { projects } from './data/world';
import { jobID, respond } from './respond';

const source = (path: string) => readFileSync(new URL(path, import.meta.url), 'utf8');
// Every read of this project fails on purpose, so it has nothing to check.
const working = projects.filter((item) => item.project.handle !== 'reads-fail');
const pageOf = { limit: 100 };

// Every string the website receives, by the shape and field that carries it.
const seen = new Map<string, Set<string>>();
type Fields = Record<string, string>;
const shapes = apiShapes as unknown as Record<string, Fields>;
function note(value: unknown, shape: string): void {
  if (value === null || value === undefined) return;
  if (shape.startsWith('[]')) return (value as unknown[]).forEach((item) => note(item, shape.slice(2)));
  for (const [field, kind] of Object.entries(shapes[shape])) {
    const inner = (value as Record<string, unknown>)[field];
    const at = `${shape}.${field}`;
    if (!seen.has(at)) seen.set(at, new Set());
    if (inner === undefined || inner === null) continue;
    const code = kind.replace(/^[?~]+/u, '');
    if (code === 's') seen.get(at)!.add(String(inner));
    else if (code.startsWith('@')) note(inner, code.slice(1));
    else if (code.startsWith('[]@')) note(inner, `[]${code.slice(3)}`);
  }
}
const keep = async <T,>(read: Promise<T>, shape: string): Promise<T> => {
  const value = await read;
  note(value, shape);
  return value;
};

async function open(at: DemoProject): Promise<Api> {
  const session = await Api.adoptBrowserSession(at.project.handle);
  const api = Api.resume(session.project_id, session.session_id, session.instance_id);
  await api.connectWithPresentation();
  return api;
}

// Every label the pages compute for a PR, and every text the queue page shows.
const labels = new Set<string>();
const lines = new Map<DemoProject, string>();
function labelLanes(pulls: ReviewPullSummary[], next: NextReviews, progress?: ReviewProgress): void {
  for (const pull of pulls) {
    const own = progress?.items.find((item) => item.pull_number === pull.number);
    const badge = reviewQueueBadge(pull, own);
    if (badge) labels.add(badge.text);
    for (const channel of ['hosted', 'cli'] as const) {
      const position = reviewChannelPosition(pull, next.snapshot_id!, channel, next, own);
      const attempt = [...pull.latest_attempts].reverse().find((item) => item.channel === channel);
      const lane = own?.channels.find((item) => item.channel === channel);
      const status = reviewAttemptStatus(attempt, lane, position, pull.state !== 'open', pull.head_sha);
      for (const item of [position, status]) if (item) labels.add(item.text);
    }
  }
}
// The text a visitor reads on each page that shows work, once its reads are in.
const visible = new Map<string, string>();
async function readPage(name: string, session: Session, path: string, route: string, page: ReactNode): Promise<void> {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const value = { session, key: ['visible', name], home: '', fail: () => {} };
  const draw = () =>
    renderToStaticMarkup(
      <MemoryRouter initialEntries={[path]}>
        <QueryClientProvider client={client}>
          <WorkspaceContext.Provider value={value}>
            <Routes>
              <Route path={route} element={page} />
            </Routes>
          </WorkspaceContext.Provider>
        </QueryClientProvider>
      </MemoryRouter>,
    );
  // Each drawing asks for what it still needs; answer that and draw again.
  for (let round = 0; ; round++) {
    const html = draw();
    const asked = client
      .getQueryCache()
      .getAll()
      .filter(({ state, options }) => state.status === 'pending' && options.queryFn);
    if (!asked.length || round === 5) {
      visible.set(name, html.replaceAll('&#x27;', "'").replace(/<[^>]*>/gu, '\n'));
      break;
    }
    await Promise.all(asked.map((query) => query.fetch().catch(() => undefined)));
  }
  client.clear();
}
async function readEverything(at: DemoProject): Promise<void> {
  const api = await open(at);
  const workers = await keep(
    api.workers({ ...pageOf, include_retired: true }).then((page) => page.items),
    '[]Worker',
  );
  if (workers.length) await keep(api.workerPresence(workers.map((item) => item.id)), 'WorkerPresence');
  await keep(api.projectRoles(), '[]ProjectRole');
  await keep(api.myQuestions(), 'MyQuestions');
  await keep(api.myQuestionHistory(), 'MyQuestionHistory');
  for (const { id } of workers) {
    await api.worker(id);
    await keep(api.workerPrimary(id), 'WorkerPrimary');
    await keep(
      api.workerPrimaryHistory(id, pageOf).then((page) => page.items),
      '[]WorkerPrimaryHistoryEntry',
    );
    await keep(api.workerPause(id), 'WorkerPause');
    await api.workerPauseHistory(id, pageOf);
    await keep(api.workerWakeLocation(id), 'WorkerWakeLocation');
    await api.workerRoleBrief(id);
    await api.workerRetirement(id);
    const inbox = await keep(
      api.inbox(id, pageOf).then((page) => page.items),
      '[]InboxItem',
    );
    await api.snapshot(id, pageOf);
    for (const item of inbox) await keep(api.thread(item.conversation_id, pageOf), 'ConversationPage');
  }
  await keep(api.delivery(), 'DeliverySnapshot');
  await api.delivery({ view: 'cards' });
  const latest = await api.jobs({ ...pageOf, status: 'active', latest: true });
  const active = at.jobs.filter((job) => job.status === 'active').sort((a, b) => a.updated - b.updated);
  expect(latest.page_count).toBe(Math.min(active.length, pageOf.limit));
  expect(latest.items.map((job) => job.id)).toEqual(active.slice(0, 5).map((job) => jobID(at, job.key)));
  for (const { id } of await keep(
    api.jobs(pageOf).then((page) => page.items),
    '[]JobSummary',
  )) {
    await keep(api.job(id), 'Job');
    await api.jobSummary(id);
    await api.jobLog(id, pageOf);
    await api.checkpointLatest(id);
    await api.checkpoints(id, pageOf);
    await api.jobUpdates(id, pageOf);
    await api.jobChecklist(id);
    await api.jobChecklistHistory(id, pageOf);
    await api.jobWorkstream(id);
    await api.jobWorkstreamHistory(id, pageOf);
    await keep(api.pageQuestions('job', id), 'PageQuestions');
  }
  for (const { id, revision } of await keep(
    api.notes({ ...pageOf, status: 'all' }).then((page) => page.items),
    '[]NoteSummary',
  )) {
    await keep(api.note(id), 'Note');
    await keep(
      api.noteHistory(id, pageOf).then((page) => page.items),
      '[]NoteHistorySummary',
    );
    for (let past = 1; past <= revision; past++) await keep(api.noteRevision(id, past), 'NoteRevision');
  }
  await api.projectMapEditorial();
  await keep(api.projectMapOverview(), 'ProjectMapOverview');
  for (const archived of [false, true])
    for (const { id } of await keep(
      api.projectMapEntries({ ...pageOf, archived }).then((page) => page.items),
      '[]ProjectMapSummary',
    )) {
      await keep(api.projectMapEntry(id), 'ProjectMapEntry');
      for (const { revision } of (await api.projectMapHistory(id, pageOf)).items)
        await api.projectMapRevision(id, revision);
    }
  await keep(api.changes(), 'JobChanges');
  await api.projectCredentials();
  await api.publication(validPublication);
  await api.projectRecord();
  await keep(api.backupHealth(), 'BackupHealth');
  await keep(api.computers(), 'Computers');
  await api.healthIssuesPage();
  const { issues } = await api.healthIssues(undefined, undefined, true);
  for (const { id } of issues) await api.healthIssue(id);
  for (const { key } of await api.settings()) {
    await api.setting(key);
    for (const scope of ['project', 'instance'] as const) await api.settingHistory(key, scope, pageOf);
  }
  for (const kind of [undefined, 'job', 'note', 'finding'] as const)
    await keep(api.search({ ...pageOf, query: 'a', kind }), 'SearchResults');
  await keep(api.workStyle(''), 'WorkStyleView');
  await api.queueSorting();
  await api.reviewQueuePriority();
  await keep(api.reviewScheduling(), 'ReviewScheduling');
  await api.reviewDeferredFindings(pageOf);
  for (const { id, kind } of (await api.reviewRoutedFindings(pageOf)).items) {
    if (kind === 'carried') await api.reviewObligation(id);
    else if (kind === 'entry') await api.reviewRouteEntry(id);
    else await api.reviewRoute(id);
  }
  for (const view of ['active', 'merged', 'finished'] as const) await api.reviewQueue({ ...pageOf, view });
  const queue = await keep(api.reviewQueue({ ...pageOf, view: 'recent' }), 'ReviewQueue');
  const next = await api.nextReviews();
  const asked = queue.items.length ? api.reviewProgress(queue.items.map((pull) => pull.number)) : undefined;
  const progress = at.failing ? await asked!.catch(() => undefined) : await asked;
  for (const { number } of queue.items) {
    await api.reviewPull(number);
    await api.pullScheduling(number);
    await api.reviewSourceReadiness(number);
    await api.reviewObligations(number, { ...pageOf, status: 'open' });
    await api.reviewRoutedFindings({ ...pageOf, pullNumber: number });
    await api.reviewDeferredFindings({ ...pageOf, pullNumber: number });
    await keep(api.pageQuestions('pull', String(number)), 'PageQuestions');
    for (const run of (await api.reviewRuns(number, { ...pageOf, view: 'timeline' })).items) {
      const { findings } = await keep(api.reviewRun(run.id), 'ReviewRunDetail');
      await keep(api.reviewPolicyAssessment(run.source_run_id), 'ReviewPolicyAssessment');
      for (const { route } of findings) if (route) await api.reviewRoute(route.id);
    }
    for (const attempt of (await keep(api.reviewAttempts(number, pageOf), 'ReviewAttempts')).items) {
      if (attempt.channel === 'hosted' && !attempt.source_run_id)
        await api.hostedAttemptDiagnostic(number, attempt.source_attempt_id, attempt.head_sha);
      if (attempt.reason === 'hosted_finished_incomplete') await api.hostedUnreadComments(attempt.source_attempt_id);
    }
  }
  labelLanes(queue.items, next, progress);
  // The queue page as a visitor sees it, with every PR on one page.
  const session = {
    api,
    controller: new AbortController(),
    actions: new BrowserActionMemory(),
    project: at.project,
  } as unknown as Session;
  const key = ['demo', at.project.id];
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, enabled: false, queryFn: () => new Promise(() => {}) } },
  });
  client.setQueryData(reviewQueueQuery(session, key, 'recent').queryKey, queue);
  client.setQueryData([...key, 'reviews', 'current', 'next'], next);
  if (progress) client.setQueryData(reviewProgressQuery(session, key, queue.items).queryKey, progress);
  const markup = renderToStaticMarkup(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <WorkspaceContext.Provider value={{ session, key, home: '/projects/demo', fail: () => {} }}>
          <ReviewQueueView />
        </WorkspaceContext.Provider>
      </QueryClientProvider>
    </MemoryRouter>,
  );
  client.clear();
  if (!at.failing) {
    const { handle } = at.project;
    await readPage(`${handle} Delivery`, session, '/', '/', <Delivery />);
    await readPage(`${handle} jobs`, session, '/jobs?status=all', '/jobs', <Jobs />);
    for (const { key, title } of at.jobs)
      await readPage(`${handle} job ${title}`, session, `/jobs/${jobID(at, key)}`, '/jobs/:jobId', <JobDetail />);
  }
  lines.set(at, markup.replaceAll('&#x27;', "'").replace(/<[^>]*>/gu, '\n'));
  api.close();
}

beforeAll(async () => {
  vi.useFakeTimers({ toFake: ['Date'] });
  vi.setSystemTime(new Date(demoNow));
  vi.stubGlobal('location', { origin: 'https://demo.example' });
  vi.stubGlobal('fetch', async (url: string, init: RequestInit = {}) => {
    const { status, body } = respond({
      method: init.method ?? 'GET',
      url,
      headers: new Headers(init.headers),
      body: String(init.body ?? ''),
    });
    return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });
  });
  for (const at of working) await readEverything(at);
}, 60_000);
afterAll(() => {
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

describe('the demo', () => {
  it('has a valid published page', () => {
    for (const revision of [1, 2])
      expect(validatePublicSnapshot(publicSnapshot(revision), publicProject, undefined, revision)).toBe(true);
  });

  it('shows every value the website knows for each field', () => {
    const missing: string[] = [];
    for (const [at, known] of knownValues()) {
      const found = seen.get(at);
      if (!found) {
        if (!Object.hasOwn(unread, at)) missing.push(`${at}: never read`);
        continue;
      }
      for (const value of known)
        if (!found.has(value) && !Object.hasOwn(unshown, `${at}=${value}`)) missing.push(`${at}=${value}`);
    }
    expect(missing).toEqual([]);
  });

  it('shows every label a review lane, CI pill or merge pill can have', () => {
    const shown = [...labels, ...[...lines.values()].flatMap((text) => text.split('\n').map((line) => line.trim()))];
    const starts = (label: string) => shown.some((line) => line === label || line.startsWith(`${label} `));
    expect(knownLabels().filter((label) => !starts(label))).toEqual([]);
  });

  // Behaviour B05. The exact time belongs in hover text, which `visible` and `lines` leave out.
  it('shows how long ago things happened, never a clock time', () => {
    const texts = [...visible, ...[...lines].map(([at, text]) => [`${at.project.handle} queue`, text] as const)];
    const clock = /\b\d{1,2}:\d{2}(?::\d{2})?\b|\b\d{4}-\d{2}-\d{2}(?:T|\b)|\b\d{1,2}\/\d{1,2}\/\d{4}\b/u;
    for (const [name, text] of texts)
      expect
        .soft(
          text.split('\n').filter((line) => clock.test(line)),
          name,
        )
        .toEqual([]);
    // A page that failed to load has no clock times either, so check that each kind shows ages.
    for (const kind of [' queue', ' Delivery', ' jobs', ' job '])
      expect(
        texts.some(([name, text]) => name.includes(kind) && /\b\d+[mhd] ago\b/u.test(text)),
        kind,
      ).toBe(true);
  });

  it('shows every kind of health alert', () => {
    const kinds = [...source('../src/health-banner.tsx').matchAll(/^ {2}([a-z_]+): '[A-Z]/gmu)].map(([, kind]) => kind);
    const all = projects.flatMap((at) => (at.reads['health/issues'] as { issues: { kind: string }[] })?.issues ?? []);
    expect(kinds.length).toBeGreaterThan(5);
    expect(kinds.filter((kind) => !all.some((issue) => issue.kind === kind))).toEqual([]);
    expect(all.map((issue) => healthIssueLabel(issue))).not.toContain('Instance issue');
  });

  it('shows every kind of job blocker', () => {
    const page = source('../src/App.tsx');
    const kinds = [...page.matchAll(/blocker\.kind === '([a-z_]+)'/gu)].map(([, kind]) => kind);
    const used = new Set(
      projects.flatMap((at) => at.jobs.flatMap((job) => job.blockers ?? [])).map((item) => item.kind),
    );
    expect([...kinds, 'text'].filter((kind) => !used.has(kind))).toEqual([]);
  });

  it('saves nothing and never signs the visitor out', () => {
    const url = `https://demo.example/api/v1/projects/${projects[0].project.id}/jobs`;
    for (const method of ['POST', 'PUT', 'PATCH', 'DELETE'])
      expect(respond({ method, url, headers: new Headers(), body: '{}' })).toMatchObject({
        status: 403,
        readOnly: true,
      });
  });
});

// Literal unions of the generated types: `ReviewRunSummary.outcome` can be 'completed', 'failed' and so on.
function knownValues(): Map<string, string[]> {
  const enums = new Map<string, string[]>();
  const literals = (type: string): string[] => [
    ...[...type.matchAll(/'([^']+)'/gu)].map(([, value]) => value),
    ...[...type.matchAll(/\b[A-Z]\w+\b/gu)].flatMap(([name]) => enums.get(name) ?? []),
  ];
  for (const file of ['../src/api-enums.ts', '../src/backup-health-model.ts'])
    for (const [, name, type] of source(file).matchAll(/export type (\w+) =([^;]+);/gu))
      enums.set(name, literals(type));
  const known = new Map<string, string[]>();
  for (const [, name, body] of source('../src/generated/api-types.ts').matchAll(
    /export interface (\w+)[^{]*\{\n([\s\S]*?)\n\}/gu,
  ))
    for (const [, field, type] of body.matchAll(/^ {2}(\w+)\??: (.+);$/gmu)) {
      const values = literals(type.replaceAll(/import\('[^']+'\)\./gu, ''));
      if (values.length && !type.startsWith('{')) known.set(`${name}.${field}`, values);
    }
  return known;
}

// Labels written in the code that names a lane, a CI pill or a merge pill.
function knownLabels(): string[] {
  const rows = source('../src/review-workspace.tsx');
  const between = (from: string, to: string) => rows.slice(rows.indexOf(from), rows.indexOf(to));
  const texts = [source('../src/review-attempt-status.ts'), source('../src/next-reviews.ts')].flatMap((code) =>
    [...code.matchAll(/\btext:([^,\n]*(?:\n\s+[?:][^,\n]*)*)/gu)].flatMap(([, value]) => [
      ...value.matchAll(/'([A-Z][^']*)'|`([A-Z][^`$]*)/gu),
    ]),
  );
  const pills = between('function reviewCIVerdict', 'const autoMergeMethods').matchAll(/label: '([^']+)'/gu);
  const merges = between('export function ReviewMergeStatus', 'const colours = {').matchAll(/\w+: '([A-Z][^']+)'/gu);
  return [
    ...new Set([
      ...texts.map(([, plain, template]) => (plain ?? template).replace(/[ ·]+$/u, '')),
      ...[...pills].map(([, label]) => label),
      ...[...merges].map(([, label]) => `Merge: ${label}`),
    ]),
  ];
}

// Values with no example, each with the reason.
const unread: Record<string, string> = {
  'QuestionReceipt.state': 'The demo saves nothing, so an answer never gets its receipt.',
  'WorkStyleReceipt.style': 'The demo saves nothing, so a way of working never gets its receipt.',
  'MessageEvent.type': 'Nothing happens in the demo, so its event streams stay empty.',
};
const unshown: Record<string, string> = {
  ...Object.fromEntries(
    [
      'WorkStyleCurrent.style=jobs',
      'WorkStyleCurrent.style=simple',
      'WorkStyleCurrent.style=stacked',
      'WorkStyleCurrent.amount=light',
      'WorkStyleCurrent.amount=thorough',
      'WorkStyleSuggestion.style=jobs',
      'WorkStyleSuggestion.style=simple',
      'WorkStyleSuggestion.style=stacked',
      'WorkStyleView.reviews=available',
      'WorkStyleView.reviews=unavailable',
    ].map((value) => [value, 'Every demo project works develop first; a visitor can pick the others on the page.']),
  ),
  'DeliveryJob.status=completed': 'The server sends Delivery open jobs only.',
  ...Object.fromEntries(
    ['ReviewAttemptSummary', 'ReviewAttemptItem', 'ReviewPullStackWait'].flatMap((shape) =>
      ['manual', 'subagent'].map((channel) => [
        `${shape}.channel=${channel}`,
        'Only Hosted and CLI reviews are queued and attempted; the others are recorded once done.',
      ]),
    ),
  ),
};
