import { TryAgain } from './recovery-notice';
import { StaleReadNotice } from './read-recovery';
import { clearBrowserDrafts } from './browser-drafts';
import { RelativeTime, exactTime } from './relative-time';
import { historyPages, useHistoryPage, records, useRecord } from './project-reads';
import { JobTitle, WorkerName } from './record-names';
import { DetailGap } from './detail-separator';
import { Suspense, lazy, useCallback, useContext, useEffect, useMemo, useRef, useState, useLayoutEffect } from 'react';
import type { FormEvent, ReactNode } from 'react';
import {
  Link,
  Navigate,
  Route,
  Routes,
  matchPath,
  useBlocker,
  useLocation,
  useMatch,
  useNavigate,
  useNavigationType,
  useParams,
  useSearchParams,
} from 'react-router';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import {
  Api,
  ApiError,
  withBrowserCookieLock,
  type BrowserCookieLease,
  type BrowserSessionView,
  type BrowserProjectOption,
} from './api';
import { WorkspaceContext, useWorkspace, signalFor, usePaging, Pager, ReadState, errorText } from './workspace';
import type { Session } from './workspace';
import { canonicalProjectLocation, projectAddress, projectHome, projectMatches } from './project-address';
import { validPublicAddress, validPublicGeneration } from './public-site-api';
import { PublicProjectAddress, PublicProjectLoadState } from './public-site';
import {
  ActionRecoveryDetails,
  BrowserActionMemory,
  DetachedActionNotice,
  OtherLoginActionNotice,
  detachBrowserActions,
  keepActions,
  keptActionCount,
  keptActionsOf,
  nothingKept,
  recoverBrowserActions,
  takeKeptActions,
} from './browser-actions';
import { BrowserUpdate, guardBrowserUpdate, notifyBrowserUpdateSafety } from './browser-update';
import './work-style.css';
import { JobVisitors, PublicTextNotice } from './publication-notices';
import { ProjectMap, ProjectMapEntryView, ProjectMapRevisionView, JobWorkstreamPanel } from './project-map';
import './coordination.css';
import { ContextualNotes } from './contextual-notes';
import { JobHistoryEntry } from './job-history';
import { ApprovedWork, JobWorkLine, workRefresh } from './job-work';
import { JobFiles } from './job-files';
import { JobWriters } from './job-writers';
import { JobFinish } from './job-finish';
import { JobQuestions, UserInbox, useProjectQuestions } from './job-questions';
import { forgetDevice } from './phone-notifications';
import { JobList, jobStateLabel } from './job-list';
import { WorkerChooser } from './worker-list';
import { ConversationLink, WorkerPage } from './worker-page';
import { workerPath } from './record-names';
import { AskAboutThis } from './page-questions';
import { EditorialMarkdown } from './editorial-markdown';
import { githubRepositoryURL } from './github-links';
import { DeliveryHero } from './delivery-hero';
import { jobFilterSearch, readJobFilters, type JobFilters } from './job-navigation';
import { Popup } from './popup';
import { PullRefresh } from './pull-refresh';
import { ReviewQueueView, ReviewPullView, ReviewRunView } from './review-workspace';
import { PageSkeleton, WorkspaceSkeleton } from './loading';
import { lazyPage, PageUnavailable } from './lazy-page';
import {
  clearAllBrowserSessions,
  browserTabLogin,
  clearBrowserSession,
  loadBrowserSession,
  newSessionID,
  renewedBrowserSessionBinding,
  saveBrowserSession,
  updateBrowserSession,
  terminalBrowserSession,
  type BrowserSessionBinding,
} from './browser-session';
import { openingFailure } from './opening-failure';
import type { OpeningStep } from './api';
import { openingRead, isRecoverableRead, refreshEvery } from './read-retry';
import { useSessionLookup } from './session-lookup';
import { BrowserSessionRenewal, listenForSessionActivity } from './session-renewal';
import { applyPresentationRoot } from './presentation';
import { ChangesPage } from './changes-page';
import { PresentationContext, usePresentation, useProjectHeading } from './presentation-context';
import { isCurrentProjectView, refreshOwnedMetadataView, refreshSessionProjectQueries } from './project-metadata';
import { refreshRepositoryName, startMetadataAttempt } from './metadata-recovery';
import {
  ReviewFragmentNavigation,
  isReviewQueueFragment,
  useReviewFragmentNavigation,
} from './review-queue-navigation';
import { RestoringReadingPosition, usePageStart, useReadingPosition } from './reading-position';
import { createAppearanceAcceptor, refreshProjectView } from './appearance-refresh';
import type { Presentation } from './types';
import flameEmber from './flame-ember.svg?no-inline';
import './oauth.css';
import { ProjectTabs } from './project-tabs';
import { bannerFolded, FoldedHero, ProjectIdentityHero } from './project-hero';
import { PublicSite, useVisit, VisitorOpening, visitorPath, VisitorWorkspace } from './visitor';
import { HealthBanner, useHeaderPopover, useHealthBannerIssues } from './health-banner';
import { relativeWhen } from './review-operation-wait';
import { DispatchHoldNotice } from './dispatch-hold';
import { MissingContactsNotice } from './missing-contacts';
import type {
  ChecklistItem,
  JobBlocker,
  JobIdentity,
  JobProgress,
  Job,
  JobChecklistSummary,
  LiveStatus,
  Page,
  Project,
  Worker,
} from './types';

const pageSize = 20;
function nonce(): string {
  return Array.from(crypto.getRandomValues(new Uint32Array(4)), (value) => value.toString(16).padStart(8, '0')).join(
    '',
  );
}
function terminal(error: unknown): boolean {
  return error instanceof ApiError && terminalBrowserSession(error);
}
// The health banner polls on its own, so a terminal failure there must end
// the session like any other read, unless this session is already closing.
export function forwardTerminalHealthFailure(error: unknown, signal: AbortSignal, fail: (error: unknown) => void) {
  if (!signal.aborted && terminal(error)) fail(error);
}
const discardActionWarning =
  'An action is still pending or its result is unknown. Keep this connection open to retry its original key and content. Leave this connection and discard that local recovery context?';

export function leavesActionProject(projectId: string, pathname: string, handle?: string): boolean {
  return !projectMatches(
    { id: projectId, handle } as Project,
    matchPath('/projects/:projectId/*', pathname)?.params.projectId,
  );
}

// Use the update owner's write/draft markers, including collapsed drafts.
// Unlike an automatic reload, an explicit project change may leave paged reads.
export function browserProjectSwitchSafe(unresolved: number, root: Document = document): boolean {
  if (
    unresolved > 0 ||
    root.visibilityState !== 'visible' ||
    root.querySelector('[data-browser-dirty="true"], [data-browser-busy="true"]')
  )
    return false;
  return !root.activeElement?.matches(
    '[data-browser-draft] input, [data-browser-draft] textarea, [data-browser-draft] select, [data-browser-draft] [contenteditable="true"]',
  );
}

export function verifyProjectSwitch(
  source: Api,
  target: Api,
  selector: string,
  signal: AbortSignal,
  lease?: BrowserCookieLease,
) {
  return withBrowserCookieLock(
    signal,
    (held) => verifyProjectSwitchLocked(source, target, selector, signal, held),
    lease,
  );
}

async function verifyProjectSwitchLocked(
  source: Api,
  target: Api,
  selector: string,
  signal: AbortSignal,
  lease: BrowserCookieLease,
) {
  try {
    const opened = await source.switchBrowserSession(target.projectId, selector, signal, lease);
    target.useBrowserSession(opened.session_id);
  } catch (error) {
    // Set-Cookie can succeed before its body is lost. Only normal resume can
    // recover that result; a definite refusal never initiates target reads.
    if (!(error instanceof ApiError && error.outcomeUnknown) || signal.aborted) throw error;
  }
  return openingRead(signal, () => target.connectWithPresentation(signal));
}

// A project switch belongs to this document even after connection state clears
// or the private workspace unmounts during navigation.
function holdBrowserSessionCleanup(): () => void {
  const release = guardBrowserUpdate(() => true);
  return () => {
    release();
    notifyBrowserUpdateSafety();
  };
}

// Opened on its own from an app's sign-in or the header, so no other page
// downloads its code. Its styles stay above, in the shared order.
const OAuthPage = lazy(() => import('./oauth').catch(() => ({ default: OAuthPageUnavailable })));

// Keep the reading position pending until Delivery has its saved job window.
const Delivery = lazyPage(
  () => import('./delivery').then((page) => page.Delivery),
  <div data-reading-region="delivery" data-reading-ready="false">
    <PageSkeleton />
  </div>,
);
const WorkersList = lazyPage(() => import('./worker-management').then((page) => page.WorkersList));
const SearchPage = lazyPage(() => import('./search-page').then((page) => page.SearchPage));
const HealthPage = lazyPage(() => import('./health-page').then((page) => page.HealthPage));
const ProjectSettings = lazyPage(() => import('./project-settings').then((page) => page.ProjectSettings));
const NotesView = lazyPage(() => import('./coordination').then((page) => page.NotesView));
const NoteView = lazyPage(() => import('./coordination').then((page) => page.NoteView));
const NoteRevisionView = lazyPage(() => import('./coordination').then((page) => page.NoteRevisionView));

function OAuthPageUnavailable() {
  return (
    <main className="project-signin oauth-page">
      <PageUnavailable />
    </main>
  );
}

function OAuthPageLoading() {
  return (
    <main className="project-signin oauth-page">
      <p className="muted" role="status">
        Loading…
      </p>
    </main>
  );
}

export default function App() {
  const location = useLocation();
  const reviewFragment = useReviewFragmentNavigation();
  return (
    <ReviewFragmentNavigation.Provider value={reviewFragment}>
      <BrowserUpdate />
      {location.pathname === '/oauth/authorize' || location.pathname === '/oauth/apps' ? (
        <Suspense fallback={<OAuthPageLoading />}>
          <OAuthPage consent={location.pathname === '/oauth/authorize'} />
        </Suspense>
      ) : location.pathname === '/public' || location.pathname.startsWith('/public/') ? (
        <PublicSite />
      ) : (
        <PrivateApp />
      )}
    </ReviewFragmentNavigation.Provider>
  );
}

