import { SearchPage } from "./search-page";
import { ChangesPage } from "./changes-page";
import {
  findingSourceAnchor,
  resolveFindingLink,
  scrollFindingNavigation,
} from "./review-finding-display";
import {
  BrowserUpdate,
  guardBrowserUpdate,
  notifyBrowserUpdateSafety,
} from "./browser-update";
import { useReadingPosition } from "./reading-position";
import { ReviewAttemptBadge } from "./review-attempt-badge";
import {
  OptionalReviewTimeline,
  reviewRunObservedTotals,
} from "./review-workspace";
import {
  reviewAttemptStatus,
  visibleReviewOperationWait,
} from "./review-attempt-status";
import { useMinuteRefresh } from "./relative-time";
import { ReviewHistoryInspector } from "./review-history-inspector";
import { recentMergedDisplayOrder } from "./review-merged-order";
import { ReviewOperationWaitBadge } from "./review-operation-wait";
import { useReviewPillCapacity } from "./review-pill-capacity";
import type { ReviewRoundProgress } from "./review-progress";
import { ReviewProgressView, useReviewProgress } from "./review-progress-view";
import "./review-states.css";
import { attemptArchiveIdentity } from "./review-archive";
import { ReviewArchiveMore, useReviewArchive } from "./review-archive-view";
import { reviewQueueWindowView } from "./review-queue-navigation";
import {
  ReviewQueuePosition,
  ReviewRoundPillDisplay,
  ReviewTopologyHint,
  reviewRoundCountText,
} from "./review-display";
import { retainedTimestampMillis } from "./retained-timestamp";
import { ReviewRoutedFindings } from "./review-routed-findings";
import { ReviewDeferredFindings } from "./review-deferred-findings";
import { ReviewObligations } from "./review-obligations";
import {
  jobFilterSearch,
  readJobFilters,
  type JobFilters,
} from "./job-navigation";
import { CurrentJobWaits } from "./job-waits";
import { JobResumeProgress } from "./job-resume-progress";
import { JobRevisionArchive } from "./job-revision-archive";
import { JobAuthoredSummaryPanel } from "./job-authored-summary";
import {
  hostedAttemptLabel,
  HostedAttemptObservation,
  ReviewAttemptState,
} from "./hosted-attempt-diagnostic";
import {
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
  useLayoutEffect,
} from "react";
import type { FormEvent } from "react";
import {
  Link,
  NavLink,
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
} from "react-router";
import {
  useQuery,
  useQueryClient,
  type QueryClient,
  type QueryKey,
} from "@tanstack/react-query";
import {
  Api,
  ApiError,
  operationalProofDate,
  withBrowserCookieLock,
  type BrowserSessionView,
  type BrowserCookieLease,
} from "./api";
import {
  BrowserSessionRenewal,
  listenForSessionActivity,
} from "./session-renewal";
import {
  canonicalProjectLocation,
  projectMatches,
  projectHome,
} from "./project-address";
import {
  WorkspaceContext,
  useWorkspace,
  useSelectedWorkerName,
  signalFor,
  usePaging,
  Pager,
  ReadState,
  errorText,
} from "./workspace";
import type { Session } from "./workspace";
import { PublicSiteRouter } from "./public-site";
import {
  BrowserActionMemory,
  MessageComposer,
  RecipientActions,
} from "./browser-actions";
import {
  HealthBanner,
  healthVisible,
  useHealthBannerIssues,
} from "./health-banner";
import { HealthPage } from "./health-page";
import { ProjectSettings } from "./project-settings";
import { ProjectSwitcher } from "./project-workspace";
import {
  ProjectMap,
  ProjectMapEntryView,
  ProjectMapRevisionView,
  JobWorkstreamPanel,
} from "./project-map";
import {
  WorkerCoordinationView,
  NotesView,
  NoteView,
  NoteRevisionView,
  notesPath,
} from "./coordination";
import { refreshEventQueries } from "./queries";
import {
  clearBrowserSession,
  forgetBrowserSession,
  historyRecoveryIdentity,
  rememberHistoryRecovery,
  loadBrowserSession,
  newSessionID,
  renewedBrowserSessionBinding,
  saveBrowserSession,
  terminalBrowserSession,
  workerIdentity,
  type BrowserSessionBinding,
} from "./browser-session";
import { applyPresentationRoot } from "./presentation";
import {
  PresentationContext,
  usePresentation,
  useProjectHeading,
} from "./presentation-context";
import {
  isCurrentProjectView,
  refreshMetadataView,
  verifiedWorkerFirstPage,
  workerOrderKey,
} from "./project-metadata";
import {
  refreshRepositoryName,
  startMetadataAttempt,
} from "./metadata-recovery";
import type { Presentation } from "./types";
import flameEmber from "./flame-ember.svg?no-inline";
import type {
  Checkpoint,
  ChecklistItem,
  JobUpdate,
  InboxItem,
  JobSummary,
  LiveStatus,
  Project,
  Worker,
  ReviewAttemptHistoryItem,
  ReviewAttemptSummary,
  ReviewFinding,
  ReviewPullSummary,
  ReviewRunSummary,
  ReviewSnapshot,
} from "./types";
import { ConnectedApps, connectedAppsAvailable, OAuthConsent } from "./oauth";

const pageSize = 20;
function nonce(): string {
  return Array.from(crypto.getRandomValues(new Uint32Array(4)), (value) =>
    value.toString(16).padStart(8, "0"),
  ).join("");
}
function terminal(error: unknown): boolean {
  return error instanceof ApiError && terminalBrowserSession(error);
}
function time(value: string): string {
  return new Date(value).toLocaleString();
}
function retainedTime(value: string): string {
  const millis = retainedTimestampMillis(value);
  return Number.isFinite(millis)
    ? new Date(millis).toLocaleString()
    : "Date unknown";
}
const discardActionWarning =
  "An action is still pending or its result is unknown. Keep this connection open to retry its original key and content. Leave this connection and discard that local recovery context?";

export function leavesActionProject(
  projectId: string,
  pathname: string,
  handle?: string,
): boolean {
  return !projectMatches(
    { id: projectId, handle },
    matchPath("/projects/:projectId/*", pathname)?.params.projectId,
  );
}

// Session cleanup belongs to this document even after connection state clears
// or the private workspace unmounts during navigation.
export async function withBrowserSessionCleanupGuard(
  finish: () => Promise<void>,
): Promise<void> {
  const release = guardBrowserUpdate(() => true);
  try {
    await finish();
  } finally {
    release();
    notifyBrowserUpdateSafety();
  }
}

export { projectOptionLabels } from "./project-workspace";

export default function App() {
  const location = useLocation();
  if (location.pathname === "/oauth/authorize")
    return <OAuthConsent key={location.key} />;
  if (location.pathname === "/oauth/apps") return <ConnectedApps />;
  return (
    <>
      <BrowserUpdate />
      {location.pathname === "/public" ||
      location.pathname.startsWith("/public/") ? (
        <PublicSiteRouter />
      ) : (
        <PrivateApp />
      )}
    </>
  );
}

