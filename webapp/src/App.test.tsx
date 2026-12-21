import { describe, expect, it, vi } from 'vitest';
import { ApiError } from './api';
import { browserUpdateSafe } from './browser-update';
import { renderToStaticMarkup } from 'react-dom/server';
import { createMemoryRouter, MemoryRouter } from 'react-router';
import {
  ArchivedHostedAttemptControl,
  HostedAttemptDetails,
  CapturedComparisonRefusal,
  CapturedComparisonResult,
  JobOwnerAttribution,
  projectOptionLabels,
  restoredWorker,
  WorkspaceHealthStatus,
  forwardTerminalHealthFailure,
  readJobPanel,
  restoreReviewQueuePage,
  restoreReviewQueueScroll,
  saveReviewQueuePage,
  scheduleReviewQueueScroll,
  withBrowserSessionCleanupGuard,
} from './App';

describe('health poll session ownership', () => {
  it('forwards an authoritative terminal failure only to the active owner', () => {
    const fail = vi.fn();
    const session = new AbortController();
    const temporary = new ApiError('store_unavailable', 'Synthetic temporary health failure', 503);
    const ended = new ApiError('unauthorized', 'Synthetic ended session', 401);
    forwardTerminalHealthFailure(undefined, session.signal, fail);
    forwardTerminalHealthFailure(temporary, session.signal, fail);
    expect(fail).not.toHaveBeenCalled();
    forwardTerminalHealthFailure(ended, session.signal, fail);
    expect(fail).toHaveBeenCalledExactlyOnceWith(ended);
    session.abort();
    forwardTerminalHealthFailure(ended, session.signal, fail);
    expect(fail).toHaveBeenCalledTimes(1);
  });
});

describe('job optional panel session ownership', () => {
  it('forwards current terminal errors, preserving local errors and abort ownership', async () => {
    const request = new AbortController();
    const project = new AbortController();
    const scope = AbortSignal.any([request.signal, project.signal]);
    const fail = vi.fn();
    const missing = new ApiError('not_found', 'missing job panel', 404);
    const denied = new ApiError('forbidden', 'access ended', 403);
    const read = vi.fn(async (_signal: AbortSignal) => { throw missing; });
    await expect(readJobPanel(scope, read, fail)).rejects.toBe(missing);
    expect(read).toHaveBeenCalledWith(scope);
    expect(fail).not.toHaveBeenCalled();
    await expect(readJobPanel(scope, async () => { throw denied; }, fail)).rejects.toBe(denied);
    expect(fail).toHaveBeenCalledExactlyOnceWith(denied);
    const stale = readJobPanel(scope, async () => {
      project.abort();
      throw denied;
    }, fail);
    await expect(stale).rejects.toBe(denied);
    expect(fail).toHaveBeenCalledTimes(1);
  });
});

describe('captured comparison refusal presentation', () => {
  it('explains the repository binding refusal without suggesting a refresh', () => {
    const html = renderToStaticMarkup(<CapturedComparisonRefusal code="review_held" />);
    expect(html).toContain('role="alert"');
    expect(html).toContain('project repository no longer matches this captured comparison');
    expect(html).toContain('administrator to verify the repository binding');
    expect(html).not.toMatch(/refresh|sufficient|merge.ready|PRIVATE_|<script>/iu);
  });
  it('explains a retained-history capacity refusal without suggesting a refresh', () => {
    const html = renderToStaticMarkup(<CapturedComparisonRefusal code="review_capacity" />);
    expect(html).toContain('role="alert"');
    expect(html).toContain('supported review-history capacity');
    expect(html).toContain('operator to address the retained history limit');
    expect(html).not.toMatch(/refresh|sufficient|merge.ready|PRIVATE_|<script>/iu);
  });
});