function PrivateApp() {
  const navigate = useNavigate();
  const location = useLocation();
  const route = useRef(location);
  route.current = location;
  const match = useMatch('/projects/:projectId/*');
  const conversationMatch = useMatch('/projects/:projectId/inbox/:conversationId');
  const routeProject = match?.params.projectId;
  const openProject = useRef(routeProject);
  openProject.current = routeProject;
  const publishedHistory = useMatch('/projects/:projectId/published/history/:revision');
  const signInButton = useRef<HTMLButtonElement>(null);
  const [signIn, setSignIn] = useState(() => new URLSearchParams(location.search).has('signin'));
  const publicRoute = Boolean(
    routeProject &&
    (location.pathname === `/projects/${encodeURIComponent(routeProject)}` ||
      location.pathname === `/projects/${encodeURIComponent(routeProject)}/project` ||
      publishedHistory),
  );
  const queryClient = useQueryClient();
  const [session, setSession] = useState<Session | null>(null);
  const current = useRef<Session | null>(null);
  // Actions whose result is unknown outlive a connection that lost access, so
  // they can still be retried with their original keys after reconnecting.
  const recovery = useRef(nothingKept);
  const [detached, setDetached] = useState(nothingKept);
  const setKept = useCallback((kept: typeof nothingKept) => {
    recovery.current = kept;
    setDetached(kept);
    notifyBrowserUpdateSafety();
  }, []);
  const switching = useRef<{ api: Api; controller: AbortController; routeKey: string } | null>(null);
  const [switchBusy, setSwitchBusy] = useState(false);
  const disconnecting = useRef(false);
  const [disconnectBusy, setDisconnectBusy] = useState(false);
  const [switchNotice, setSwitchNotice] = useState('');
  useEffect(
    () =>
      guardBrowserUpdate(() =>
        Boolean(
          current.current?.actions.unresolved ||
          keptActionCount(recovery.current) ||
          switching.current ||
          disconnecting.current,
        ),
      ),
    [],
  );
  useEffect(() => {
    notifyBrowserUpdateSafety();
  }, [switchBusy, disconnectBusy]);
  useEffect(() => {
    const all = [...(detached.shown ? [detached.shown] : []), ...detached.others];
    if (!all.length) return;
    const stops = all.map((entry) => entry.actions.subscribe(() => setDetached((kept) => ({ ...kept }))));
    const guard = (event: BeforeUnloadEvent) => {
      if (keptActionCount(detached) > 0) {
        event.preventDefault();
        event.returnValue = '';
      }
    };
    window.addEventListener('beforeunload', guard);
    notifyBrowserUpdateSafety();
    return () => {
      for (const stop of stops) stop();
      window.removeEventListener('beforeunload', guard);
      notifyBrowserUpdateSafety();
    };
  }, [detached]);
  // here: whether the page still wants the connection that is being made.
  const pending = useRef<{ api: Api; controller: AbortController; projectId: string; here: () => boolean } | null>(
    null,
  );
  const choosing = useRef<{ controller: AbortController; routeKey: string } | null>(null);
  const saved = useRef<BrowserSessionBinding | null>(null);
  const [resumable, setResumable] = useState<BrowserSessionBinding | null>(null);
  const [retryBinding, setRetryBinding] = useState<BrowserSessionBinding>();
  const [reconnect, setReconnect] = useState(0);
  const [notice, setNotice] = useState('');
  const [connecting, setConnecting] = useState(false);
  const [restoring, setRestoring] = useState(false);
  const signedOut = useRef(false);
  const [appearance, setAppearance] = useState<Presentation>();
  const [repositoryMetadata, setRepositoryMetadata] = useState<{ lifetime: AbortController; repository: string }>();
  const appearanceAcceptor = useRef<ReturnType<typeof createAppearanceAcceptor> | null>(null);
  const [metadataStatus, setMetadataStatus] = useState<LiveStatus>('connecting');
  const [refreshingSession, setRefreshingSession] = useState<Session | null>(null);
  const renewal = useRef<BrowserSessionRenewal<BrowserSessionView> | null>(null);
  const [metadataRetry, setMetadataRetry] = useState<{ lifetime: AbortController; attempt: number }>();
  // A refused tab looks for its login's other session at most once a minute.
  const lookedAt = useRef(-Infinity);
  // Other tabs may share this tab's session, so only 'signed out' ends it, for
  // the whole browser. 'left' keeps the tab's record, and 'refused' drops it.
  const clear = useCallback(
    (message = '', why: 'left' | 'refused' | 'signed out' = 'left') => {
      choosing.current?.controller.abort();
      choosing.current = null;
      switching.current?.controller.abort();
      switching.current?.api.close();
      switching.current = null;
      setSwitchBusy(false);
      setSwitchNotice('');
      if (why === 'signed out') {
        signedOut.current = true;
        clearAllBrowserSessions();
        clearBrowserDrafts();
        setKept(nothingKept);
      } else if (why === 'refused') {
        clearBrowserSession();
        setSignIn(true);
      }
      setRetryBinding(undefined);
      saved.current = null;
      setResumable(null);
      pending.current?.controller.abort();
      pending.current?.api.close();
      pending.current = null;
      const old = current.current;
      // Access ended without the person choosing to leave: keep this tab's
      // unresolved actions, never the old connection or its authorization.
      if (why === 'refused' && old) {
        const login = old.binding.login;
        setKept(keepActions(recovery.current, login, detachBrowserActions({ ...old, login })));
      }
      current.current = null;
      appearanceAcceptor.current = null;
      old?.controller.abort();
      old?.projectController.abort();
      old?.api.close();
      if (old) {
        void queryClient.cancelQueries({ queryKey: ['fc', old.nonce] });
        queryClient.removeQueries({ queryKey: ['fc', old.nonce] });
      }
      setSession(null);
      setRefreshingSession(null);
      setAppearance(undefined);
      applyPresentationRoot(document.documentElement, document);
      setConnecting(false);
      setRestoring(false);
      setNotice(message);
    },
    [queryClient, setKept],
  );
  const refused = useCallback(
    (error: unknown) => {
      const known = saved.current?.login;
      clear(errorText(error), 'refused');
      // A live feed reports it by code alone, inside an answer that had begun.
      if (!known || !(error instanceof ApiError) || (error.status !== 401 && error.code !== 'unauthorized')) return;
      if (recovery.current.shown?.actions.unresolved || performance.now() - lookedAt.current < 60_000) return;
      lookedAt.current = performance.now();
      setRestoring(true);
      setReconnect((value) => value + 1);
    },
    [clear],
  );
  // The data router asks before it unmounts this private workspace, including
  // Back navigation and transitions to the separate public application.
  const blocker = useBlocker(({ nextLocation }) => {
    const live = current.current ?? recovery.current.shown;
    return Boolean(
      live &&
      live.actions.unresolved > 0 &&
      leavesActionProject(live.project.id, nextLocation.pathname, live.project.handle),
    );
  });
  useEffect(() => {
    if (blocker.state !== 'blocked') return;
    if (window.confirm(discardActionWarning)) {
      const wasShown = !current.current;
      clear();
      if (wasShown) setKept({ ...recovery.current, shown: null });
      blocker.proceed();
    } else blocker.reset();
  }, [blocker, clear, setKept]);
  useEffect(() => {
    if (current.current && !projectMatches(current.current.project, routeProject))
      clear('Connect to open this project.');
    if (choosing.current ? location.key !== choosing.current.routeKey : pending.current && !pending.current.here())
      clear('Connect to open this project.');
    if (switching.current && location.key !== switching.current.routeKey) {
      switching.current.controller.abort();
      switching.current.api.close();
      switching.current = null;
      setSwitchBusy(false);
    }
  }, [routeProject, location.key, clear]);
  useEffect(() => {
    setSignIn(new URLSearchParams(location.search).has('signin'));
  }, [routeProject]);
  useEffect(
    () => () => {
      choosing.current?.controller.abort();
      choosing.current = null;
      switching.current?.controller.abort();
      switching.current?.api.close();
      switching.current = null;
      pending.current?.controller.abort();
      pending.current?.api.close();
      pending.current = null;
      const old = current.current;
      old?.controller.abort();
      old?.projectController.abort();
      old?.api.close();
      applyPresentationRoot(document.documentElement, document);
      current.current = null;
      if (old) queryClient.removeQueries({ queryKey: ['fc', old.nonce] });
    },
    [queryClient],
  );
  useEffect(() => {
    if (!retryBinding || resumable !== retryBinding) return;
    const retry = () => {
      if (saved.current === retryBinding && !current.current && !pending.current && !signedOut.current)
        void connect(retryBinding.projectID, undefined, retryBinding);
    };
    window.addEventListener('online', retry);
    return () => window.removeEventListener('online', retry);
  }, [retryBinding, resumable]);
  const checked = useSessionLookup(routeProject, reconnect, () => {
    // Retained actions need a deliberate connection with changes enabled, not
    // an automatic restore of a possibly read-only session.
    if (current.current || pending.current || recovery.current.shown?.actions.unresolved) return;
    const binding =
      saved.current &&
      (saved.current.projectID === routeProject ||
        (saved.current.projectHandle !== undefined && saved.current.projectHandle === routeProject))
        ? saved.current
        : loadBrowserSession(routeProject);
    saved.current = binding;
    setResumable(binding);
    setRestoring(Boolean(binding));
    if (binding) void connect(binding.projectID, undefined, binding);
    else void adopt(routeProject);
  });
  // A tab without its own session opens from the browser-wide sign-in, if any.
  // Refusal is the ordinary signed-out state and shows the sign-in form. A tab
  // that had a login keeps to it, even when the browser holds another. Moving
  // within the project doesn't stop the look; moving to another starts its own.
  async function adopt(project: string | undefined) {
    const wanted = () => openProject.current === project && !current.current && !pending.current && !signedOut.current;
    if (signedOut.current) {
      setRestoring(false);
      return;
    }
    setRestoring(true);
    try {
      await withBrowserCookieLock(undefined, async (lease) => {
        if (!wanted()) return;
        const adopted = await Api.adoptBrowserSession(project, browserTabLogin(), undefined, lease);
        const binding: BrowserSessionBinding = {
          version: 1,
          projectID: adopted.project_id,
          instanceID: adopted.instance_id,
          sessionID: adopted.session_id,
          expiresAt: adopted.expires_at,
          selectedworkerID: '',
          ...(adopted.login ? { login: adopted.login } : {}),
        };
        // An unused session stays, and opens the project next time.
        if (!wanted()) return;
        saved.current = binding;
        setResumable(binding);
        await connect(binding.projectID, undefined, binding);
      });
    } catch {
      if (wanted()) setRestoring(false);
    }
  }
  async function connect(projectId: string, token?: string, restored?: BrowserSessionBinding) {
    setRetryBinding(undefined);
    if (!restored) clear();
    if (token) signedOut.current = false;
    if (!restored && !projectId) {
      // The root sign-in has no project: open the credential's first one.
      const controller = new AbortController();
      const routeKey = route.current.key;
      choosing.current = { controller, routeKey };
      setConnecting(true);
      try {
        const first = await openingRead(controller.signal, () => Api.firstProject(token ?? '', controller.signal));
        if (choosing.current?.controller !== controller || route.current.key !== routeKey) return;
        choosing.current = null;
        await connect(first, token);
      } catch (error) {
        if (choosing.current?.controller === controller) {
          choosing.current = null;
          setConnecting(false);
          setNotice(errorText(error));
        }
      }
      return;
    }
    let api: Api;
    try {
      api = restored
        ? Api.resume(restored.projectID, restored.sessionID, restored.instanceID)
        : new Api(token ?? '', projectId);
    } catch (error) {
      setRestoring(false);
      setConnecting(false);
      setNotice(restored ? openingFailure('session', error) : errorText(error));
      return;
    }
    const controller = new AbortController();
    // Restoring a sign-in goes on while the person moves within the project.
    const [from, key] = [openProject.current, route.current.key];
    const here = () => (restored ? openProject.current === from : route.current.key === key);
    const attempt = { api, controller, projectId, here };
    pending.current = attempt;
    setConnecting(true);
    setNotice('');
    const active = () => pending.current === attempt && !controller.signal.aborted && here();
    const connectAndAdopt = async (lease?: BrowserCookieLease) => {
      let step: OpeningStep = 'session';
      try {
        // A restored tab reads the presentation alongside its connection checks.
        const resumed = restored
          ? await openingRead(controller.signal, () => api.connectWithPresentation(controller.signal))
          : undefined;
        const project = resumed
          ? resumed.project
          : await openingRead(controller.signal, () => api.connect(controller.signal));
        if (!active()) return;
        if (!api.instanceId) throw new ApiError('invalid_response', 'The service identity is unavailable.');
        let binding = restored;
        if (binding) {
          const verified = api.browserSession;
          const refreshed = verified && renewedBrowserSessionBinding(binding, verified);
          if (!refreshed) throw new ApiError('invalid_response', 'The service returned an invalid browser session.');
          binding = refreshed;
        }
        if (!binding) {
          const started = await api.startBrowserSession(controller.signal, true, lease);
          if (!active()) return;
          binding = {
            version: 1,
            projectID: started.project_id,
            instanceID: started.instance_id,
            sessionID: started.session_id,
            expiresAt: started.expires_at,
            selectedworkerID: '',
            ...(started.login ? { login: started.login } : {}),
          };
        }
        const presentationSnapshot = resumed
          ? resumed.presentationSnapshot
          : await openingRead(controller.signal, () => api.presentation(controller.signal));
        if (!active()) return;
        step = 'worker';
        const workerID = binding.selectedworkerID;
        const worker = workerID
          ? await openingRead(controller.signal, () => restoredWorker(api, workerID, controller.signal))
          : null;
        if (!active()) return;
        step = 'storage';
        binding = {
          ...binding,
          ...(project.handle ? { projectHandle: project.handle } : {}),
          selectedworkerID: worker?.id ?? '',
        };
        const recovered = recoverBrowserActions(
          keptActionsOf(recovery.current, binding.login),
          project.id,
          api.instanceId!,
          !restored && api.browserCapabilities.allow_writes,
        );
        if (!(restored ? updateBrowserSession(binding) : saveBrowserSession(binding)))
          throw new ApiError('browser_storage_unavailable', 'The browser session could not be retained safely.');
        saved.current = binding;
        setResumable(binding);
        const next: Session = {
          api,
          project,
          instanceId: api.instanceId!,
          nonce: nonce(),
          controller: new AbortController(),
          projectController: controller,
          presentationSnapshot,
          worker,
          binding,
          actions: recovered ?? new BrowserActionMemory(),
          renewalAttemptAt: restored ? undefined : performance.now(),
        };
        pending.current = null;
        current.current = next;
        setKept(takeKeptActions(recovery.current, binding.login));
        appearanceAcceptor.current = createAppearanceAcceptor(
          project.id,
          () =>
            current.current?.api === api &&
            current.current?.projectController === controller &&
            !controller.signal.aborted,
          setAppearance,
        );
        appearanceAcceptor.current(presentationSnapshot.presentation);
        setMetadataStatus('connecting');
        setSession(next);
        setConnecting(false);
        setRestoring(false);
        const destination = canonicalProjectLocation(project, route.current, attempt.projectId);
        if (`${route.current.pathname}${route.current.search}${route.current.hash}` !== destination)
          navigate(destination, { replace: true });
      } catch (error) {
        api.close();
        if (pending.current === attempt) {
          if (terminal(error)) restored ? refused(error) : clear(errorText(error));
          else {
            if (restored && isRecoverableRead(error)) setRetryBinding(restored);
            pending.current = null;
            setConnecting(false);
            setRestoring(false);
            setNotice(restored ? openingFailure(step, error) : errorText(error));
          }
        }
      } finally {
        if (!restored && current.current?.api !== api)
          await api.endBrowserSession(undefined, false, lease).catch(() => {});
      }
    };
    if (restored) await connectAndAdopt();
    else {
      try {
        await withBrowserCookieLock(controller.signal, connectAndAdopt);
      } catch (error) {
        api.close();
        if (pending.current === attempt) {
          pending.current = null;
          setConnecting(false);
          setRestoring(false);
          setNotice(errorText(error));
        }
      }
    }
  }
  async function switchProject(projectID: string) {
    const old = current.current;
    if (
      !old ||
      switching.current ||
      disconnecting.current ||
      pending.current ||
      projectID === old.project.id ||
      !old.api.browserSession?.projects?.some((option) => option.id === projectID)
    )
      return;
    if (!browserProjectSwitchSafe(old.actions.unresolved)) {
      setSwitchNotice('Finish or clear your edit and resolve pending actions before switching projects.');
      return;
    }
    const selector = newSessionID();
    const api = Api.resume(projectID, selector, old.instanceId);
    const controller = new AbortController();
    const attempt = { api, controller, routeKey: route.current.key };
    switching.current = attempt;
    setSwitchBusy(true);
    setSwitchNotice('');
    const active = () =>
      switching.current === attempt &&
      current.current?.api === old.api &&
      !controller.signal.aborted &&
      route.current.key === attempt.routeKey;
    let adopted = false;
    // Acquire before cancellation can clear the switch ref.
    const releaseCleanup = holdBrowserSessionCleanup();
    try {
      await withBrowserCookieLock(controller.signal, async (lease) => {
        try {
          const { project, presentationSnapshot } = await verifyProjectSwitch(
            old.api,
            api,
            selector,
            controller.signal,
            lease,
          );
          if (!active()) return;
          const verified = api.browserSession;
          if (!verified) throw new ApiError('invalid_response', 'The service returned an invalid browser session.');
          const binding: BrowserSessionBinding = {
            version: 1,
            projectID: project.id,
            ...(project.handle ? { projectHandle: project.handle } : {}),
            instanceID: old.instanceId,
            sessionID: verified.session_id,
            expiresAt: verified.expires_at,
            selectedworkerID: '',
            ...(verified.login ? { login: verified.login } : {}),
          };
          if (!saveBrowserSession(binding))
            throw new ApiError('browser_storage_unavailable', 'The browser session could not be retained safely.');
          const next: Session = {
            api,
            project,
            instanceId: old.instanceId,
            nonce: nonce(),
            controller: new AbortController(),
            projectController: controller,
            presentationSnapshot,
            worker: null,
            binding,
            actions: new BrowserActionMemory(),
            renewalAttemptAt: performance.now(),
          };
          // No source worker, draft, query identity, route suffix, search or hash
          // crosses the handoff. Late source callbacks lose their current owner.
          switching.current = null;
          current.current = next;
          adopted = true;
          saved.current = binding;
          setResumable(binding);
          old.controller.abort();
          old.projectController.abort();
          old.api.close();
          void queryClient.cancelQueries({ queryKey: ['fc', old.nonce] });
          queryClient.removeQueries({ queryKey: ['fc', old.nonce] });
          appearanceAcceptor.current = createAppearanceAcceptor(
            project.id,
            () => current.current?.api === api && !controller.signal.aborted,
            setAppearance,
          );
          appearanceAcceptor.current(presentationSnapshot.presentation);
          setMetadataStatus('connecting');
          setSession(next);
          setSwitchBusy(false);
          setNotice('');
          navigate(projectHome(project), { replace: true });
        } catch (error) {
          // Target refusal is not a source-session logout. Keep the readable
          // source. A target that did open is used by the next switch.
          if (active())
            setSwitchNotice(
              terminal(error) || (error instanceof ApiError && error.status === 404)
                ? 'The target project is unavailable. Your current project is still open.'
                : errorText(error),
            );
        } finally {
          if (!adopted) {
            controller.abort();
            api.close();
          }
          if (switching.current === attempt) {
            switching.current = null;
            setSwitchBusy(false);
          }
        }
      });
    } catch (error) {
      api.close();
      if (active()) setSwitchNotice(errorText(error));
      if (switching.current === attempt) {
        switching.current = null;
        setSwitchBusy(false);
      }
    } finally {
      releaseCleanup();
    }
  }
  // This lifetime is project-bound: selecting an inbox worker replaces only
  // its content/message controller and does not restart the metadata feed.
  const projectLifetime = session?.projectController;
  const metadataAttempt = metadataRetry?.lifetime === projectLifetime ? (metadataRetry?.attempt ?? 0) : 0;
  function reconnectProjectUpdates() {
    const live = current.current;
    if (
      !live ||
      metadataStatus !== 'closed' ||
      !isCurrentProjectView(
        live.project.id,
        route.current.pathname,
        live.projectController,
        projectLifetime,
        live.project.handle,
      )
    )
      return;
    setMetadataStatus('connecting');
    setMetadataRetry((previous) => ({
      lifetime: live.projectController,
      attempt: previous?.lifetime === live.projectController ? previous.attempt + 1 : 1,
    }));
  }
  useEffect(() => {
    if (!session || !projectLifetime) return;
    const api = session.api;
    const active = () =>
      current.current?.api === api &&
      current.current.projectController === projectLifetime &&
      !projectLifetime.signal.aborted;
    const owner = new BrowserSessionRenewal({
      renew: (signal) => api.renewBrowserSession(AbortSignal.any([signal, projectLifetime.signal])),
      current: active,
      visible: () => document.visibilityState === 'visible',
      initialAttemptAt: session.renewalAttemptAt,
      success: (value) => {
        if (!active()) return;
        const live = current.current!;
        const binding = renewedBrowserSessionBinding(live.binding, value);
        if (!binding) return;
        if (!updateBrowserSession(binding)) {
          clear('The browser session could not be retained safely. Connect again.', 'refused');
          return;
        }
        // Keep the connection object and query identity stable. Persisting the
        // fresh expiry must not remount views or discard in-flight actions.
        live.binding = binding;
        saved.current = binding;
        setResumable(binding);
      },
      failure: (error) => {
        if (active() && terminal(error)) refused(error);
      },
    });
    renewal.current = owner;
    const stop = listenForSessionActivity(owner, window, document);
    void owner.activity();
    return () => {
      if (renewal.current === owner) renewal.current = null;
      stop();
    };
  }, [projectLifetime, clear, refused]);
  useEffect(() => {
    void renewal.current?.activity();
  }, [location.key, projectLifetime]);
  useEffect(() => {
    if (!session) return;
    const memory = session.actions;
    const stop = memory.subscribe(notifyBrowserUpdateSafety);
    notifyBrowserUpdateSafety();
    const guard = (event: BeforeUnloadEvent) => {
      if (memory.unresolved > 0) {
        event.preventDefault();
        event.returnValue = '';
      }
    };
    window.addEventListener('beforeunload', guard);
    return () => {
      stop();
      window.removeEventListener('beforeunload', guard);
      notifyBrowserUpdateSafety();
    };
  }, [projectLifetime]);
  useEffect(() => {
    const acceptAppearance = appearanceAcceptor.current;
    if (!session || !projectLifetime || !acceptAppearance || !projectMatches(session.project, routeProject)) return;
    const api = session.api;
    const valid = () =>
      isCurrentProjectView(
        session.project.id,
        route.current.pathname,
        projectLifetime,
        current.current?.projectController,
        session.project.handle,
      );
    const view = () => {
      const live = current.current;
      if (!live || !valid()) return;
      return {
        key: ['fc', live.nonce, live.instanceId, live.project.id, live.worker?.id ?? ''],
        signal: live.controller.signal,
      };
    };
    const attempt = startMetadataAttempt(api, session.presentationSnapshot, {
      lifetime: projectLifetime.signal,
      current: valid,
      retry: metadataAttempt > 0,
      refreshProject: (signal, selected) =>
        refreshRepositoryName(api, session.project, signal, selected, (repository) =>
          setRepositoryMetadata((previous) =>
            previous?.lifetime === projectLifetime && previous.repository === repository
              ? previous
              : { lifetime: projectLifetime, repository },
          ),
        ),
      refresh: (page, signal, holds) => refreshOwnedMetadataView(queryClient, view, page, signal, holds),
      appearance: acceptAppearance,
      status: setMetadataStatus,
      failure: (error) => {
        if (terminal(error)) refused(error);
      },
    });
    return () => attempt.cancel();
  }, [projectLifetime, metadataAttempt, routeProject, queryClient, refused]);
  async function refreshVisibleData() {
    const live = current.current;
    if (!live || switching.current || live.controller.signal.aborted || refreshingSession === live) return;
    setRefreshingSession(live);
    const noticed = new Promise((resolve) => window.setTimeout(resolve, refreshShownFor));
    const key = ['fc', live.nonce, live.instanceId, live.project.id, live.worker?.id ?? ''];
    const acceptAppearance = appearanceAcceptor.current;
    const active = () =>
      current.current === live &&
      !live.controller.signal.aborted &&
      isCurrentProjectView(
        live.project.id,
        route.current.pathname,
        live.projectController,
        current.current?.projectController,
        live.project.handle,
      );
    try {
      const failures = await refreshProjectView(
        () => live.api.presentation(live.controller.signal),
        async () => {
          await refreshSessionProjectQueries(queryClient, key, live.controller.signal);
        },
        active,
        (value) => acceptAppearance?.(value),
      );
      const failure = failures.find(terminal);
      if (active() && failure) refused(failure);
    } finally {
      // A quick refresh still shows its button turning once.
      await noticed;
      setRefreshingSession((previous) => (previous === live ? null : previous));
    }
  }
  async function disconnect() {
    const live = current.current;
    if (
      !live ||
      disconnecting.current ||
      switching.current ||
      ((live.actions.unresolved > 0 || keptActionCount(recovery.current) > 0) && !window.confirm(discardActionWarning))
    )
      return;
    disconnecting.current = true;
    setDisconnectBusy(true);
    setSwitchNotice('');
    try {
      await forgetDevice(live.api).catch(() => {});
      await live.api.endBrowserSession(undefined, true);
      if (current.current?.api === live.api) {
        const home = projectHome(live.project);
        clear('', 'signed out');
        setSignIn(false);
        navigate(home);
      }
    } catch {
      if (current.current?.api === live.api) {
        setSwitchNotice('Sign-out could not be confirmed. Try Disconnect again.');
      }
    } finally {
      disconnecting.current = false;
      setDisconnectBusy(false);
    }
  }
  const connected = session && projectMatches(session.project, routeProject);
  const projectOptions = connected ? session.api.browserSession?.projects : undefined;
  const showProjectSwitcher = connected && canSwitchProject(session.project.id, projectOptions);
  const visiting =
    !session &&
    !restoring &&
    !resumable &&
    !publishedHistory &&
    validPublicAddress(routeProject) &&
    visitorPath(location.pathname)
      ? routeProject
      : undefined;
  const visit = useVisit(checked ? visiting : undefined);
  const visitor = visiting !== undefined && visit.status === 'open' ? visit.visit.session : undefined;
  const visibleAppearance = connected ? appearance : visitor?.presentationSnapshot.presentation;
  const brandName = visibleAppearance?.brand_name ?? 'FireController';
  const projectName = connected ? (visibleAppearance?.name ?? session.project.name) : visitor?.project.name;
  const headerHome = connected
    ? projectHome(session.project)
    : routeProject && !restoring && !resumable
      ? `/projects/${encodeURIComponent(routeProject)}`
      : '/';
  useLayoutEffect(() => {
    applyPresentationRoot(document.documentElement, document, visibleAppearance);
  }, [visibleAppearance]);
  // Even without a saved tab the browser may already be signed in.
  const opening =
    !connected &&
    !detached.shown &&
    (!checked ||
      restoring ||
      session ||
      (resumable && connecting) ||
      (!publicRoute && visiting !== undefined && visit.status === 'loading' && !signIn));
  const canSignIn = !connected && Boolean(routeProject) && !restoring && !resumable;
  const signInForm = (dialog: boolean) => (
    <Connect
      key={routeProject ?? 'root'}
      inline={Boolean(routeProject)}
      dialog={dialog}
      projectId={routeProject ?? ''}
      busy={connecting}
      notice={notice}
      onConnect={(project, token) => void connect(project, token)}
      cancel={() => clear('Connection cancelled.')}
    />
  );
  // One form at a time: the page's own steps aside while the dialog is open.
  const login = !(canSignIn && signIn) && signInForm(false);
  const historyRevision = publishedHistory ? Number(publishedHistory.params.revision) : undefined;
  const historyGeneration = new URLSearchParams(location.search).get('generation') ?? undefined;
  const validHistory =
    !publishedHistory ||
    (Number.isSafeInteger(historyRevision) &&
      Number(historyRevision) > 0 &&
      String(historyRevision) === publishedHistory.params.revision &&
      validPublicGeneration(historyGeneration));
  if (opening)
    return (
      <>
        <header className="mast workspace-mast">
          <div className="mast-inner">
            <div className="mast-identity">
              <div className="mast-title">
                <span className="brand">
                  <Flame />
                  <span className="mast-name">{brandName}</span>
                </span>
              </div>
            </div>
          </div>
        </header>
        <main role="status">
          <span className="visually-hidden">Opening project</span>
        </main>
      </>
    );
  return (
    <PresentationContext.Provider value={visibleAppearance}>
      {connected && (
        <PullRefresh refreshing={refreshingSession === session} refresh={() => void refreshVisibleData()} />
      )}
      <header className="mast workspace-mast">
        <div className="mast-inner">
          <div className="mast-identity">
            <span className="mast-app">{brandName}</span>
            <div className="mast-title">
              <Link
                className="brand"
                to={headerHome}
                aria-label={showProjectSwitcher ? `${projectName} home` : undefined}
              >
                <Flame />
                {!showProjectSwitcher && <span className="mast-name">{projectName ?? brandName}</span>}
              </Link>
              {showProjectSwitcher && (
                <ProjectSwitcher
                  projectID={session.project.id}
                  activeName={projectName}
                  projects={projectOptions}
                  busy={switchBusy || disconnectBusy}
                  select={(project) => void switchProject(project)}
                />
              )}
            </div>
          </div>
          {connected && !switchBusy && <HealthBanner key={session.nonce} session={session} placement="badges" />}
          <div className="mast-meta">
            {canSignIn && (
              <button ref={signInButton} type="button" onClick={() => setSignIn(true)} aria-expanded={signIn}>
                Sign in
              </button>
            )}
            {connected && (
              <ProjectHeaderUtilities
                status={metadataStatus}
                refreshing={refreshingSession === session}
                busy={switchBusy || disconnectBusy}
                refresh={() => void refreshVisibleData()}
                disconnect={disconnect}
                notices={!switchBusy && <HealthBanner key={session.nonce} session={session} placement="menu" />}
              />
            )}
          </div>
        </div>
      </header>
      {canSignIn && signIn && (
        <Popup
          accessibleLabel="Sign in"
          onClose={() => {
            setSignIn(false);
            signInButton.current?.focus({ preventScroll: true });
          }}
        >
          {signInForm(true)}
        </Popup>
      )}
      {connected && !switchBusy && <HealthBanner key={session.nonce} session={session} placement="bars" />}
      {connected && switchNotice && (
        <p className="project-switch-notice notice" role="alert">
          {switchNotice}
        </p>
      )}
      {!connected && detached.shown && (
        <DetachedActionNotice
          recovery={detached.shown}
          discard={() => {
            if (window.confirm(discardActionWarning)) setKept({ ...recovery.current, shown: null });
          }}
        />
      )}
      {connected && (
        <OtherLoginActionNotice
          kept={detached}
          discard={() => {
            if (window.confirm(discardActionWarning)) setKept(nothingKept);
          }}
        />
      )}
      {connected ? (
        switchBusy ? (
          <WorkspaceSkeleton folded={bannerFolded(location.pathname)} />
        ) : (
          <Workspace
            key={session.nonce}
            session={session}
            repository={
              repositoryMetadata?.lifetime === session.projectController
                ? repositoryMetadata.repository
                : session.project.repository
            }
            metadataStatus={metadataStatus}
            reconnectProjectUpdates={reconnectProjectUpdates}
            fail={(error) => {
              if (terminal(error)) refused(error);
            }}
          />
        )
      ) : resumable ? (
        <OpeningProject
          notice={notice}
          signIn={() => {
            clear('');
            setSignIn(true);
          }}
          retry={() => setReconnect((value) => value + 1)}
          cancel={() => clear('Connection cancelled.')}
        />
      ) : visiting !== undefined && visit.status === 'open' ? (
        <VisitorWorkspace key={visit.visit.session.nonce} visit={visit.visit} signIn={login} />
      ) : visiting !== undefined && visit.status !== 'none' ? (
        <VisitorOpening state={visit} pathname={location.pathname} />
      ) : publicRoute && routeProject && validPublicAddress(routeProject) && validHistory ? (
        <PublicProjectAddress
          key={`${routeProject}:${historyRevision ?? ''}:${historyGeneration ?? ''}`}
          address={routeProject}
          found={visiting !== undefined && visit.status === 'none' ? visit : undefined}
          revision={historyRevision}
          generation={historyGeneration}
          embedded
          fallback={login || <p className="empty">This project has no published overview.</p>}
        />
      ) : (
        login
      )}
      <footer className="footer">
        <span className="attribution">
          Powered by{' '}
          <a
            href="https://github.com/FireController-FireDevOps/FireController"
            target="_blank"
            rel="noreferrer noopener"
          >
            FireController
          </a>
        </span>
      </footer>
    </PresentationContext.Provider>
  );
}

