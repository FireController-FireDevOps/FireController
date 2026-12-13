import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react';
import type { FormEvent, ReactNode } from 'react';
import flameEmber from './flame-ember.svg?no-inline';
import './oauth.css';
import { RelativeTime } from './relative-time';
import { LatestReload, ViewOwnership, retainedWorkerChoices, workerDraftFromProject } from './oauth-editor-state';
import { consentSelectionLimits } from './oauth-consent-limits';

// These pages use only the browser-wide sign-in cookie: no tab selector, no
// credential and no project binding. The service rechecks management access.

type Worker = { id: string; name: string };
type WorkerOptionsPage = { workers: Worker[]; cursor?: string };
type ConsentProject = { id: string; handle: string; name: string; workers: Worker[]; worker_cursor?: string };
type ConsentView = {
  client_name: string;
  redirect_host: string;
  projects?: ConsentProject[];
  error_redirect?: string;
  consent_context: string;
};
type ConnectedApp = {
  id: string;
  client_name: string;
  redirect_host: string;
  created_at: string;
  last_used_at: string;
  can_disconnect: boolean;
  projects: {
    project_id: string;
    handle: string;
    name: string;
    all_workers: boolean;
    worker_ids: string[];
    worker_names: string[];
    can_edit_workers: boolean;
    access: 'none' | 'read' | 'write';
  }[];
};
type Choice = { selected: boolean; all: boolean; workers: string[]; access: 'read' | 'write' };

class PageError extends Error {
  constructor(
    message: string,
    readonly status: number,
    readonly code?: string,
  ) {
    super(message);
  }
}

async function call<T>(path: string, init?: RequestInit): Promise<T> {
  let response: Response;
  try {
    response = await fetch(path, {
      ...init,
      headers: { Accept: 'application/json', ...(init?.body ? { 'Content-Type': 'application/json' } : {}) },
      credentials: 'same-origin',
      cache: 'no-store',
      redirect: 'error',
    });
  } catch {
    throw new PageError('FireController could not be reached. Check your connection and try again.', 0);
  }
  let text: string;
  try {
    text = await response.text();
  } catch {
    throw new PageError('FireController could not finish sending the response. Check your connection and try again.', response.status);
  }
  let body: unknown;
  try {
    body = text ? JSON.parse(text) : {};
  } catch {
    throw new PageError('FireController returned an unreadable response.', response.status);
  }
  if (!response.ok) {
    const message =
      typeof body === 'object' && body !== null && 'error' in body
        ? String((body as { error: { message?: unknown } }).error?.message ?? '')
        : '';
    const code = typeof body === 'object' && body !== null && 'error' in body
      ? (body as { error: { code?: string } }).error?.code
      : undefined;
    throw new PageError(message || 'The request was refused.', response.status, code);
  }
  return body as T;
}

// Only follow a redirect the service built for this request: an absolute URL
// that is not this origin's API and not a script URL.
function follow(target: unknown) {
  if (typeof target !== 'string') throw new PageError('FireController returned no return address.', 500);
  const url = new URL(target);
  if (['javascript:', 'data:', 'vbscript:', 'blob:', 'file:'].includes(url.protocol))
    throw new PageError('FireController returned an unsafe return address.', 500);
  window.location.assign(url.toString());
}

function Shell({ children }: { children: ReactNode }) {
  return (
    <>
      <header className="mast">
        <div className="mast-inner">
          <a className="brand" href="/">
            <img className="flame" src={flameEmber} alt="" aria-hidden="true" />
            <span className="mast-name">FireController</span>
          </a>
        </div>
      </header>
      <main className="project-signin oauth-page">{children}</main>
    </>
  );
}

function SignInFirst({ retry }: { retry(): void }) {
  return (
    <section className="connect-card">
      <h2>Sign in first</h2>
      <p className="muted">
        Sign in to FireController in this browser, then come back to this tab and try again. Your sign-in is shared by
        every tab.
      </p>
      <p>
        <a className="oauth-button-link" href="/" target="_blank" rel="noopener">
          Open sign-in
        </a>{' '}
        <button type="button" className="primary" onClick={retry}>
          Try again
        </button>
      </p>
    </section>
  );
}