const assessmentContext = vi.hoisted(() => ({
  data: {} as Record<string, unknown>,
  error: null as unknown,
  readState: vi.fn(),
  diagnostic: vi.fn(),
  query: vi.fn(),
}));
vi.mock('@tanstack/react-query', async importOriginal => ({ ...await importOriginal<object>(), useQuery: (options: unknown) => {
  assessmentContext.query(options);
  return { data: assessmentContext.data, isPending: false, error: assessmentContext.error };
} }));
vi.mock('./workspace', async importOriginal => ({ ...await importOriginal<object>(), useWorkspace: () => ({ session: { api: { hostedAttemptDiagnostic: assessmentContext.diagnostic }, controller: new AbortController() }, key: ['test'] }), ReadState: ({ children, error }: { children: React.ReactNode; error?: unknown }) => {
  assessmentContext.readState(error);
  return <>{children}</>;
} }));
describe('carried captured assessment presentation', () => {
  it.each([false, true])('shows carried holds and configured round completion %s', complete => {
    assessmentContext.data = { state: 'held', source_obligations_pending: 2, incoming_routes_pending: 1, policy_revision: 1, anchor: { pull_number: 7 }, channels: [{ channel: 'hosted', covered: true, pending: false, rounds_configured: true, rounds_complete: complete }] };
    const html = renderToStaticMarkup(<CapturedComparisonResult evidenceId="test" />);
    expect(html).toContain('2 carried source obligation(s) remain pending.');
    expect(html).toContain('1 incoming routed finding obligation(s) remain pending.');
    expect(html).toContain(`<dt>Required rounds complete</dt><dd>${complete ? 'Yes' : 'No'}</dd>`);
  });
  it('preserves unconfigured status alongside carried obligations', () => {
    assessmentContext.data = { state: 'unconfigured', source_obligations_pending: 1, policy_revision: 0, anchor: { pull_number: 7 }, channels: [] };
    const html = renderToStaticMarkup(<CapturedComparisonResult evidenceId="test" />);
    expect(html).toContain('Project review requirements are unconfigured.');
    expect(html).toContain('1 carried source obligation(s) remain pending.');
    expect(html).not.toContain('Required rounds complete');
  });
});

describe('saved inbox worker restoration', () => {
  it('uses the exact worker detail and preserves a retired historical selection', async () => {
    const retired = { id: 'worker_one', project_id: 'project_one', name: 'Archive', retired: true };
    const worker = vi.fn().mockResolvedValue(retired);
    const signal = new AbortController().signal;
    await expect(restoredWorker({ worker }, retired.id, signal)).resolves.toEqual(retired);
    expect(worker).toHaveBeenCalledExactlyOnceWith(retired.id, signal);
  });

  it('clears only a missing worker and preserves other failures', async () => {
    const worker = vi.fn().mockRejectedValueOnce(new ApiError('not_found', 'Missing', 404))
      .mockRejectedValueOnce(new ApiError('forbidden', 'Forbidden', 403))
      .mockRejectedValueOnce(new ApiError('invalid_response', 'Invalid'));
    const signal = new AbortController().signal;
    await expect(restoredWorker({ worker }, 'worker_one', signal)).resolves.toBeNull();
    await expect(restoredWorker({ worker }, 'worker_one', signal)).rejects.toMatchObject({ code: 'forbidden' });
    await expect(restoredWorker({ worker }, 'worker_one', signal)).rejects.toMatchObject({ code: 'invalid_response' });
  });
});

describe('job owner attribution', () => {
  it('keeps stored non-selectable owners readable without a broken worker link', () => {
    const opaque = 'retained-worker-'.padEnd(3400, 'x');
    expect(renderToStaticMarkup(<JobOwnerAttribution home="/projects/project_one" workerId={opaque} />)).toBe(opaque);
    expect(renderToStaticMarkup(<JobOwnerAttribution home="/projects/project_one" workerId="" />)).toBe('Unassigned');

    const linked = renderToStaticMarkup(<MemoryRouter><JobOwnerAttribution home="/projects/project_one" workerId="worker_one" /></MemoryRouter>);
    expect(linked).toContain('href="/projects/project_one/workers/worker_one"');
  });
});

describe('project choice labels', () => {
  const projects = [
    { id: 'project_one', handle: 'one', name: 'Shared project' },
    { id: 'project_two', handle: 'two', name: 'Shared project' },
    { id: 'project_three', handle: 'three', name: 'Other project' },
  ];
  it('uses familiar names and adds a handle only for shared names', () => {
    expect(projectOptionLabels(projects)).toEqual(['Shared project (one)', 'Shared project (two)', 'Other project']);
  });
  it('distinguishes names that look the same after native whitespace normalization', () => {
    expect(projectOptionLabels([projects[0]!, { ...projects[1]!, name: ' Shared\t  project\n' }, projects[2]!])).toEqual([
      'Shared project (one)', 'Shared project (two)', 'Other project',
    ]);
  });
  it.each([' \t ', '\u00a0', '\u2003'])('uses the handle for whitespace-only display names (%j) before detecting collisions', (name) => {
    expect(projectOptionLabels([{ ...projects[0]!, name }, { ...projects[1]!, name: 'one' }, projects[2]!])).toEqual([
      'one (one)', 'one (two)', 'Other project',
    ]);
  });
  it('keeps every rendered choice distinct if a name looks like a generated label', () => {
    expect(projectOptionLabels([...projects.slice(0, 2), { ...projects[2]!, name: 'Shared project (one)' }])).toEqual([
      'project_one: Shared project', 'project_two: Shared project', 'project_three: Shared project (one)',
    ]);
  });
});