function PublishedOverviewUnavailable({ historical = false }: { historical?: boolean }) {
  return (
    <section className="panel empty">
      <h2>{historical ? 'Published page unavailable' : 'No published overview'}</h2>
      <p>{historical ? 'This revision is no longer available.' : 'This project has no published overview yet.'}</p>
    </section>
  );
}

export function ProjectPage() {
  const { session, home } = useWorkspace();
  const [search] = useSearchParams();
  const published = search.get('view') === 'public';
  const label = useProjectHeading('map');
  const visit = useVisit(published ? projectAddress(session.project) : undefined);
  // Visitors get the real pages, so this opens what they see.
  if (published && visit.status === 'open')
    return <Navigate replace to={`/public/${visit.visit.session.visitor.slug}`} />;
  const known = visit.status === 'none' ? visit : undefined;
  const actions = (
    <div className="project-view-actions">
      <span className="badge neutral">{published ? 'Public' : 'Private'}</span>
      <Link className="review-details-link" to={`${home}/project${published ? '' : '?view=public'}`}>
        {published ? 'Private version' : 'Public version'} ↗
      </Link>
    </div>
  );
  return published ? (
    <>
      <header className="page-heading tab-heading">
        <h2>{label}</h2>
        {actions}
      </header>
      {visit.status === 'failed' ? (
        <PublicProjectLoadState
          embedded
          notice="The published view could not be loaded. Try again."
          retry={visit.retry}
        />
      ) : !known ? (
        <PublicProjectLoadState embedded retry={() => {}} />
      ) : (
        <PublicProjectAddress
          address={projectAddress(session.project)}
          found={known}
          embedded
          theme={false}
          fallback={<PublishedOverviewUnavailable />}
        />
      )}
    </>
  ) : (
    <ProjectMap headerActions={actions} />
  );
}