export function OAuthConsent() {
  const [view, setView] = useState<ConsentView>();
  const [failure, setFailure] = useState<PageError>();
  const [choices, setChoices] = useState<Map<string, Choice>>(() => new Map());
  const [busy, setBusy] = useState(false);
  const [attempt, setAttempt] = useState(0);
  const query = window.location.search.replace(/^\?/u, '');
  const consentOwner = useRef(new ViewOwnership()).current;
  useLayoutEffect(() => {
    setBusy(false);
    return () => consentOwner.invalidate();
  }, [consentOwner, query]);

  useEffect(() => {
    let live = true;
    const owner = consentOwner.capture();
    setView(undefined);
    setChoices(new Map());
    setFailure(undefined);
    call<ConsentView>(`/api/v1/oauth/authorization?${query}`)
      .then((value) => {
        if (!live || !consentOwner.owns(owner)) return;
        if (value.error_redirect) {
          follow(value.error_redirect);
          return;
        }
        setView(value);
        const projects = value.projects ?? [];
        const initial = new Map<string, Choice>();
        for (const project of projects) {
          initial.set(project.id, {
            selected: projects.length === 1,
            all: false,
            workers: project.workers.length === 1 ? [project.workers[0].id] : [],
            access: 'write',
          });
        }
        setChoices(initial);
      })
      .catch((error: PageError) => live && consentOwner.owns(owner) && setFailure(error));
    return () => {
      live = false;
    };
  }, [query, attempt, consentOwner]);

  const update = (id: string, change: Partial<Choice>) =>
    setChoices((previous) => {
      const choice = previous.get(id);
      if (!choice) return previous;
      return new Map(previous).set(id, { ...choice, ...change });
    });
  const selected = [...choices].filter(([, choice]) => choice.selected);
  const limits = consentSelectionLimits(selected);
  const ready = limits.ready;

  const resetConsent = (problem: PageError) => {
    consentOwner.invalidate();
    setView(undefined);
    setChoices(new Map());
    setFailure(problem);
    setBusy(false);
  };

  async function decide(decision: 'approve' | 'deny', event?: FormEvent) {
    event?.preventDefault();
    if (!view || failure?.status === 401 || busy || (decision === 'approve' && !ready)) return;
    const owner = consentOwner.capture();
    setBusy(true);
    setFailure(undefined);
    try {
      const result = await call<{ redirect_to: string }>('/api/v1/oauth/authorization', {
        method: 'POST',
        body: JSON.stringify({
          request: query,
          consent_context: view.consent_context,
          decision,
          projects:
            decision === 'approve'
              ? selected.map(([id, choice]) => ({
                  project_id: id,
                  // The service stores one worker per project plus the rest;
                  // which one comes first carries no meaning.
                  worker_id: choice.all ? '*' : choice.workers[0],
                  additional_worker_ids: choice.all ? [] : choice.workers.slice(1),
                  access: choice.access,
                }))
              : [],
        }),
      });
      if (consentOwner.owns(owner)) follow(result.redirect_to);
    } catch (error) {
      if (!consentOwner.owns(owner)) return;
      const problem = error as PageError;
      if (problem.status === 401 || problem.code === 'oauth_consent_changed') {
        resetConsent(problem);
        return;
      }
      setFailure(problem);
      setBusy(false);
    }
  }

  const retryConsentRead = () => {
    consentOwner.invalidate();
    setView(undefined);
    setChoices(new Map());
    setFailure(undefined);
    setBusy(false);
    setAttempt((n) => n + 1);
  };
  if (failure?.status === 401) {
    return <Shell><SignInFirst retry={retryConsentRead} /></Shell>;
  }
  const retryableRead = failure && (failure.code === 'oauth_consent_changed' || failure.status === 0 || failure.status >= 500 ||
    (failure.status >= 200 && failure.status < 300));
  return (
    <Shell>
      <section className="connect-card" aria-busy={!view && !failure}>
        {!view ? (
          failure ? (
            <>
              <h2>{retryableRead ? 'Could not load the connection request' : 'This connection cannot continue'}</h2>
              <div className="notice" role="alert">
                {failure.message}
              </div>
              {retryableRead && <button type="button" onClick={retryConsentRead}>Try again</button>}
            </>
          ) : (
            <p className="muted">Checking the request…</p>
          )
        ) : (
          <form onSubmit={(event) => void decide('approve', event)}>
            <p className="eyebrow">Connect an app</p>
            <h2>{view.client_name} wants to connect</h2>
            <p className="muted">
              After you decide, you return to <strong>{view.redirect_host}</strong>. Only approve apps you started
              connecting yourself.
            </p>
            {failure && (
              <div className="notice" role="alert">
                {failure.message}
              </div>
            )}
            {(view.projects ?? []).length === 0 ? (
              <div className="notice">
                Your sign-in does not manage any project, so it cannot approve a connection. Sign in with a credential
                that manages the project.
              </div>
            ) : (
              <fieldset className="oauth-projects" disabled={busy}>
                <legend>Projects this app may use</legend>
                {(view.projects ?? []).map((project) => {
                  const choice = choices.get(project.id);
                  if (!choice) return null;
                  return (
                    <div className="oauth-project" key={project.id}>
                      <label className="checkbox-label oauth-project-name">
                        <input
                          type="checkbox"
                          checked={choice.selected}
                          onChange={(event) => update(project.id, { selected: event.target.checked })}
                        />
                        <span>
                          <strong>{project.name}</strong> <small className="muted">{project.handle}</small>
                        </span>
                      </label>
                      <div className="oauth-project-options">
                        <WorkerPicker
                          workers={project.workers}
                          cursor={project.worker_cursor}
                          loadPage={(cursor) => call<WorkerOptionsPage>(
                            `/api/v1/oauth/authorization/projects/${encodeURIComponent(project.id)}/workers?${new URLSearchParams({ request: query, cursor, consent_context: view.consent_context })}`,
                          )}
                          onUnauthorized={resetConsent}
                          onConsentChanged={resetConsent}
                          all={choice.all}
                          chosen={choice.workers}
                          disabled={!choice.selected}
                          onChange={(all, workers) => update(project.id, { all, workers })}
                        />
                        <label>
                          Access
                          <select
                            value={choice.access}
                            disabled={!choice.selected}
                            onChange={(event) => update(project.id, { access: event.target.value as Choice['access'] })}
                          >
                            <option value="write">Read and write</option>
                            <option value="read">Read only</option>
                          </select>
                        </label>
                      </div>
                    </div>
                  );
                })}
              </fieldset>
            )}
            {(limits.tooManyProjects || limits.workerLimitProjects.length > 0) && (
              <div className="notice" role="alert">
                {limits.tooManyProjects && <p>Select at most {limits.maxProjects} projects.</p>}
                {limits.workerLimitProjects.map((id) => (
                  <p key={id}>
                    Select at most {limits.maxWorkers} individual workers in{' '}
                    {(view.projects ?? []).find((project) => project.id === id)?.name ?? id}, or select All workers.
                  </p>
                ))}
              </div>
            )}
            <p className="oauth-actions">
              <button type="submit" className="primary" disabled={busy || !ready}>
                Approve
              </button>
              <button type="button" disabled={busy} onClick={() => void decide('deny')}>
                Deny
              </button>
            </p>
            <p className="field-note">
              You can disconnect this app later from <a href="/oauth/apps">Connected apps</a>.
            </p>
          </form>
        )}
      </section>
    </Shell>
  );
}