describe('workspace health status', () => {
  const empty = { visible: true, operations_home_project_id: 'project_home', operators_configured: true, issues: [] };
  it('indicates an unavailable initial read rather than implying good health', () => {
    const html = renderToStaticMarkup(<WorkspaceHealthStatus projectID="project_home" list={undefined} failed />);
    expect(html).toContain('role="status"');
    expect(html).toContain('Instance health is temporarily unavailable.');
    expect(html).not.toContain('health-banner');
  });

  it('marks a retained status as stale and preserves the known incident', () => {
    const issue = {
      id: 'health_issue_fixture',
      kind: 'restore_proof', severity: 'critical' as const, state: 'open' as const,
      first_seen_at: '2026-12-12T08:00:00Z', last_seen_at: '2026-12-12T08:00:00Z',
      occurrences: 1, reminders: 0, detail: 'Restore proof failed.',
    };
    const list = { ...empty, issues: [issue] };
    const html = renderToStaticMarkup(<WorkspaceHealthStatus projectID="project_home" list={list} failed />);
    expect(html).toContain('Showing the last known status.');
    expect(html).toContain('1 instance health issue is open');
    expect(html).toContain('Restore proof failed.');
    const refused = renderToStaticMarkup(<WorkspaceHealthStatus projectID="project_home" list={list} failed accessEnded />);
    expect(refused).toContain('Instance health access ended.');
    expect(refused).not.toContain('Restore proof failed.');
    const other = renderToStaticMarkup(<WorkspaceHealthStatus projectID="project_other" list={list} failed />);
    expect(other).toBe('<p class="health-announcement" role="status" aria-live="polite" aria-atomic="true"></p>');
  });

  it('keeps a polite region mounted for a successful poll that introduces an issue', () => {
    const pending = renderToStaticMarkup(<WorkspaceHealthStatus projectID="project_home" list={empty} failed={false} />);
    const incoming = renderToStaticMarkup(<WorkspaceHealthStatus projectID="project_home"
      list={{ ...empty, open_count: 1, open_critical_count: 1 }} failed={false} />);
    const region = '<p class="health-announcement" role="status" aria-live="polite" aria-atomic="true">';
    expect(pending).toBe(region + '</p>');
    expect(incoming).toContain(region + '1 instance health issue is open (critical)</p>');
    expect(incoming).toContain('<details');
    expect(incoming).not.toContain('temporarily unavailable');
  });
});