function FormerProjectMap() {
  const { home } = useWorkspace();
  const location = useLocation();
  // The address can still have the project's ID while home already has its handle.
  const suffix = location.pathname.replace(/^\/projects\/[^/]+\/map/u, '');
  return <Navigate replace to={`${home}/project${suffix}${location.search}${location.hash}`} />;
}

function ProjectPublishedHistory() {
  const { session } = useWorkspace(),
    { revision } = useParams(),
    [search] = useSearchParams();
  const number = Number(revision),
    generation = search.get('generation') ?? undefined;
  return Number.isSafeInteger(number) &&
    number > 0 &&
    String(number) === revision &&
    validPublicGeneration(generation) ? (
    <PublicProjectAddress
      address={projectAddress(session.project)}
      revision={number}
      generation={generation}
      embedded
      theme={false}
      fallback={<PublishedOverviewUnavailable historical />}
    />
  ) : (
    <PublishedOverviewUnavailable historical />
  );
}
export async function readJobPanel<T>(
  signal: AbortSignal,
  read: (signal: AbortSignal) => Promise<T>,
  fail: (error: unknown) => void,
): Promise<T> {
  try {
    return await read(signal);
  } catch (error) {
    if (!signal.aborted && terminal(error)) fail(error);
    throw error;
  }
}