// One "Acts as" choice: every worker including later ones, or a tick list.
// With several, each chat names its worker on every call.
function WorkerPicker({
  workers,
  retainedIDs = [],
  retainedNames = [],
  cursor,
  loadPage,
  onUnauthorized,
  onConsentChanged,
  all,
  chosen,
  disabled,
  onChange,
}: {
  workers: Worker[];
  retainedIDs?: string[];
  retainedNames?: string[];
  cursor?: string;
  loadPage: (cursor: string) => Promise<WorkerOptionsPage>;
  onUnauthorized?: (error: PageError) => void;
  onConsentChanged?: (error: PageError) => void;
  all: boolean;
  chosen: string[];
  disabled?: boolean;
  onChange: (all: boolean, workers: string[]) => void;
}) {
  const [page, setPage] = useState<WorkerOptionsPage>();
  const [paging, setPaging] = useState(false);
  const [pageError, setPageError] = useState('');
  const remembered = useRef(new Map<string, string>());
  const pageOwner = useRef(new ViewOwnership()).current;
  useLayoutEffect(() => () => pageOwner.invalidate(), [pageOwner]);
  const loaded = page?.workers ?? workers;
  const next = page ? page.cursor : cursor;
  const retained = retainedWorkerChoices(chosen, loaded, retainedIDs, retainedNames)
    .map((worker) => ({ ...worker, name: remembered.current.get(worker.id) ?? worker.name }));

  function keepSelectedLabels() {
    const labels = new Map(loaded.map((worker) => [worker.id, worker.name]));
    remembered.current = new Map(chosen.flatMap((id) => {
      const label = labels.get(id) ?? remembered.current.get(id);
      return label === undefined ? [] : [[id, label] as const];
    }));
  }

  async function nextPage() {
    if (!next || paging) return;
    keepSelectedLabels();
    setPageError('');
    setPaging(true);
    const owner = pageOwner.capture();
    try {
      const value = await loadPage(next);
      if (pageOwner.owns(owner)) setPage(value);
    } catch (error) {
      if (!pageOwner.owns(owner)) return;
      if (error instanceof PageError && error.status === 401 && onUnauthorized) {
        onUnauthorized(error);
      } else if (error instanceof PageError && error.code === 'oauth_consent_changed' && onConsentChanged) {
        onConsentChanged(error);
      } else {
        setPageError((error as Error).message);
      }
    } finally {
      if (pageOwner.owns(owner)) setPaging(false);
    }
  }

  return (
    <fieldset className="oauth-workers" disabled={disabled || paging} aria-busy={paging}>
      <legend>Acts as</legend>
      <label className="oauth-check oauth-all">
        <input type="checkbox" checked={all} onChange={(event) => onChange(event.target.checked, chosen)} />
        <span>All workers, including new ones</span>
      </label>
      <div className="oauth-worker-grid" aria-disabled={all}>
        {loaded.map((worker) => (
          <label className="oauth-check" key={worker.id}>
            <input
              type="checkbox"
              disabled={all}
              checked={all || chosen.includes(worker.id)}
              onChange={(event) =>
                onChange(false, event.target.checked ? [...chosen, worker.id] : chosen.filter((id) => id !== worker.id))
              }
            />
            <span>{worker.name} <small className="muted">({worker.id})</small></span>
          </label>
        ))}
        {retained.map((worker) => (
          <label className="oauth-check" key={worker.id}>
            <input
              type="checkbox"
              checked
              disabled={all}
              onChange={() => onChange(false, chosen.filter((id) => id !== worker.id))}
            />
            <span>{worker.name} <small className="muted">({worker.id})</small> (not on this page; uncheck to remove)</span>
          </label>
        ))}
      </div>
      {(page || next) && !all && (
        <nav aria-label="Worker options pages">
          {page && <button type="button" onClick={() => { keepSelectedLabels(); setPage(undefined); setPageError(''); }}>First page</button>}{' '}
          {next && <button type="button" onClick={() => void nextPage()}>{paging ? 'Loading workers…' : 'More workers'}</button>}
        </nav>
      )}
      {pageError && <small className="notice" role="alert">{pageError}</small>}
      {(all || chosen.length > 1) && (
        <small className="muted oauth-workers-note">
          Each chat then says which of these workers it is on every call.
        </small>
      )}
    </fieldset>
  );
}

