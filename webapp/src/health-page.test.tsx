import {
  environmentManager,
  focusManager,
  QueryClient,
  QueryClientProvider,
  QueryObserver,
} from '@tanstack/react-query';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter, Route, Routes } from 'react-router';
import { describe, expect, it, vi } from 'vitest';
import { ApiError, type HealthIssue, type HealthIssueList } from './api';
import { BrowserActionMemory } from './browser-actions';
import { healthQueryKey } from './health-banner';
import {
  applyConfirmedHealthResolution,
  backupHealthQueryOptions,
  healthDetailDisappearanceRefresh,
  HealthPage,
} from './health-page';
import { WorkspaceContext, type Session } from './workspace';

const open: HealthIssue = {
  id: 'health_issue_0123456789abcdef0123456789abcdef',
  kind: 'restore_proof',
  severity: 'critical',
  state: 'open',
  first_seen_at: '2026-12-12T08:00:00Z',
  last_seen_at: '2026-12-12T09:00:00Z',
  occurrences: 3,
  reminders: 1,
  notified_at: '2026-12-12T08:01:00Z',
  last_push_at: '2026-12-12T08:02:00Z',
  detail: 'The last restore proof failed.',
};
const resolved: HealthIssue = {
  ...open,
  id: 'health_issue_abcdef0123456789abcdef0123456789',
  kind: 'backup_offsite',
  subject: 'report f81f9c6f3fac5f93',
  detail: 'Backblaze: State failed.',
  severity: 'warning',
  state: 'resolved',
  resolved_at: '2026-12-12T10:00:00Z',
  resolution_note: 'The next upload finished.',
};

function render(
  path: string,
  writes = true,
  issues = [open, resolved],
  project = 'project_home',
  history?: { issues: HealthIssue[]; error?: Error },
  exactOpen = open,
  failures?: { banner?: ApiError; exact?: ApiError },
  stuckWork?: HealthIssueList['stuck_work'],
) {
  const client = new QueryClient();
  const session = {
    api: { browserCapabilities: { allow_writes: writes } },
    project: { id: project },
    worker: { id: 'worker_operator' },
    actions: new BrowserActionMemory(),
  } as unknown as Session;
  const home = `/projects/${project}`;
  const key = healthQueryKey(session);
  const list: HealthIssueList = {
    visible: true,
    operations_home_project_id: 'project_home',
    operators_configured: true,
    issues: [...issues],
    stuck_work: stuckWork,
  };
  client.setQueryData([...key, 'banner'], { ...list, issues: issues.filter((issue) => issue.state === 'open') });
  client.setQueryData([...key, 'backups'], {
    version: 1,
    checked_at: '2026-12-12T10:00:00Z',
    local: { state: 'healthy', last_success_at: '2026-12-12T09:00:00Z' },
    offsite: [],
    restore: { state: 'unknown' },
  });
  const recentKey = [...key, 'recent'];
  client.setQueryData(recentKey, { ...list, issues: history?.issues ?? list.issues });
  if (history?.error) {
    client.getQueryCache().find({ queryKey: recentKey })?.setState({ error: history.error, status: 'error' });
  }
  client.setQueryData([...key, 'issue', resolved.id], resolved);
  client.setQueryData([...key, 'issue', open.id], exactOpen);
  if (failures?.banner) {
    client
      .getQueryCache()
      .find({ queryKey: [...key, 'banner'] })
      ?.setState({ error: failures.banner, status: 'error' });
  }
  if (failures?.exact) {
    client
      .getQueryCache()
      .find({ queryKey: [...key, 'issue', open.id] })
      ?.setState({ error: failures.exact, status: 'error' });
  }
  try {
    return renderToStaticMarkup(
      <QueryClientProvider client={client}>
        <WorkspaceContext.Provider value={{ session, key, home, ready: true, fail: vi.fn(), selectWorker: vi.fn() }}>
          <MemoryRouter initialEntries={[`${home}/health${path}`]}>
            <Routes>
              <Route path="/projects/:projectId/health/:issueId?" element={<HealthPage />} />
            </Routes>
          </MemoryRouter>
        </WorkspaceContext.Provider>
      </QueryClientProvider>,
    );
  } finally {
    client.clear();
  }
}