function jobPanelSignal(session: Session, signal: AbortSignal): AbortSignal {
  return AbortSignal.any([signalFor(session, signal), session.projectController.signal]);
}

export function JobSummaryPanel({ jobId, jobRevision }: { jobId: string; jobRevision: number }) {
  const { session, key, fail } = useWorkspace();
  const query = useQuery({
    queryKey: [...key, 'job-summary', jobId],
    queryFn: ({ signal }) =>
      readJobPanel(jobPanelSignal(session, signal), (current) => session.api.jobSummary(jobId, current), fail),
    staleTime: Infinity,
  });
  return (
    <ReadState read={query} error={query.error} loading={query.isPending} empty={false}>
      {query.data && query.data.revision > 0 && query.data.title !== '' && (
        <section className="panel brief" aria-label="Job summary">
          <h3>{query.data.title || 'Job summary'}</h3>
          <p className="item-meta">Summary revision {query.data.revision}</p>
          {query.data.job_revision !== jobRevision && (
            <p className="notice">
              The job changed while its summary was being read. Refresh visible data to align this view.
            </p>
          )}
          <EditorialMarkdown>{query.data.body}</EditorialMarkdown>
        </section>
      )}
    </ReadState>
  );
}

export async function restoredWorker(
  api: Pick<Api, 'worker'>,
  workerID: string,
  signal: AbortSignal,
): Promise<Worker | null> {
  try {
    return await api.worker(workerID, signal);
  } catch (error) {
    if (error instanceof ApiError && error.status === 404 && error.code === 'not_found') return null;
    throw error;
  }
}

function Flame() {
  return <img className="flame" src={flameEmber} alt="" aria-hidden="true" />;
}
export function OpeningProject({
  notice,
  retry,
  cancel,
  signIn,
}: {
  notice: string;
  retry(): void;
  cancel(): void;
  signIn?(): void;
}) {
  return (
    <main className="opening-project">
      <section className="panel opening-project-card" aria-labelledby="opening-project-title">
        <h1 id="opening-project-title">Project connection unavailable</h1>
        <p className="notice" role="alert">
          {notice || 'The project could not be reached. Try again when the connection is available.'}
        </p>
        <div className="opening-project-actions">
          <TryAgain className="primary" onClick={retry} />
          {signIn && (
            <button type="button" onClick={signIn}>
              Sign in again
            </button>
          )}
          <button type="button" onClick={cancel}>
            Cancel connection
          </button>
        </div>
      </section>
    </main>
  );
}

