import { useEffect, useLayoutEffect, useMemo, useState, type ReactNode } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Link, Navigate, Route, Routes, useLocation, useMatch, useNavigate } from 'react-router';
import { BrowserActionMemory } from './browser-actions';
import { ChangesPage } from './changes-page';
import { DeliveryHero } from './delivery';
import { EditorialMarkdown } from './editorial-markdown';
import { JobGroup, JobList, JobRow } from './job-list';
import { workRefresh } from './job-work';
import { WorkspaceSkeleton } from './loading';
import { applyPresentationRoot } from './presentation';
import { PresentationContext, useProjectHeading } from './presentation-context';
import { projectHome } from './project-address';
import { bannerFolded, FoldedHero, ProjectIdentityHero } from './project-hero';
import { refreshSessionProjectQueries } from './project-metadata';
import { ProjectLanding } from './project-landing';
import { ProjectNow } from './project-now';
import { ProjectTabs, visitorTabs } from './project-tabs';
import { PublicProjectLoadState, PublicSiteRouter, PublicUnavailable } from './public-site';
import { publicProjectLocation, PublicSiteApi, validPublicSlug, type PublicContent } from './public-site-api';
import { RelativeTime, useMinuteRefresh } from './relative-time';
import { retainedTimestampMillis } from './retained-timestamp';
import { ReviewPullView, ReviewQueueView, ReviewRunView } from './review-workspace';
import type { JobSummary, Presentation, WorkerInbox } from './types';
import { VisitorApi, visitorAccessChanged, visitorCanLook, visitorParts, type VisitorParts } from './visitor-api';
import { rolesLine } from './worker-inboxes';
import { WorkerChooser } from './worker-list';
import { WorkerPage, WorkerSwitch } from './worker-page';
import { ReadState, signalFor, useWorkspace, WorkspaceContext, type Session } from './workspace';
import flameEmber from './flame-ember.svg?no-inline';
import './visitor.css';

const refreshPeriod = 60_000;

export type Visit = { session: Session & { api: VisitorApi; visitor: VisitorParts }; content: PublicContent };
export type VisitState =
  | { status: 'loading' }
  /** Only the short public page, or nothing at all when no published project was found. */
  | { status: 'none'; slug?: string }
  | { status: 'failed'; retry(): void }
  | { status: 'open'; visit: Visit };

function newVisit(address: string, parts: VisitorParts, content: PublicContent, publishedAt: string): Visit {
  const { name, brand_name, tagline, headings, theme } = content.presentation;
  const presentation: Presentation = {
    project_id: parts.slug,
    revision: 0,
    name,
    brand_name,
    tagline,
    headings,
    theme,
    updated_at: publishedAt,
  };
  return {
    content,
    session: {
      api: new VisitorApi(parts),
      visitor: parts,
      // The address in the link stays the address of every page.
      project: { id: parts.slug, handle: address, name, repository: parts.repository, github_repository_id: 0 },
      instanceId: 'visitor',
      nonce: `visitor-${Math.random().toString(36).slice(2)}`,
      controller: new AbortController(),
      projectController: new AbortController(),
      presentationSnapshot: { presentation, event_cursor: '' },
      worker: null,
      binding: {
        version: 1,
        projectID: parts.slug,
        instanceID: 'visitor',
        sessionID: 'visitor',
        expiresAt: '',
        selectedworkerID: '',
      },
      actions: new BrowserActionMemory(),
    },
  };
}
const missing = (error: unknown) => (error as { status?: number } | undefined)?.status === 404;

const visitorPage = (pathname: string) => pathname.split('/').slice(3).join('/');
/** Whether visitors could have this page. Every other one asks for a sign-in straight away. */
export const visitorPath = (pathname: string): boolean =>
  /^(|project|reviews(\/.*)?|changes|jobs|workers(\/[^/]+)?)$/u.test(visitorPage(pathname).replace(/\/$/u, ''));