function exactReviewProjection(
  detectorID: string,
  ...relatedIDs: string[]
): NonNullable<HealthIssueList['stuck_work']> {
  return [
    {
      kind: 'stuck_review_operation',
      project_id: 'project_home',
      project_name: 'Home',
      pull_number: 42,
      since: open.first_seen_at,
      reminders: 0,
      detail: 'Review wait',
      channel: 'hosted',
      operation_id: 'review_operation_' + 'a'.repeat(32),
      issue_id: detectorID,
      related_issue_ids: relatedIDs,
    },
  ];
}

describe('confirmed Health resolution cache', () => {
  const project = 'project_home';
  const other = { ...open, id: 'health_issue_abcdefabcdefabcdefabcdefabcdefab', severity: 'warning' as const };
  const receipt = {
    ...open,
    state: 'resolved' as const,
    resolved_at: resolved.resolved_at,
    resolution_note: 'Confirmed.',
  };
  const list: HealthIssueList = {
    visible: true,
    operations_home_project_id: project,
    operators_configured: true,
    open_count: 4,
    open_critical_count: 2,
    issues: [open, other],
  };

  it('removes the exact banner row and updates aggregate counts without discarding unseen issues', () => {
    const next = applyConfirmedHealthResolution(list, project, receipt, true);
    expect(next).toMatchObject({ issues: [other], open_count: 3, open_critical_count: 1 });
    expect(applyConfirmedHealthResolution(next, project, receipt, true)).toBe(next);
    expect(list.issues).toEqual([open, other]);
  });

  it('removes only the resolved exact projection key, even outside the loaded rows', () => {
    const current = { ...list, issues: [other], stuck_work: exactReviewProjection(other.id, open.id, 'remaining') };
    const next = applyConfirmedHealthResolution(current, project, receipt, true);
    expect(next).toMatchObject({
      issues: [other],
      open_count: 4,
      open_critical_count: 2,
      stuck_work: [{ issue_id: other.id, related_issue_ids: ['remaining'] }],
    });
    expect(applyConfirmedHealthResolution(next, project, receipt, true)).toBe(next);
    expect(applyConfirmedHealthResolution(current, project, { ...receipt, id: other.id }, true)?.stuck_work).toEqual(
      [],
    );
  });

  it('debits a projected primary once, retaining valid aggregate bounds', () => {
    const projected = { ...list, issues: [other], stuck_work: exactReviewProjection(open.id) };
    const next = applyConfirmedHealthResolution(projected, project, receipt, true);
    expect(next).toMatchObject({ issues: [other], stuck_work: [], open_count: 3, open_critical_count: 2 });
    expect(applyConfirmedHealthResolution(next, project, receipt, true)).toBe(next);
    for (const count of [0, 1]) {
      const bounded = { ...projected, issues: [], open_count: count, open_critical_count: count };
      expect(applyConfirmedHealthResolution(bounded, project, receipt, true)).toMatchObject({
        open_count: 0,
        open_critical_count: 0,
      });
    }
    expect(applyConfirmedHealthResolution({ ...projected, issues: [receipt] }, project, receipt, false)).toMatchObject({
      open_count: 4,
      open_critical_count: 2,
      stuck_work: [],
    });
  });

  it('keeps the terminal receipt and freshest delivery details in the recent list', () => {
    const current = { ...list, issues: [{ ...open, reminders: 3 }, other] };
    const next = applyConfirmedHealthResolution(current, project, receipt, false);
    expect(next).toMatchObject({
      issues: [{ ...receipt, reminders: 3 }, other],
      open_count: 3,
      open_critical_count: 1,
    });
    expect(applyConfirmedHealthResolution(next, project, receipt, false)).toEqual(next);
    expect(applyConfirmedHealthResolution(list, 'different_project', receipt, false)).toBe(list);
  });
});