export function Connect({
  projectId,
  busy,
  notice,
  onConnect,
  cancel,
  inline = false,
  dialog = false,
}: {
  inline?: boolean;
  /** Shown in a popup, which brings its own frame. */
  dialog?: boolean;
  projectId: string;
  busy: boolean;
  notice: string;
  onConnect(project: string, token: string): void;
  cancel(): void;
}) {
  const [token, setToken] = useState('');
  const field = useRef<HTMLInputElement>(null);
  useEffect(() => {
    if (dialog && !busy) field.current?.focus({ preventScroll: true });
  }, [dialog, busy]);
  function submit(event: FormEvent) {
    event.preventDefault();
    const supplied = token;
    setToken('');
    onConnect(projectId, supplied);
  }
  const card = (
    <section className="connect-card">
      <h2>{inline ? `Sign in to ${projectId}` : 'Sign in'}</h2>
      {notice && (
        <div className="notice" role="alert">
          {notice}
        </div>
      )}
      <form
        data-browser-draft
        data-browser-dirty={Boolean(token)}
        data-browser-busy={busy}
        onSubmit={submit}
        autoComplete="off"
      >
        <label htmlFor="project-credential">{projectId ? 'Project credential' : 'Credential'}</label>
        <input
          ref={field}
          id="project-credential"
          name="project-credential"
          type="password"
          value={token}
          onChange={(event) => setToken(event.target.value)}
          required
          maxLength={4096}
          autoComplete="off"
          disabled={busy}
        />
        <p className="field-note">Sign in again after 30 days away or 90 days from sign-in, whichever comes first.</p>
        <button className="primary" type="submit" disabled={busy}>
          {busy ? 'Connecting…' : projectId ? 'Connect to project' : 'Sign in'}
        </button>
        {busy && (
          <button type="button" onClick={cancel}>
            Cancel connection
          </button>
        )}
      </form>
    </section>
  );
  if (dialog) return card;
  return (
    <main className={inline ? 'project-signin' : 'connect-layout'}>
      {!inline && (
        <section className="connect-intro">
          <h1>
            Keep work
            <br /> moving.
          </h1>
          <p>A clear view of your AI agents, their jobs, and your review queue.</p>
          <div className="intro-rule" />
          <p className="quiet-light">Sign in with your credential to open your projects.</p>
        </section>
      )}
      {card}
    </main>
  );
}

export function ProjectConnectionStatus({
  status,
  connectedLabel = 'Connected',
}: {
  status: LiveStatus;
  connectedLabel?: string;
}) {
  const label =
    status === 'live'
      ? connectedLabel
      : status === 'closed'
        ? 'Disconnected'
        : status === 'reconnecting'
          ? 'Reconnecting'
          : 'Connecting';
  return (
    <span
      className={`connection-note connection-${status}`}
      role="status"
      aria-label={`Project updates: ${status === 'live' ? 'connected' : label.toLowerCase()}`}
    >
      {label}
    </span>
  );
}

function canSwitchProject(projectID: string, projects?: BrowserProjectOption[]): projects is BrowserProjectOption[] {
  return Boolean(
    projects?.some((project) => project.id === projectID) && projects.some((project) => project.id !== projectID),
  );
}

export function ProjectSwitcher({
  projectID,
  activeName,
  projects,
  busy,
  select,
}: {
  projectID: string;
  activeName?: string;
  projects?: BrowserProjectOption[];
  busy: boolean;
  select(projectID: string): void;
}) {
  if (!canSwitchProject(projectID, projects)) return null;
  const options = projects.map((project) =>
    project.id === projectID && activeName ? { ...project, name: activeName } : project,
  );
  return (
    <label className="project-switcher">
      <span className="visually-hidden">Switch project</span>
      <span className="project-switcher-name" aria-hidden="true">
        {options.find((project) => project.id === projectID)?.name}
      </span>
      <span className="project-switcher-chevron" aria-hidden="true">
        ▾
      </span>
      <select
        aria-label="Switch project"
        value={projectID}
        disabled={busy}
        aria-busy={busy}
        onChange={(event) => select(event.target.value)}
      >
        {options.map((project) => {
          const duplicateName = options.some((other) => other.id !== project.id && other.name === project.name);
          return (
            <option key={project.id} value={project.id}>
              {duplicateName ? `${project.name} · ${project.handle}` : project.name}
            </option>
          );
        })}
      </select>
    </label>
  );
}

/** One turn of the refresh icon. */
const refreshShownFor = 800;

// Drawn rather than typed, so it turns about its own middle in every font.
function RefreshIcon() {
  return (
    <svg className="refresh-icon" viewBox="0 0 24 24" aria-hidden="true">
      <path d="M19.5 12a7.5 7.5 0 1 1-2.2-5.3L20 9.4M20 4v5.4h-5.4" />
    </svg>
  );
}

export function ProjectHeaderUtilities({
  status,
  refreshing,
  busy = false,
  refresh,
  disconnect,
  notices,
}: {
  status: LiveStatus;
  refreshing: boolean;
  busy?: boolean;
  refresh(): void;
  disconnect(): void;
  notices?: ReactNode;
}) {
  const menu = useHeaderPopover();
  return (
    <div className="header-utilities" role="group" aria-label="Project utilities">
      <button
        type="button"
        className="header-icon-button"
        aria-label="Refresh visible data"
        title={refreshing ? 'Refreshing…' : 'Refresh'}
        aria-busy={refreshing}
        disabled={refreshing || busy}
        onClick={refresh}
      >
        <RefreshIcon />
        <span className="visually-hidden">{refreshing ? 'Refreshing…' : 'Refresh'}</span>
      </button>
      {notices}
      <details ref={menu} name="header-popover" className="header-menu">
        <summary className="header-icon-button" aria-label="Project menu" title="Menu">
          <span aria-hidden="true">☰</span>
          <span className={`header-menu-dot connection-dot-${status}`} aria-hidden="true" />
        </summary>
        <div className="header-menu-panel">
          <ProjectConnectionStatus status={status} />
          <a className="header-utility-link" href="/oauth/apps" target="_blank" rel="noopener">
            Connected apps
          </a>
          <button type="button" onClick={disconnect}>
            Sign out
          </button>
        </div>
      </details>
    </div>
  );
}

export function ProjectUpdateNotice({ status, reconnect }: { status: LiveStatus; reconnect(): void }) {
  if (status !== 'closed') return null;
  return (
    <p className="notice" role="status">
      Project updates disconnected. Displayed project data may be stale.{' '}
      <button type="button" onClick={reconnect}>
        Reconnect project updates
      </button>
    </p>
  );
}

export function Workspace({
  session,
  repository = session.project.repository,
  metadataStatus,
  reconnectProjectUpdates,
  fail,
}: {
  session: Session;
  repository?: string;
  metadataStatus: LiveStatus;
  reconnectProjectUpdates(): void;
  fail(error: unknown): void;
}) {
  const presentation = usePresentation();
  const reviewsHeading = useProjectHeading('reviews');
  const queryClient = useQueryClient();
  const key = useMemo(
    () => ['fc', session.nonce, session.instanceId, session.project.id, session.worker?.id ?? ''] as const,
    [session],
  );
  const home = projectHome(session.project);
  const health = useHealthBannerIssues(session);
  const location = useLocation();
  const pathname = location.pathname;
  const reviewsPath = `${home}/reviews`;
  const openedQueue = pathname === reviewsPath;
  const pageStart = usePageStart();
  const readingRoot = useRef<HTMLElement>(null);
  const navigationType = useNavigationType();
  const { follow: followReviewFragment } = useContext(ReviewFragmentNavigation);
  const queueFragment = (pathname === home || openedQueue) && isReviewQueueFragment(location.hash);
  const legacyQueueLink = pathname === home && queueFragment;
  const restoringPosition = useReadingPosition(
    readingRoot,
    JSON.stringify([
      session.instanceId,
      session.project.id,
      session.binding?.sessionID ?? session.nonce,
      pathname,
      location.search,
      location.key,
    ]),
    navigationType === 'POP' && !(followReviewFragment && queueFragment),
    openedQueue,
  );
  const reviewsSelected = legacyQueueLink || openedQueue || pathname.startsWith(`${reviewsPath}/`);
  const publicPreview = pathname === `${home}/project` && new URLSearchParams(location.search).get('view') === 'public';
  const [unresolved, setUnresolved] = useState(session.actions.unresolved);
  useEffect(() => session.actions.subscribe(() => setUnresolved(session.actions.unresolved)), [session.actions]);
  const failRef = useRef(fail);
  useEffect(() => {
    failRef.current = fail;
  }, [fail]);
  const onFailure = useCallback((error: unknown) => failRef.current(error), []);
  useEffect(() => {
    forwardTerminalHealthFailure(health.error, session.controller.signal, onFailure);
  }, [health.error, session.controller, onFailure]);
  const value = useMemo(
    () => ({ session, key, home, repository, fail: onFailure }),
    [session, key, home, repository, onFailure],
  );
  const projectName = presentation?.name ?? session.project.name;
  const hero = (
    <DeliveryHero>
      <ProjectIdentityHero
        name={projectName}
        repository={repository}
        category={presentation?.headings.hero_eyebrow}
        introduction={presentation?.headings.hero_description}
        publicHref={session.project.published ? `${home}/project?view=public` : undefined}
      />
    </DeliveryHero>
  );
  return (
    <WorkspaceContext.Provider value={value}>
      <RestoringReadingPosition.Provider value={restoringPosition}>
        <main ref={readingRoot} className="workspace">
          {/* Above the queue, which fills a phone's first screens. */}
          {!publicPreview && pathname === home && !legacyQueueLink && <MissingContactsNotice />}
          {!publicPreview &&
            (bannerFolded(pathname) ? (
              <FoldedHero name={projectName} label={reviewsHeading}>
                {hero}
              </FoldedHero>
            ) : (
              hero
            ))}
          <ProjectTabs home={home} pathname={pathname} reviewsSelected={reviewsSelected} health={health.data} />
          <StaleReadNotice scope={key} />
          <ProjectUpdateNotice status={metadataStatus} reconnect={reconnectProjectUpdates} />
          {pathname === home && <PublicTextNotice />}
          {(pathname === home || reviewsSelected) && <DispatchHoldNotice />}
          {unresolved > 0 && (
            <section className="notice" role="status">
              <p>
                {unresolved} change{unresolved === 1 ? ' is' : 's are'} still waiting for confirmation. Return to the
                original page before leaving or reloading.
              </p>
              <ActionRecoveryDetails
                actions={session.actions}
                projectID={session.project.id}
                instanceID={session.instanceId}
              />
            </section>
          )}
          <div className="project-main">
            <div ref={pageStart} className="main-content">
              <Routes>
                <Route
                  path="/projects/:projectId"
                  element={
                    legacyQueueLink ? (
                      <Navigate replace to={{ pathname: reviewsPath, search: location.search, hash: location.hash }} />
                    ) : (
                      <Delivery />
                    )
                  }
                />
                <Route path="/projects/:projectId/project" element={<ProjectPage />} />
                <Route path="/projects/:projectId/published/history/:revision" element={<ProjectPublishedHistory />} />
                <Route path="/projects/:projectId/jobs" element={<Jobs />} />
                <Route path="/projects/:projectId/changes" element={<ChangesPage />} />
                <Route path="/projects/:projectId/search" element={<SearchPage />} />
                <Route path="/projects/:projectId/health/:issueId?" element={<HealthPage />} />
                <Route path="/projects/:projectId/settings" element={<ProjectSettings />} />
                <Route path="/projects/:projectId/workers" element={<Workers />} />
                <Route path="/projects/:projectId/workers/:workerId" element={<WorkerPage />} />
                <Route path="/projects/:projectId/notes" element={<NotesView />} />
                <Route path="/projects/:projectId/notes/:noteId" element={<NoteView />} />
                <Route path="/projects/:projectId/notes/:noteId/history/:revision" element={<NoteRevisionView />} />
                <Route path="/projects/:projectId/jobs/:jobId" element={<JobDetail />} />
                <Route path="/projects/:projectId/inbox" element={<Inbox />} />
                <Route path="/projects/:projectId/inbox/:conversationId" element={<ConversationLink />} />
                <Route path="/projects/:projectId/reviews" element={<ReviewQueueView />} />
                <Route
                  path="/projects/:projectId/reviews/history"
                  element={<ReviewQueueView key="history" history />}
                />
                <Route path="/projects/:projectId/reviews/pulls/:number" element={<ReviewPullView />} />
                <Route path="/projects/:projectId/reviews/runs/:runId" element={<ReviewRunView />} />
                <Route path="/projects/:projectId/map/*" element={<FormerProjectMap />} />
                <Route path="/projects/:projectId/project/entries/:entryId" element={<ProjectMapEntryView />} />
                <Route
                  path="/projects/:projectId/project/entries/:entryId/history/:revision"
                  element={<ProjectMapRevisionView />}
                />
                <Route
                  path="*"
                  element={
                    <section className="panel panel-padded">
                      <h2>Page unavailable</h2>
                      <Link to={home}>Return to Delivery</Link>
                    </section>
                  }
                />
              </Routes>
            </div>
          </div>
        </main>
      </RestoringReadingPosition.Provider>
    </WorkspaceContext.Provider>
  );
}