describe('retained Hosted attempt diagnostics', () => {
  const head = 'a'.repeat(40);
  const attemptId = `review_attempt_${'1'.repeat(32)}`;
  const attempt = {
    source: 'native-executor', source_attempt_id: attemptId, channel: 'hosted', head_sha: head,
    state: 'cancelled', started_at: '', finished_at: '', duration_seconds: null,
    source_run_id: '', trigger_id: '', provider_review_id: '',
  } as const;
  it.each([false, true])('routes terminal diagnostic errors through ReadState (%s = archived)', archived => {
    const render = () => renderToStaticMarkup(archived
      ? <ArchivedHostedAttemptControl number={192} snapshot="test" observedHead={head} attempt={attempt} selected onSelect={vi.fn()} />
      : <HostedAttemptDetails number={192} attempts={[attempt]} />);
    const ended = new ApiError('unauthorized', 'Synthetic ended session', 401);
    assessmentContext.readState.mockClear();
    try {
      assessmentContext.error = ended;
      expect(render()).not.toContain('diagnostics could not be loaded');
      expect(assessmentContext.readState).toHaveBeenCalledExactlyOnceWith(ended);

      assessmentContext.readState.mockClear();
      assessmentContext.error = new ApiError('store_unavailable', 'Synthetic store failure', 503);
      expect(render()).toContain(archived ? 'Stored Hosted diagnostics could not be loaded.' : 'Hosted diagnostics could not be loaded.');
      expect(assessmentContext.readState).not.toHaveBeenCalled();
    } finally {
      assessmentContext.error = null;
    }
  });

  it('does not query a closed diagnostic or offer control on imported and non-Hosted rows', () => {
    assessmentContext.query.mockClear();
    const props = { number: 192, snapshot: 'historical-snapshot', observedHead: head, selected: false, onSelect: vi.fn() };
    expect(renderToStaticMarkup(<ArchivedHostedAttemptControl {...props} attempt={attempt} />)).toContain('aria-expanded="false"');
    expect(renderToStaticMarkup(<ArchivedHostedAttemptControl {...props} selected attempt={{...attempt, source: 'imported'}} />)).toBe('');
    expect(renderToStaticMarkup(<ArchivedHostedAttemptControl {...props} selected attempt={{...attempt, channel: 'cli'}} />)).toBe('');
    expect(renderToStaticMarkup(<ArchivedHostedAttemptControl {...props} selected attempt={{...attempt, head_sha: ''}} />)).toBe('');
    expect(assessmentContext.query).not.toHaveBeenCalled();
  });
  it('does not offer stored diagnostics for a retained source-gate hold', () => {
    assessmentContext.query.mockClear();
    const props = { number: 192, snapshot: 'historical-snapshot', observedHead: head, selected: false, onSelect: vi.fn() };
    const held = {...attempt, state: 'held'} as const;
    expect(renderToStaticMarkup(<ArchivedHostedAttemptControl {...props} selected attempt={{...held, reason: 'source_retained_gate'}} />)).toBe('');
    expect(renderToStaticMarkup(<ArchivedHostedAttemptControl {...props} attempt={{...held, reason: 'hosted_allowance_cooldown'}} />)).toContain('Read Hosted diagnostics');
    expect(assessmentContext.query).not.toHaveBeenCalled();
  });
  it('skips source-gate holds for latest diagnostics and keeps the eligible attempt identity', () => {
    assessmentContext.query.mockClear();
    const held = {...attempt, state: 'held', reason: 'source_retained_gate'} as const;
    expect(renderToStaticMarkup(<HostedAttemptDetails number={192} attempts={[held]} />)).toBe('');
    expect(assessmentContext.query).toHaveBeenLastCalledWith(expect.objectContaining({enabled: false}));
    const eligible = {...attempt, source_attempt_id: 'review_attempt_' + '2'.repeat(32)};
    const previous = assessmentContext.data;
    assessmentContext.data = { attempt_id: eligible.source_attempt_id, pull_number: 192, head_sha: head, state: 'not_observed' };
    try {
      renderToStaticMarkup(<HostedAttemptDetails number={192} attempts={[held, eligible]} />);
    } finally {
      assessmentContext.data = previous;
    }
    expect(assessmentContext.query).toHaveBeenLastCalledWith(expect.objectContaining({
      enabled: true,
      queryKey: ['test', 'reviews', 'pull', 192, 'hosted-observation', eligible.source_attempt_id, head],
    }));
  });
  it('does not label same-head or unknown-head attempts as different', () => {
    const props = { number: 192, snapshot: 'historical-snapshot', attempt, selected: false, onSelect: vi.fn() };
    for (const observedHead of [head, '']) {
      expect(renderToStaticMarkup(<ArchivedHostedAttemptControl {...props} observedHead={observedHead} />))
        .not.toContain('Different observed head');
    }
  });
  it('loads the selected historical head and labels abandonment without assuming provider stop', async () => {
    assessmentContext.query.mockClear();
    assessmentContext.diagnostic.mockClear();
    assessmentContext.data = { attempt_id: attemptId, pull_number: 192, head_sha: head, state: 'abandoned_locally' };
    const html = renderToStaticMarkup(<ArchivedHostedAttemptControl number={192} snapshot="historical-snapshot" observedHead={'b'.repeat(40)} attempt={attempt} selected onSelect={vi.fn()} />);
    expect(html).toContain('Different observed head');
    expect(html).toContain('Abandoned locally');
    expect(html).toContain('current status is unknown');
    expect(assessmentContext.query).toHaveBeenCalledOnce();
    const [options] = assessmentContext.query.mock.calls[0];
    expect(options).toMatchObject({
      queryKey: ['test', 'reviews', 'historical-snapshot', 'pull', 192, 'archived-hosted-observation', attemptId, head],
      retry: false, refetchOnWindowFocus: false, refetchOnReconnect: false,
    });
    await options.queryFn({ signal: new AbortController().signal });
    expect(assessmentContext.diagnostic).toHaveBeenCalledExactlyOnceWith(192, attemptId, head, expect.any(AbortSignal));
  });
});