function PrivateApp() {
  const navigate = useNavigate();
  const location = useLocation();
  const route = useRef(location);
  route.current = location;
  const match = useMatch("/projects/:projectId/*");
  const conversationMatch = useMatch(
    "/projects/:projectId/inbox/:conversationId",
  );
  const routeProject = match?.params.projectId;
  const queryClient = useQueryClient();
  const [session, setSession] = useState<Session | null>(null);
  const current = useRef<Session | null>(null);
  const pending = useRef<{
    api: Api;
    controller: AbortController;
    projectId: string;
    routeKey: string;
  } | null>(null);
  const switching = useRef<{
    controller: AbortController;
    routeKey: string;
  } | null>(null);
  const [switchBusy, setSwitchBusy] = useState(false);
  const disconnecting = useRef(false);
  const [disconnectBusy, setDisconnectBusy] = useState(false);
  const [switchNotice, setSwitchNotice] = useState("");
  const saved = useRef<BrowserSessionBinding | null>(null);
  // A new deliberately opened tab gets its own selector and credential
  // exchange. Durable metadata only repairs a lost record on reload/history.
  const lostTabIdentity = useRef(
    performance
      .getEntriesByType("navigation")
      .some(
        (entry) =>
          (entry as PerformanceNavigationTiming).type === "reload" ||
          (entry as PerformanceNavigationTiming).type === "back_forward",
      )
      ? historyRecoveryIdentity(history.state)
      : undefined,
  );
  useLayoutEffect(() => {
    if (session && projectMatches(session.project, routeProject))
      rememberHistoryRecovery(session.binding);
  }, [session, location.key, routeProject]);

  const [resumable, setResumable] = useState<BrowserSessionBinding | null>(
    null,
  );
  const [reconnect, setReconnect] = useState(0);
  const [notice, setNotice] = useState("");
  const [connecting, setConnecting] = useState(false);
  // The deployment indicator may not reload while connection recovery is in
  // flight or an action's original result is still unknown in this tab.
  useEffect(() => {
    const release = guardBrowserUpdate(() =>
      Boolean(
        pending.current ||
        switching.current ||
        disconnecting.current ||
        current.current?.actions.unresolved,
      ),
    );
    return release;
  }, []);
  useEffect(() => {
    const unsubscribe = session?.actions.subscribe(notifyBrowserUpdateSafety);
    notifyBrowserUpdateSafety();
    return unsubscribe;
  }, [session, connecting, switchBusy, disconnectBusy]);

  const [appearance, setAppearance] = useState<Presentation>();
  // Repository metadata is project-lifetime scoped, not an authentication or
  // worker switch. A refreshed name must not replace a pending switch's owner.
  const [repositoryMetadata, setRepositoryMetadata] = useState<{
    lifetime: AbortController;
    repository: string;
  }>();
  const [metadataStatus, setMetadataStatus] =
    useState<LiveStatus>("connecting");
  const [metadataRetry, setMetadataRetry] = useState<{
    lifetime: AbortController;
    attempt: number;
  }>();
  const clear = useCallback(
    (message = "", revoke = true) => {
      switching.current?.controller.abort();
      switching.current = null;
      setSwitchBusy(false);
      setSwitchNotice("");
      const expiring = current.current?.api;
      if (revoke) {
        if (expiring)
          void withBrowserSessionCleanupGuard(() =>
            expiring.endBrowserSession().catch(() => {}),
          );
        else if (saved.current) expireBinding(saved.current);
      }
      clearBrowserSession();
      saved.current = null;
      setResumable(null);
      pending.current?.controller.abort();
      pending.current?.api.close();
      pending.current = null;
      const old = current.current;
      current.current = null;
      old?.controller.abort();
      old?.projectController.abort();
      old?.api.close();
      if (old) {
        void queryClient.cancelQueries({ queryKey: ["fc", old.nonce] });
        queryClient.removeQueries({ queryKey: ["fc", old.nonce] });
      }
      setSession(null);
      setAppearance(undefined);
      applyPresentationRoot(document.documentElement, document);
      setConnecting(false);
      setNotice(message);
    },
    [queryClient],
  );
  // The data router asks before it unmounts this private workspace, including
  // Back navigation and transitions to the separate public application.
  const blocker = useBlocker(({ nextLocation }) => {
    const live = current.current;
    return Boolean(
      live &&
      live.actions.unresolved > 0 &&
      leavesActionProject(
        live.project.id,
        nextLocation.pathname,
        live.project.handle,
      ),
    );
  });
  useEffect(() => {
    if (blocker.state !== "blocked") return;
    if (window.confirm(discardActionWarning)) {
      clear();
      blocker.proceed();
    } else blocker.reset();
  }, [blocker, clear]);
  useEffect(() => {
    if (switching.current && location.key !== switching.current.routeKey) {
      switching.current.controller.abort();
      switching.current = null;
      setSwitchBusy(false);
    }
    if (
      current.current &&
      !projectMatches(current.current.project, routeProject)
    )
      clear("Connect to open this project.");
    if (pending.current && location.key !== pending.current.routeKey)
      clear("Connect to open this project.");
  }, [routeProject, location.key, clear]);
  useEffect(
    () => () => {
      switching.current?.controller.abort();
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
      if (old) queryClient.removeQueries({ queryKey: ["fc", old.nonce] });
    },
    [queryClient],
  );
  useEffect(() => {
    if (current.current || pending.current) return;
    const identity = lostTabIdentity.current;
    lostTabIdentity.current = undefined;
    const binding = loadBrowserSession(
      routeProject,
      expireBinding,
      undefined,
      undefined,
      undefined,
      Boolean(identity),
      identity,
    );
    saved.current = binding;
    setResumable(binding);
    if (binding) void connect(binding.projectID, undefined, binding);
  }, [routeProject, reconnect]);
  async function connect(
    projectId: string,
    token?: string,
    restored?: BrowserSessionBinding,
    allowWrites = false,
    allowProjectSwitching = false,
  ) {
    if (!restored) clear();
    let api: Api;
    try {
      api = restored
        ? Api.resume(
            restored.projectID,
            restored.sessionID,
            restored.instanceID,
          )
        : new Api(token ?? "", projectId);
    } catch (error) {
      setNotice(errorText(error));
      return;
    }
    const controller = new AbortController();
    const attempt = { api, controller, projectId, routeKey: location.key };
    pending.current = attempt;
    setConnecting(true);
    setNotice("");
    const active = () =>
      pending.current === attempt &&
      !controller.signal.aborted &&
      route.current.key === attempt.routeKey;
    try {
      const project = await api.connect(controller.signal);
      if (!active()) return;
      if (restored && !projectMatches(project, routeProject)) {
        forgetBrowserSession(restored);
        saved.current = null;
        setResumable(null);
        throw new ApiError(
          "invalid_binding",
          "The saved project address no longer matches its verified project.",
        );
      }
      if (!api.instanceId)
        throw new ApiError(
          "invalid_response",
          "The service identity is unavailable.",
        );
      const adopt = async (lease?: BrowserCookieLease) => {
        let adopted = false;
        try {
          if (!active()) return;
          let binding = restored;
          if (!binding) {
            const started = await api.startBrowserSession(
              controller.signal,
              allowWrites,
              allowProjectSwitching,
              lease,
            );
            if (!active()) return;
            binding = {
              version: 1,
              projectID: started.project_id,
              instanceID: started.instance_id,
              sessionID: started.session_id,
              expiresAt: started.expires_at,
              selectedworkerID: "",
            };
          }
          if (restored) {
            const verified = api.browserSession;
            if (!verified)
              throw new ApiError(
                "invalid_response",
                "The service returned an invalid browser session.",
              );
            binding = { ...binding, expiresAt: verified.expires_at };
          }
          const presentationSnapshot = await api.presentation(
            controller.signal,
          );
          if (!active()) return;
          const worker = binding.selectedworkerID
            ? await restoredWorker(
                api,
                binding.selectedworkerID,
                controller.signal,
              )
            : null;
          if (!active()) return;
          const { projectHandle: _oldHandle, ...stableBinding } = binding;
          binding = {
            ...stableBinding,
            ...(project.handle ? { projectHandle: project.handle } : {}),
            selectedworkerID: worker?.id ?? "",
          };
          if (
            !saveBrowserSession(
              binding,
              undefined,
              undefined,
              undefined,
              !restored,
            )
          )
            throw new ApiError(
              "browser_storage_unavailable",
              "The browser session could not be retained safely.",
            );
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
            actions: new BrowserActionMemory(),
          };
          pending.current = null;
          current.current = next;
          setAppearance(presentationSnapshot.presentation);
          setMetadataStatus("connecting");
          setSession(next);
          setConnecting(false);
          if (routeProject !== project.id)
            navigate(canonicalProjectLocation(project, location), {
              replace: projectMatches(project, routeProject),
            });
          adopted = true;
        } finally {
          if (!restored && !adopted)
            await api.endBrowserSession(undefined, lease).catch(() => {});
        }
      };
      if (restored) await adopt();
      else await withBrowserCookieLock(controller.signal, adopt);
    } catch (error) {
      api.close();
      if (pending.current === attempt) {
        if (terminal(error)) clear(errorText(error));
        else {
          pending.current = null;
          setConnecting(false);
          setNotice(errorText(error));
        }
      }
    }
  }
  async function switchProject(target: string) {
    const old = current.current;
    if (
      !old ||
      pending.current ||
      switching.current ||
      disconnecting.current ||
      old.project.id === target ||
      !old.api.browserSession?.projects?.some(
        (project) => project.id === target,
      )
    )
      return;
    if (old.actions.unresolved || document.visibilityState !== "visible") {
      setSwitchNotice("Resolve pending actions before switching projects.");
      return;
    }
    if (
      document.querySelector("form.browser-action-form") &&
      !window.confirm(
        "Switch projects? Any unsaved edits in this project will be discarded.",
      )
    )
      return;
    const selector = newSessionID();
    const controller = new AbortController();
    const attempt = { controller, routeKey: route.current.key };
    switching.current = attempt;
    setSwitchBusy(true);
    setSwitchNotice("");
    const active = () =>
      switching.current === attempt &&
      current.current === old &&
      !controller.signal.aborted &&
      route.current.key === attempt.routeKey;
    const api = Api.resume(target, selector, old.instanceId);
    try {
      // Hold the document guard before cancellation can clear the switch ref.
      await withBrowserSessionCleanupGuard(() =>
        withBrowserCookieLock(controller.signal, async (lease) => {
          if (!active()) return;
          let dispatched = false;
          let adopted = false;
          try {
            try {
              await old.api.switchBrowserSession(
                target,
                selector,
                controller.signal,
                lease,
              );
              dispatched = true;
            } catch (error) {
              if (!(error instanceof ApiError && error.outcomeUnknown))
                throw error;
              dispatched = true;
              if (controller.signal.aborted) throw error;
            }
            const project = await api.connect(controller.signal);
            const presentationSnapshot = await api.presentation(
              controller.signal,
            );
            if (!active()) return;
            const verified = api.browserSession;
            if (!verified)
              throw new ApiError(
                "invalid_response",
                "The service returned an invalid browser session.",
              );
            const binding: BrowserSessionBinding = {
              version: 1,
              projectID: project.id,
              ...(project.handle ? { projectHandle: project.handle } : {}),
              instanceID: old.instanceId,
              sessionID: selector,
              expiresAt: verified.expires_at,
              selectedworkerID: "",
            };
            if (!saveBrowserSession(binding)) {
              saveBrowserSession(
                old.binding,
                undefined,
                undefined,
                undefined,
                false,
              );
              throw new ApiError(
                "browser_storage_unavailable",
                "The browser session could not be retained safely.",
              );
            }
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
            };
            switching.current = null;
            current.current = next;
            adopted = true;
            saved.current = binding;
            setResumable(binding);
            forgetBrowserSession(old.binding);
            old.controller.abort();
            old.projectController.abort();
            old.api.close();
            void queryClient.cancelQueries({ queryKey: ["fc", old.nonce] });
            queryClient.removeQueries({ queryKey: ["fc", old.nonce] });
            setAppearance(presentationSnapshot.presentation);
            setMetadataStatus("connecting");
            setSession(next);
            setSwitchBusy(false);
            navigate(projectHome(project), { replace: true });
            await old.api.endBrowserSession(undefined, lease).catch(() => {});
          } finally {
            if (!adopted && dispatched)
              await api.endBrowserSession(undefined, lease).catch(() => {});
          }
        }),
      );
    } catch (error) {
      if (active())
        setSwitchNotice(
          terminal(error)
            ? "Could not switch projects. If your session ended, reconnect and try again."
            : errorText(error),
        );
    } finally {
      if (current.current?.api !== api) {
        controller.abort();
        api.close();
      }
      if (switching.current === attempt) {
        switching.current = null;
        setSwitchBusy(false);
      }
    }
  }
  async function disconnectProject() {
    const live = current.current;
    if (!live || disconnecting.current || switching.current) return;
    if (live.actions.unresolved > 0 && !window.confirm(discardActionWarning))
      return;
    disconnecting.current = true;
    setDisconnectBusy(true);
    setSwitchNotice("");
    try {
      await live.api.endBrowserSession();
      if (current.current?.api === live.api) {
        clear("", false);
        navigate("/");
      }
    } catch (error) {
      if (current.current?.api === live.api) {
        setSwitchNotice(
          error instanceof ApiError && error.code === "browser_lock_unavailable"
            ? "This browser cannot complete Disconnect. To sign out here, clear FireController site data in this browser profile. This signs out all FireController tabs in the profile but does not revoke your credential."
            : error instanceof ApiError && error.code === "browser_lock_timeout"
              ? errorText(error)
              : "Sign-out could not be confirmed. Try Disconnect again.",
        );
      }
    } finally {
      disconnecting.current = false;
      setDisconnectBusy(false);
    }
  }
  function selectWorker(worker: Worker) {
    const old = current.current;
    if (!old) return;
    if (old.worker?.id !== worker.id) {
      old.controller.abort();
      void queryClient.cancelQueries({ queryKey: ["fc", old.nonce] });
      queryClient.removeQueries({ queryKey: ["fc", old.nonce] });
      const binding = { ...old.binding, selectedworkerID: worker.id };
      if (
        !saveBrowserSession(binding, undefined, undefined, undefined, false)
      ) {
        clear(
          "The selected worker could not be retained. Enable session storage and connect again.",
        );
        return;
      }
      saved.current = binding;
      setResumable(binding);
      const next = {
        ...old,
        worker,
        binding,
        nonce: nonce(),
        controller: new AbortController(),
      };
      current.current = next;
      setSession(next);
    }
    if (
      old.worker !== null ||
      !projectMatches(old.project, conversationMatch?.params.projectId)
    ) {
      navigate(`/projects/${encodeURIComponent(old.project.id)}/inbox`);
    }
  }
  // This lifetime is project-bound: selecting an inbox worker replaces only
  // its content/message controller and does not restart the metadata feed.
  const projectLifetime = session?.projectController;
  const renewal = useRef<BrowserSessionRenewal<BrowserSessionView> | null>(
    null,
  );
  useEffect(() => {
    if (!session || !projectLifetime) return;
    const api = session.api;
    const active = () =>
      current.current?.api === api &&
      current.current.projectController === projectLifetime &&
      !projectLifetime.signal.aborted;
    const admit = () =>
      active() && !switching.current && !disconnecting.current;
    const owner = new BrowserSessionRenewal({
      renew: (signal) =>
        api.renewBrowserSession(
          AbortSignal.any([signal, projectLifetime.signal]),
        ),
      current: admit,
      visible: () => document.visibilityState === "visible",
      initialAttemptAt: performance.now(),
      success: (value) => {
        if (!admit()) return;
        const live = current.current!;
        const binding = renewedBrowserSessionBinding(live.binding, value);
        if (!binding) {
          clear("The browser session could not be verified. Connect again.");
          return;
        }
        if (
          !saveBrowserSession(binding, undefined, undefined, undefined, false)
        ) {
          clear(
            "The browser session could not be retained safely. Connect again.",
          );
          return;
        }
        live.binding = binding;
        saved.current = binding;
        setResumable(binding);
      },
      failure: (error) => {
        if (admit() && terminal(error)) clear(errorText(error));
      },
    });
    renewal.current = owner;
    const stop = listenForSessionActivity(owner, window, document);
    return () => {
      if (renewal.current === owner) renewal.current = null;
      stop();
    };
  }, [projectLifetime, clear]);
  useEffect(() => {
    void renewal.current?.activity();
  }, [location.key, projectLifetime]);

  const metadataAttempt =
    metadataRetry?.lifetime === projectLifetime
      ? (metadataRetry?.attempt ?? 0)
      : 0;
  function reconnectProjectUpdates() {
    const live = current.current;
    if (
      !live ||
      !canRecoverWorkerOrder(metadataStatus) ||
      !isCurrentProjectView(
        live.project.id,
        route.current.pathname,
        live.projectController,
        projectLifetime,
        live.project.handle,
      )
    )
      return;
    setMetadataStatus("connecting");
    setMetadataRetry((previous) => ({
      lifetime: live.projectController,
      attempt:
        previous?.lifetime === live.projectController
          ? previous.attempt + 1
          : 1,
    }));
  }
  useEffect(() => {
    if (!session) return;
    const memory = session.actions;
    const guard = (event: BeforeUnloadEvent) => {
      if (memory.unresolved > 0) {
        event.preventDefault();
        event.returnValue = "";
      }
    };
    window.addEventListener("beforeunload", guard);
    return () => window.removeEventListener("beforeunload", guard);
  }, [projectLifetime]);
  useEffect(() => {
    if (
      !session ||
      !projectLifetime ||
      !projectMatches(session.project, routeProject)
    )
      return;
    const api = session.api;
    const valid = () =>
      isCurrentProjectView(
        session.project.id,
        route.current.pathname,
        projectLifetime,
        current.current?.projectController,
        session.project.handle,
      );
    const attempt = startMetadataAttempt(api, session.presentationSnapshot, {
      lifetime: projectLifetime.signal,
      current: valid,
      retry: metadataAttempt > 0,
      refreshProject: (signal) =>
        refreshRepositoryName(
          api,
          session.project,
          signal,
          valid,
          (repository) =>
            setRepositoryMetadata((previous) =>
              previous?.lifetime === projectLifetime &&
              previous.repository === repository
                ? previous
                : { lifetime: projectLifetime, repository },
            ),
        ),
      refresh: (page, signal, presentation, editorialTerminal) =>
        refreshMetadataView(
          queryClient,
          () => {
            const live = current.current!;
            return {
              key: [
                "fc",
                live.nonce,
                live.instanceId,
                live.project.id,
                live.worker?.id ?? "",
              ],
              signal: live.controller.signal,
              workers: {
                orderKey: workerOrderKey(presentation),
                firstPage: (querySignal) =>
                  verifiedWorkerFirstPage(
                    live.api,
                    pageSize,
                    presentation,
                    querySignal,
                  ),
              },
            };
          },
          page,
          signal,
          editorialTerminal,
        ),
      appearance: setAppearance,
      status: setMetadataStatus,
      failure: (error) => {
        if (terminal(error)) clear(errorText(error));
      },
    });
    return () => attempt.cancel();
  }, [projectLifetime, metadataAttempt, routeProject, queryClient, clear]);
  const connected = session && projectMatches(session.project, routeProject);
  const visibleAppearance = connected ? appearance : undefined;
  const workspaceSession = useMemo(
    () =>
      session &&
      repositoryMetadata?.lifetime === session.projectController &&
      repositoryMetadata.repository !== session.project.repository
        ? {
            ...session,
            project: {
              ...session.project,
              repository: repositoryMetadata.repository,
            },
          }
        : session,
    [session, repositoryMetadata],
  );
  const projects = connected
    ? (session.api.browserSession?.projects ?? [])
    : [];
  useLayoutEffect(() => {
    applyPresentationRoot(
      document.documentElement,
      document,
      visibleAppearance,
    );
  }, [visibleAppearance]);
  return (
    <PresentationContext.Provider value={visibleAppearance}>
      <header className="mast">
        <div className="mast-inner">
          <Link
            className="brand"
            to={
              connected
                ? `/projects/${encodeURIComponent(session.project.id)}`
                : "/"
            }
          >
            <Flame />
            {visibleAppearance?.brand_name ?? "FireController"}
          </Link>
          <span className="mast-label">
            {visibleAppearance?.tagline ?? "Project workspace"}
          </span>
          {connected && (
            <ProjectSwitcher
              projectID={session.project.id}
              activeName={visibleAppearance?.name ?? session.project.name}
              projects={projects}
              busy={switchBusy || disconnectBusy}
              select={(target) => void switchProject(target)}
            />
          )}
        </div>
      </header>
      {switchNotice && (
        <p className="notice" role="alert">
          {switchNotice}
        </p>
      )}
      {connected ? (
        <div inert={switchBusy || disconnectBusy}>
          <Workspace
            key={session.nonce}
            session={workspaceSession!}
            metadataStatus={metadataStatus}
            reconnectProjectUpdates={reconnectProjectUpdates}
            selectWorker={selectWorker}
            disconnect={() => void disconnectProject()}
            fail={(error) => {
              if (terminal(error)) clear(errorText(error));
            }}
          />
        </div>
      ) : (
        <Connect
          key={routeProject ?? "root"}
          projectId={routeProject ?? ""}
          busy={connecting}
          notice={notice}
          onConnect={(project, token, allowWrites, allowProjectSwitching) =>
            void connect(
              project,
              token,
              undefined,
              allowWrites,
              allowProjectSwitching,
            )
          }
          reconnect={
            resumable ? () => setReconnect((value) => value + 1) : undefined
          }
          cancel={() => clear("Connection cancelled.")}
        />
      )}
      <footer className="footer">
        <span className="attribution">
          Powered by{" "}
          <a
            href="https://github.com/benhook1013/FireController"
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

function expireBinding(binding: BrowserSessionBinding): void {
  const api = Api.resume(
    binding.projectID,
    binding.sessionID,
    binding.instanceID,
  );
  void withBrowserSessionCleanupGuard(() =>
    api
      .endBrowserSession()
      .catch(() => {})
      .finally(() => api.close()),
  );
}
export async function restoredWorker(
  api: Pick<Api, "worker">,
  workerID: string,
  signal: AbortSignal,
): Promise<Worker | null> {
  try {
    return await api.worker(workerID, signal);
  } catch (error) {
    if (
      error instanceof ApiError &&
      error.status === 404 &&
      error.code === "not_found"
    )
      return null;
    throw error;
  }
}

function Flame() {
  return <img className="flame" src={flameEmber} alt="" aria-hidden="true" />;
}
function Connect({
  projectId,
  busy,
  notice,
  onConnect,
  reconnect,
  cancel,
}: {
  projectId: string;
  busy: boolean;
  notice: string;
  onConnect(
    project: string,
    token: string,
    allowWrites: boolean,
    allowProjectSwitching: boolean,
  ): void;
  reconnect?: () => void;
  cancel(): void;
}) {
  const [project, setProject] = useState(projectId);
  const [token, setToken] = useState("");
  const [allowWrites, setAllowWrites] = useState(false);
  const [allowProjectSwitching, setAllowProjectSwitching] = useState(false);
  function submit(event: FormEvent) {
    event.preventDefault();
    const supplied = token;
    setToken("");
    onConnect(project, supplied, allowWrites, allowProjectSwitching);
  }
  return (
    <main className="connect-layout">
      <section className="connect-intro">
        <h1>
          Keep work
          <br /> moving.
        </h1>
        <p>A clear view of your workers, jobs and conversations.</p>
        <div className="intro-rule" />
        <p className="quiet-light">
          Connect to a project on this service to begin.
        </p>
      </section>
      <section className="connect-card">
        <h2>Connect to a project</h2>
        {notice && (
          <div className="notice" role="alert">
            {notice}
          </div>
        )}
        {reconnect && !busy && (
          <button type="button" onClick={reconnect}>
            Reconnect to project
          </button>
        )}
        <form onSubmit={submit} autoComplete="off">
          <label htmlFor="project-id">Project ID</label>
          <input
            id="project-id"
            name="project-id"
            value={project}
            onChange={(event) => setProject(event.target.value)}
            required
            maxLength={128}
            spellCheck={false}
            autoCapitalize="none"
            disabled={busy}
          />
          <label htmlFor="project-credential">Project credential</label>
          <input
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
          <label className="write-consent">
            <input
              type="checkbox"
              checked={allowWrites}
              onChange={(event) => setAllowWrites(event.target.checked)}
              disabled={busy}
            />
            <span>Allow changes (messages, appearance, workers and roles)</span>
          </label>
          <label className="write-consent">
            <input
              type="checkbox"
              checked={allowProjectSwitching}
              onChange={(event) =>
                setAllowProjectSwitching(event.target.checked)
              }
              disabled={busy}
            />
            <span>Allow switching to my other authorized projects</span>
          </label>
          <p className="field-note">
            Stay logged in for up to 24 hours. Disconnect to log out.
          </p>
          <button className="primary" type="submit" disabled={busy}>
            {busy ? "Connecting…" : "Connect to project"}
          </button>
          {busy && (
            <button type="button" onClick={cancel}>
              Cancel connection
            </button>
          )}
        </form>
      </section>
    </main>
  );
}

export function ProjectUpdateNotice({
  status,
  reconnect,
}: {
  status: LiveStatus;
  reconnect(): void;
}) {
  if (status === "live") return null;
  return (
    <p className="notice" role="status">
      Project updates {status === "connecting" ? "connecting" : "disconnected"}.
      Displayed project data may be stale.{" "}
      {status === "closed" && (
        <button type="button" onClick={reconnect}>
          Reconnect project updates
        </button>
      )}
    </p>
  );
}

export function canRecoverWorkerOrder(status: LiveStatus): boolean {
  return status === "closed" || status === "reconnecting";
}

export async function refreshVisibleProjectData(
  client: QueryClient,
  key: QueryKey,
  orderKey: string,
  signal: AbortSignal,
  reconnect: () => void,
  readOrder?: (signal: AbortSignal) => Promise<string | undefined>,
): Promise<void> {
  let orderConflict = false,
    possibleStaleContinuation = false;
  try {
    await refreshEventQueries(client, key, signal, false, (failures) => {
      for (const { queryKey, error } of failures) {
        if (
          queryKey.length !== key.length + 3 ||
          queryKey[key.length] !== "workers" ||
          queryKey[key.length + 1] !== orderKey ||
          !(error instanceof ApiError)
        )
          continue;
        const cursor = queryKey.at(-1);
        if (
          cursor === "" &&
          error.status === 409 &&
          error.code === "project_presentation_revision_conflict"
        )
          orderConflict = true;
        if (
          typeof cursor === "string" &&
          cursor !== "" &&
          error.status === 400 &&
          error.code === "validation_failed"
        )
          possibleStaleContinuation = true;
      }
    });
  } catch (error) {
    // The server uses the same 400 for other validation errors. Only a
    // verified order change is grounds to replace the visible pager.
    if (
      !orderConflict &&
      possibleStaleContinuation &&
      readOrder &&
      !signal.aborted &&
      !terminal(error)
    ) {
      try {
        const currentOrder = await readOrder(signal);
        orderConflict = currentOrder !== undefined && currentOrder !== orderKey;
      } catch (orderError) {
        if (!signal.aborted && terminal(orderError)) throw orderError;
        // Preserve the original refresh error if the order cannot be verified.
      }
    }
    // Keep successful independent refreshes. The project owner will take a
    // fresh snapshot only if its stream is closed or reconnecting and its route is still current.
    if (orderConflict && !signal.aborted && !terminal(error)) reconnect();
    throw error;
  }
}

export function forwardTerminalHealthFailure(
  error: unknown,
  signal: AbortSignal,
  fail: (error: unknown) => void,
) {
  if (!signal.aborted && terminal(error)) fail(error);
}

export function WorkspaceHealthStatus({
  list,
  projectID,
  failed,
  accessEnded = false,
  healthStatus,
}: {
  list: ReturnType<typeof useHealthBannerIssues>["data"];
  projectID: string;
  failed: boolean;
  accessEnded?: boolean;
  healthStatus?: "all" | "resolved";
}) {
  if (accessEnded)
    return (
      <p className="notice" role="status">
        Instance health access ended.
      </p>
    );
  const visible = healthVisible(list, projectID);
  return (
    <>
      {failed && (!list || visible) && (
        <p className="notice" role="status">
          {visible
            ? "Could not refresh instance health. Showing the last known status."
            : "Instance health is temporarily unavailable."}
        </p>
      )}
      <HealthBanner
        list={list}
        projectID={projectID}
        healthStatus={healthStatus}
      />
    </>
  );
}

function Workspace({
  session,
  metadataStatus,
  reconnectProjectUpdates,
  selectWorker,
  disconnect,
  fail,
}: {
  session: Session;
  metadataStatus: LiveStatus;
  reconnectProjectUpdates(): void;
  selectWorker(worker: Worker): void;
  disconnect(): void;
  fail(error: unknown): void;
}) {
  const presentation = usePresentation();
  const inboxReading = useMatch("/projects/:projectId/inbox");
  const readingRoot = useRef<HTMLElement>(null);
  const location = useLocation();
  const sameTabReload = useRef(
    performance
      .getEntriesByType?.("navigation")
      .some(
        (entry) => (entry as PerformanceNavigationTiming).type === "reload",
      ) ?? false,
  );
  useReadingPosition(
    readingRoot,
    JSON.stringify([
      session.instanceId,
      session.project.id,
      session.worker?.id ?? "",
      location.pathname,
    ]),
    sameTabReload.current &&
      Boolean(projectMatches(session.project, inboxReading?.params.projectId)),
  );
  const health = useHealthBannerIssues(session, true);
  const healthRoute = useMatch("/projects/:projectId/health/:issueId?");
  const healthStatusParam = useSearchParams()[0].get("status");
  const healthStatus =
    healthRoute?.params.projectId === session.project.id &&
    (healthStatusParam === "all" || healthStatusParam === "resolved")
      ? healthStatusParam
      : undefined;
  const healthAccessEnded = terminal(health.error);
  const jobsHeading = useProjectHeading("jobs"),
    workersHeading = useProjectHeading("workers"),
    inboxHeading = useProjectHeading("inbox"),
    reviewsHeading = useProjectHeading("reviews"),
    mapHeading = useProjectHeading("map");
  const notesHeading = useProjectHeading("notes");
  const heroEyebrow = useProjectHeading("hero_eyebrow"),
    heroTitle = useProjectHeading("hero_title"),
    heroDescription = useProjectHeading("hero_description");
  const queryClient = useQueryClient();
  const key = useMemo(
    () =>
      [
        "fc",
        session.nonce,
        session.instanceId,
        session.project.id,
        session.worker?.id ?? "",
      ] as const,
    [session.nonce, session.instanceId, session.project.id, session.worker?.id],
  );
  const selectedWorkerName = useSelectedWorkerName(session, key);
  const home = `/projects/${encodeURIComponent(session.project.id)}`;
  const [live, setLive] = useState<LiveStatus>("connecting");
  const [ready, setReady] = useState(false);
  const [feedError, setFeedError] = useState<unknown>(null);
  const [attempt, setAttempt] = useState(0);
  const [refreshing, setRefreshing] = useState(false);
  const [unresolved, setUnresolved] = useState(session.actions.unresolved);
  useEffect(
    () =>
      session.actions.subscribe(() =>
        setUnresolved(session.actions.unresolved),
      ),
    [session.actions],
  );
  const failRef = useRef(fail);
  const metadataRef = useRef({
    status: metadataStatus,
    reconnect: reconnectProjectUpdates,
  });
  useEffect(() => {
    failRef.current = fail;
  }, [fail]);
  useLayoutEffect(() => {
    metadataRef.current = {
      status: metadataStatus,
      reconnect: reconnectProjectUpdates,
    };
  }, [metadataStatus, reconnectProjectUpdates]);
  const onFailure = useCallback((error: unknown) => failRef.current(error), []);
  useEffect(() => {
    forwardTerminalHealthFailure(
      health.error,
      session.controller.signal,
      onFailure,
    );
  }, [health.error, session.controller, onFailure]);
  useEffect(() => {
    if (!session.worker) return;
    const controller = new AbortController();
    const signal = signalFor(session, controller.signal);
    let active = true;
    setLive("connecting");
    setFeedError(null);
    void session.api
      .watchMessages(
        session.worker.id,
        { limit: pageSize },
        {
          snapshot: async (value) => {
            if (!active || signal.aborted) return;
            queryClient.setQueryData([...key, "inbox", ""], value.inbox);
            setReady(true);
            await refreshEventQueries(
              queryClient,
              [...key, "inbox"],
              signal,
              true,
            );
            await refreshEventQueries(queryClient, [...key, "thread"], signal);
          },
          events: async (value) => {
            if (!active || signal.aborted || value.items.length === 0) return;
            await refreshEventQueries(queryClient, [...key, "inbox"], signal);
            for (const conversation of new Set(
              value.items.map((item) => item.payload.conversation_id),
            )) {
              if (!active || signal.aborted) return;
              await refreshEventQueries(
                queryClient,
                [...key, "thread", conversation],
                signal,
              );
            }
          },
          status: (value) => {
            if (active && !signal.aborted) setLive(value);
          },
        },
        signal,
      )
      .catch((error) => {
        if (!active || signal.aborted) return;
        setFeedError(error);
        setLive("closed");
        onFailure(error);
      });
    return () => {
      active = false;
      controller.abort();
    };
  }, [
    session.api,
    session.controller,
    session.worker?.id,
    key,
    queryClient,
    onFailure,
    attempt,
  ]);
  async function refresh() {
    setRefreshing(true);
    try {
      await refreshVisibleProjectData(
        queryClient,
        key,
        workerOrderKey(presentation),
        session.controller.signal,
        () => metadataRef.current.reconnect(),
        async (signal) =>
          canRecoverWorkerOrder(metadataRef.current.status)
            ? workerOrderKey(
                (await session.api.presentation(signal)).presentation,
              )
            : undefined,
      );
    } catch (error) {
      onFailure(error);
    } finally {
      if (!session.controller.signal.aborted) setRefreshing(false);
    }
  }
  const value = useMemo(
    () => ({
      session,
      key,
      home,
      selectWorker,
      selectedWorkerName,
      fail: onFailure,
      ready,
    }),
    [session, key, home, selectWorker, selectedWorkerName, onFailure, ready],
  );
  const liveLabel = !session.worker
    ? "Choose a worker"
    : live === "live"
      ? "Live inbox connected"
      : live === "reconnecting"
        ? "Reconnecting inbox…"
        : live === "closed"
          ? "Inbox disconnected"
          : "Connecting inbox…";
  return (
    <WorkspaceContext.Provider value={value}>
      <main className="workspace" ref={inboxReading ? readingRoot : undefined}>
        <section className="hero">
          <div className="hero-project">
            <p className="eyebrow">
              {presentation?.tagline ?? "Project workspace"}{" "}
              <span className="read-only">
                {session.api.browserCapabilities.allow_writes
                  ? "Changes enabled"
                  : "Read only"}
              </span>
            </p>
            <h1>{presentation?.name ?? session.project.name}</h1>
            <p className="repository">{session.project.repository}</p>
            <p className="identity">Project {session.project.id}</p>
          </div>
          <div className="hero-side">
            <div className="connection-card">
              <span className="eyebrow">{heroEyebrow}</span>
              <strong>{heroTitle}</strong>
              <p>{heroDescription}</p>
              <div className="hero-actions">
                <button
                  type="button"
                  onClick={() => void refresh()}
                  disabled={refreshing}
                >
                  {refreshing ? "Refreshing…" : "Refresh visible data"}
                </button>
                <button
                  className="quiet-button"
                  type="button"
                  onClick={disconnect}
                >
                  Disconnect
                </button>
              </div>
            </div>
          </div>
        </section>
        <nav className="navigation" aria-label="Project navigation">
          <NavLink to={home} end>
            {jobsHeading}
          </NavLink>
          <NavLink to={`${home}/workers`}>{workersHeading}</NavLink>
          <NavLink to={`${home}/inbox`}>{inboxHeading}</NavLink>
          <NavLink to={`${home}/reviews`}>{reviewsHeading}</NavLink>
          <NavLink to={`${home}/map`}>{mapHeading}</NavLink>
          <NavLink to={`${home}/notes`}>{notesHeading}</NavLink>
          {!healthAccessEnded &&
            healthVisible(health.data, session.project.id) && (
              <NavLink to={`${home}/health`}>Health</NavLink>
            )}
          <NavLink to={`${home}/search`}>Search</NavLink>
          <NavLink to={`${home}/changes`}>What changed</NavLink>
          <NavLink to={`${home}/settings`}>Settings</NavLink>
          {connectedAppsAvailable() && (
            <a
              className="connection-note"
              href="/oauth/apps"
              target="_blank"
              rel="noopener"
            >
              Connected apps
            </a>
          )}
        </nav>
        <WorkspaceHealthStatus
          list={health.data}
          projectID={session.project.id}
          failed={health.isError}
          accessEnded={healthAccessEnded}
          healthStatus={healthStatus}
        />
        <ProjectUpdateNotice
          status={metadataStatus}
          reconnect={reconnectProjectUpdates}
        />
        {unresolved > 0 && (
          <p className="notice" role="status">
            {unresolved} pending or uncertain action
            {unresolved === 1 ? "" : "s"} retained in this connection. Return to
            the original worker and view to retry before reloading or
            disconnecting.
          </p>
        )}
        <div className="workspace-grid">
          <aside className="sidebar">
            <WorkerList compact />
            <section className="feed-card" aria-label="Inbox connection">
              <span
                className={`status-dot ${live === "live" && session.worker ? "online" : ""}`}
              />
              <strong role="status">{liveLabel}</strong>
              <p>
                {selectedWorkerName ??
                  "Select a worker to follow incoming messages."}
              </p>
              {Boolean(feedError) && (
                <>
                  <p className="error-copy">{errorText(feedError)}</p>
                  <button
                    type="button"
                    onClick={() => {
                      setReady(false);
                      setAttempt((value) => value + 1);
                    }}
                  >
                    Reconnect inbox
                  </button>
                </>
              )}
            </section>
          </aside>
          <div className="main-content">
            <Routes>
              <Route path="/projects/:projectId" element={<Jobs />} />
              <Route
                path="/projects/:projectId/search"
                element={<SearchPage />}
              />
              <Route
                path="/projects/:projectId/changes"
                element={<ChangesPage />}
              />
              <Route
                path="/projects/:projectId/health"
                element={<HealthPage />}
              />
              <Route
                path="/projects/:projectId/health/:issueId"
                element={<HealthPage />}
              />
              <Route
                path="/projects/:projectId/settings"
                element={<ProjectSettings metadataStatus={metadataStatus} />}
              />
              <Route
                path="/projects/:projectId/workers"
                element={<Workers />}
              />
              <Route
                path="/projects/:projectId/workers/:workerId"
                element={<WorkerCoordinationView />}
              />
              <Route
                path="/projects/:projectId/notes"
                element={<NotesView />}
              />
              <Route
                path="/projects/:projectId/notes/:noteId"
                element={<NoteView />}
              />
              <Route
                path="/projects/:projectId/notes/:noteId/history/:revision"
                element={<NoteRevisionView />}
              />
              <Route
                path="/projects/:projectId/jobs/:jobId"
                element={<JobDetail />}
              />
              <Route path="/projects/:projectId/inbox" element={<Inbox />} />
              <Route
                path="/projects/:projectId/inbox/:conversationId"
                element={<Conversation />}
              />
              <Route
                path="/projects/:projectId/reviews"
                element={<ReviewQueueView />}
              />
              <Route
                path="/projects/:projectId/reviews/pulls/:number"
                element={<ReviewPullView />}
              />
              <Route
                path="/projects/:projectId/reviews/runs/:runId"
                element={<ReviewRunView />}
              />
              <Route path="/projects/:projectId/map" element={<ProjectMap />} />
              <Route
                path="/projects/:projectId/map/entries/:entryId"
                element={<ProjectMapEntryView />}
              />
              <Route
                path="/projects/:projectId/map/entries/:entryId/history/:revision"
                element={<ProjectMapRevisionView />}
              />
              <Route
                path="*"
                element={
                  <section className="panel">
                    <h2>Page unavailable</h2>
                    <Link to={home}>Return to project jobs</Link>
                  </section>
                }
              />
            </Routes>
          </div>
        </div>
      </main>
    </WorkspaceContext.Provider>
  );
}

function WorkerList({ compact = false }: { compact?: boolean }) {
  const presentation = usePresentation();
  const orderKey = workerOrderKey(presentation);
  // The server issues cursors for a specific configured order. Remount only
  // this pager when that order changes, not on unrelated appearance edits.
  return (
    <WorkerListPage key={orderKey} compact={compact} orderKey={orderKey} />
  );
}

function WorkerListPage({
  compact,
  orderKey,
}: {
  compact: boolean;
  orderKey: string;
}) {
  const presentation = usePresentation();
  const label = useProjectHeading("workers");
  const { session, key, home, selectWorker } = useWorkspace();
  const paging = usePaging();
  const query = useQuery({
    queryKey: [...key, "workers", orderKey, paging.cursor],
    queryFn: ({ signal }) =>
      paging.cursor
        ? session.api.workers(
            { limit: pageSize, cursor: paging.cursor },
            signalFor(session, signal),
          )
        : presentation
          ? verifiedWorkerFirstPage(
              session.api,
              pageSize,
              presentation,
              signalFor(session, signal),
            )
          : session.api.workers(
              { limit: pageSize, presentationRevision: 0 },
              signalFor(session, signal),
            ),
    staleTime: Infinity,
    refetchOnMount: paging.cursor ? "always" : true,
  });
  return (
    <section className={compact ? "worker-panel" : "panel"}>
      <div className="section-heading">
        <div>
          <p className="eyebrow">People & agents</p>
          <h2>
            {compact
              ? label
              : (presentation?.headings.workers ?? "Project workers")}
          </h2>
        </div>
        {compact && <span className="small-label">Select inbox</span>}
      </div>
      <ReadState
        error={query.error}
        loading={query.isPending}
        empty={!query.data?.items.length}
      >
        <ul className="worker-list">
          {query.data?.items.map((worker) => (
            <li key={worker.id}>
              <button
                type="button"
                aria-label={`Open ${worker.name} inbox`}
                aria-pressed={session.worker?.id === worker.id}
                onClick={() => selectWorker(worker)}
              >
                <span className="worker-avatar" aria-hidden="true">
                  {worker.name.slice(0, 2).toUpperCase()}
                </span>
                <span>
                  <strong>{worker.name}</strong>
                  <small>{worker.id}</small>
                </span>
                <span className="worker-arrow" aria-hidden="true">
                  ↗
                </span>
              </button>
              <Link
                className="worker-detail-link"
                to={`${home}/workers/${encodeURIComponent(worker.id)}`}
                aria-label={`Read ${worker.name} details`}
              >
                Worker details
              </Link>
            </li>
          ))}
        </ul>
      </ReadState>
      <Pager
        paging={paging}
        page={query.data}
        label="workers"
        busy={query.isFetching}
      />
    </section>
  );
}
function Workers() {
  const label = useProjectHeading("workers");
  return (
    <>
      <div className="page-heading">
        <p className="eyebrow">Connected project</p>
        <h2>{label}</h2>
        <p>Select a worker to read their inbox and follow new messages.</p>
      </div>
      <WorkerList />
    </>
  );
}
export function Jobs() {
  const label = useProjectHeading("jobs");
  const [search, setSearch] = useSearchParams();
  const filters = readJobFilters(search);
  const { session, selectedWorkerName } = useWorkspace();
  const assigned = Boolean(
    session.worker && filters.workerID === session.worker.id,
  );
  const select = (next: JobFilters) => setSearch(jobFilterSearch(next));
  return (
    <>
      <div className="page-heading">
        <p className="eyebrow">Work in motion</p>
        <h2>{label}</h2>
        <p>Current work and its full context, one job at a time.</p>
      </div>
      <div className="filters">
        <label>
          Status
          <select
            aria-label="Job status"
            value={filters.status}
            onChange={(event) =>
              select({
                ...filters,
                status: event.target.value as JobFilters["status"],
              })
            }
          >
            <option value="open">Open</option>
            <option value="">All statuses</option>
            <option value="active">Active</option>
            <option value="parked">Parked</option>
            <option value="blocked">Blocked</option>
            <option value="completed">Completed</option>
          </select>
        </label>
        {session.worker && (
          <label className="checkbox-label">
            <input
              type="checkbox"
              checked={assigned}
              onChange={(event) =>
                select({
                  ...filters,
                  workerID: event.target.checked ? session.worker!.id : "",
                })
              }
            />
            Assigned to {selectedWorkerName ?? session.worker.name}
          </label>
        )}
        {filters.workerID && !assigned && (
          <span className="job-worker-filter">
            Assigned to {filters.workerID}{" "}
            <Link
              to={{ search: jobFilterSearch({ ...filters, workerID: "" }) }}
            >
              Clear worker filter
            </Link>
          </span>
        )}
      </div>
      <JobList key={jobFilterSearch(filters)} filters={filters} />
    </>
  );
}
function JobList({ filters }: { filters: JobFilters }) {
  const { status, workerID } = filters;
  const search = jobFilterSearch(filters);
  const { session, key, home } = useWorkspace();
  const paging = usePaging();
  const query = useQuery({
    queryKey: [...key, "jobs", status, workerID, paging.cursor],
    queryFn: ({ signal }) =>
      session.api.jobs(
        {
          limit: pageSize,
          ...(paging.cursor ? { cursor: paging.cursor } : {}),
          ...(status ? { status } : {}),
          ...(workerID ? { worker_id: workerID } : {}),
        },
        signalFor(session, signal),
      ),
    staleTime: Infinity,
  });
  return (
    <section
      className="panel"
      data-browser-window-unsafe={Boolean(paging.cursor)}
    >
      <ReadState
        error={query.error}
        loading={query.isPending}
        empty={!query.data?.items.length}
      >
        <ul className="job-list">
          {query.data?.items.map((job) => (
            <li key={job.id}>
              <div>
                <span className={`badge status-${job.status}`}>
                  {job.status}
                </span>
                <Link
                  className="job-title"
                  to={`${home}/jobs/${encodeURIComponent(job.id)}${search}`}
                >
                  {job.title}
                </Link>
                <p className="item-meta">
                  {job.worker_id || "Unassigned"}
                  <span>Revision {job.revision}</span>
                </p>
              </div>
              <Link
                className="detail-link"
                aria-label={`Read job ${job.title}`}
                to={`${home}/jobs/${encodeURIComponent(job.id)}${search}`}
              >
                Read job <span aria-hidden="true">→</span>
              </Link>
            </li>
          ))}
        </ul>
      </ReadState>
      <Pager
        paging={paging}
        page={query.data}
        label="jobs"
        busy={query.isFetching}
      />
    </section>
  );
}
export function JobOwnerAttribution({
  workerId,
  home,
}: {
  workerId: string;
  home: string;
}) {
  if (workerId === "") return <>Unassigned</>;
  if (!workerIdentity(workerId)) return <>{workerId}</>;
  return (
    <Link to={`${home}/workers/${encodeURIComponent(workerId)}`}>
      {workerId}
    </Link>
  );
}

export async function readJobPanel<T>(
  scope: AbortSignal,
  read: (signal: AbortSignal) => Promise<T>,
  fail: (error: unknown) => void,
): Promise<T> {
  try {
    return await read(scope);
  } catch (error) {
    if (!scope.aborted && terminal(error)) fail(error);
    throw error;
  }
}

function JobDetail() {
  const { jobId = "" } = useParams();
  const [search] = useSearchParams();
  const returnSearch = jobFilterSearch(readJobFilters(search));
  const { session, key, home, fail } = useWorkspace();
  const readPanel = <T,>(
    signal: AbortSignal,
    read: (signal: AbortSignal) => Promise<T>,
  ) =>
    readJobPanel(
      AbortSignal.any([
        signalFor(session, signal),
        session.projectController.signal,
      ]),
      read,
      fail,
    );
  const query = useQuery({
    queryKey: [...key, "job", jobId],
    queryFn: ({ signal }) => session.api.job(jobId, signalFor(session, signal)),
    staleTime: Infinity,
  });
  const job = query.data;
  const [showWaits, setShowWaits] = useState(false);
  const waits = useQuery({
    queryKey: [...key, "job-waits", jobId, job?.revision],
    queryFn: ({ signal }) =>
      readPanel(signal, (current) =>
        session.api.jobWithBlockers(jobId, current),
      ),
    enabled: showWaits && Boolean(job),
    staleTime: Infinity,
  });
  return (
    <>
      <Link className="back-link" to={home + returnSearch}>
        ← All jobs
      </Link>
      <ReadState error={query.error} loading={query.isPending} empty={false}>
        {job && (
          <>
            <div className="page-heading">
              <span className={`badge status-${job.status}`}>{job.status}</span>
              <h2>{job.title}</h2>
              <p>
                <JobOwnerAttribution workerId={job.worker_id} home={home} /> ·
                Revision {job.revision}
              </p>
              <Link to={notesPath(home, { job_id: job.id })}>
                Notes for this job
              </Link>
            </div>
            <section className="panel brief">
              <h3>Job brief</h3>
              <p className="full-text">{job.brief || "No brief supplied."}</p>
              <dl className="metadata">
                <div>
                  <dt>Job ID</dt>
                  <dd>{job.id}</dd>
                </div>
                <div>
                  <dt>Created</dt>
                  <dd>{time(job.created_at)}</dd>
                </div>
                <div>
                  <dt>Updated</dt>
                  <dd>{time(job.updated_at)}</dd>
                </div>
              </dl>
            </section>
            {job.progress && (
              <JobResumeProgress
                progress={job.progress}
                revision={job.revision}
              />
            )}
            <CurrentJobWaits
              open={showWaits}
              onToggle={() => setShowWaits((value) => !value)}
              waits={waits.data?.blockers}
              loading={waits.isFetching}
              error={Boolean(waits.error)}
              home={home}
              revisionChanged={Boolean(
                waits.data && job.revision !== waits.data.revision,
              )}
            />
            <JobAuthoredSummaryPanel
              key={`authored-${jobId}`}
              scopeKey={key}
              job={job}
              load={(signal) =>
                readPanel(signal, (current) =>
                  session.api.jobAuthoredSummary(jobId, current),
                )
              }
            />
            <JobRevisionArchive
              key={`revisions-${jobId}`}
              scopeKey={key}
              job={job}
              loadPage={(cursor, signal) =>
                readPanel(signal, (current) =>
                  session.api.jobHistory(
                    jobId,
                    { limit: 5, ...(cursor ? { cursor } : {}) },
                    current,
                  ),
                )
              }
              loadRevision={(revision, signal) =>
                readPanel(signal, (current) =>
                  session.api.jobRevision(jobId, revision, current),
                )
              }
            />
            <JobWorkstreamPanel key={`workstream-${jobId}`} jobId={jobId} />
            <JobChecklistPanel
              key={`checklist-${jobId}`}
              jobId={jobId}
              jobRevision={job.revision}
            />
            <JobCheckpointPanel
              key={jobId}
              jobId={jobId}
              jobRevision={job.revision}
            />
            <JobUpdatesPanel
              key={`updates-${jobId}`}
              jobId={jobId}
              jobRevision={job.revision}
            />
          </>
        )}
      </ReadState>
    </>
  );
}
function ChecklistItems({ items }: { items: ChecklistItem[] }) {
  return items.length ? (
    <ol>
      {items.map((item) => (
        <li key={item.id}>
          <span className="badge neutral">
            {item.done ? "Completed" : "To do"}
          </span>
          <p className="full-text">{item.text}</p>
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
}: {
  jobId: string;
  jobRevision: number;
}) {
  const { session, key } = useWorkspace();
  const [showHistory, setShowHistory] = useState(false);
  const query = useQuery({
    queryKey: [...key, "checklist-current", jobId],
    queryFn: ({ signal }) =>
      session.api.jobChecklist(jobId, signalFor(session, signal)),
    staleTime: Infinity,
  });
  const checklist = query.data;
  return (
    <section className="panel" aria-label="Current job checklist">
      <div className="section-heading">
        <div>
          <p className="eyebrow">Job progress</p>
          <h3>Current checklist</h3>
        </div>
      </div>
      <ReadState error={query.error} loading={query.isPending} empty={false}>
        {checklist && (
          <>
            <div className="brief">
              <p className="item-meta">
                Checklist revision {checklist.revision} · Job revision{" "}
                {checklist.job_revision}
              </p>
              {checklist.job_revision !== jobRevision && (
                <p className="notice" role="status">
                  This job changed while its details were being read. Refresh
                  visible data to align the brief and checklist.
                </p>
              )}
              <ChecklistItems items={checklist.items} />
              <button
                type="button"
                aria-expanded={showHistory}
                onClick={() => setShowHistory((value) => !value)}
              >
                {showHistory
                  ? "Close checklist history"
                  : "Show checklist history"}
              </button>
            </div>
            {showHistory && (
              <JobChecklistHistory
                jobId={jobId}
                jobRevision={jobRevision}
                checklistRevision={checklist.revision}
              />
            )}
          </>
        )}
      </ReadState>
    </section>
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
  const { session, key } = useWorkspace();
  const paging = usePaging();
  const query = useQuery({
    queryKey: [...key, "checklist-history", jobId, paging.cursor],
    queryFn: ({ signal }) =>
      session.api.jobChecklistHistory(
        jobId,
        {
          limit: pageSize,
          ...(paging.cursor ? { cursor: paging.cursor } : {}),
        },
        signalFor(session, signal),
      ),
    staleTime: Infinity,
    gcTime: 0,
    refetchOnMount: "always",
  });
  return (
    <div className="brief" aria-label="Checklist revision history">
      <h4>Checklist history</h4>
      <ReadState
        error={query.error}
        loading={query.isPending}
        empty={!query.data?.items.length}
      >
        {query.data?.items.map((entry) => (
          <article className="brief" key={entry.revision}>
            <p className="item-meta">
              Checklist revision {entry.revision} · Recorded against job
              revision {entry.job_revision}
            </p>
            {(entry.job_revision > jobRevision ||
              entry.revision > checklistRevision) && (
              <p className="notice" role="status">
                The job or checklist changed while its details were being read.
                Refresh visible data to align this view.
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
                <dd>{entry.worker_id || "No worker attribution"}</dd>
              </div>
              <div>
                <dt>Recorded</dt>
                <dd>
                  <time dateTime={entry.created_at}>
                    {time(entry.created_at)}
                  </time>
                </dd>
              </div>
            </dl>
          </article>
        ))}
      </ReadState>
      <Pager
        paging={paging}
        page={query.data}
        label="checklist history"
        busy={query.isFetching}
      />
    </div>
  );
}
function JobUpdatesPanel({
  jobId,
  jobRevision,
}: {
  jobId: string;
  jobRevision: number;
}) {
  const [open, setOpen] = useState(false);
  return (
    <section className="panel" aria-label="Job narrative updates">
      <div className="section-heading">
        <div>
          <p className="eyebrow">Recorded progress</p>
          <h3>Narrative updates</h3>
        </div>
        <button
          type="button"
          aria-expanded={open}
          onClick={() => setOpen((value) => !value)}
        >
          {open ? "Close updates" : "Show updates"}
        </button>
      </div>
      {open && <JobUpdates jobId={jobId} jobRevision={jobRevision} />}
    </section>
  );
}
function JobUpdateContent({
  update,
  jobRevision,
}: {
  update: JobUpdate;
  jobRevision: number;
}) {
  return (
    <article className="brief">
      <p className="item-meta">
        Update {update.sequence} · Recorded against job revision{" "}
        {update.job_revision}
      </p>
      {update.job_revision > jobRevision && (
        <p className="notice" role="status">
          The job changed while its details were being read. Refresh visible
          data to align the brief and updates.
        </p>
      )}
      <p className="full-text">{update.body}</p>
      <div>
        <strong>Evidence</strong>
        {update.evidence.length ? (
          <ul>
            {update.evidence.map((reference, index) => (
              <li className="full-text" key={`${index}-${reference}`}>
                {reference}
              </li>
            ))}
          </ul>
        ) : (
          <p className="empty">No evidence references.</p>
        )}
      </div>
      <dl className="metadata">
        <div>
          <dt>Recorded by</dt>
          <dd>{update.actor_id}</dd>
        </div>
        <div>
          <dt>Worker</dt>
          <dd>{update.worker_id || "No worker attribution"}</dd>
        </div>
        <div>
          <dt>Recorded</dt>
          <dd>
            <time dateTime={update.created_at}>{time(update.created_at)}</time>
          </dd>
        </div>
      </dl>
    </article>
  );
}
function JobUpdates({
  jobId,
  jobRevision,
}: {
  jobId: string;
  jobRevision: number;
}) {
  const { session, key } = useWorkspace();
  const paging = usePaging();
  const query = useQuery({
    queryKey: [...key, "job-updates", jobId, paging.cursor],
    queryFn: ({ signal }) =>
      session.api.jobUpdates(
        jobId,
        {
          limit: pageSize,
          ...(paging.cursor ? { cursor: paging.cursor } : {}),
        },
        signalFor(session, signal),
      ),
    staleTime: Infinity,
    gcTime: 0,
    refetchOnMount: "always",
  });
  return (
    <div className="brief">
      <ReadState
        error={query.error}
        loading={query.isPending}
        empty={!query.data?.items.length}
      >
        {query.data?.items.map((update) => (
          <JobUpdateContent
            key={update.id}
            update={update}
            jobRevision={jobRevision}
          />
        ))}
      </ReadState>
      <Pager
        paging={paging}
        page={query.data}
        label="updates"
        busy={query.isFetching}
      />
    </div>
  );
}
function JobCheckpointPanel({
  jobId,
  jobRevision,
}: {
  jobId: string;
  jobRevision: number;
}) {
  const { session, key } = useWorkspace();
  const [showHistory, setShowHistory] = useState(false);
  const query = useQuery({
    queryKey: [...key, "checkpoint-latest", jobId],
    queryFn: ({ signal }) =>
      session.api.checkpointLatest(jobId, signalFor(session, signal)),
    staleTime: Infinity,
  });
  const checkpoint = query.data?.checkpoint;
  return (
    <section className="panel">
      <div className="section-heading">
        <div>
          <p className="eyebrow">Job progress</p>
          <h3>Latest checkpoint</h3>
        </div>
      </div>
      <ReadState error={query.error} loading={query.isPending} empty={false}>
        {query.data && (
          <>
            {query.data.job_revision !== jobRevision && (
              <p className="notice" role="status">
                This job changed while its details were being read. Refresh
                visible data to align the brief and checkpoint.
              </p>
            )}
            {checkpoint ? (
              <CheckpointContent checkpoint={checkpoint} />
            ) : (
              <p className="empty">
                No checkpoint has been recorded for this job.
              </p>
            )}
            <button
              type="button"
              onClick={() => setShowHistory((value) => !value)}
            >
              {showHistory
                ? "Close checkpoint history"
                : "Show checkpoint history"}
            </button>
            {showHistory && <CheckpointHistory key={jobId} jobId={jobId} />}
          </>
        )}
      </ReadState>
    </section>
  );
}
function CheckpointContent({ checkpoint }: { checkpoint: Checkpoint }) {
  return (
    <article className="brief">
      <p className="item-meta">
        Sequence {checkpoint.sequence} · Captured at job revision{" "}
        {checkpoint.job_revision}
      </p>
      <p className="full-text">
        <strong>Done</strong>
        <br />
        {checkpoint.done}
      </p>
      <p className="full-text">
        <strong>Next</strong>
        <br />
        {checkpoint.next}
      </p>
      <p className="full-text">
        <strong>Blocker</strong>
        <br />
        {checkpoint.blocker || "None"}
      </p>
      <div>
        <strong>Evidence</strong>
        {checkpoint.evidence.length ? (
          <ul>
            {checkpoint.evidence.map((item, index) => (
              <li className="full-text" key={`${index}-${item}`}>
                {item}
              </li>
            ))}
          </ul>
        ) : (
          <p className="empty">No evidence references.</p>
        )}
      </div>
      <dl className="metadata">
        <div>
          <dt>Recorded by</dt>
          <dd>{checkpoint.actor_id}</dd>
        </div>
        <div>
          <dt>Worker</dt>
          <dd>{checkpoint.worker_id || "No worker attribution"}</dd>
        </div>
        <div>
          <dt>Recorded</dt>
          <dd>
            <time dateTime={checkpoint.created_at}>
              {time(checkpoint.created_at)}
            </time>
          </dd>
        </div>
      </dl>
    </article>
  );
}
function CheckpointHistory({ jobId }: { jobId: string }) {
  const { session, key } = useWorkspace();
  const paging = usePaging();
  const query = useQuery({
    queryKey: [...key, "checkpoints", jobId, paging.cursor],
    queryFn: ({ signal }) =>
      session.api.checkpoints(
        jobId,
        {
          limit: pageSize,
          ...(paging.cursor ? { cursor: paging.cursor } : {}),
        },
        signalFor(session, signal),
      ),
    staleTime: Infinity,
  });
  return (
    <div className="brief">
      <h4>Checkpoint history</h4>
      <ReadState
        error={query.error}
        loading={query.isPending}
        empty={!query.data?.items.length}
      >
        {query.data?.items.map((checkpoint) => (
          <CheckpointContent checkpoint={checkpoint} key={checkpoint.id} />
        ))}
      </ReadState>
      <Pager
        paging={paging}
        page={query.data}
        label="checkpoints"
        busy={query.isFetching}
      />
    </div>
  );
}
function ChooseWorker() {
  return (
    <section className="panel empty">
      <h3>Choose a worker to open an inbox</h3>
      <p>
        Select a worker from the list. Their incoming messages will stay
        connected as you browse.
      </p>
    </section>
  );
}
function Inbox() {
  const presentation = usePresentation();
  const label = useProjectHeading("inbox");
  const { session, selectedWorkerName } = useWorkspace();
  return (
    <>
      <div className="page-heading">
        <p className="eyebrow">Conversations</p>
        <h2>
          {session.worker
            ? presentation?.headings.inbox
              ? `${selectedWorkerName ?? session.worker.name} · ${label}`
              : `${selectedWorkerName ?? session.worker.name} inbox`
            : label}
        </h2>
        <p>
          Read incoming messages without changing their seen or acknowledged
          state.
        </p>
      </div>
      {session.worker ? (
        <>
          <MessageComposer />
          <InboxPage />
        </>
      ) : (
        <ChooseWorker />
      )}
    </>
  );
}
function InboxPage() {
  const { session, key, home, ready } = useWorkspace();
  const paging = usePaging();
  const query = useQuery({
    queryKey: [...key, "inbox", paging.cursor],
    queryFn: ({ signal }) =>
      session.api.inbox(
        session.worker!.id,
        {
          limit: pageSize,
          ...(paging.cursor ? { cursor: paging.cursor } : {}),
        },
        signalFor(session, signal),
      ),
    enabled: ready,
    staleTime: Infinity,
  });
  return (
    <section
      className="panel"
      data-reading-region="delivery"
      data-reading-ready={ready && !query.isPending}
      data-browser-window-unsafe={Boolean(paging.cursor)}
    >
      <ReadState
        error={query.error}
        loading={!ready || query.isPending}
        empty={!query.data?.items.length}
      >
        <ul className="inbox-list">
          {query.data?.items.map((item) => (
            <InboxRow key={item.id} item={item} home={home} />
          ))}
        </ul>
      </ReadState>
      <Pager
        paging={paging}
        page={query.data}
        label="inbox"
        busy={query.isFetching || !ready}
      />
    </section>
  );
}
export function HistoricalImportAttribution({
  historicalImport,
}: {
  historicalImport?: true;
}) {
  return historicalImport ? (
    <span className="badge neutral">
      Historical import (sender not attested)
    </span>
  ) : null;
}
function InboxRow({ item, home }: { item: InboxItem; home: string }) {
  return (
    <li data-reading-anchor={`inbox-${item.id}`}>
      <div className="message-top">
        <strong>{item.sender_worker_id}</strong>
        <HistoricalImportAttribution
          historicalImport={item.historical_import}
        />
        <time dateTime={item.created_at}>{time(item.created_at)}</time>
      </div>
      <Link
        className="message-preview"
        aria-label={
          item.historical_import
            ? `Read historical conversation attributed to ${item.sender_worker_id}`
            : `Read conversation from ${item.sender_worker_id}`
        }
        to={`${home}/inbox/${encodeURIComponent(item.conversation_id)}`}
      >
        {item.preview || "Open conversation"}
        {item.preview_truncated ? "…" : ""}
      </Link>
      <div className="item-meta">
        <span className={`badge ${item.seen ? "neutral" : "status-active"}`}>
          {item.seen ? "Seen" : "Unread"}
        </span>
        <span>{item.acknowledged ? "Acknowledged" : "Not acknowledged"}</span>
      </div>
      <RecipientActions item={item} />
    </li>
  );
}
function Conversation() {
  const { session, home, selectedWorkerName } = useWorkspace();
  const { conversationId = "" } = useParams();
  return (
    <>
      <Link className="back-link" to={`${home}/inbox`}>
        ← Worker inbox
      </Link>
      <div className="page-heading">
        <p className="eyebrow">
          {selectedWorkerName ?? session.worker?.name ?? "Worker inbox"}
        </p>
        <h2>Conversation</h2>
        <p>Reading leaves message state unchanged.</p>
      </div>
      {session.worker ? (
        <ConversationMessages key={conversationId} id={conversationId} />
      ) : (
        <ChooseWorker />
      )}
    </>
  );
}
function ConversationMessages({ id }: { id: string }) {
  const { session, key } = useWorkspace();
  const paging = usePaging();
  const query = useQuery({
    queryKey: [...key, "thread", id, paging.cursor],
    queryFn: ({ signal }) =>
      session.api.thread(
        id,
        {
          limit: pageSize,
          ...(paging.cursor ? { cursor: paging.cursor } : {}),
        },
        signalFor(session, signal),
      ),
    staleTime: Infinity,
  });
  return (
    <section className="panel">
      <ReadState
        error={query.error}
        loading={query.isPending}
        empty={!query.data?.items.length}
      >
        <ol className="conversation-list">
          {query.data?.items.map((message) => (
            <li key={message.id}>
              <div className="message-top">
                <strong>
                  {message.sender_worker_id}
                  <span className="message-direction">
                    {" "}
                    to {message.recipient_worker_id}
                  </span>
                </strong>
                <HistoricalImportAttribution
                  historicalImport={message.historical_import}
                />
                <time dateTime={message.created_at}>
                  {time(message.created_at)}
                </time>
              </div>
              <p className="full-text">{message.body}</p>
              <MessageComposer reply={message} />
            </li>
          ))}
        </ol>
      </ReadState>
      <Pager
        paging={paging}
        page={query.data}
        label="messages"
        busy={query.isFetching}
      />
    </section>
  );
}

function useReviewSnapshot(): string | undefined {
  const [params] = useSearchParams();
  const values = params.getAll("snapshot");
  return values.length === 0 ? undefined : values.length === 1 ? values[0] : "";
}
function reviewLink(
  home: string,
  kind: "pulls" | "runs",
  id: string | number,
  snapshot: string,
): string {
  return `${home}/reviews/${kind}/${encodeURIComponent(String(id))}?${new URLSearchParams({ snapshot })}`;
}
function githubLink(project: Project, path: string): string | undefined {
  if (
    !/^[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+$/u.test(project.repository) ||
    project.repository.split("/").some((part) => part === "." || part === "..")
  )
    return undefined;
  return `https://github.com/${project.repository.split("/").map(encodeURIComponent).join("/")}/${path}`;
}
function ReviewNotice() {
  return (
    <p className="review-boundary">
      Stored review history. Attempt completion, current-comparison coverage and
      merge readiness are separate. These pages do not authorize a merge.
      <span className="review-count-key">
        Round counts: found / accepted / routed. Oldest to newest within each
        channel. Completed totals are historical, not coverage credit.
      </span>
    </p>
  );
}
function ReviewProvenance({ value }: { value: ReviewSnapshot }) {
  const age = Math.max(
    0,
    Math.floor((Date.now() - Date.parse(value.observed_at)) / 3600000),
  );
  return (
    <section className="review-provenance" aria-label="Review observation">
      <dl>
        <div>
          <dt>Source</dt>
          <dd>{value.source}</dd>
        </div>
        <div>
          <dt>Observed</dt>
          <dd>
            <time dateTime={value.observed_at}>{time(value.observed_at)}</time>
            <small>
              {age < 1 ? "Less than an hour ago" : `${age} hours ago`} · reread
              does not refresh the source
            </small>
          </dd>
        </div>
        <div>
          <dt>Recorded</dt>
          <dd>
            <time dateTime={value.recorded_at}>{time(value.recorded_at)}</time>
          </dd>
        </div>
      </dl>
      <details>
        <summary>Snapshot · revision {value.revision}</summary>
        <code>{value.snapshot_id}</code>
      </details>
    </section>
  );
}
function RunPill({
  run,
  snapshot,
  head,
}: {
  run: ReviewRunSummary;
  snapshot: string;
  head: string;
}) {
  const { home } = useWorkspace();
  const mismatch = !!head && !!run.head_sha && head !== run.head_sha;
  return (
    <Link
      className={`review-round review-outcome-${run.outcome}`}
      to={reviewLink(home, "runs", run.id, snapshot)}
      aria-label={`Open ${run.channel} run ${run.source_run_id}`}
    >
      <span className="review-channel">{run.channel}</span>
      <strong>
        {run.found}
        <small>found</small>
      </strong>
      <span>{run.outcome.replaceAll("_", " ")}</span>
      <small>
        {run.finalized
          ? `${run.accepted} accepted · ${run.routed} routed · ${run.fixed} fixed`
          : "Accepted, routed and fixed counts are not finalized"}
      </small>
      {!run.complete && (
        <span className="review-warning">Incomplete record</span>
      )}
      {!run.finalized && (
        <span className="review-warning">Counts not finalized</span>
      )}
      {!run.attributable && (
        <span className="review-warning">Attribution unconfirmed</span>
      )}
      {mismatch && (
        <span className="review-warning">Different observed head</span>
      )}
    </Link>
  );
}
function PullFacts({ pull }: { pull: ReviewPullSummary }) {
  return (
    <div className="review-pull-facts">
      <span
        className={`badge ${pull.state === "merged" || pull.state === "closed" ? "review-merged-badge" : "status-active"}`}
      >
        {pull.state}
        {pull.state === "merged" || pull.state === "closed"
          ? " · retained history"
          : ""}
      </span>
      <span>Observed CI: {pull.ci_state}</span>
      <span>Observed mergeability: {pull.mergeability}</span>
      <span>
        {pull.run_count} runs · {pull.attempt_count} attempts
      </span>
      {!pull.complete && (
        <span className="review-warning">Incomplete PR observation</span>
      )}
    </div>
  );
}
type ReviewQueuePageState = {
  trail: string[];
  index: number;
  pinned: string;
  scroll: number;
};
const reviewQueueHistory = new WeakMap<
  object,
  Map<string, ReviewQueuePageState>
>();
const initialQueuePage = (): ReviewQueuePageState => ({
  trail: [""],
  index: 0,
  pinned: "",
  scroll: 0,
});
function savedReviewQueuePage(
  api: object,
  entry: string,
  navigationType: ReturnType<typeof useNavigationType>,
) {
  return navigationType === "POP"
    ? reviewQueueHistory.get(api)?.get(entry)
    : undefined;
}
export function restoreReviewQueuePage(
  api: object,
  entry: string,
  navigationType: ReturnType<typeof useNavigationType>,
): ReviewQueuePageState {
  return savedReviewQueuePage(api, entry, navigationType) ?? initialQueuePage();
}
export function restoreReviewQueueScroll(
  api: object,
  entry: string,
  navigationType: ReturnType<typeof useNavigationType>,
) {
  const saved = savedReviewQueuePage(api, entry, navigationType);
  return saved === undefined
    ? undefined
    : { cursor: saved.trail[saved.index], offset: saved.scroll };
}
export function saveReviewQueuePage(
  api: object,
  entry: string,
  state: ReviewQueuePageState,
) {
  const entries =
    reviewQueueHistory.get(api) ?? new Map<string, ReviewQueuePageState>();
  if (!entries.has(entry) && entries.size >= 24) {
    const oldest = entries.keys().next().value;
    if (oldest !== undefined) entries.delete(oldest);
  }
  entries.set(entry, state);
  reviewQueueHistory.set(api, entries);
}

export function scheduleReviewQueueScroll(
  queue: HTMLElement | null,
  offset: number,
  finish: (apply: boolean) => void,
  pageReady = true,
) {
  let frame: number | undefined;
  let observer: MutationObserver | undefined;
  function cleanup() {
    if (frame !== undefined) window.cancelAnimationFrame(frame);
    observer?.disconnect();
    window.removeEventListener("wheel", cancel);
    window.removeEventListener("touchmove", cancel);
    window.removeEventListener("pointerdown", cancel);
    window.removeEventListener("keydown", keydown);
  }
  function cancel() {
    cleanup();
    finish(false);
  }
  function keydown(event: KeyboardEvent) {
    if (
      [
        "ArrowUp",
        "ArrowDown",
        "PageUp",
        "PageDown",
        "Home",
        "End",
        " ",
      ].includes(event.key)
    )
      cancel();
  }
  function schedule() {
    if (frame !== undefined) return;
    frame = window.requestAnimationFrame(() => {
      frame = undefined;
      const root = document.scrollingElement;
      const max = root ? root.scrollHeight - root.clientHeight : 0;
      // Keep the saved offset (and capture guard) if loading rounds would
      // clamp it. Once the target fits, or every lane finishes, apply once.
      if (
        offset > max &&
        queue?.querySelector("[data-review-rounds-pending]")
      ) {
        if (!observer) {
          observer = new MutationObserver(schedule);
          observer.observe(queue, {
            subtree: true,
            childList: true,
            attributes: true,
            attributeFilter: ["data-review-rounds-pending"],
          });
        }
        return;
      }
      cleanup();
      finish(true);
    });
  }
  window.addEventListener("wheel", cancel, { passive: true });
  window.addEventListener("touchmove", cancel, { passive: true });
  window.addEventListener("pointerdown", cancel, { passive: true });
  window.addEventListener("keydown", keydown);
  if (pageReady) schedule();
  return cleanup;
}

export function ReviewQueueView() {
  const location = useLocation();
  const view = reviewQueueWindowView(location.search);
  return (
    <ReviewQueuePage
      key={location.key}
      entry={location.key}
      finished={view === "finished"}
      selectedView={view}
    />
  );
}
export function ReviewQueuePage({
  entry,
  finished,
  selectedView,
}: {
  entry: string;
  finished: boolean;
  selectedView?: ReturnType<typeof reviewQueueWindowView>;
}) {
  const label = useProjectHeading("reviews");
  const presentation = usePresentation();
  const groupsByPull = new Map<number, string>();
  for (const group of presentation?.review_groups ?? []) {
    for (const number of group.pull_numbers)
      groupsByPull.set(number, group.title);
  }
  const { session, key, home } = useWorkspace();
  const navType = useNavigationType();
  const [paging, setPaging] = useState(() =>
    restoreReviewQueuePage(session.api, entry, navType),
  );
  const [seekHead, setSeekHead] = useState(false);
  const cursor = paging.trail[paging.index];
  const restoreScroll = useRef(
    restoreReviewQueueScroll(session.api, entry, navType),
  );
  const queueList = useRef<HTMLUListElement>(null);
  const view = selectedView ?? (finished ? "finished" : "active");
  const historical = view === "finished" || view === "merged";
  const query = useQuery({
    queryKey: [
      ...key,
      "reviews",
      paging.index === 0 ? "current" : paging.pinned,
      "queue",
      view,
      cursor,
    ],
    queryFn: async ({ signal }) => {
      const page = await session.api.reviewQueue(
        { view, limit: pageSize, ...(cursor ? { cursor } : {}) },
        signalFor(session, signal),
      );
      if (cursor && page.snapshot_id !== paging.pinned) {
        throw new ApiError(
          "invalid_response",
          "The continued review queue page changed snapshots.",
        );
      }
      return page;
    },
    staleTime: Infinity,
  });
  const page = query.data;
  const head = page?.head_position;
  const snapshot = page?.snapshot_id;
  // Save committed paging while this history entry still owns the screen.
  // POP and project navigation can remove it without clicking a queue link.
  useLayoutEffect(() => {
    saveReviewQueuePage(session.api, entry, paging);
  }, [session.api, entry, paging]);
  const pageVisible = !!page;
  useLayoutEffect(() => {
    if (!pageVisible) return;
    const captureScroll = () => {
      // Do not replace retained scroll with the transient offset while the
      // restored page is loading or awaiting its first scroll restoration.
      if (restoreScroll.current === undefined) {
        saveReviewQueuePage(session.api, entry, {
          ...paging,
          scroll: window.scrollY,
        });
      }
    };
    window.addEventListener("scroll", captureScroll, { passive: true });
    window.addEventListener("click", captureScroll, true);
    window.addEventListener("popstate", captureScroll);
    return () => {
      window.removeEventListener("scroll", captureScroll);
      window.removeEventListener("click", captureScroll, true);
      window.removeEventListener("popstate", captureScroll);
    };
  }, [session.api, entry, paging, pageVisible]);
  const navigation = {
    cursor,
    number: paging.index + 1,
    previous: () => {
      if (paging.index === 0) return;
      restoreScroll.current = {
        cursor: paging.trail[paging.index - 1],
        offset: 0,
      };
      setSeekHead(false);
      setPaging((previous) => ({
        ...previous,
        index: Math.max(0, previous.index - 1),
        scroll: 0,
      }));
    },
    next: (next: string) => {
      if (!snapshot) return;
      restoreScroll.current = { cursor: next, offset: 0 };
      setSeekHead(false);
      setPaging((previous) => ({
        trail: [...previous.trail.slice(0, previous.index + 1), next],
        index: previous.index + 1,
        pinned: snapshot,
        scroll: 0,
      }));
    },
  };
  useLayoutEffect(() => {
    const scroll = restoreScroll.current;
    // Give user input priority as soon as the matching cursor is pending,
    // but apply its reset only after the matching page has rendered.
    if (!scroll || scroll.cursor !== cursor) return;
    return scheduleReviewQueueScroll(
      queueList.current,
      scroll.offset,
      (apply) => {
        if (restoreScroll.current !== scroll) return;
        if (apply) window.scrollTo(0, scroll.offset);
        restoreScroll.current = undefined;
      },
      !!page,
    );
  }, [page, cursor]);
  useEffect(() => {
    if (!seekHead) return;
    if (query.isError && !query.isFetching) {
      setSeekHead(false);
      return;
    }
    if (!page) return;
    const matched = page.items.find(
      (pull) =>
        pull.state === "open" && pull.queue_position === page.head_position,
    );
    if (matched) {
      const target = document.getElementById(
        `review-queue-pr-${matched.number}`,
      );
      target?.focus({ preventScroll: true });
      target?.scrollIntoView?.({ block: "start" });
      setSeekHead(false);
      return;
    }
    const next = page.cursor;
    if (
      page.head_position === undefined ||
      !page.has_more ||
      !next ||
      paging.trail.includes(next)
    ) {
      setSeekHead(false);
      return;
    }
    setPaging((previous) => ({
      trail: [...previous.trail.slice(0, previous.index + 1), next],
      index: previous.index + 1,
      pinned: page.snapshot_id,
      scroll: 0,
    }));
  }, [seekHead, page, paging.trail, query.isError, query.isFetching]);
  function jumpToHead() {
    if (!page || head === undefined) return;
    restoreScroll.current = undefined; // Head navigation owns its own focus and scroll.
    if (
      !page.items.some((pull) => pull.queue_position === head) &&
      (page.items[0]?.queue_position ?? -1) > head
    ) {
      setPaging(initialQueuePage());
    }
    setSeekHead(true);
  }
  return (
    <>
      <div
        className="page-heading"
        data-browser-window-unsafe={Boolean(cursor)}
      >
        <p className="eyebrow">Review workspace</p>
        <h2>
          {view === "merged"
            ? "Merged pull requests"
            : finished
              ? "Finished pull requests"
              : label}
        </h2>
        <p>
          {historical
            ? "Retained pull request history."
            : "Stored queue, review rounds and finding evidence."}
        </p>
        <div className="review-queue-controls">
          <Link
            to={finished ? `${home}/reviews` : `${home}/reviews?view=finished`}
          >
            {finished ? "Active review queue" : "Finished PR history"}
          </Link>
          {view === "active" && (
            <Link to={`${home}/reviews?view=recent`}>
              Recent queue and merges
            </Link>
          )}
          {view === "recent" && (
            <Link to={`${home}/reviews`}>Active review queue</Link>
          )}
          {view === "finished" && (
            <Link to={`${home}/reviews?view=merged`}>Merged PRs only</Link>
          )}
          {!historical && head !== undefined && (
            <button
              type="button"
              disabled={seekHead || query.isFetching}
              onClick={jumpToHead}
            >
              Jump to active head
            </button>
          )}
        </div>
      </div>
      <ReviewNotice />
      <ReadState error={query.error} loading={query.isPending} empty={false}>
        {page &&
          (page.configured ? (
            <>
              <ReviewProvenance value={page} />
              <section className="panel">
                <ul className="review-queue" ref={queueList}>
                  {(view === "recent"
                    ? recentMergedDisplayOrder(page.items)
                    : page.items
                  ).map((pull) => {
                    const group = groupsByPull.get(pull.number);
                    return (
                      <li
                        id={`review-queue-pr-${pull.number}`}
                        tabIndex={-1}
                        key={pull.number}
                        className={
                          pull.state === "merged" || pull.state === "closed"
                            ? "review-merged-row"
                            : undefined
                        }
                      >
                        <div className="review-pull-heading">
                          <span className="review-number">#{pull.number}</span>
                          <h3>
                            <Link
                              to={reviewLink(
                                home,
                                "pulls",
                                pull.number,
                                page.snapshot_id,
                              )}
                            >
                              {pull.title}
                            </Link>
                          </h3>
                          {group && (
                            <span className="review-group-label">{group}</span>
                          )}
                          {view === "recent" && (
                            <ReviewQueuePosition
                              position={pull.queue_position}
                            />
                          )}
                        </div>
                        {view === "recent" && (
                          <ReviewTopologyHint
                            parent={pull.parent_pull_number}
                            moved={pull.parent_base_moved}
                          />
                        )}
                        <PullFacts pull={pull} />
                        <p className="review-head">
                          Observed head:{" "}
                          <code>{pull.head_sha || "Unknown"}</code>
                        </p>
                        <ReviewRunsView
                          number={pull.number}
                          snapshot={page.snapshot_id}
                          head={pull.head_sha}
                          attempts={pull.latest_attempts}
                          expected={pull.run_count}
                        />
                        <Link
                          className="detail-link"
                          to={reviewLink(
                            home,
                            "pulls",
                            pull.number,
                            page.snapshot_id,
                          )}
                        >
                          Read PR #{pull.number} history →
                        </Link>
                      </li>
                    );
                  })}
                </ul>
                {page.items.length === 0 && (
                  <p className="empty">
                    No pull requests in this stored queue.
                  </p>
                )}
                <Pager
                  paging={navigation}
                  page={page}
                  label="review queue"
                  busy={query.isFetching}
                />
              </section>
            </>
          ) : (
            <section className="panel empty">
              <h3>Review workspace unconfigured</h3>
              <p>No review observation has been recorded for this project.</p>
            </section>
          ))}
      </ReadState>
      {!historical && !terminal(query.error) && <ReviewRoutedFindings />}
    </>
  );
}
export function archiveReadErrors(error: unknown, hasPage: boolean) {
  return hasPage && !terminal(error)
    ? { blocking: undefined, refresh: error }
    : { blocking: error, refresh: undefined };
}

function ArchiveRefreshNotice({
  error,
  retry,
  busy,
}: {
  error: unknown;
  retry(): void;
  busy: boolean;
}) {
  if (!error) return null;
  return (
    <div className="notice">
      <p role="status">Refresh failed. Showing already loaded history.</p>
      <button type="button" disabled={busy} onClick={retry}>
        Retry refresh
      </button>
    </div>
  );
}

const roundArchiveIdentity = (value: ReviewRunSummary) => value.id;
function ReviewAttempts({
  number,
  snapshot,
  head,
  total,
}: {
  number: number;
  snapshot: string;
  head: string;
  total: number;
}) {
  const { session, key } = useWorkspace();
  const [expanded, setExpanded] = useState(false);
  const [selectedAttempt, setSelectedAttempt] = useState("");
  const read = useCallback(
    (cursor: string, signal: AbortSignal) =>
      session.api.reviewAttempts(
        number,
        { snapshot, limit: pageSize, ...(cursor ? { cursor } : {}) },
        signalFor(session, signal),
      ),
    [session, number, snapshot],
  );
  const query = useQuery({
    queryKey: [...key, "reviews", snapshot, "pull", number, "attempts"],
    queryFn: ({ signal }) => read("", signal),
    enabled: expanded,
    staleTime: Infinity,
  });
  const archive = useReviewArchive(read, attemptArchiveIdentity, query.data);
  const errors = archiveReadErrors(query.error, !!query.data);
  return (
    <section className="panel review-attempts">
      <details
        onToggle={(event) => {
          const open = event.currentTarget.open;
          setExpanded(open);
          if (!open) {
            archive.cancel();
            setSelectedAttempt("");
          }
        }}
      >
        <summary>Attempts ({total})</summary>
        {expanded && (
          <>
            <ArchiveRefreshNotice
              error={errors.refresh}
              retry={() => {
                void query.refetch();
              }}
              busy={query.isFetching}
            />
            <ReadState
              error={errors.blocking}
              loading={query.isPending}
              empty={!archive.items.length}
            >
              <ul>
                {archive.items.map((attempt) => (
                  <li key={attemptArchiveIdentity(attempt)}>
                    <div>
                      <span className="review-channel">{attempt.channel}</span>
                      <ReviewAttemptState attempt={attempt} head={head} />
                    </div>
                    <div>
                      <small>Started</small>
                      {attempt.started_at
                        ? time(attempt.started_at)
                        : "Unknown"}
                    </div>
                    <div>
                      <small>Duration</small>
                      {attempt.duration_seconds === null
                        ? "Unknown"
                        : `${attempt.duration_seconds}s`}
                    </div>
                    <div>
                      <small>Head</small>
                      <code>{attempt.head_sha || "Unknown"}</code>
                    </div>
                    <div>
                      <small>Source attempt / run</small>
                      <span>
                        {attempt.source} · {attempt.source_attempt_id}
                      </span>
                      <span>{attempt.source_run_id || "No run attached"}</span>
                    </div>
                    {attempt.reason && (
                      <p>{attempt.reason.replaceAll("_", " ")}</p>
                    )}
                    <ArchivedHostedAttemptControl
                      number={number}
                      snapshot={snapshot}
                      observedHead={head}
                      attempt={attempt}
                      selected={selectedAttempt === attempt.source_attempt_id}
                      onSelect={() =>
                        setSelectedAttempt(
                          selectedAttempt === attempt.source_attempt_id
                            ? ""
                            : attempt.source_attempt_id,
                        )
                      }
                    />
                  </li>
                ))}
              </ul>
            </ReadState>
            <ReviewArchiveMore {...archive} label="attempts" />
          </>
        )}
      </details>
    </section>
  );
}

function canReadHostedAttemptDiagnostic(
  attempt: ReviewAttemptSummary,
): boolean {
  // Retained source-gate holds do not carry diagnostic proof.
  return (
    attempt.channel === "hosted" &&
    !(attempt.state === "held" && attempt.reason === "source_retained_gate") &&
    /^review_attempt_[a-f0-9]{32}$/u.test(attempt.source_attempt_id) &&
    /^[a-f0-9]{40}$/u.test(attempt.head_sha)
  );
}

export function ArchivedHostedAttemptControl({
  number,
  snapshot,
  observedHead,
  attempt,
  selected,
  onSelect,
}: {
  number: number;
  snapshot: string;
  observedHead: string;
  attempt: ReviewAttemptHistoryItem;
  selected: boolean;
  onSelect: () => void;
}) {
  if (
    attempt.source !== "native-executor" ||
    !canReadHostedAttemptDiagnostic(attempt)
  )
    return null;
  const differentHead =
    /^[a-f0-9]{40}$/u.test(observedHead) && observedHead !== attempt.head_sha;
  return (
    <div>
      {differentHead && (
        <p className="review-warning">
          Different observed head. These diagnostics apply to this stored
          attempt only.
        </p>
      )}
      <button type="button" aria-expanded={selected} onClick={onSelect}>
        {selected ? "Close Hosted diagnostics" : "Read Hosted diagnostics"}
      </button>
      {selected && (
        <ArchivedHostedAttemptDetails
          number={number}
          snapshot={snapshot}
          attempt={attempt}
        />
      )}
    </div>
  );
}

function HostedDiagnosticFailure({
  error,
  archived = false,
}: {
  error: unknown;
  archived?: boolean;
}) {
  const { session } = useWorkspace();
  if (session.controller.signal.aborted) return null;
  if (terminal(error))
    return (
      <ReadState error={error} loading={false} empty={false}>
        {null}
      </ReadState>
    );
  return (
    <p role="status">
      {archived
        ? "Stored Hosted diagnostics could not be loaded."
        : "Hosted diagnostics could not be loaded."}
    </p>
  );
}

function ArchivedHostedAttemptDetails({
  number,
  snapshot,
  attempt,
}: {
  number: number;
  snapshot: string;
  attempt: ReviewAttemptHistoryItem;
}) {
  const { session, key } = useWorkspace();
  const query = useQuery({
    queryKey: [
      ...key,
      "reviews",
      snapshot,
      "pull",
      number,
      "archived-hosted-observation",
      attempt.source_attempt_id,
      attempt.head_sha,
    ],
    queryFn: ({ signal }) =>
      session.api.hostedAttemptDiagnostic(
        number,
        attempt.source_attempt_id,
        attempt.head_sha,
        signalFor(session, signal),
      ),
    retry: false,
    staleTime: 15000,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
  });
  if (query.isPending)
    return <p role="status">Reading stored Hosted diagnostics…</p>;
  if (query.error)
    return <HostedDiagnosticFailure error={query.error} archived />;
  return query.data?.state === "not_observed" ? (
    <p>No stored Hosted diagnostic is available for this attempt.</p>
  ) : (
    <HostedAttemptObservation value={query.data} />
  );
}

export function HostedAttemptDetails({
  number,
  attempts,
}: {
  number: number;
  attempts: ReviewAttemptSummary[];
}) {
  const { session, key } = useWorkspace();
  const attempt = attempts.find(canReadHostedAttemptDiagnostic);
  const query = useQuery({
    queryKey: [
      ...key,
      "reviews",
      "pull",
      number,
      "hosted-observation",
      attempt?.source_attempt_id,
      attempt?.head_sha,
    ],
    queryFn: ({ signal }) =>
      session.api.hostedAttemptDiagnostic(
        number,
        attempt!.source_attempt_id,
        attempt!.head_sha,
        signalFor(session, signal),
      ),
    enabled: !!attempt,
    retry: false,
    staleTime: 15000,
  });
  if (!attempt) return null;
  if (query.error) return <HostedDiagnosticFailure error={query.error} />;
  return <HostedAttemptObservation value={query.data} />;
}

export function reviewSnapshotKey(
  key: readonly string[],
  snapshot: string | undefined,
  kind: "pull" | "run",
  item: string | number,
) {
  return [
    ...key,
    "reviews",
    ...(snapshot === undefined ? ["current"] : ["snapshot", snapshot]),
    kind,
    item,
  ];
}

export function ReviewPullView() {
  const { number: rawNumber = "" } = useParams();
  const number = /^[1-9][0-9]*$/u.test(rawNumber) ? Number(rawNumber) : NaN;
  // Match the API's positive int32 PR-number range.
  const validNumber =
    Number.isSafeInteger(number) && number > 0 && number <= 2147483647;
  const snapshot = useReviewSnapshot();
  const { session, key, home } = useWorkspace();
  const query = useQuery({
    queryKey: reviewSnapshotKey(key, snapshot, "pull", number),
    queryFn: ({ signal }) =>
      session.api.reviewPull(number, snapshot, signalFor(session, signal)),
    enabled: validNumber,
    staleTime: Infinity,
  });
  const value = query.data;
  return (
    <>
      <Link className="back-link" to={`${home}/reviews`}>
        ← Review queue
      </Link>
      <ReviewNotice />
      {validNumber && snapshot === undefined && (
        <>
          <ReviewRoutedFindings number={number} />
          <ReviewDeferredFindings key={`deferred:${number}`} number={number} />
          <ReviewObligations
            key={`obligations:${number}`}
            number={number}
            excludeRoutes
          />
        </>
      )}
      {!validNumber && (
        <p className="notice" role="alert">
          Invalid pull request number.
        </p>
      )}
      {validNumber && (
        <ReadState error={query.error} loading={query.isPending} empty={false}>
          {value && (
            <>
              <div className="page-heading">
                <p className="eyebrow">Pull request #{value.pull.number}</p>
                <h2>{value.pull.title}</h2>
                {githubLink(session.project, `pull/${value.pull.number}`) && (
                  <a
                    href={githubLink(
                      session.project,
                      `pull/${value.pull.number}`,
                    )}
                    target="_blank"
                    rel="noopener noreferrer"
                  >
                    Open PR #{value.pull.number} on GitHub ↗
                  </a>
                )}
              </div>
              <ReviewProvenance value={value} />
              {snapshot !== undefined && (
                <Link to={`${home}/reviews/pulls/${number}`}>
                  See current finding follow-through
                </Link>
              )}
              <section className="panel review-pull-summary">
                <PullFacts pull={value.pull} />
                <dl className="review-ref-grid">
                  <div>
                    <dt>Observed head</dt>
                    <dd>
                      <code>{value.pull.head_sha || "Unknown"}</code>
                    </dd>
                  </div>
                  <div>
                    <dt>Base</dt>
                    <dd>
                      {value.pull.base_ref || "Unknown"}
                      <code>{value.pull.base_sha}</code>
                    </dd>
                  </div>
                </dl>
              </section>
              <ReviewRunsView
                key={`runs:${value.snapshot_id}:${number}`}
                number={number}
                snapshot={value.snapshot_id}
                head={value.pull.head_sha}
                attempts={value.pull.latest_attempts}
                expected={value.pull.run_count}
                detail
                currentPull={
                  snapshot === undefined && value.pull.state === "open"
                    ? value.pull
                    : undefined
                }
              />
              <OptionalReviewTimeline
                key={value.snapshot_id}
                number={number}
                snapshot={value.snapshot_id}
                head={value.pull.head_sha}
                expected={value.pull.run_count}
                channelTotals={value.pull.run_counts}
              />
              <HostedAttemptDetails
                number={number}
                attempts={value.pull.latest_attempts}
              />
              <ReviewAttempts
                key={`attempts:${value.snapshot_id}:${number}`}
                number={number}
                snapshot={value.snapshot_id}
                head={value.pull.head_sha}
                total={value.pull.attempt_count}
              />
            </>
          )}
        </ReadState>
      )}
    </>
  );
}
function roundAge(value: string): string {
  if (!value) return "Date unknown";
  const minutes = Math.floor((Date.now() - Date.parse(value)) / 60000);
  if (minutes < 0) return "Future date";
  if (minutes < 1) return "Just now";
  if (minutes < 60) return `${minutes}m ago`;
  if (minutes < 1440)
    return `${Math.floor(minutes / 60)}h ${minutes % 60}m ago`;
  return `${Math.floor(minutes / 1440)}d ${Math.floor((minutes % 1440) / 60)}h ago`;
}
function CompactRunPill({
  run,
  snapshot,
  head,
}: {
  run: ReviewRunSummary;
  snapshot: string;
  head: string;
}) {
  const { home } = useWorkspace();
  const date = run.finished_at || run.started_at;
  const warnings = [
    !run.complete && "Incomplete record",
    !run.finalized && "Counts not finalized",
    !run.attributable && "Attribution unconfirmed",
    !head || !run.head_sha
      ? "Head association unknown"
      : head !== run.head_sha && "Different observed head",
  ]
    .filter(Boolean)
    .join(". ");
  const description = `${reviewRoundCountText(run.found, run.accepted, run.routed)} (found / accepted / routed). ${run.outcome.replaceAll("_", " ")}. ${date ? `${run.finished_at ? "Finished" : "Started"} ${time(date)} (${date})` : "Date unknown"}.${warnings ? ` ${warnings}.` : ""}`;
  return (
    <ReviewRoundPillDisplay
      found={run.found}
      accepted={run.accepted}
      routed={run.routed}
      className={`review-pill-${run.outcome}`}
      zeroAccepted={run.outcome === "completed" && run.accepted === 0}
      title={description}
      label={`Open ${run.channel} run ${run.source_run_id}: ${description}`}
      wrap={(content) => (
        <Link {...content} to={reviewLink(home, "runs", run.id, snapshot)} />
      )}
    >
      {run.outcome !== "completed" && (
        <span className="review-pill-state">
          {run.outcome.replaceAll("_", " ")}
        </span>
      )}
      {date ? (
        <time dateTime={date}>{roundAge(date)}</time>
      ) : (
        <span className="review-pill-age">Date unknown</span>
      )}
    </ReviewRoundPillDisplay>
  );
}
function ReviewLane({
  channel,
  title,
  runs,
  attempts,
  snapshot,
  head,
  loading,
  failed,
  partial,
  progress,
  historical,
  preview,
}: {
  channel: string;
  title: string;
  runs: ReviewRunSummary[];
  attempts: ReviewAttemptSummary[];
  snapshot: string;
  head: string;
  loading: boolean;
  failed: boolean;
  partial: boolean;
  progress?: ReviewRoundProgress;
  historical: boolean;
  preview: boolean;
}) {
  const laneRuns = runs.filter((run) => run.channel === channel);
  const attempt = [...attempts]
    .reverse()
    .find((item) => item.channel === channel);
  const status = reviewAttemptStatus(
    attempt,
    progress,
    undefined,
    historical,
    head,
  );
  useMinuteRefresh(Boolean(progress && status?.refreshOnMinute));
  const wait = visibleReviewOperationWait(status, progress?.wait, historical);
  const layout = useReviewPillCapacity();
  const shown = preview ? laneRuns.slice(-layout.capacity) : laneRuns;
  const date = attempt?.finished_at || attempt?.started_at;
  return (
    <section
      ref={preview ? layout.ref : undefined}
      className="review-lane"
      aria-label={title}
    >
      <div className="review-lane-heading">
        <h4>{title}</h4>
        <span title="Historical completed outcomes; no coverage or policy credit">
          {loading
            ? "Loading…"
            : failed
              ? "History unavailable"
              : `${laneRuns.filter((run) => run.outcome === "completed").length} completed${partial ? " on this page" : ""}`}
        </span>
      </div>
      {progress && (
        <ReviewProgressView
          value={progress}
          queued={!!wait}
          status={
            wait ? (
              <ReviewOperationWaitBadge channel={channel} wait={wait} />
            ) : status ? (
              <ReviewAttemptBadge
                key={attempt?.source_attempt_id}
                channel={channel}
                status={status}
              />
            ) : undefined
          }
        />
      )}
      {attempt && !progress && (
        <p className="review-lane-attempt">
          Latest attempt:{" "}
          <strong>
            {channel === "hosted"
              ? hostedAttemptLabel(attempt, head)
              : attempt.state.replaceAll("_", " ")}
          </strong>
          {date && (
            <>
              {" "}
              ·{" "}
              <time dateTime={date} title={`${time(date)} (${date})`}>
                {roundAge(date)}
              </time>
            </>
          )}
        </p>
      )}
      {loading ? (
        <p className="review-lane-empty" role="status">
          Loading retained rounds…
        </p>
      ) : failed ? (
        <p className="review-lane-empty">Round history could not be loaded.</p>
      ) : laneRuns.length ? (
        <div className="review-round-pills">
          {shown.map((run) => (
            <CompactRunPill
              key={run.id}
              run={run}
              snapshot={snapshot}
              head={head}
            />
          ))}
        </div>
      ) : partial ? (
        <p className="review-lane-empty">No rounds on this page.</p>
      ) : null}
      {shown.length < laneRuns.length && (
        <p className="item-meta">
          Showing the newest {shown.length} loaded rounds. Open PR history for
          more.
        </p>
      )}
    </section>
  );
}
// Coverage text alone can occupy 96 KiB per run after JSON escaping.
// Leave space for run metadata and the cursor under the API's 1 MiB limit.
const reviewRunsPageSize = 8;

export function ReviewRunsView({
  number,
  snapshot,
  head,
  attempts,
  expected,
  detail = false,
  currentPull,
}: {
  number: number;
  snapshot: string;
  head: string;
  attempts: ReviewAttemptSummary[];
  expected: number;
  detail?: boolean;
  currentPull?: ReviewPullSummary;
}) {
  const { session, key } = useWorkspace();
  const read = useCallback(
    (cursor: string, signal: AbortSignal) =>
      session.api.reviewRuns(
        number,
        {
          snapshot,
          view: "timeline",
          limit: reviewRunsPageSize,
          ...(cursor ? { cursor } : {}),
        },
        signalFor(session, signal),
      ),
    [session, number, snapshot],
  );
  const query = useQuery({
    queryKey: [
      ...key,
      "reviews",
      snapshot,
      "pull",
      number,
      "runs",
      reviewRunsPageSize,
      "timeline-newest-first",
    ],
    queryFn: ({ signal }) => read("", signal),
    enabled: expected > 0,
    staleTime: Infinity,
  });
  const progress = useReviewProgress(currentPull ? [currentPull] : []);
  const progressError =
    currentPull &&
    progress.error &&
    !terminal(progress.error) &&
    !(
      progress.error instanceof ApiError && progress.error.code === "cancelled"
    );

  const archive = useReviewArchive(
    read,
    roundArchiveIdentity,
    detail ? query.data : undefined,
  );
  const errors = archiveReadErrors(query.error, !!query.data);
  // Reverse the snapshot-bound newest-first timeline so the newest pill stays on the right.
  const runs = [
    ...(detail ? archive.items : (query.data?.items ?? [])),
  ].reverse();
  const lane = (channel: string, title: string) => (
    <ReviewLane
      key={channel}
      channel={channel}
      title={title}
      runs={runs}
      attempts={attempts}
      snapshot={snapshot}
      head={head}
      loading={expected > 0 && query.isPending}
      failed={!!errors.blocking}
      partial={Boolean(
        query.data &&
        (runs.length !== expected ||
          (detail ? archive.hasMore : query.data.has_more)),
      )}
      progress={
        progress.error
          ? undefined
          : progress.data?.items[0]?.channels.find(
              (value) => value.channel === channel,
            )
      }
      historical={!currentPull}
      preview={!detail}
    />
  );
  const otherChannels = [
    ["manual", "Manual reviews"],
    ["subagent", "Subagent Reviews"],
  ].filter(
    ([channel]) =>
      runs.some((run) => run.channel === channel) ||
      attempts.some((attempt) => attempt.channel === channel),
  );
  return (
    <section
      className={detail ? "panel review-history" : "review-history"}
      data-review-rounds-pending={
        !detail && expected > 0 && query.isPending ? "true" : undefined
      }
      aria-label={`PR #${number} review rounds`}
    >
      {detail && (
        <div className="section-heading">
          <h3>Review rounds</h3>
          <span className="small-label">
            Retained rounds · oldest to newest per channel on this page
          </span>
        </div>
      )}
      {Boolean(errors.blocking) && (
        <ReadState error={errors.blocking} loading={false} empty={false}>
          {null}
        </ReadState>
      )}
      <ArchiveRefreshNotice
        error={errors.refresh}
        retry={() => {
          void query.refetch();
        }}
        busy={query.isFetching}
      />
      {progressError && (
        <div className="notice">
          <p role="status">
            Current review progress could not be loaded. Retained rounds are
            still available.
          </p>
          <button
            type="button"
            disabled={progress.isFetching}
            onClick={() => {
              void progress.refetch();
            }}
          >
            Retry current progress
          </button>
        </div>
      )}
      {!progress.error && progress.data && (
        <p className="item-meta">
          Queue stages evaluated{" "}
          <time dateTime={progress.data.evaluated_at}>
            {time(progress.data.evaluated_at)}
          </time>
          . This is a PR/channel readback, separate from the retained review
          snapshot.
        </p>
      )}
      <div className="review-lanes">
        {lane("hosted", "Hosted CodeRabbit")}
        {lane("cli", "CLI CodeRabbit")}
      </div>
      {otherChannels.length > 0 && (
        <section className="review-other-history">
          <h4>Other retained reviews</h4>
          <div className="review-lanes">
            {otherChannels.map(([channel, title]) => lane(channel, title))}
          </div>
        </section>
      )}
      {detail && (
        <>
          <ReviewHistoryInspector
            number={number}
            runs={runs}
            snapshot={snapshot}
            head={head}
            renderFinding={(finding) => (
              <FindingView key={finding.source_finding_id} finding={finding} />
            )}
          />
          <ReviewArchiveMore {...archive} label="rounds" />
        </>
      )}
      {!detail &&
        query.data &&
        (query.data.has_more || runs.length !== expected) && (
          <p className="notice">
            This retained round list is incomplete. The visible rounds do not
            represent the full history.
          </p>
        )}
    </section>
  );
}
export function FindingView({
  finding,
  anchorID,
}: {
  finding: ReviewFinding;
  anchorID?: string;
}) {
  const { session } = useWorkspace();
  const route = finding.route;
  const receiver =
    route &&
    Number.isSafeInteger(route.target_pull_number) &&
    route.target_pull_number > 0
      ? route.target_pull_number
      : undefined;
  const receiverLink =
    receiver === undefined
      ? undefined
      : githubLink(session.project, `pull/${receiver}`);
  const commit = route?.fix_sha ?? finding.fix_sha;
  const operational = finding.operational_proof;
  const proof = route?.proof_note ?? operational?.note ?? finding.proof_note;
  const resolved =
    route?.fixed_at ??
    (operational
      ? operationalProofDate(operational.recorded_at)
      : finding.resolved_at);
  return (
    <li id={anchorID} className="review-finding">
      <div className="review-finding-heading">
        <span className={`badge review-severity-${finding.severity}`}>
          {finding.severity}
        </span>
        <span className="badge neutral">{finding.disposition}</span>
      </div>
      <h3>{finding.title}</h3>
      <p className="full-text">
        {finding.detail || "No additional detail recorded."}
      </p>
      <div className="review-decision">
        <h4>Decision</h4>
        <p className="full-text">
          {finding.decision_reason || "No decision reason recorded."}
        </p>
        <p className="item-meta">
          {finding.actor || "Actor unknown"} ·{" "}
          {finding.decided_at
            ? retainedTime(finding.decided_at)
            : "Decision time unknown"}
        </p>
      </div>
      {route && (
        <div className="review-decision">
          <h4>Receiving PR</h4>
          <p>
            {receiverLink ? (
              <a href={receiverLink} target="_blank" rel="noopener noreferrer">
                PR #{receiver}
              </a>
            ) : receiver === undefined ? (
              "Unassigned receiver"
            ) : (
              `PR #${receiver}`
            )}{" "}
            · {route.disposition} · {route.state}
          </p>
          <p className="full-text">
            {route.reason || "Awaiting receiving decision."}
          </p>
          <p className="item-meta">
            {route.actor || "No receiving actor recorded"}
            {route.decided_at ? ` · ${retainedTime(route.decided_at)}` : ""}
          </p>
          {route.state === "active" &&
            (route.disposition === "unadjudicated" ||
              (route.disposition === "accepted" && !route.fix_sha)) && (
              <p className="notice">Receiving obligation remains pending.</p>
            )}
        </div>
      )}
      <div className="review-proof">
        <h4>{route ? "Receiving fix proof" : "Fix proof"}</h4>
        {commit ? (
          <p>
            {githubLink(session.project, `commit/${commit}`) ? (
              <a
                href={githubLink(session.project, `commit/${commit}`)}
                target="_blank"
                rel="noopener noreferrer"
              >
                <code>{commit}</code> ↗
              </a>
            ) : (
              <code>{commit}</code>
            )}
          </p>
        ) : (
          <p className="muted">
            {route?.disposition === "rejected"
              ? "Receiving finding rejected; no fix claimed."
              : operational
                ? "Operational fix recorded."
                : "No fix commit recorded."}
          </p>
        )}
        <p className="full-text">{proof || "No proof note recorded."}</p>
        <p className="item-meta">
          {resolved
            ? `Resolved: ${retainedTime(resolved)}`
            : "Resolution time unknown"}
          {operational && ` · ${operational.actor_id}`}
        </p>
      </div>
    </li>
  );
}

function ReviewCoverageLimits({ limits }: { limits: string[] }) {
  return limits.length ? (
    <section className="panel review-coverage">
      <h3>Source coverage limitations</h3>
      <ul>
        {limits.map((limit, index) => (
          <li key={index}>{limit}</li>
        ))}
      </ul>
    </section>
  ) : null;
}
function CapturedComparisonAssessment({ evidenceId }: { evidenceId: string }) {
  const [open, setOpen] = useState(false);
  const { key } = useWorkspace();
  const queryClient = useQueryClient();
  const assessmentKey = [...key, "reviews", "policy-assessment", evidenceId];
  function close() {
    void queryClient.cancelQueries({ queryKey: assessmentKey, exact: true });
    setOpen(false);
  }
  return (
    <section
      className="panel review-assessment"
      aria-label="Captured comparison assessment"
    >
      <div className="section-heading">
        <div>
          <h3>Captured comparison policy</h3>
          <p>
            Current project requirements and retained PR/channel completion.
          </p>
        </div>
        <button
          type="button"
          aria-expanded={open}
          onClick={() => (open ? close() : setOpen(true))}
        >
          {open ? "Close assessment" : "Assess captured comparison"}
        </button>
      </div>
      {open && <CapturedComparisonResult evidenceId={evidenceId} />}
    </section>
  );
}
export function CapturedComparisonRefusal({
  code,
}: {
  code: "review_held" | "review_capacity";
}) {
  return (
    <div className="notice" role="alert">
      {code === "review_held"
        ? "The project repository no longer matches this captured comparison. Ask an administrator to verify the repository binding."
        : "This assessment exceeds the supported review-history capacity. Ask an operator to address the retained history limit."}
    </div>
  );
}
export function CapturedComparisonResult({
  evidenceId,
}: {
  evidenceId: string;
}) {
  const { session, key } = useWorkspace();
  // Unmounting consumes the request signal and removes this query immediately.
  // Every explicit reopen reads current policy, rather than showing cached proof.
  const query = useQuery({
    queryKey: [...key, "reviews", "policy-assessment", evidenceId],
    queryFn: ({ signal }) =>
      session.api.reviewPolicyAssessment(
        evidenceId,
        signalFor(session, signal),
      ),
    staleTime: Infinity,
    gcTime: 0,
    refetchOnMount: "always",
  });
  // Durable refusals need operator action. Authorization and cancellation keep
  // their existing ReadState/session handling, independent of the refusal code.
  if (
    query.error instanceof ApiError &&
    !terminal(query.error) &&
    (query.error.code === "review_held" ||
      query.error.code === "review_capacity")
  )
    return <CapturedComparisonRefusal code={query.error.code} />;
  const value = query.data;
  return (
    <ReadState error={query.error} loading={query.isPending} empty={false}>
      {value && (
        <div className="review-assessment-result">
          {query.isFetching && <p role="status">Refreshing assessment…</p>}
          <dl className="review-ref-grid">
            <div>
              <dt>Assessment state</dt>
              <dd>
                <span className="badge neutral">{value.state}</span>
              </dd>
            </div>
            <div>
              <dt>Policy revision</dt>
              <dd>{value.policy_revision}</dd>
            </div>
            <div>
              <dt>Captured target</dt>
              <dd>
                PR #{value.anchor.pull_number}
                <code>{value.anchor.candidate_sha}</code>
              </dd>
            </div>
            <div>
              <dt>Captured source observed</dt>
              <dd>{time(value.anchor.observed_at)}</dd>
            </div>
            <div>
              <dt>Captured comparison base</dt>
              <dd>
                <code>{value.anchor.base_sha}</code>
              </dd>
            </div>
            <div>
              <dt>Policy evaluated</dt>
              <dd>{time(value.evaluated_at)}</dd>
            </div>
          </dl>
          {value.incoming_routes_capacity && (
            <p className="notice">
              Incoming route inspection reached its supported capacity; policy
              remains held.
            </p>
          )}
          {(value.incoming_routes_pending ?? 0) > 0 && (
            <p className="notice">
              {value.incoming_routes_pending} incoming routed finding
              obligation(s) remain pending.
            </p>
          )}
          {(value.source_obligations_pending ?? 0) > 0 && (
            <p className="notice">
              {value.source_obligations_pending} carried source obligation(s)
              remain pending.
            </p>
          )}
          {value.state === "unconfigured" ? (
            <p className="notice">
              Project review requirements are unconfigured.
            </p>
          ) : (
            <div className="review-assessment-channels">
              {value.channels.map((channel) => (
                <section
                  key={channel.channel}
                  aria-label={`${channel.channel === "hosted" ? "Hosted" : "CLI"} assessment`}
                >
                  <h4>{channel.channel === "hosted" ? "Hosted" : "CLI"}</h4>
                  <dl>
                    <div>
                      <dt>Review credit earned</dt>
                      <dd>{channel.covered ? "Yes" : "No"}</dd>
                    </div>
                    <div>
                      <dt>Pending</dt>
                      <dd>{channel.pending ? "Yes" : "No"}</dd>
                    </div>
                    {channel.rounds_configured && (
                      <div>
                        <dt>Required rounds complete</dt>
                        <dd>{channel.rounds_complete ? "Yes" : "No"}</dd>
                      </div>
                    )}
                  </dl>
                </section>
              ))}
            </div>
          )}
          <p className="item-meta">
            Completed PR/channel reviews remain earned as code changes. The
            captured anchor identifies the original reviewed code; it does not
            claim later code was reviewed. This assessment does not refresh
            GitHub, assess CI or declare merge readiness.
          </p>
        </div>
      )}
    </ReadState>
  );
}
export function ReviewRunView() {
  const { runId = "" } = useParams();
  const snapshot = useReviewSnapshot();
  const { session, key, home } = useWorkspace();
  const query = useQuery({
    queryKey: reviewSnapshotKey(key, snapshot, "run", runId),
    queryFn: ({ signal }) =>
      session.api.reviewRun(runId, snapshot, signalFor(session, signal)),
    staleTime: Infinity,
  });
  const value = query.data;
  const location = useLocation();
  const findingLink = value
    ? resolveFindingLink(location.hash, value.findings)
    : undefined;
  // Navigation identifies the reader's intent, not the live observation.
  const findingNavigation = JSON.stringify([
    key,
    location.key,
    runId,
    location.hash,
  ]);
  const findingScroll = useRef({ navigation: "", scrolled: false });
  useEffect(() => {
    scrollFindingNavigation(
      findingScroll.current,
      findingNavigation,
      findingLink?.id,
      (id) => document.getElementById(id),
    );
  }, [
    findingNavigation,
    findingLink?.id,
    value?.snapshot_id,
    query.error,
    query.isPending,
  ]);
  const pull = useQuery({
    queryKey: reviewSnapshotKey(
      key,
      value?.snapshot_id ?? snapshot,
      "pull",
      value?.pull_number ?? "unknown",
    ),
    queryFn: ({ signal }) =>
      session.api.reviewPull(
        value!.pull_number,
        value!.snapshot_id,
        signalFor(session, signal),
      ),
    enabled: !!value,
    staleTime: Infinity,
  });
  const mismatch =
    !!value?.run.head_sha &&
    !!pull.data?.pull.head_sha &&
    value.run.head_sha !== pull.data.pull.head_sha;
  return (
    <>
      <Link
        className="back-link"
        to={
          value
            ? reviewLink(home, "pulls", value.pull_number, value.snapshot_id)
            : `${home}/reviews`
        }
      >
        ← {value ? `PR #${value.pull_number} history` : "Review queue"}
      </Link>
      <ReviewNotice />
      <ReadState error={query.error} loading={query.isPending} empty={false}>
        {value && (
          <>
            <div className="page-heading">
              <p className="eyebrow">
                PR #{value.pull_number} · {value.run.channel} run
              </p>
              <h2>Review findings</h2>
              <p>
                {value.run.reviewer || "Reviewer unknown"} · {value.run.scope}
              </p>
            </div>
            <ReviewProvenance value={value} />
            <section className="panel review-run-summary">
              <RunPill
                run={value.run}
                snapshot={value.snapshot_id}
                head={pull.data?.pull.head_sha ?? ""}
              />
              <dl className="review-ref-grid">
                <div>
                  <dt>Original run source</dt>
                  <dd>{value.run.source}</dd>
                </div>
                <div>
                  <dt>Run head</dt>
                  <dd>
                    <code>{value.run.head_sha || "Unknown"}</code>
                  </dd>
                </div>
                <div>
                  <dt>Observed PR head</dt>
                  <dd>
                    <code>{pull.data?.pull.head_sha || "Unknown"}</code>
                  </dd>
                </div>
                <div>
                  <dt>Started / finished</dt>
                  <dd>
                    {value.run.started_at
                      ? time(value.run.started_at)
                      : "Unknown"}
                    <br />
                    {value.run.finished_at
                      ? time(value.run.finished_at)
                      : "Unknown"}
                  </dd>
                </div>
              </dl>
              {mismatch && (
                <p className="notice">
                  This run belongs to a different head than the PR head in this
                  observation. It does not establish coverage for that head.
                </p>
              )}
              {(!value.run.complete ||
                !value.run.attributable ||
                !value.run.finalized) && (
                <p className="notice">
                  {!value.run.complete || !value.run.attributable
                    ? "This run has incomplete or unattributed source evidence."
                    : "This run has unfinalized source evidence."}{" "}
                  Counts are historical observations.
                </p>
              )}
              <ReadState
                error={pull.error}
                loading={pull.isPending}
                empty={false}
              >
                {!value.run.head_sha || !pull.data?.pull.head_sha ? (
                  <p className="review-warning">Head association is unknown.</p>
                ) : null}
              </ReadState>
            </section>
            {value.run.source === "native-executor" &&
              /^review_evidence_[a-f0-9]{32}$/u.test(
                value.run.source_run_id,
              ) && (
                <CapturedComparisonAssessment
                  key={value.run.source_run_id}
                  evidenceId={value.run.source_run_id}
                />
              )}
            <ReviewCoverageLimits limits={value.run.coverage_limits} />
            <section className="panel review-findings">
              <div className="section-heading">
                <h3>
                  Findings
                  {value.run.finalized
                    ? ` (${value.findings.length} recorded / ${value.run.found} reported)`
                    : ""}
                </h3>
                <p>{reviewRunObservedTotals(value.run)}</p>
              </div>
              {findingLink?.missing && (
                <p role="status" className="notice">
                  This finding is no longer available in this review run.
                </p>
              )}
              {value.findings.length ? (
                <ul>
                  {value.findings.map((finding) => (
                    <FindingView
                      key={finding.source_finding_id}
                      finding={finding}
                      anchorID={findingSourceAnchor(finding.source_finding_id)}
                    />
                  ))}
                </ul>
              ) : (
                <p className="empty">
                  No findings recorded for this run.
                  {!value.run.complete
                    ? " The source record is incomplete."
                    : ""}
                </p>
              )}
            </section>
          </>
        )}
      </ReadState>
    </>
  );
}