describe('Health page', () => {
  it('keeps a history-only open review visible without duplicating a displayed review', () => {
    const displayed: HealthIssue = {
      ...open,
      kind: 'stuck_review_operation',
      detail: 'Already displayed in Stuck Work',
    };
    const omitted: HealthIssue = {
      ...displayed,
      id: 'health_issue_' + 'e'.repeat(32),
      detail: 'Outside the banner snapshot',
    };
    const projected: HealthIssue = {
      ...displayed,
      id: 'health_issue_' + 'f'.repeat(32),
      severity: 'warning',
      detail: 'Represented by the banner projection only',
    };
    const html = render(
      '?status=all',
      false,
      [displayed],
      'project_home',
      { issues: [omitted, projected] },
      displayed,
      undefined,
      exactReviewProjection(projected.id),
    );
    expect(html).toContain(omitted.detail);
    expect(html).not.toContain(displayed.detail);
    expect(html).not.toContain(projected.detail);
  });

  it('keeps an open critical history row when a projection has no matching critical banner issue', () => {
    const critical: HealthIssue = {
      ...open,
      kind: 'stuck_review_operation',
      detail: 'Critical outside the banner page',
    };
    const history = { issues: [critical] };
    const projection = exactReviewProjection(critical.id);
    const renderWithProjection = (route: string, banner: HealthIssue[]) =>
      render(route, false, banner, 'project_home', history, critical, undefined, projection);

    const all = renderWithProjection('?status=all', []);
    expect(all).toContain('badge status-blocked">Critical');
    expect(all.split(critical.detail)).toHaveLength(2);
    expect(renderWithProjection('?status=all', [critical])).not.toContain(critical.detail);
    expect(renderWithProjection('?status=resolved', [])).not.toContain(critical.detail);
    expect(renderWithProjection('', [])).not.toContain(critical.detail);
  });

  it('shows independent reports and resolved history, without duplicating the exact active report', () => {
    const related: HealthIssue = { ...open, kind: 'controller_fault', detail: 'Exact linked report' };
    const unrelated: HealthIssue = { ...related, id: 'health_issue_' + 'd'.repeat(32), detail: 'Independent report' };
    const closed: HealthIssue = { ...resolved, kind: 'controller_fault', detail: 'History remains visible' };
    const active = exactReviewProjection('detector', related.id, closed.id);
    const all = render(
      '?status=all',
      false,
      [related, unrelated, closed],
      'project_home',
      undefined,
      related,
      undefined,
      active,
    );
    expect(all).not.toContain(related.detail);
    expect(all).toContain(unrelated.detail);
    expect(all).toContain(closed.detail);
    const detail = render(`/${related.id}`, false, [related], 'project_home', undefined, related, undefined, active);
    expect(detail).toContain(related.detail);
    const settled = render('', false, [related], 'project_home', undefined, related);
    expect(settled).toContain(related.detail);
  });

  it('shows one newer critical observation until the grouped banner catches up', () => {
    const warning: HealthIssue = { ...open, kind: 'controller_fault', severity: 'warning' };
    const critical: HealthIssue = {
      ...warning,
      severity: 'critical',
      occurrences: warning.occurrences + 1,
      detail: 'New grouped critical observation.',
    };
    const projection = exactReviewProjection('detector', warning.id);
    const renderGrouped = (banner: HealthIssue, history: HealthIssue) =>
      render('', false, [banner], 'project_home', { issues: [history] }, banner, undefined, projection);

    const escalated = renderGrouped(warning, critical);
    expect(escalated).toContain('badge status-blocked">Critical');
    expect(escalated.split(critical.detail)).toHaveLength(2);
    expect(renderGrouped({ ...warning, occurrences: critical.occurrences + 1 }, critical)).not.toContain(
      critical.detail,
    );
    expect(renderGrouped(critical, critical)).not.toContain(critical.detail);
  });

  it('shows retained backup health only on the authorized Health list', () => {
    expect(render('')).toContain('Snapshot time of last successful local backup');
    const timeZone = 'Pacific/Auckland';
    vi.stubEnv('TZ', timeZone);
    try {
      const title = new Date('2026-12-12T10:00:00Z').toLocaleString(undefined, { timeZone });
      expect(render('')).toContain(`Last checked <time dateTime="2026-12-12T10:00:00Z" title="${title}">`);
    } finally {
      vi.unstubAllEnvs();
    }
    expect(render('')).toContain('Last verified restore</strong> Not recorded');
    expect(render('', true, [open], 'project_other')).not.toContain('Backup health');
    expect(render('/' + open.id)).not.toContain('Backup health');
    expect(
      render('', true, [open], 'project_home', undefined, open, {
        banner: new ApiError('storage_unavailable', 'Unavailable'),
      }),
    ).not.toContain('Backup health');
  });

  it.each([
    ['', true, false],
    ['?status=all', true, true],
    ['?status=resolved', false, true],
    ['?status=unknown', true, false],
  ])('filters issue states from the URL (%s)', (path, showOpen, showResolved) => {
    const html = render(path);
    expect(html.includes('Restore proof')).toBe(showOpen);
    expect(html.includes('Backblaze: State failed.')).toBe(showResolved);
    expect(html).not.toContain('f81f9c6f3fac5f93');
    expect(html).not.toContain('restore_proof');
    expect(html).not.toContain('backup_offsite');
  });

  it('ignores retained history rows and errors when viewing open issues', () => {
    const history = { issues: [open], error: new Error('History unavailable') };
    expect(render('', true, [resolved], 'project_home', history)).toContain('Nothing here yet.');
    expect(render('', true, [open], 'project_home', history)).toContain('The last restore proof failed.');
  });

  it('filters a known resolved banner row from Open without importing other history rows', () => {
    const settled = { ...open, state: 'resolved' as const, resolved_at: resolved.resolved_at };
    const other = { ...open, id: 'health_issue_other_open', detail: 'Still open.' };
    const historyOnly = { ...resolved, state: 'open' as const, detail: 'History-only open issue.' };
    const history = { issues: [settled, historyOnly], error: new Error('History refresh unavailable') };
    const html = render('', true, [open, other], 'project_home', history);

    expect(html).toContain('Still open.');
    expect(html).not.toContain('The last restore proof failed.');
    expect(html).not.toContain('History-only open issue.');
    expect(html).not.toContain('This information could not be loaded.');
  });

  it('reconciles a newer matching open history observation in Open and detail', () => {
    const warning = { ...open, severity: 'warning' as const, detail: 'Earlier warning.' };
    const critical = { ...open, last_seen_at: '2026-12-12T09:01:00Z', detail: 'Later critical observation.' };
    const historyOnly = { ...resolved, state: 'open' as const, detail: 'History-only incident.' };
    const history = { issues: [critical, historyOnly] };

    for (const route of ['', `/${open.id}`]) {
      const html = render(route, false, [warning], 'project_home', history, warning);
      expect(html).toContain('badge status-blocked">Critical');
      expect(html).toContain(critical.detail);
      expect(html).not.toContain(warning.detail);
      expect(html).not.toContain(historyOnly.detail);
    }

    const settled = { ...warning, state: 'resolved' as const, resolution_note: 'Confirmed resolution.' };
    const detail = render(`/${open.id}`, false, [warning], 'project_home', history, settled);
    expect(detail).toContain('badge status-completed">Resolved');
    expect(detail).toContain('Confirmed resolution.');
    expect(detail).not.toContain(critical.detail);
  });

  it('shows the status, times and detail link in the list', () => {
    const html = render('?status=all', false);
    expect(html).toContain('badge status-blocked">Critical');
    expect(html).toContain('Operator told <time');
    expect(html).toContain('Phone push <time');
    expect(html).toContain('1 reminder');
    expect(html).toContain(`href="/projects/project_home/health/${open.id}?status=all"`);
    expect(html).not.toContain('Resolve issue');
  });

  it('keeps an escalated banner observation over cached warning history', () => {
    const warning = { ...open, severity: 'warning' as const, detail: 'Older warning' };
    const html = render('?status=all', false, [open], 'project_home', { issues: [warning] });
    expect(html).toContain('badge status-blocked">Critical');
    expect(html).toContain(open.detail);
    expect(html).not.toContain(warning.detail);
  });

  it('keeps the latest occurrence when the server clock moves backward', () => {
    const later = {
      ...open,
      last_seen_at: '2026-12-12T08:59:00Z',
      occurrences: open.occurrences + 1,
      detail: 'The later restore proof failed.',
    };
    const history = { issues: [later] };
    for (const route of ['', `/${open.id}`]) {
      const html = render(route, false, [open], 'project_home', history, open);
      expect(html).toContain(later.detail);
      expect(html).not.toContain(open.detail);
    }
  });

  it('keeps independent delivery facts from equal banner and history observations', () => {
    const history = { ...open, notified_at: undefined, last_push_at: undefined, reminders: 2 };
    const html = render('?status=all', false, [open], 'project_home', { issues: [history] });
    expect(html).toContain('Operator told <time');
    expect(html).toContain('Phone push <time');
    expect(html).toContain('2 reminders');
  });

  it('uses the newer banner severity for the open detail without waiting for another detail request', () => {
    const older = { ...open, severity: 'warning' as const, detail: 'Earlier warning' };
    const html = render(`/${open.id}`, false, [open], 'project_home', undefined, older);
    expect(html).toContain('badge status-blocked">Critical');
    expect(html).toContain(open.detail);
    expect(html).not.toContain(older.detail);
  });

  it('keeps a resolved history observation when opening a detail still cached as open', () => {
    const settled = {
      ...open,
      state: 'resolved' as const,
      resolved_at: resolved.resolved_at,
      resolution_note: 'Resolved in history.',
    };
    const history = { issues: [settled] };
    const html = render(`/${open.id}?status=resolved`, true, [open], 'project_home', history);
    expect(html).toContain('badge status-completed">Resolved');
    expect(html).toContain('Resolved in history.');
    expect(html).not.toContain('Resolve issue');

    const otherHistory = { issues: [resolved] };
    const other = render(`/${open.id}?status=all`, true, [open], 'project_home', otherHistory);
    expect(other).toContain('badge status-blocked">Critical');
    expect(other).toContain('Resolve issue');
  });

  it('uses a later history observation and never restores a resolved issue to open', () => {
    const later = {
      ...open,
      severity: 'warning' as const,
      last_seen_at: '2026-12-12T09:01:00Z',
      occurrences: open.occurrences + 1,
      detail: 'Later warning',
    };
    const history = { issues: [later] };
    const html = render('?status=all', false, [open], 'project_home', history);
    expect(html).toContain('badge status-active">Open');
    expect(html).toContain(later.detail);
    expect(html).not.toContain(open.detail);

    const settled = { ...resolved, id: open.id };
    const resolvedHtml = render('?status=all', false, [open], 'project_home', { issues: [settled] });
    expect(resolvedHtml).toContain('badge status-completed">Resolved');
    expect(resolvedHtml).not.toContain(open.detail);
  });

  it('offers a copyable handoff and gates the resolve control on write access', () => {
    const href = `/${open.id}`;
    expect(render(href)).toContain(`FireController health issue ${open.id}: Restore proof (critical), open.`);
    expect(render(href)).toContain('Resolve issue');
    expect(render(href, false)).not.toContain('Resolve issue');
  });

  it('opens the selected issue with its resolution and a link back to its filter', () => {
    const html = render(`/${resolved.id}?status=resolved`);
    expect(html).toContain('href="/projects/project_home/health?status=resolved"');
    expect(html).toContain('<strong>Resolved</strong> <time');
    expect(html).toContain('The next upload finished.');
    expect(html).not.toContain('Restore proof');
  });

  it('keeps the resolve form mounted after temporary banner and detail refresh failures', () => {
    const unavailable = new ApiError('store_unavailable', 'PRIVATE_BACKEND_DETAIL', 503);
    const path = `/${open.id}`;
    const html = render(path, true, [open], 'project_home', undefined, open, { banner: unavailable });
    expect(html).toContain('Resolve issue');
    expect(html).not.toContain('PRIVATE_BACKEND_DETAIL');

    const detail = render(path, true, [open], 'project_home', undefined, open, { exact: unavailable });
    expect(detail).toContain('Resolve issue');
    expect(detail).toContain('Showing the last known details.');
    expect(detail).not.toContain('PRIVATE_BACKEND_DETAIL');
  });

  it.each([401, 403])('does not display retained details when access ends (%s)', (status) => {
    const refused = new ApiError('forbidden', 'PRIVATE_BACKEND_DETAIL', status);
    for (const failed of [{ banner: refused }, { exact: refused }]) {
      const html = render(`/${open.id}`, true, [open], 'project_home', undefined, open, failed);
      expect(html).toContain('Access ended.');
      expect(html).not.toContain('Resolve issue');
      expect(html).not.toContain(open.detail);
      expect(html).not.toContain('PRIVATE_BACKEND_DETAIL');
    }
  });

  it('shows an empty state and keeps the page scoped to the operations home project', () => {
    expect(render('', true, [resolved])).toContain('Nothing here yet.');
    const foreignProject = render('?status=all', true, [open], 'project_other');
    expect(foreignProject).toContain('Health issues are unavailable in this project.');
    expect(foreignProject).not.toContain('The last restore proof failed.');
  });
});