describe('review queue history entries', () => {
  it('restores independent active and finished cursors and scroll on Back/Forward and project exits', async () => {
    const session = {};
    const routes = [{path: '*'}];
    const router = createMemoryRouter(routes, {initialEntries: ['/projects/project_one/reviews']});
    try {
      const active = router.state.location.key;
      const activePage = {trail: ['', 'active-cursor'], index: 1, pinned: 'active-snapshot', scroll: 0};
      saveReviewQueuePage(session, active, activePage);
      await router.navigate('/projects/project_one/reviews?view=finished');
      const finished = router.state.location.key;
      expect(restoreReviewQueuePage(session, finished, router.state.historyAction).index).toBe(0);
      const finishedPage = {trail: ['', 'finished-cursor'], index: 1, pinned: 'finished-snapshot', scroll: 560};
      saveReviewQueuePage(session, finished, finishedPage);
      await router.navigate(-1);
      expect(restoreReviewQueuePage(session, router.state.location.key, router.state.historyAction)).toEqual(activePage);
      expect(restoreReviewQueueScroll(session, router.state.location.key, router.state.historyAction)).toEqual({cursor: 'active-cursor', offset: 0});
      expect(restoreReviewQueueScroll({}, router.state.location.key, router.state.historyAction)).toBeUndefined();
      await router.navigate(1);
      expect(restoreReviewQueuePage(session, router.state.location.key, router.state.historyAction)).toEqual(finishedPage);
      expect(restoreReviewQueueScroll(session, router.state.location.key, router.state.historyAction)).toEqual({cursor: 'finished-cursor', offset: 560});
      await router.navigate('/projects/project_one/settings');
      await router.navigate(-1);
      expect(restoreReviewQueuePage(session, router.state.location.key, router.state.historyAction)).toEqual(finishedPage);
      expect(restoreReviewQueuePage({}, finished, router.state.historyAction).index).toBe(0);
      await router.navigate('/projects/project_one/reviews?view=finished');
      expect(restoreReviewQueuePage(session, router.state.location.key, router.state.historyAction).index).toBe(0);
      expect(restoreReviewQueueScroll(session, finished, router.state.historyAction)).toBeUndefined();
    } finally {
      router.dispose();
    }
  });
});

describe('review queue scroll restoration', () => {
  function fixture(run: (view: {
    queue: HTMLElement; finish: (apply: boolean) => void; layout: {pending: boolean; scrollHeight: number};
    paint: () => void; changed: () => void; wheel: () => void;
  }) => void) {
    const layout = {pending: true, scrollHeight: 800, clientHeight: 600};
    const queue = {querySelector: () => layout.pending ? {} : null} as unknown as HTMLElement;
    const listeners = new Map<string, () => void>();
    let nextFrame = 0;
    const frames = new Map<number, FrameRequestCallback>();
    let changed: (() => void) | undefined;
    vi.stubGlobal('document', {scrollingElement: layout});
    vi.stubGlobal('MutationObserver', class {
      constructor(callback: () => void) { changed = callback; }
      observe() { /* The fixture commits layout before notifying the observer. */ }
      disconnect() { changed = undefined; }
    });
    vi.stubGlobal('window', {
      requestAnimationFrame: (callback: FrameRequestCallback) => { frames.set(++nextFrame, callback); return nextFrame; },
      cancelAnimationFrame: (id: number) => frames.delete(id),
      addEventListener: (type: string, callback: () => void) => listeners.set(type, callback),
      removeEventListener: (type: string) => listeners.delete(type),
    });
    const finish = vi.fn();
    try {
      run({
        queue, finish, layout,
        paint: () => { for (const [id, frame] of [...frames]) { frames.delete(id); frame(0); } },
        changed: () => changed?.(),
        wheel: () => listeners.get('wheel')?.(),
      });
    } finally {
      vi.unstubAllGlobals();
    }
  }

  it('arms input cancellation before the requested page arrives and preserves untouched paging resets', () => {
    fixture(view => {
      const cleanup = scheduleReviewQueueScroll(null, 0, view.finish, false);
      view.paint();
      expect(view.finish).not.toHaveBeenCalled();
      view.wheel();
      expect(view.finish).toHaveBeenCalledExactlyOnceWith(false);
      cleanup();
    });
    fixture(view => {
      const cleanup = scheduleReviewQueueScroll(null, 0, view.finish, false);
      view.paint();
      expect(view.finish).not.toHaveBeenCalled();
      cleanup(); // Matching page committed; rearm the still-pending reset.
      scheduleReviewQueueScroll(view.queue, 0, view.finish, true);
      view.paint();
      expect(view.finish).toHaveBeenCalledExactlyOnceWith(true);
    });
  });

  it('does not record a clamped offset while uncached rounds are still loading', () => fixture(view => {
    scheduleReviewQueueScroll(view.queue, 900, view.finish);
    view.paint();
    expect(view.finish).not.toHaveBeenCalled();
    view.layout.scrollHeight = 1200; // An earlier lane rendered, but 900 still cannot fit.
    view.changed();
    view.paint();
    expect(view.finish).not.toHaveBeenCalled();
    view.layout.scrollHeight = 1800;
    view.layout.pending = false;
    view.changed();
    view.paint();
    expect(view.finish).toHaveBeenCalledExactlyOnceWith(true);
  }));

  it('restores cached and settled-short pages once, but never moves after user scrolling', () => {
    fixture(view => {
      view.layout.pending = false;
      view.layout.scrollHeight = 1800;
      scheduleReviewQueueScroll(view.queue, 900, view.finish);
      view.paint();
      expect(view.finish).toHaveBeenCalledExactlyOnceWith(true);
    });
    fixture(view => {
      scheduleReviewQueueScroll(view.queue, 900, view.finish);
      view.paint();
      view.layout.pending = false; // A settled error/no-round result may stay short.
      view.changed();
      view.paint();
      expect(view.finish).toHaveBeenCalledExactlyOnceWith(true);
    });
    fixture(view => {
      scheduleReviewQueueScroll(view.queue, 900, view.finish);
      view.paint();
      view.wheel();
      view.layout.scrollHeight = 1800;
      view.changed();
      view.paint();
      expect(view.finish).toHaveBeenCalledExactlyOnceWith(false);
    });
  });
});