function when(value: string): string {
  const time = Date.parse(value);
  return Number.isFinite(time)
    ? new Date(time).toLocaleString(undefined, { day: 'numeric', month: 'short', hour: 'numeric', minute: '2-digit' })
    : 'unknown';
}

type AppProject = ConnectedApp['projects'][number];

function AppProjectWorkers({
  app,
  project,
  awaitingRefresh,
  sessionOwner,
  onChanged,
  onFailure,
  beginSave,
  finishSave,
}: {
  app: ConnectedApp;
  project: AppProject;
  awaitingRefresh: boolean;
  sessionOwner: ViewOwnership;
  onChanged: () => void;
  onFailure: (error: PageError) => void;
  beginSave: () => boolean;
  finishSave: () => void;
}) {
  const [editing, setEditing] = useState(false);
  const [all, setAll] = useState(false);
  const [chosen, setChosen] = useState<string[]>([]);
  const [busy, setBusy] = useState(false);
  const [roster, setRoster] = useState<WorkerOptionsPage>();
  const [original, setOriginal] = useState<{ ids: string[]; names: string[] }>({ ids: [], names: [] });
  const [conflict, setConflict] = useState('');
  const endpoint = `/api/v1/oauth/apps/${encodeURIComponent(app.id)}/projects/${encodeURIComponent(project.project_id)}/workers`;
  const rowKey = JSON.stringify([app.id, project.project_id, project.can_edit_workers, project.all_workers,
    project.worker_ids, project.worker_names]);
  const rowRevision = useRef(0);
  useLayoutEffect(() => {
    rowRevision.current++;
    return () => { rowRevision.current++; };
  }, [rowKey]);

  async function openEditor() {
    if (awaitingRefresh || busy || !project.can_edit_workers) return;
    setBusy(true);
    setConflict('');
    const openedOn = rowRevision.current;
    const session = sessionOwner.capture();
    try {
      const page = await call<WorkerOptionsPage>(endpoint);
      if (!sessionOwner.owns(session)) return;
      if (openedOn !== rowRevision.current) {
        setConflict('The app changed while loading workers. Open the editor again to review the current selection.');
        return;
      }
      const draft = workerDraftFromProject(project);
      setOriginal({ ids: draft.all ? ['*'] : draft.chosen, names: [...project.worker_names] });
      setAll(draft.all);
      setChosen(draft.chosen);
      setRoster(page);
      setEditing(true);
    } catch (error) {
      if (sessionOwner.owns(session) && openedOn === rowRevision.current) onFailure(error as PageError);
    } finally {
      if (sessionOwner.owns(session)) setBusy(false);
    }
  }
  const pageSession = sessionOwner.capture();
  const names = project.all_workers ? 'All workers, including new ones' : [...project.worker_names].sort().join(', ');
  const maxIndividualWorkers = 16; // Mirrors the server connector worker limit.
  const overWorkerLimit = !all && chosen.length > maxIndividualWorkers;
  const canSave = project.can_edit_workers && !busy && !awaitingRefresh && (all || (chosen.length > 0 && !overWorkerLimit));
  async function save() {
    if (!canSave || !beginSave()) return;
    const session = sessionOwner.capture();
    setBusy(true);
    try {
      await call(endpoint, {
        method: 'PUT', body: JSON.stringify({ all, expected_worker_ids: original.ids, worker_ids: all ? [] : chosen }),
      });
      if (!sessionOwner.owns(session)) return;
      setEditing(false);
      onChanged();
    } catch (error) {
      if (!sessionOwner.owns(session)) return;
      const failure = error instanceof PageError
        ? error
        : new PageError('FireController returned no usable response.', 0);
      if (failure.code === 'connector_workers_changed') {
        setEditing(false);
        setConflict(failure.message);
        onChanged();
      } else if (failure.status === 0 || failure.status >= 500 || (failure.status >= 200 && failure.status < 300)) {
        // The write may have committed. A new authorized app read must
        // finish before another editor can use this project's selection.
        setEditing(false);
        setConflict(`Worker update was not confirmed. ${failure.message} Review the refreshed selection before editing again.`);
        onChanged();
      } else {
        onFailure(failure);
      }
    } finally {
      if (sessionOwner.owns(session)) {
        finishSave();
        setBusy(false);
      }
    }
  }
  return (
    <>
      <tr>
        <th scope="row">
          {project.name} <small className="muted">({project.handle})</small>
        </th>
        <td data-label="Acts as">{names}</td>
        <td data-label="Access">
          {{ none: 'No access', read: 'Read only', write: 'Read and write' }[project.access]}
        </td>
        <td>
          {project.can_edit_workers && !editing && (
            <button type="button" className="link-button" disabled={awaitingRefresh || busy} onClick={() => void openEditor()}>
              {busy ? 'Loading workers.' : 'Change workers'}
            </button>
          )}
          {conflict && <small className="notice" role="status">{conflict}</small>}
        </td>
      </tr>
      {editing && project.can_edit_workers && roster && (
        <tr className="oauth-grant-edit">
          <td colSpan={4}>
            <div className="oauth-app-edit">
              <WorkerPicker
                workers={roster.workers}
                retainedIDs={original.ids[0] === '*' ? [] : original.ids}
                retainedNames={original.names}
                cursor={roster.cursor}
                loadPage={(cursor) => call<WorkerOptionsPage>(
                  `${endpoint}?cursor=${encodeURIComponent(cursor)}`,
                )}
                onUnauthorized={(error) => {
                  if (sessionOwner.owns(pageSession)) onFailure(error);
                }}
                all={all}
                chosen={chosen}
                disabled={busy || awaitingRefresh}
                onChange={(nextAll, nextWorkers) => {
                  setAll(nextAll);
                  setChosen(nextWorkers);
                }}
              />
              <p>Select up to {maxIndividualWorkers} individual workers, or choose All workers.</p>
              {overWorkerLimit && <p role="status">Too many workers selected ({chosen.length}/{maxIndividualWorkers}).</p>}
              <button type="button" disabled={!canSave} onClick={() => void save()}>
                {busy ? 'Saving…' : 'Save'}
              </button>{' '}
              <button
                type="button"
                disabled={busy}
                onClick={() => setEditing(false)}
              >
                Cancel
              </button>
            </div>
          </td>
        </tr>
      )}
    </>
  );
}

