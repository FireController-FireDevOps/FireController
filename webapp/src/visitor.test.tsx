import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter } from 'react-router';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { newPublicManifest } from './publication-model';
import { CompactReviewFinding } from './review-finding-display';
import type { JobSummary, ProjectMapOverview, ReviewFinding, WorkerInboxes } from './types';
import { visitorTabs } from './project-tabs';
import { VisitorApi, visitorAccessChanged, visitorCanLook, visitorParts, type VisitorParts } from './visitor-api';
import { VisitorWorkspace, type Visit } from './visitor';
import { BrowserActionMemory } from './browser-actions';
import { WorkspaceContext } from './workspace';

const all: VisitorParts = {
  slug: 'lantern',
  repository: 'demo/lantern',
  project: true,
  reviews: true,
  hosted_findings: true,
  cli_findings: true,
  changes: true,
  jobs: true,
  workers: true,
};
const none = Object.fromEntries(
  Object.entries(all).map(([name, value]) => [name, value === true ? false : value]),
) as unknown as VisitorParts;
const worker = `worker_${'a'.repeat(32)}`;
const now = new Date().toISOString();

const job = (title: string, status: JobSummary['status'] = 'active'): JobSummary => ({
  id: title.replaceAll(' ', '_'),
  title,
  worker_id: worker,
  status,
  revision: 0,
  progress_summary: '',
  progress_truncated: false,
  blocker: '',
  blocker_truncated: false,
  work: {
    state: '',
    last_moved_at: now,
    reason: '',
    approved_work: '',
    approved_by: '',
  } as unknown as JobSummary['work'],
});

function visitOf(parts: VisitorParts): Visit {
  return {
    content: {
      slug: 'lantern',
      presentation: { name: 'Lantern', brand_name: 'FireController', tagline: 'Read later.', headings: {}, theme: {} },
      description: 'A calm reading list.',
      links: [{ key: 'guide', label: 'Guide', url: 'https://example.com/guide' }],
      project_map: [],
      progress: [],
      worker_lanes: [],
      reviews: [],
    },
    session: {
      api: new VisitorApi(parts),
      visitor: parts,
      project: {
        id: 'lantern',
        handle: 'lantern',
        name: 'Lantern',
        repository: parts.repository,
        github_repository_id: 0,
      },
      instanceId: 'visitor',
      nonce: 'visitor-1',
      controller: new AbortController(),
      projectController: new AbortController(),
      worker: null,
      actions: new BrowserActionMemory(),
    } as unknown as Visit['session'],
  };
}

function draw(path: string, parts: VisitorParts = all, active = [job('Add offline reading')]): string {
  const client = new QueryClient();
  const key = ['fc', 'visitor-1', 'visitor', 'lantern', ''];
  client.setQueryData([...key, 'worker-inboxes'], {
    project_id: 'lantern',
    people_id: '',
    items: [
      {
        worker_id: worker,
        name: 'Fern',
        roles: ['coordinator'],
        questions: 0,
        messages: 0,
        notices: 0,
        active_jobs: active.length,
      },
    ],
  } satisfies WorkerInboxes);
  client.setQueryData([...key, 'jobs', 'visitor'], {
    active,
    blocked: [job('Move the server', 'blocked')],
  });
  client.setQueryData([...key, 'changes'], {
    project_id: 'lantern',
    days: 14,
    items: [{ job_id: 'job_one', title: 'Faster search', body: 'Results show at once.', at: now }],
  });
  client.setQueryData([...key, 'map-overview'], {
    project_id: 'lantern',
    areas: [],
    pieces: [],
    active_jobs: 0,
  } satisfies ProjectMapOverview);
  return renderToStaticMarkup(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={client}>
        <VisitorWorkspace visit={visitOf(parts)} signIn={<p>Sign in here</p>} />
      </QueryClientProvider>
    </MemoryRouter>,
  );
}

afterEach(() => vi.unstubAllGlobals());