it.each([false, true])('keeps reload parked until document-owned session cleanup settles (failure=%s)', async (fails) => {
  const root = { visibilityState: 'visible', querySelector: () => null, activeElement: null } as unknown as Document;
  const target = new EventTarget();
  const safety = vi.fn();
  target.addEventListener('firecontroller:browser-update-safety', safety);
  vi.stubGlobal('window', target);
  let finish!: () => void;
  let fail!: (reason: Error) => void;
  const logout = new Promise<void>((resolve, reject) => {
    finish = resolve;
    fail = reject;
  });
  try {
    expect(browserUpdateSafe(root)).toBe(true);
    const settled = withBrowserSessionCleanupGuard(async () => {
      expect(browserUpdateSafe(root)).toBe(false);
      await logout;
    });
    expect(browserUpdateSafe(root)).toBe(false);
    expect(safety).not.toHaveBeenCalled();
    if (fails) {
      const failure = new Error('inert sign-out failure');
      const rejected = expect(settled).rejects.toBe(failure);
      fail(failure);
      await rejected;
    } else {
      finish();
      await settled;
    }
    expect(browserUpdateSafe(root)).toBe(true);
    expect(safety).toHaveBeenCalledOnce();
  } finally {
    vi.unstubAllGlobals();
  }
});

it('keeps reload parked when canceled-switch and connection-clear cleanup overlap', async () => {
  const root = { visibilityState: 'visible', querySelector: () => null, activeElement: null } as unknown as Document;
  const target = new EventTarget();
  const observedSafety: boolean[] = [];
  target.addEventListener('firecontroller:browser-update-safety', () => {
    observedSafety.push(browserUpdateSafe(root));
  });
  vi.stubGlobal('window', target);
  let finishSwitch!: () => void;
  let finishClear!: () => void;
  const switchCleanup = new Promise<void>(resolve => { finishSwitch = resolve; });
  const clearCleanup = new Promise<void>(resolve => { finishClear = resolve; });
  const canceledSwitch = withBrowserSessionCleanupGuard(() => switchCleanup);
  const clearedConnection = withBrowserSessionCleanupGuard(() => clearCleanup);
  try {
    expect(browserUpdateSafe(root)).toBe(false);
    finishSwitch();
    await canceledSwitch;
    expect(browserUpdateSafe(root)).toBe(false);
    expect(observedSafety).toEqual([false]);

    finishClear();
    await clearedConnection;
    expect(browserUpdateSafe(root)).toBe(true);
    expect(observedSafety).toEqual([false, true]);
  } finally {
    finishSwitch();
    finishClear();
    await Promise.all([canceledSwitch, clearedConnection]);
    vi.unstubAllGlobals();
  }
});