describe('Health detail disappearance refresh', () => {
  it('retries a temporary exact failure only after a later successful banner read', () => {
    const refresh = healthDetailDisappearanceRefresh();
    expect(refresh.observe(1, true, true)).toBeUndefined();
    const first = refresh.observe(2, false, true)!;
    expect(first).toBeDefined();
    refresh.finish(first, true);
    expect(refresh.observe(undefined, false, false)).toBeUndefined();
    expect(refresh.observe(2, false, false)).toBeUndefined();
    const retry = refresh.observe(3, false, false)!;
    expect(retry).toBeDefined();
    expect(refresh.observe(3, false, false)).toBeUndefined();
    refresh.finish(retry, false);
    expect(refresh.observe(4, false, true)).toBeUndefined();
  });

  it('checks an omitted cached open issue once per new successful banner', () => {
    const refresh = healthDetailDisappearanceRefresh();
    expect(refresh.observe(undefined, false, true, true)).toBeUndefined();
    const read = refresh.observe(1, false, true, true);
    expect(read).toBeDefined();
    expect(refresh.observe(1, false, true, true)).toBeUndefined();
    refresh.finish(read!, false);
    expect(refresh.observe(2, false, true, true)).toBeDefined();
  });

  it('confirms an issue discovered by the initial exact read on later banner revisions only', () => {
    const refresh = healthDetailDisappearanceRefresh();
    expect(refresh.observe(1, false, false, false, true)).toBeUndefined();
    // The initial read found an open issue, but this is not a new banner.
    expect(refresh.observe(1, false, true, true)).toBeUndefined();
    const read = refresh.observe(2, false, true, true);
    expect(read).toBeDefined();
    expect(refresh.observe(2, false, true, true, true)).toBeUndefined();
    refresh.finish(read!, false);
    expect(refresh.observe(2, false, true, true)).toBeUndefined();
    const next = refresh.observe(3, false, true, true);
    expect(next).toBeDefined();
    refresh.finish(next!, false);
    expect(refresh.observe(3, false, true, false, false, true)).toBeUndefined();
    expect(refresh.observe(4, false, true, false, false, true)).toBeUndefined();
  });

  it('waits for an existing read before confirming the first disappearance', () => {
    const refresh = healthDetailDisappearanceRefresh();
    refresh.observe(1, true, true, true, true);
    expect(refresh.observe(2, false, true, true, true)).toBeUndefined();
    const followUp = refresh.observe(2, false, true, true, false);
    expect(followUp).toBeDefined();
    refresh.finish(followUp!, false);
    expect(refresh.observe(2, false, true, true)).toBeUndefined();
    const next = refresh.observe(3, false, true, true);
    expect(next).toBeDefined();
    refresh.finish(next!, false);
    expect(refresh.observe(4, false, true, false, false, true)).toBeUndefined();
    expect(refresh.observe(5, false, true, false, false, true)).toBeUndefined();
  });

  it('keeps a new disappearance queued when an earlier confirmation succeeds', () => {
    const refresh = healthDetailDisappearanceRefresh();
    refresh.observe(1, true, true);
    const earlier = refresh.observe(2, false, true)!;
    refresh.observe(3, true, true, true, true);
    expect(refresh.observe(4, false, true, true, true)).toBeUndefined();
    expect(refresh.finish(earlier, false)).toBe(true);
    const followUp = refresh.observe(4, false, true, true, false);
    expect(followUp).toBeDefined();
    refresh.finish(followUp!, false);
    expect(refresh.observe(4, false, true, true)).toBeUndefined();
    expect(refresh.observe(5, false, true, true)).toBeDefined();
  });

  it('needs no follow-up after the existing read confirms resolution', () => {
    const refresh = healthDetailDisappearanceRefresh();
    refresh.observe(1, true, true, true, true);
    expect(refresh.observe(2, false, true, true, true)).toBeUndefined();
    expect(refresh.observe(2, false, true, false, false, true)).toBeUndefined();
    expect(refresh.observe(3, false, true)).toBeUndefined();
  });

  it('stops retrying if an ordinary manual read succeeds first', () => {
    const refresh = healthDetailDisappearanceRefresh();
    refresh.observe(1, true, true);
    const first = refresh.observe(2, false, true)!;
    refresh.finish(first, true);
    expect(refresh.observe(2, false, true)).toBeUndefined();
    expect(refresh.observe(3, false, true)).toBeUndefined();
  });
});