function Workers() {
  const label = useProjectHeading('workers');
  return (
    <>
      <div className="page-heading tab-heading">
        <h2>{label}</h2>
      </div>
      <WorkersList>
        <WorkerChooser className="worker-chooser-page" />
      </WorkersList>
    </>
  );
}
export function Jobs() {
  const label = useProjectHeading('jobs');
  const [search, setSearch] = useSearchParams();
  const filters = readJobFilters(search);
  const select = (next: JobFilters) => setSearch(jobFilterSearch(next));
  return (
    <>
      <div className="page-heading tab-heading">
        <h2>{label}</h2>
      </div>
      <div className="filters">
        <label>
          Status
          <select
            aria-label="Job status"
            value={filters.status}
            onChange={(event) => select({ ...filters, status: event.target.value as JobFilters['status'] })}
          >
            <option value="open">Open jobs</option>
            <option value="">All statuses</option>
            <option value="active">Active</option>
            <option value="parked">Parked</option>
            <option value="blocked">Blocked</option>
            <option value="completed">Closed</option>
          </select>
        </label>
        <JobWorkerFilter selected={filters.workerID} select={(workerID) => select({ ...filters, workerID })} />
      </div>
      <JobList key={`${filters.status}/${filters.workerID}`} filters={filters} />
    </>
  );
}
function JobWorkerFilter({ selected, select }: { selected: string; select(workerID: string): void }) {
  const { session, key } = useWorkspace();
  const client = useQueryClient();
  const paging = usePaging(JSON.stringify(usePresentation()?.worker_order ?? []));
  const query = useQuery({
    queryKey: [...key, 'workers', paging.cursor],
    queryFn: ({ signal }) =>
      session.api.workers(
        { limit: pageSize, ...(paging.cursor ? { cursor: paging.cursor } : {}) },
        signalFor(session, signal),
      ),
    staleTime: Infinity,
  });
  const workers = query.data?.items ?? [];
  // Reuse already loaded page labels; an off-page URL identity needs no new read.
  const selectedWorker = selected
    ? client
        .getQueriesData<{ items: Worker[] }>({ queryKey: [...key, 'workers'] })
        .flatMap(([, page]) => page?.items ?? [])
        .find((worker) => worker.id === selected)
    : undefined;
  return (
    <div className="job-worker-filter">
      <label>
        Worker
        <select aria-label="Job worker" value={selected} onChange={(event) => select(event.target.value)}>
          <option value="">All workers</option>
          {selected && !workers.some((worker) => worker.id === selected) && (
            <option value={selected}>{selectedWorker?.name ?? selected}</option>
          )}
          {workers.map((worker) => (
            <option key={worker.id} value={worker.id}>
              {worker.name}
            </option>
          ))}
        </select>
      </label>
      {selected && (
        <button
          className="worker-filter-clear"
          type="button"
          aria-label="Show jobs for all workers"
          onClick={() => select('')}
        >
          ×
        </button>
      )}
      {(paging.number > 1 || query.data?.has_more) && (
        <div className="worker-option-pages small-buttons">
          <span>Workers page {paging.number}</span>
          <button type="button" disabled={paging.number === 1 || query.isFetching} onClick={paging.previous}>
            Previous workers
          </button>
          <button
            type="button"
            disabled={!query.data?.has_more || !query.data.cursor || query.isFetching}
            onClick={() => {
              if (query.data?.cursor) paging.next(query.data.cursor);
            }}
          >
            More workers
          </button>
        </div>
      )}
      {query.error && (
        <span className="error-copy" role="alert">
          Worker choices could not be loaded.
        </span>
      )}
    </div>
  );
}