describe('visitor access on refresh', () => {
  it('invalidates an open session when a single switch turns off and others stay on', () => {
    expect(visitorAccessChanged(all, { ...all })).toBe(false);
    for (const key of Object.keys(all)) {
      const changed = { ...all, [key]: typeof all[key as keyof VisitorParts] === 'boolean' ? false : 'changed' };
      expect(visitorCanLook(changed)).toBe(true);
      expect(visitorAccessChanged(all, changed)).toBe(true);
    }
  });
});

describe('the pages a visitor gets', () => {
  const home = '/projects/lantern';
  it('opens on the project, with only the tabs that are on', () => {
    const html = draw(home);
    for (const text of ['A calm reading list.', 'Guide', 'Faster search', 'Working on now'])
      expect(html).toContain(text);
    expect(html).toContain('<h2>Project</h2>');
    for (const tab of ['Review queue', 'Jobs', 'Workers', 'What changed']) expect(html).toContain(`>${tab}<`);
    for (const tab of ['Delivery', 'Inbox', 'Health', 'Settings', 'Search']) expect(html).not.toContain(`>${tab}<`);
    const changes = draw(home, { ...none, project: true, changes: true });
    expect(changes).toContain('>What changed<');
    for (const tab of ['Review queue', 'Jobs', 'Workers']) expect(changes).not.toContain(`>${tab}<`);
    expect(changes).not.toContain('Working on now');
    // Without a Project page, its address opens the first part that is on.
    expect(visitorTabs({ ...none, workers: true, changes: true })).toEqual(['workers', 'changes']);
    expect(draw(home, { ...none, changes: true })).not.toContain('Sign in here');
  });
  it('shows jobs and changes without a way into the job', () => {
    for (const path of [`${home}/jobs`, `${home}/changes`, home]) expect(draw(path)).not.toContain(`${home}/jobs/`);
    const html = draw(`${home}/jobs`);
    for (const text of ['Add offline reading', 'Move the server', 'Fern']) expect(html).toContain(text);
  });
  it('names who has a job, but opens nobody, while Workers is off', () => {
    const html = draw(`${home}/jobs`, { ...all, workers: false });
    expect(html).toContain('Fern');
    expect(html).not.toContain('/workers/');
  });
  it('shows a worker’s role and jobs, and none of its inbox', () => {
    const html = draw(`${home}/workers/${worker}`);
    for (const text of ['Fern', 'coordinator', '1 active job', 'Add offline reading']) expect(html).toContain(text);
    for (const text of ['Inbox', 'About', 'message']) expect(html).not.toContain(text);
  });
  it('shows a worker’s blocked job even without any active jobs', () => {
    const html = draw(`${home}/workers/${worker}`, all, []);
    expect(html).toContain('Move the server');
    expect(html).not.toContain('Add offline reading');
  });
  it('asks for a sign-in on every other page, and on a page that is off', () => {
    for (const path of [
      'inbox',
      'settings',
      'health',
      'search',
      'notes',
      'jobs/job_one',
      'project/entries/one',
      'published/x',
    ])
      expect(draw(`${home}/${path}`), path).toContain('Sign in here');
    for (const path of [
      'reviews',
      'reviews/pulls/4',
      'reviews/runs/one',
      'changes',
      'jobs',
      'workers',
      `workers/${worker}`,
    ])
      expect(draw(`${home}/${path}`, none), path).toContain('Sign in here');
    expect(draw(`${home}/reviews/runs/one`, { ...all, hosted_findings: false, cli_findings: false })).toContain(
      'Sign in here',
    );
  });
});