describe('visible Backup Health refresh', () => {
  it('reads at the bounded interval while foregrounded, not hidden or denied', async () => {
    vi.useFakeTimers();
    const wasServer = environmentManager.isServer();
    environmentManager.setIsServer(() => false);
    focusManager.setFocused(true);
    const client = new QueryClient();
    const reading = vi.fn().mockResolvedValue({
      version: 1,
      checked_at: '2026-12-12T10:00:00Z',
      local: { state: 'healthy' },
      offsite: [],
      restore: { state: 'unknown' },
    });
    const session = {
      nonce: 'session-epoch',
      instanceId: 'instance_current',
      project: { id: 'project_home' },
      worker: { id: 'worker_operator' },
      api: { backupHealth: reading },
    } as unknown as Session;
    const observer = new QueryObserver(client, backupHealthQueryOptions(session));
    const unsubscribe = observer.subscribe(() => {});
    try {
      await vi.advanceTimersByTimeAsync(0);
      expect(reading).toHaveBeenCalledTimes(1);
      expect(reading).toHaveBeenLastCalledWith(expect.any(AbortSignal), 'worker_operator');
      await vi.advanceTimersByTimeAsync(119999);
      expect(reading).toHaveBeenCalledTimes(1);
      await vi.advanceTimersByTimeAsync(1);
      expect(reading).toHaveBeenCalledTimes(2);

      focusManager.setFocused(false);
      await vi.advanceTimersByTimeAsync(240000);
      expect(reading).toHaveBeenCalledTimes(2);

      focusManager.setFocused(true);
      reading.mockRejectedValueOnce(new ApiError('forbidden', 'Not allowed', 403));
      await vi.advanceTimersByTimeAsync(120000);
      expect(reading).toHaveBeenCalledTimes(3);
      expect(observer.getCurrentResult().isError).toBe(true);
      await vi.advanceTimersByTimeAsync(240000);
      expect(reading).toHaveBeenCalledTimes(3);
    } finally {
      unsubscribe();
      client.clear();
      focusManager.setFocused(undefined);
      environmentManager.setIsServer(() => wasServer);
      vi.useRealTimers();
    }
  });
});