export function connectedAppsAvailable() {
  return document.querySelector('meta[name="firecontroller-connected-apps"]')?.getAttribute('content') === 'enabled';
}

export function ConnectedApps() {
  if (!connectedAppsAvailable()) {
    return <Shell><section className="connect-card"><h2>Connected apps unavailable</h2>
      <p className="muted">This FireController deployment does not have connected apps enabled.</p>
    </section></Shell>;
  }
  return <ConnectedAppsPage />;
}

function ConnectedAppsPage() {
  const [apps, setApps] = useState<ConnectedApp[]>();
  const [first, setFirst] = useState(true);
  const [nextCursor, setNextCursor] = useState('');
  const [loading, setLoading] = useState(false);
  const [refreshRequired, setRefreshRequired] = useState(false);
  const pageCursor = useRef('');
  const [failure, setFailure] = useState<PageError>();
  const [disconnectProblem, setDisconnectProblem] = useState<PageError>();
  const [busy, setBusy] = useState('');
  const [savingWorkers, setSavingWorkers] = useState(false);
  const workerSaveLock = useRef(false);
  const reload = useRef(new LatestReload());
  const sessionOwner = useRef(new ViewOwnership()).current;
  useLayoutEffect(() => () => sessionOwner.invalidate(), [sessionOwner]);
  const clearApps = useCallback(() => {
    sessionOwner.invalidate();
    reload.current.invalidate();
    setApps(undefined);
    setDisconnectProblem(undefined);
    setNextCursor('');
    setFirst(true);
    pageCursor.current = '';
    setRefreshRequired(false);
    setLoading(false);
    setBusy('');
    workerSaveLock.current = false;
    setSavingWorkers(false);
  }, [sessionOwner]);
  const failApps = useCallback((problem: PageError) => {
    if (problem.status === 401) clearApps();
    setFailure(problem);
  }, [clearApps]);
  const loadPage = useCallback((cursor: string) => {
    setFailure(undefined);
    setLoading(true);
    void reload.current.run(
      () => call<{ apps: ConnectedApp[]; cursor?: string }>(
        cursor ? `/api/v1/oauth/apps?cursor=${encodeURIComponent(cursor)}` : '/api/v1/oauth/apps',
      ),
      (value) => {
        pageCursor.current = cursor;
        setFirst(cursor === '');
        setNextCursor(value.cursor ?? '');
        setApps(value.apps);
        setRefreshRequired(false);
        setLoading(false);
      },
      (error) => {
        failApps(error as PageError);
        setLoading(false);
      },
    );
  }, [failApps]);
  const load = useCallback(() => loadPage(pageCursor.current), [loadPage]);
  function refreshAfterMutation() {
    // This starts a new read generation before an earlier page can replace
    // the committed change. Keep edits disabled until a fresh page arrives.
    setRefreshRequired(true);
    load();
  }
  useEffect(() => {
    const pending = reload.current;
    load();
    return () => pending.invalidate();
  }, [load]);

  function beginWorkerSave() {
    if (workerSaveLock.current || loading || refreshRequired || busy !== '') return false;
    workerSaveLock.current = true;
    setSavingWorkers(true);
    return true;
  }
  function finishWorkerSave() {
    workerSaveLock.current = false;
    setSavingWorkers(false);
  }
  const pageBlocked = loading || refreshRequired || savingWorkers || busy !== '';
  function navigatePage(cursor: string) {
    if (!workerSaveLock.current && !pageBlocked) loadPage(cursor);
  }

  async function disconnect(app: ConnectedApp) {
    if (workerSaveLock.current || pageBlocked) return;
    if (!window.confirm(`Disconnect ${app.client_name}? It loses access immediately.`)) return;
    const session = sessionOwner.capture();
    setDisconnectProblem(undefined);
    setBusy(app.id);
    try {
      await call(`/api/v1/oauth/apps/${encodeURIComponent(app.id)}`, { method: 'DELETE' });
      if (!sessionOwner.owns(session)) return;
      setApps((previous) => previous?.filter((entry) => entry.id !== app.id));
      refreshAfterMutation();
    } catch (error) {
      if (!sessionOwner.owns(session)) return;
      const problem = error as PageError;
      if (problem.status === 401) {
        failApps(problem);
      } else {
        // The write outcome may be unknown. Only a fresh authorized
        // list, not the DELETE status, decides what remains visible.
        setDisconnectProblem(problem);
        refreshAfterMutation();
      }
    } finally {
      if (sessionOwner.owns(session)) setBusy('');
    }
  }

  if (failure?.status === 401) {
    return <Shell><SignInFirst retry={() => { clearApps(); loadPage(''); }} /></Shell>;
  }
  return (
    <Shell>
      <section className="connect-card oauth-apps" aria-busy={loading}>
        <p className="eyebrow">Your sign-in</p>
        <h2>Connected apps</h2>
        <p className="muted">
          Apps you approved through FireController sign-in, for the projects you manage. Tokens you set up by hand are
          not listed here.
        </p>
        {disconnectProblem && (
          <div className="notice" role="alert">
            Disconnect was not confirmed. {disconnectProblem.message}
            {loading && ' Checking the current app list…'}
            {!loading && !failure && (
              <>{' '}<button type="button" onClick={load}>Refresh app list</button></>
            )}
          </div>
        )}
        {failure && (
          <div className="notice" role="alert">
            {failure.message}
            {(refreshRequired || !apps) && (
              <>
                {' '}
                <button type="button" disabled={loading} onClick={load}>Retry refresh</button>
              </>
            )}
          </div>
        )}
        {!apps ? (
          !failure && <p className="muted">Loading…</p>
        ) : apps.length === 0 ? (
          <p className="muted">{first && !nextCursor ? 'No apps are connected.' : 'No apps on this page.'}</p>
        ) : (
          <ul className="oauth-app-list">
            {apps.map((app) => (
              <li key={app.id}>
                <div className="oauth-app-head">
                  <span id={`oauth-app-name-${app.id}`}>
                    <strong>{app.client_name}</strong> <small className="muted">returns to {app.redirect_host}</small>
                  </span>
                  {app.can_disconnect ? (
                    <button type="button" disabled={pageBlocked} onClick={() => void disconnect(app)}>
                      {busy === app.id ? 'Disconnecting…' : 'Disconnect'}
                    </button>
                  ) : (
                    <small className="muted">Covers a project you do not manage</small>
                  )}
                </div>
                <div className="oauth-grant-table-scroll" role="region" aria-labelledby={`oauth-app-name-${app.id}`} tabIndex={0}>
                  <table className="oauth-grant-table" aria-labelledby={`oauth-app-name-${app.id}`}>
                    <thead>
                      <tr>
                        <th scope="col">Project</th>
                        <th scope="col">Acts as</th>
                        <th scope="col">Access</th>
                        <th scope="col">
                          <span className="visually-hidden">Actions</span>
                        </th>
                      </tr>
                    </thead>
                    <tbody>
                      {app.projects.map((project) => (
                        <AppProjectWorkers
                          key={project.project_id}
                          app={app}
                          project={project}
                          awaitingRefresh={pageBlocked}
                          beginSave={beginWorkerSave}
                          finishSave={finishWorkerSave}
                          sessionOwner={sessionOwner}
                          onChanged={refreshAfterMutation}
                          onFailure={failApps}
                        />
                      ))}
                    </tbody>
                  </table>
                </div>
                <p className="oauth-app-times">
                  <small className="muted" title={when(app.created_at)}>
                    Approved <RelativeTime value={app.created_at} />
                  </small>
                  <small className="muted" title={when(app.last_used_at)}>
                    Last refreshed <RelativeTime value={app.last_used_at} />
                  </small>
                </p>
              </li>
            ))}
          </ul>
        )}
        {(!first || nextCursor) && (
          <nav aria-label="Connected apps pages">
            {!first && <button type="button" disabled={pageBlocked} onClick={() => navigatePage('')}>First page</button>}
            {nextCursor && <button type="button" disabled={pageBlocked} onClick={() => navigatePage(nextCursor)}>Next page</button>}
          </nav>
        )}
      </section>
    </Shell>
  );
}