/** The pages a project shows to anyone, or 'none' when it only has its short public page. */
export function useVisit(address: string | undefined, isSlug = false): VisitState {
  const client = useQueryClient();
  const [attempt, setAttempt] = useState(0);
  const [state, setState] = useState<{ address?: string; value: VisitState }>({ value: { status: 'loading' } });
  useEffect(() => {
    if (address === undefined) return;
    const lifetime = new AbortController();
    const { signal } = lifetime;
    let open: Visit | undefined;
    let reading = false;
    const show = (value: VisitState) => {
      if (!signal.aborted) setState({ address, value });
    };
    const close = () => {
      if (!open) return;
      open.session.controller.abort();
      open.session.projectController.abort();
      open.session.api.close();
      client.removeQueries({ queryKey: ['fc', open.session.nonce] });
      open = undefined;
    };
    const read = async () => {
      const slug = isSlug ? address : await publicProjectLocation(address, signal);
      if (signal.aborted) return;
      if (open && open.session.visitor.slug !== slug) {
        close();
        show({ status: 'loading' });
      }
      const parts = await visitorParts(slug, signal);
      if (signal.aborted) return;
      if (!visitorCanLook(parts)) {
        // The short page reads its own text.
        show({ status: 'none', slug });
        close();
        return;
      }
      // The switches take effect even if the following content read fails.
      if (open && visitorAccessChanged(open.session.visitor, parts)) {
        close();
        show({ status: 'loading' });
      }
      const page = await new PublicSiteApi(slug).snapshot(signal);
      if (signal.aborted) return;
      if (open && JSON.stringify(open.content) === JSON.stringify(page.content)) {
        const { session } = open;
        const key = ['fc', session.nonce, session.instanceId, session.project.id, ''];
        void refreshSessionProjectQueries(client, key, session.controller.signal).catch(() => {});
        return;
      }
      const next = newVisit(address, parts, page.content, page.published_at);
      show({ status: 'open', visit: next });
      close();
      open = next;
    };
    const retry = () => setAttempt((value) => value + 1);
    setState({ address, value: { status: 'loading' } });
    const check = async () => {
      if (reading) return;
      reading = true;
      try {
        await read();
      } catch (error) {
        if (missing(error)) {
          close();
          show({ status: 'none' });
        } else if (!open) {
          show({ status: 'failed', retry });
        }
      } finally {
        reading = false;
      }
    };
    void check();
    // A handle may move or its visitor switches may be turned back on.
    const timer = setInterval(() => {
      if (document.visibilityState === 'visible') void check();
    }, refreshPeriod);
    return () => {
      lifetime.abort();
      clearInterval(timer);
      close();
    };
  }, [address, isSlug, attempt, client]);
  return state.address === address ? state.value : { status: 'loading' };
}

export function PublicAbout({ content }: { content: PublicContent }) {
  if (!content.description && !content.links.length) return null;
  return (
    <section className="panel project-card visitor-about" aria-labelledby="visitor-about">
      <header>
        <h3 id="visitor-about">About</h3>
      </header>
      <div>
        {content.description && (
          <EditorialMarkdown passiveLinks headingBase={4}>
            {content.description}
          </EditorialMarkdown>
        )}
        {content.links.length > 0 && (
          <ul>
            {content.links.map((link) => (
              <li key={link.key}>
                <a href={link.url} target="_blank" rel="noreferrer noopener">
                  {link.label} ↗
                </a>
              </li>
            ))}
          </ul>
        )}
      </div>
    </section>
  );
}

function Heading({ children }: { children: ReactNode }) {
  return (
    <div className="page-heading tab-heading">
      <h2>{children}</h2>
    </div>
  );
}

function VisitorProject({ content }: { content: PublicContent }) {
  const heading = useProjectHeading('map');
  return (
    <>
      <Heading>{heading}</Heading>
      <ProjectLanding
        plain={
          <>
            <PublicAbout content={content} />
            <ProjectNow />
          </>
        }
      />
    </>
  );
}

const byLatest = (a: JobSummary, b: JobSummary) =>
  retainedTimestampMillis(b.work?.last_moved_at ?? '') - retainedTimestampMillis(a.work?.last_moved_at ?? '');