export function JobDetail() {
  const { jobId = '' } = useParams();
  const [search] = useSearchParams();
  const returnSearch = jobFilterSearch(readJobFilters(search));
  const { home } = useWorkspace();
  const query = useRecord(records.job, jobId, { refetchInterval: refreshEvery(workRefresh) });
  const job = query.data;
  return (
    <>
      <Link className="back-link" to={`${home}/jobs${returnSearch}`}>
        ← Back to jobs
      </Link>
      <ReadState read={query} error={query.error} loading={query.isPending} empty={false}>
        {job && (
          <>
            <div className="page-heading job-page-heading">
              <h2>{job.title}</h2>
              <p className="job-standing">
                <JobStanding job={job} />
                <span>
                  <JobWorkLine
                    job={job}
                    name={
                      <Link to={`${home}/workers/${encodeURIComponent(job.worker_id)}`}>
                        <WorkerName id={job.worker_id} />
                      </Link>
                    }
                  />
                </span>
                {job.asked_by && <span>Asked for by {job.asked_by.name}</span>}
              </p>
              <ApprovedWork job={job} />
            </div>
            <JobQuestions key={`questions-${jobId}`} job={job} />
            <JobFiles job={job} />
            <JobFinish job={job} />
            <AskAboutThis key={`ask-${jobId}`} page="job" pageId={jobId} />
            <ContextualNotes key={`notes-${jobId}`} jobId={jobId} initialPage={job.notes} />
            <JobSummaryPanel jobId={jobId} jobRevision={job.revision} />
            <section className="panel brief">
              <h3>Job brief</h3>
              <EditorialMarkdown>{job.brief || 'No brief supplied.'}</EditorialMarkdown>
              <dl className="metadata">
                <div>
                  <dt>Job ID</dt>
                  <dd>{job.id}</dd>
                </div>
                <div>
                  <dt>Created</dt>
                  <dd>
                    <RelativeTime value={job.created_at} />
                  </dd>
                </div>
                <div>
                  <dt>Updated</dt>
                  <dd>
                    <RelativeTime value={job.updated_at} />
                  </dd>
                </div>
                <JobWriters job={job} />
                <JobVisitors jobId={jobId} shown={job.show_visitors === true} />
              </dl>
            </section>
            <JobWorkstreamPanel key={`workstream-${jobId}`} jobId={jobId} />
            <JobBlockersContent
              blockers={job.blockers.filter(
                (blocker) => !job.questions?.some((question) => question.blocker_id === blocker.id),
              )}
            />
            <JobProgressPanel progress={job.progress} status={job.status} />
            <JobHistoryPanel key={`history-${jobId}`} jobId={jobId} />
            <JobChecklistPanel
              key={`checklist-${jobId}`}
              jobId={jobId}
              jobRevision={job.revision}
              summary={job.checklist}
            />
          </>
        )}
      </ReadState>
    </>
  );
}
/** The job's state as a filled label, which says so when the job waits for the user. */
function JobStanding({ job }: { job: Job }) {
  const waiting = useProjectQuestions().some((question) => question.job_id === job.id && !question.held_step);
  return waiting ? (
    <span className="job-state job-state-hot">Needs you</span>
  ) : (
    <span className={`job-state status-${job.finish?.closed_as === 'dropped' ? 'parked' : job.status}`}>
      {jobStateLabel({ status: job.status, closed_as: job.finish?.closed_as })}
    </span>
  );
}
export function ChecklistItems({ items }: { items: ChecklistItem[] }) {
  return items.length ? (
    <ol>
      {items.map((item) => (
        <li key={item.id}>
          <span className="badge neutral">{item.done ? 'Completed' : 'To do'}</span>
          <EditorialMarkdown>{item.text}</EditorialMarkdown>
        </li>
      ))}
    </ol>
  ) : (
    <p className="empty">No checklist items.</p>
  );
}
function JobChecklistPanel({
  jobId,
  jobRevision,
  summary,
}: {
  jobId: string;
  jobRevision: number;
  summary: JobChecklistSummary;
}) {
  const [open, setOpen] = useState(false);
  return (
    <section className="panel panel-padded job-detail-panel" aria-label="Current job checklist">
      <h3>Checklist</h3>
      <p className="item-meta">
        <span>
          {summary.completed}/{summary.total} completed
          <DetailGap />
          Checklist revision {summary.revision}
        </span>
      </p>
      <ChecklistItems items={summary.remaining} />
      <button type="button" aria-expanded={open} onClick={() => setOpen((value) => !value)}>
        {open ? 'Close full checklist' : 'Show full checklist and history'}
      </button>
      {open && <JobFullChecklist jobId={jobId} jobRevision={jobRevision} />}
    </section>
  );
}
function JobFullChecklist({ jobId, jobRevision }: { jobId: string; jobRevision: number }) {
  const [showHistory, setShowHistory] = useState(false);
  const query = useRecord(records.checklist, jobId);
  const checklist = query.data;
  return (
    <ReadState read={query} error={query.error} loading={query.isPending} empty={false}>
      {checklist && (
        <div className="brief">
          {checklist.job_revision !== jobRevision && (
            <p className="notice" role="status">
              This job changed while its details were being read. Refresh visible data to align the brief and checklist.
            </p>
          )}
          <ChecklistItems items={checklist.items} />
          <button type="button" aria-expanded={showHistory} onClick={() => setShowHistory((value) => !value)}>
            {showHistory ? 'Close checklist history' : 'Show checklist history'}
          </button>
          {showHistory && (
            <JobChecklistHistory jobId={jobId} jobRevision={jobRevision} checklistRevision={checklist.revision} />
          )}
        </div>
      )}
    </ReadState>
  );
}
function JobChecklistHistory({
  jobId,
  jobRevision,
  checklistRevision,
}: {
  jobId: string;
  jobRevision: number;
  checklistRevision: number;
}) {
  const { query, paging } = useHistoryPage(historyPages.checklist, jobId);
  return (
    <div className="brief" aria-label="Checklist revision history">
      <h4>Checklist history</h4>
      <ReadState read={query} error={query.error} loading={query.isPending} empty={!query.data?.items.length}>
        {query.data?.items.map((entry) => (
          <article className="brief" key={entry.revision}>
            <p className="item-meta">
              <span>
                Checklist revision {entry.revision}
                <DetailGap />
                Recorded against job revision {entry.job_revision}
              </span>
            </p>
            {(entry.job_revision > jobRevision || entry.revision > checklistRevision) && (
              <p className="notice" role="status">
                The job or checklist changed while its details were being read. Refresh visible data to align this view.
              </p>
            )}
            <ChecklistItems items={entry.items} />
            <dl className="metadata">
              <div>
                <dt>Recorded by</dt>
                <dd>{entry.actor_id}</dd>
              </div>
              <div>
                <dt>Worker</dt>
                <dd>{entry.worker_id ? <WorkerName id={entry.worker_id} /> : 'No worker attribution'}</dd>
              </div>
              <div>
                <dt>Recorded</dt>
                <dd>
                  <RelativeTime value={entry.created_at} />
                </dd>
              </div>
            </dl>
          </article>
        ))}
      </ReadState>
      <Pager paging={paging} page={query.data} label="checklist history" busy={query.isFetching} />
    </div>
  );
}
/** Names the job or worker a blocker points at; the ID shows until the name is read. */
function BlockingJob({ id }: { id: string }) {
  const { home } = useWorkspace();
  return (
    <Link to={`${home}/jobs/${encodeURIComponent(id)}`}>
      <JobTitle id={id} />
    </Link>
  );
}
function BlockingWorker({ id }: { id: string }) {
  const { home } = useWorkspace();
  return (
    <Link to={`${home}/workers/${encodeURIComponent(id)}`}>
      <WorkerName id={id} />
    </Link>
  );
}
function BlockingPull({ number }: { number?: number }) {
  const { home } = useWorkspace();
  return <Link to={`${home}/reviews/pulls/${number}`}>PR #{number}</Link>;
}
export function JobBlockersContent({ blockers }: { blockers: JobBlocker[] }) {
  if (!blockers.length) return null;
  return (
    <section className="panel brief" aria-label="Job blockers">
      <h3>Blockers</h3>
      <ul>
        {blockers.map((blocker) => (
          <li key={blocker.id}>
            {blocker.kind === 'job_changed' && (
              <>
                Waiting for a change to <BlockingJob id={blocker.job_id ?? ''} /> after revision{' '}
                {blocker.since_revision}
              </>
            )}
            {blocker.kind === 'job' && (
              <>
                Job <BlockingJob id={blocker.job_id ?? ''} /> must complete
              </>
            )}
            {blocker.kind === 'pr_merged' && (
              <>
                <BlockingPull number={blocker.pull_number} /> must merge
              </>
            )}
            {blocker.kind === 'ci' && (
              <>
                Required CI for <BlockingPull number={blocker.pull_number} />
              </>
            )}
            {blocker.kind === 'idea' && 'Idea'}
            {blocker.kind === 'date' && (
              <>
                Wait ends{' '}
                <time dateTime={blocker.until} title={exactTime(Date.parse(blocker.until ?? ''))}>
                  {relativeWhen(blocker.until ?? '')}
                </time>
              </>
            )}
            {blocker.kind === 'codex_usage' && (
              <>
                Waiting for Codex usage for <BlockingWorker id={blocker.worker_id ?? ''} />
              </>
            )}
            {blocker.kind === 'command' && (
              <>
                Asleep until command <code>{blocker.command_id}</code> on {blocker.host} ends,{' '}
                <time dateTime={blocker.until} title={exactTime(Date.parse(blocker.until ?? ''))}>
                  {relativeWhen(blocker.until ?? '')}
                </time>{' '}
                at the latest
              </>
            )}
            {blocker.kind === 'person' && (
              <>
                Waiting for <BlockingWorker id={blocker.worker_id ?? ''} /> to answer
              </>
            )}
            {blocker.text && <EditorialMarkdown>{blocker.text}</EditorialMarkdown>}
          </li>
        ))}
      </ul>
    </section>
  );
}
export function JobProgressContent({ progress, status }: { progress: JobProgress; status?: JobIdentity['status'] }) {
  const parked = status === 'parked';
  return (
    <div className="brief">
      <div className="job-progress-field">
        <strong>Progress:</strong> <EditorialMarkdown>{progress.summary || 'No progress recorded.'}</EditorialMarkdown>
      </div>
      <div className="job-progress-field">
        <strong>Next:</strong> <EditorialMarkdown>{progress.next || 'None recorded.'}</EditorialMarkdown>
      </div>
      {progress.blocker && (
        <div className="job-progress-field">
          <strong>{parked ? 'Parked reason:' : 'Blocker:'}</strong>{' '}
          <EditorialMarkdown>{progress.blocker}</EditorialMarkdown>
        </div>
      )}
      <div>
        <strong>Evidence</strong>
        {progress.evidence.length ? (
          <ul>
            {progress.evidence.map((item, index) => (
              <li className="full-text" key={`${index}-${item}`}>
                {item}
              </li>
            ))}
          </ul>
        ) : (
          <p className="empty">No evidence references.</p>
        )}
      </div>
    </div>
  );
}
function JobProgressPanel({ progress, status }: { progress: JobProgress; status: JobIdentity['status'] }) {
  return (
    <section className="panel panel-padded job-detail-panel" aria-label="Job progress">
      <h3>Progress</h3>
      <JobProgressContent progress={progress} status={status} />
    </section>
  );
}
/** Everything that happened on the job, newest first, read only when opened. */
function JobHistoryPanel({ jobId }: { jobId: string }) {
  const [open, setOpen] = useState(false);
  return (
    <section className="panel panel-padded job-detail-panel" aria-label="Job history">
      <h3>History</h3>
      <button type="button" aria-expanded={open} onClick={() => setOpen((value) => !value)}>
        {open ? 'Close history' : 'Show history'}
      </button>
      {open && <JobHistory jobId={jobId} />}
    </section>
  );
}
export function jobLogQuery(session: Session, key: readonly string[], jobId: string, cursor = '') {
  return {
    queryKey: [...key, 'job-log', jobId, cursor],
    queryFn: ({ signal }: { signal: AbortSignal }) =>
      session.api.jobLog(jobId, { limit: pageSize, ...(cursor ? { cursor } : {}) }, signalFor(session, signal)),
    staleTime: Infinity,
    gcTime: 0,
    refetchOnMount: 'always' as const,
  };
}
function JobHistory({ jobId }: { jobId: string }) {
  const { session, key, fail } = useWorkspace();
  const paging = usePaging();
  const history = jobLogQuery(session, key, jobId, paging.cursor);
  const query = useQuery({
    ...history,
    queryFn: ({ signal }) =>
      readJobPanel(jobPanelSignal(session, signal), (current) => history.queryFn({ signal: current }), fail),
  });
  return (
    <>
      <ReadState read={query} error={query.error} loading={query.isPending} empty={!query.data?.items.length}>
        <ol className="question-replies job-history">
          {query.data?.items.map((entry) => (
            <JobHistoryEntry key={entry.id} entry={entry} />
          ))}
        </ol>
      </ReadState>
      <Pager paging={paging} page={query.data} label="history" busy={query.isFetching} />
    </>
  );
}
export function inboxWorkerSelector(params: URLSearchParams): string | undefined {
  const values = params.getAll('worker_id');
  if (!values.length) return '';
  return values.length === 1 && /^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$/u.test(values[0]) ? values[0] : undefined;
}
export function Inbox() {
  const [params] = useSearchParams();
  const label = useProjectHeading('inbox');
  const { home } = useWorkspace();
  const workerId = inboxWorkerSelector(params);
  // Workers' inboxes were here before they had pages of their own.
  if (workerId) return <Navigate replace to={workerPath(home, workerId)} />;
  return (
    <>
      <div className="page-heading tab-heading">
        <h2>{label}</h2>
        <Link to={`${home}/workers`}>Workers’ inboxes</Link>
      </div>
      {workerId === undefined && (
        <p className="notice" role="alert">
          This link doesn’t name a worker. Pick one under Workers’ inboxes.
        </p>
      )}
      <UserInbox />
    </>
  );
}