describe('what a visitor’s browser asks for', () => {
  it('keeps the signed-in order of workers', async () => {
    vi.stubGlobal('location', { origin: 'https://example.com' });
    const people = ['Moss', 'ash', 'Fern'].map((name, index) => ({ id: `worker_${String(index).repeat(32)}`, name }));
    const api = new VisitorApi({ ...all, workers: false });
    vi.spyOn(api, 'workers').mockResolvedValue({ items: people, has_more: false } as never);
    vi.spyOn(api, 'openJobs').mockResolvedValue([{ ...job('Busy'), worker_id: people[0].id }]);
    expect((await api.workerInboxes()).items.map(({ name }) => name)).toEqual(['ash', 'Fern', 'Moss']);
  });
  it('reads only public routes, and sends nothing that signs it in', async () => {
    const asked: [string, RequestInit][] = [];
    vi.stubGlobal('location', { origin: 'https://example.com' });
    vi.stubGlobal('fetch', (url: string, init: RequestInit) => {
      asked.push([url, init]);
      return Promise.resolve(new Response('{}', { status: 404, headers: { 'Content-Type': 'application/json' } }));
    });
    const api = new VisitorApi(all);
    const reads = [
      api.reviewQueue({ limit: 20 }),
      api.reviewPull(4),
      api.reviewRuns(4),
      api.reviewRun(`review_run_${'a'.repeat(32)}`),
      api.reviewProgress([4]),
      api.changes(),
      api.projectMapOverview(),
      api.jobs({ status: 'active' }),
      api.workerInboxes(),
      api.worker(worker),
      visitorParts('lantern', new AbortController().signal),
    ];
    await Promise.allSettled(reads);
    expect(asked.length).toBeGreaterThanOrEqual(reads.length);
    for (const [url, init] of asked) {
      expect(new URL(url, 'https://example.com').pathname).toMatch(
        /^\/api\/v1\/public\/projects\/lantern\/view(\/|$)/u,
      );
      expect(init.credentials).toBe('omit');
      // Besides Accept, only which answer format it wants.
      for (const name of new Headers(init.headers).keys())
        expect(['accept', 'x-fc-operation-wait', 'x-fc-review-queue-details']).toContain(name);
    }
  });
  it('looks round only when a page is on', () => {
    expect(visitorCanLook(none)).toBe(false);
    expect(visitorCanLook({ ...none, cli_findings: true })).toBe(false);
    for (const part of ['project', 'jobs']) expect(visitorCanLook({ ...none, [part]: true })).toBe(true);
  });
});

describe('a finding', () => {
  const finding = {
    source_finding_id: 'one',
    title: 'Close the file',
    detail: 'It stays open.',
    severity: 'medium',
    disposition: 'accepted',
    decision_reason: '',
    actor: '',
    proof_note: '',
    fix_sha: 'a'.repeat(40),
    resolved_at: '',
  } as unknown as ReviewFinding;
  const show = (value: Partial<ReviewFinding>) =>
    renderToStaticMarkup(
      <MemoryRouter>
        <WorkspaceContext.Provider
          value={{ session: visitOf(all).session, key: ['fc'], home: '/projects/lantern', fail: () => {} }}
        >
          <CompactReviewFinding finding={{ ...finding, ...value }} />
        </WorkspaceContext.Provider>
      </MemoryRouter>,
    );
  it('links the commit that fixed it, and leaves out the private record', () => {
    const html = show({});
    expect(html).toContain('Close the file');
    expect(html).toContain(`https://github.com/demo/lantern/commit/${'a'.repeat(40)}`);
    expect(html).not.toMatch(/Decision|proof|Original source|actor/iu);
  });
  it('says when it isn’t fixed yet', () => {
    const html = show({ title: '', detail: '', fix_sha: '' });
    expect(html).toContain('Not fixed yet');
    expect(html).toContain('This finding shows here once it’s fixed.');
    expect(show({ title: '', detail: '', fix_sha: '', disposition: 'rejected' })).not.toContain('Not fixed yet');
  });
});

describe('the switches', () => {
  it('start off, and are left out once all are off again', () => {
    const start = newPublicManifest(null, { id: 'one', name: 'Lantern', handle: 'lantern' });
    expect(start.text.visitors).toEqual([]);
    expect(start.manifest(start.text)).not.toHaveProperty('visitors');
    const on = start.manifest({ ...start.text, visitors: ['jobs', 'changes'] });
    expect(on.visitors).toEqual({ jobs: true, changes: true });
    const off = newPublicManifest(on, { id: 'one', name: 'Lantern', handle: 'lantern' });
    expect(off.manifest({ ...off.text, visitors: [] })).not.toHaveProperty('visitors');
  });
});