/** Active and blocked jobs, the latest to move first. */
function OpenJobs({ worker }: { worker?: string }) {
  const { session, key } = useWorkspace();
  const api = session.api as VisitorApi;
  const query = useQuery({
    queryKey: [...key, 'jobs', 'visitor'],
    queryFn: async ({ signal }) => {
      const current = signalFor(session, signal);
      const [active, blocked] = await Promise.all([api.openJobs('active', current), api.openJobs('blocked', current)]);
      return { active: active.sort(byLatest), blocked: blocked.sort(byLatest) };
    },
    staleTime: Infinity,
    refetchInterval: workRefresh,
  });
  useMinuteRefresh(true);
  const mine = (jobs: JobSummary[] = []) => jobs.filter((job) => worker === undefined || job.worker_id === worker);
  const groups = [
    { title: 'Active', jobs: mine(query.data?.active) },
    { title: 'Blocked', jobs: mine(query.data?.blocked) },
  ].filter(({ jobs }) => jobs.length > 0);
  if (worker && query.isSuccess && groups.length === 0) return null;
  return (
    <ReadState
      error={query.error}
      loading={query.isPending}
      empty={!groups.length}
      emptyText="No active jobs."
      retained={!!query.data}
    >
      {groups.map(({ title, jobs }) => (
        <JobGroup key={title} title={title}>
          {jobs.map((job) => (
            <JobRow key={job.id} job={job} />
          ))}
        </JobGroup>
      ))}
    </ReadState>
  );
}

function VisitorJobs() {
  return (
    <>
      <Heading>{useProjectHeading('jobs')}</Heading>
      <OpenJobs />
    </>
  );
}

function VisitorWorkers() {
  return (
    <>
      <Heading>{useProjectHeading('workers')}</Heading>
      <WorkerChooser className="worker-chooser-page" />
    </>
  );
}

/** One worker: its roles, what it has now and what it finished. */
function VisitorWorker({ worker, wide }: { worker: WorkerInbox; wide: boolean }) {
  const roles = rolesLine(worker);
  return (
    <>
      <header className="worker-heading">
        {wide ? <h2>{worker.name}</h2> : <WorkerSwitch worker={worker} search="" />}
      </header>
      <div className="worker-standing">
        {roles && <p>{roles}</p>}
        <p className="worker-jobs-line">
          {worker.active_jobs
            ? `${worker.active_jobs} active job${worker.active_jobs === 1 ? '' : 's'}`
            : 'No active jobs'}
          {worker.jobs_moved_at && (
            <>
              , last moved <RelativeTime value={worker.jobs_moved_at} />
            </>
          )}
        </p>
      </div>
      <OpenJobs worker={worker.worker_id} />
      <JobList filters={{ status: 'completed', workerID: worker.worker_id }} />
    </>
  );
}

/** The project's real pages, for someone who hasn't signed in. */
export function VisitorWorkspace({
  visit,
  signIn,
  home = projectHome(visit.session.project),
}: {
  visit: Visit;
  signIn: ReactNode;
  home?: string;
}) {
  const { session, content } = visit;
  const { visitor: on, project } = session;
  const { pathname } = useLocation();
  const reviewsHeading = useProjectHeading('reviews');
  const value = useMemo(
    () => ({
      session,
      key: ['fc', session.nonce, session.instanceId, session.project.id, ''] as const,
      home,
      // Each part says itself when it couldn't load. There is no sign-in to end.
      fail: () => {},
    }),
    [session, home],
  );
  const identity = (
    <ProjectIdentityHero
      name={project.name}
      repository={project.repository}
      category={content.presentation.headings.hero_eyebrow}
      introduction={content.presentation.headings.hero_description ?? content.presentation.tagline}
    />
  );
  const hero = on.reviews ? <DeliveryHero>{identity}</DeliveryHero> : identity;
  return (
    <WorkspaceContext.Provider value={value}>
      <main className="workspace visitor-workspace">
        {bannerFolded(pathname) ? (
          <FoldedHero name={project.name} label={on.reviews ? reviewsHeading : project.name}>
            {hero}
          </FoldedHero>
        ) : (
          hero
        )}
        <ProjectTabs
          home={home}
          pathname={pathname}
          reviewsSelected={pathname.startsWith(`${home}/reviews`)}
          health={undefined}
          visitor={on}
        />
        <div className="project-main">
          <div className="main-content">
            <Routes>
              <Route
                path={home}
                element={
                  on.project ? (
                    <VisitorProject content={content} />
                  ) : (
                    <Navigate replace to={`${home}/${visitorTabs(on)[0]}`} />
                  )
                }
              />
              <Route path={`${home}/project`} element={<Navigate replace to={home} />} />
              {on.reviews && (
                <>
                  <Route path={`${home}/reviews`} element={<ReviewQueueView />} />
                  <Route path={`${home}/reviews/history`} element={<ReviewQueueView key="history" history />} />
                  <Route path={`${home}/reviews/pulls/:number`} element={<ReviewPullView />} />
                </>
              )}
              {(on.hosted_findings || on.cli_findings) && (
                <Route path={`${home}/reviews/runs/:runId`} element={<ReviewRunView />} />
              )}
              {on.changes && <Route path={`${home}/changes`} element={<ChangesPage />} />}
              {on.jobs && <Route path={`${home}/jobs`} element={<VisitorJobs />} />}
              {on.workers && (
                <>
                  <Route path={`${home}/workers`} element={<VisitorWorkers />} />
                  <Route
                    path={`${home}/workers/:workerId`}
                    element={
                      <WorkerPage
                        render={(worker, wide) => <VisitorWorker key={worker.worker_id} worker={worker} wide={wide} />}
                      />
                    }
                  />
                </>
              )}
              {/* Everything else needs a sign-in, which then opens this same page. */}
              <Route path="*" element={signIn} />
            </Routes>
          </div>
        </div>
      </main>
    </WorkspaceContext.Provider>
  );
}

/** What stands in for the pages until it is known which of them this project shows. */
export function VisitorOpening({ state, pathname }: { state: VisitState; pathname: string }) {
  if (state.status === 'failed')
    return (
      <PublicProjectLoadState
        embedded
        notice="The published view could not be loaded. Try again."
        retry={state.retry}
      />
    );
  // The first page may turn out to be the short one, so it starts like that one.
  if (visitorPage(pathname) === '' || visitorPage(pathname) === 'project')
    return <PublicProjectLoadState embedded retry={() => {}} />;
  return <WorkspaceSkeleton folded={bannerFolded(pathname)} />;
}

/** The same pages at the project's public address, which someone signed in can open too. */
export function PublicSite() {
  const { pathname, search } = useLocation();
  const navigate = useNavigate();
  const slug = useMatch('/public/:slug/*')?.params.slug;
  const historical = pathname.startsWith(`/public/${slug}/history/`);
  const state = useVisit(validPublicSlug(slug) && !historical ? slug : undefined, true);
  const visit = state.status === 'open' ? state.visit : undefined;
  const presentation = visit?.session.presentationSnapshot.presentation;
  useLayoutEffect(() => {
    if (!presentation) return;
    applyPresentationRoot(document.documentElement, document, presentation);
    return () => applyPresentationRoot(document.documentElement, document);
  }, [presentation]);
  if (!validPublicSlug(slug) || historical || state.status === 'none') return <PublicSiteRouter />;
  if (!visit) return <VisitorOpening state={state} pathname={pathname} />;
  const home = `/public/${slug}`;
  // A page that needs a sign-in opens at the project's own address.
  const own = `/projects/${slug}${pathname.slice(home.length)}${search}`;
  return (
    <PresentationContext.Provider value={presentation}>
      <header className="mast workspace-mast">
        <div className="mast-inner">
          <div className="mast-identity">
            <span className="mast-app">{presentation?.brand_name}</span>
            <div className="mast-title">
              <Link className="brand" to={home}>
                <img className="flame" src={flameEmber} alt="" aria-hidden="true" />
                <span className="mast-name">{visit.session.project.name}</span>
              </Link>
            </div>
          </div>
          <div className="mast-meta">
            <button type="button" onClick={() => void navigate(`/projects/${slug}?signin=1`)}>
              Sign in
            </button>
          </div>
        </div>
      </header>
      <VisitorWorkspace
        key={visit.session.nonce}
        visit={visit}
        home={home}
        signIn={own === `/projects/${slug}` ? <PublicUnavailable /> : <Navigate replace to={own} />}
      />
    </PresentationContext.Provider>
  );
}
