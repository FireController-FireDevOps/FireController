import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter, Route, Routes } from 'react-router';
import { describe, expect, it, vi } from 'vitest';
import { ApiError, type HealthIssue, type HealthIssueDetail, type HealthIssueList } from './api';
import type { BackupHealth } from './backup-health-model';
import { BrowserActionMemory } from './browser-actions';
import { healthQueryKey } from './health-banner';
import { applyConfirmedHealthResolution, healthBrowsePage, HealthBrowsePanel, HealthPage } from './health-page';
import type { Computer } from './generated/api-types';
import { WorkspaceContext, type Session } from './workspace';

const open: HealthIssue = {
  id: 'health_issue_0123456789abcdef0123456789abcdef',
  kind: 'branch_ci_failed',
  severity: 'critical',
  state: 'open',
  first_seen_at: '2026-12-12T08:00:00Z',
  last_seen_at: '2026-12-12T09:00:00Z',
  occurrences: 3,
  reminders: 1,
  notified_at: '2026-12-12T08:01:00Z',
  last_push_at: '2026-12-12T08:02:00Z',
  detail: 'The branch check failed.',
};
const resolved: HealthIssue = {
  ...open,
  id: 'health_issue_abcdef0123456789abcdef0123456789',
  kind: 'backup_offsite',
  subject: 'Backblaze',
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
  history?: HealthIssue[],
  exact?: HealthIssueDetail,
  staleBanner = false,
  stuckWork?: HealthIssueList['stuck_work'],
  staleExact = false,
  optionalFailed = false,
  baseVisible = true,
  computers?: Computer[],
  backups: Partial<BackupHealth> = {},
) {
  const client = new QueryClient();
  const session = {
    api: { browserCapabilities: { allow_writes: writes } },
    project: { id: project },
    worker: null,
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
  client.setQueryData([...key, 'base'], {
    ...list,
    visible: baseVisible,
    issues: baseVisible ? issues.filter((issue) => issue.state === 'open') : [],
  });
  client.setQueryData([...key, 'banner'], { ...list, issues: issues.filter((issue) => issue.state === 'open') });
  client.setQueryData([...key, 'recent'], { ...list, issues: history ?? list.issues });
  client.setQueryData([...key, 'issue', resolved.id], resolved);
  if (exact) client.setQueryData([...key, 'issue', exact.id], exact);
  if (optionalFailed)
    client
      .getQueryCache()
      .find({ queryKey: [...key, 'banner'] })
      ?.setState({
        status: 'error',
        error: new ApiError('storage_unavailable', 'Try again.', 503),
      });
  if (staleBanner)
    client
      .getQueryCache()
      .find({ queryKey: [...key, 'base'] })
      ?.setState({
        status: 'error',
        error: new ApiError('storage_unavailable', 'Try again.', 503),
      });
  if (staleExact && exact)
    client
      .getQueryCache()
      .find({ queryKey: [...key, 'issue', exact.id] })
      ?.setState({
        status: 'error',
        error: new ApiError('storage_unavailable', 'Try again.', 503),
      });
  client.setQueryData(['fc', undefined, undefined, project, 'backup-health'], {
    version: 1,
    checked_at: new Date().toISOString(),
    local: { state: 'healthy' },
    offsite: [],
    ...backups,
  });
  if (computers)
    client.setQueryData(['fc', undefined, undefined, project, 'computers'], { project_id: project, items: computers });
  try {
    return renderToStaticMarkup(
      <QueryClientProvider client={client}>
        <WorkspaceContext.Provider value={{ session, key, home, fail: vi.fn() }}>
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

function renderBrowse(list: HealthIssueList, related = new Set<string>()) {
  const client = new QueryClient();
  const session = {
    nonce: 'one',
    instanceId: 'instance_one',
    project: { id: 'project_home' },
    worker: { id: 'worker_one' },
  } as unknown as Session;
  const key = healthQueryKey(session);
  const home = '/projects/project_home';
  client.setQueryData([...key, 'browse', false, ''], healthBrowsePage(list));
  try {
    return renderToStaticMarkup(
      <QueryClientProvider client={client}>
        <WorkspaceContext.Provider value={{ session, key, home, fail: vi.fn() }}>
          <MemoryRouter>
            <HealthBrowsePanel detailSearch="?status=resolved" related={related} />
          </MemoryRouter>
        </WorkspaceContext.Provider>
      </QueryClientProvider>,
    );
  } finally {
    client.clear();
  }
}

describe('Opt-in health issue browser', () => {
  it('keeps the legacy list visible and paging closed by default', () => {
    const html = render('?status=resolved');
    expect(html).toContain('Offsite backup (Backblaze)');
    expect(html).toContain('aria-expanded="false">Browse more health issues');
    expect(html).not.toContain('Paged issue browser');
  });

  it('keeps the original detail return filter and avoids duplicate resolve forms', () => {
    const html = renderBrowse({
      visible: true,
      operators_configured: true,
      operations_home_project_id: 'project_home',
      issues: [open],
      page: { has_more: true, next_cursor: 'fixture.cursor' },
    });
    expect(html).toContain(`/health/${open.id}?status=resolved`);
    expect(html).not.toContain('Resolve issue');
    expect(html).toMatch(/aria-disabled="false"[^>]*>Load more health issues</u);
  });

  it('preserves next on a filtered-empty page without surfacing the associated issue', () => {
    const html = renderBrowse(
      {
        visible: true,
        operators_configured: true,
        operations_home_project_id: 'project_home',
        issues: [{ ...open, kind: 'controller_fault' }],
        page: { has_more: true, next_cursor: 'fixture.cursor' },
      },
      new Set([open.id]),
    );
    expect(html).toContain('No open issues.');
    expect(html).not.toContain(open.id);
    expect(html).toContain('>Load more health issues</button>');
    expect(html).toMatch(/aria-disabled="false"[^>]*>Load more health issues</u);
  });

  it('pages platform faults from any project, and nothing without access', () => {
    const page = { has_more: true, next_cursor: 'fixture.cursor' };
    const elsewhere = renderBrowse({
      visible: true,
      operators_configured: true,
      operations_home_project_id: 'project_other',
      issues: [open],
      page,
    });
    expect(elsewhere).not.toContain('Paged browsing is unavailable');
    expect(elsewhere).toContain('Branch CI is red');
    const hidden = renderBrowse({ visible: false, operators_configured: false, issues: [open], page });
    expect(hidden).toContain('Paged browsing is unavailable');
    expect(hidden).not.toContain(open.id);
    expect(hidden).not.toContain('Load more health issues');
  });
});

describe('Health page', () => {
  it.each([
    ['', true, false],
    ['?status=all', true, true],
    ['?status=resolved', false, true],
    ['?status=unknown', true, false],
  ])('filters issue states from the URL (%s)', (path, showOpen, showResolved) => {
    const html = render(path);
    expect(html.includes('Branch CI is red')).toBe(showOpen);
    expect(html.includes('Offsite backup (Backblaze)')).toBe(showResolved);
    expect(html.includes('Resolve issue')).toBe(showOpen);
    expect(html).not.toContain('branch_ci_failed');
    expect(html).not.toContain('backup_offsite');
  });

  it('keeps an exact related report accessible without a duplicate Health list card', () => {
    const related = { ...open, kind: 'controller_fault', detail: 'Preserved exact fault report.' };
    const unrelated = { ...related, id: resolved.id, detail: 'Independent fault report.' };
    const stuckWork: HealthIssueList['stuck_work'] = [
      {
        kind: 'stuck_review_operation',
        issue_id: 'health_issue_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',
        operation_id: 'review_operation_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb',
        related_issue_ids: [related.id],
        channel: 'hosted',
        project_id: 'project_one',
        project_name: 'FireMUD',
        pull_number: 3525,
        detail: 'Review needs attention.',
        since: open.first_seen_at,
        reminders: 0,
      },
    ];
    const html = render(
      '?status=all',
      true,
      [related, unrelated],
      'project_home',
      undefined,
      undefined,
      false,
      stuckWork,
    );
    expect(html).not.toContain(related.detail);
    expect(html).toContain(unrelated.detail);
    const detail = render(`/${related.id}`, true, [related], 'project_home', undefined, related, false, stuckWork);
    expect(detail).toContain(related.detail);
  });

  it('keeps stuck review details and history, grouping only open items shown in Stuck Work', () => {
    const issue = { ...open, kind: 'stuck_review_operation', detail: 'Review capture still needed.' };
    const history = { ...issue, state: 'resolved' as const, detail: 'Review capture recovered.' };
    const stuck: HealthIssueList['stuck_work'] = [
      {
        kind: 'stuck_review_operation',
        issue_id: issue.id,
        operation_id: 'review_operation_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb',
        channel: 'hosted',
        project_id: 'project_one',
        project_name: 'Example',
        pull_number: 42,
        detail: 'Review needs attention.',
        since: issue.first_seen_at,
        reminders: 0,
      },
    ];
    expect(render('/' + issue.id, true, [issue], 'project_home', undefined, issue, false, stuck)).toContain(
      issue.detail,
    );
    expect(render('', true, [issue], 'project_home', undefined, undefined, false, stuck)).not.toContain(issue.detail);
    expect(render('', true, [issue])).toContain(issue.detail);
    expect(render('?status=resolved', true, [], 'project_home', [history], undefined, false, stuck)).toContain(
      history.detail,
    );
  });

  it('shows issue-level opening history without inferring who was notified', () => {
    const recorded: HealthIssue = {
      ...open,
      last_reminder_at: '2026-12-12T08:03:00Z',
      last_push_at: undefined,
    };
    const newer = {
      ...recorded,
      last_seen_at: '2026-12-12T09:05:00Z',
      detail: 'The branch check is still failing.',
      notified_at: undefined,
      reminders: 0,
      last_reminder_at: undefined,
    };
    const html = render(`/${recorded.id}`, false, [recorded], 'project_home', undefined, newer);
    expect(html).toContain(newer.detail);
    expect(html).toContain('1 reminder');
    expect(html).toContain('Opening notice recorded <time');
    expect(html).toContain(`dateTime="${recorded.notified_at}"`);
    expect(html).toContain('Latest reminder recorded <time');
    expect(html).toContain(`dateTime="${recorded.last_reminder_at}"`);
    expect(html).not.toMatch(/Operator told|Phone push/u);

    const pending = { ...recorded, notified_at: undefined, reminders: 0, last_reminder_at: undefined };
    const withoutNotice = render(`/${pending.id}`, false, [pending], 'project_home', undefined, pending);
    expect(withoutNotice).not.toMatch(/Opening notice recorded|Latest reminder recorded/u);
  });

  it('shows the mockup facts and handoff without exposing a resolve control to readers', () => {
    const html = render('?status=all', false);
    expect(html).toContain('health-pill">Critical');
    expect(html).toContain('First seen <time');
    expect(html).toContain('Last seen <time');
    // The issue's own page has the notices and reminders.
    expect(html).not.toMatch(/Opening notice recorded|Phone push|1 reminder/u);
    const own = render(`/${open.id}`, false, [open], 'project_home', undefined, open);
    for (const text of ['Opening notice recorded <time', 'Phone push <time', '1 reminder']) expect(own).toContain(text);
    expect(html).toContain(`href="/projects/project_home/health/${open.id}?status=all"`);
    expect(html).toContain(`FireController health issue ${open.id}: Branch CI is red (critical), open.`);
    expect(html).not.toContain('Resolve issue');
  });

  it('opens the selected issue with its resolution and a link back to its filter', () => {
    const html = render(`/${resolved.id}?status=resolved`);
    expect(html).toContain('href="/projects/project_home/health?status=resolved"');
    expect(html).toContain('<strong>Resolved</strong> <time');
    expect(html).toContain('The next upload finished.');
    expect(html).not.toContain('Branch CI is red');
  });

  it('uses newer matching history in Open and detail without losing develop triage', () => {
    const older = { ...open, kind: 'controller_fault', severity: 'warning' as const };
    const newer = {
      ...older,
      severity: 'critical' as const,
      last_seen_at: '2026-12-12T09:10:00Z',
      detail: 'Current critical evidence.',
    };
    const unrelated = { ...resolved, state: 'open' as const, detail: 'History-only issue.' };
    const exact = {
      ...older,
      triage: {
        likely_cause: 'Expected exact-detail triage.',
        github_answers: [],
        review_answers: [],
        deploys: [],
        earlier_this_week: [],
        log_lines: [],
      },
    };
    const history = [newer, unrelated];
    const list = render('', false, [older], 'project_home', history, undefined, true);
    const detail = render(`/${open.id}`, false, [older], 'project_home', history, exact);
    for (const html of [list, detail]) {
      expect(html).toMatch(/(health-pill|badge status-blocked)">Critical/u);
      expect(html).toContain(newer.detail);
      expect(html).not.toContain(unrelated.detail);
      expect(html).not.toContain(older.detail);
    }
    expect(detail).toContain(exact.triage.likely_cause);
    const terminal = { ...exact, state: 'resolved' as const, resolution_note: 'Confirmed resolution.' };
    const terminalDetail = render(`/${open.id}`, false, [older], 'project_home', history, terminal);
    expect(terminalDetail).toContain('Confirmed resolution.');
    expect(terminalDetail).not.toContain(newer.detail);
  });

  it('keeps ordinary issues available when only Stuck Work fails', () => {
    const html = render('', false, [open], 'project_home', undefined, undefined, false, undefined, false, true);
    expect(html).toContain(open.detail);
    expect(html).toContain('Stuck Work is unavailable.');
    expect(html).not.toContain('Health issues are unavailable in this project.');
  });

  it('does not allow the optional response to override denied base visibility', () => {
    const html = render('', false, [open], 'project_home', undefined, undefined, false, undefined, false, false, false);
    expect(html).toContain('Health issues are unavailable in this project.');
    expect(html).not.toContain(open.detail);
  });

  it('continues rendering one resolve form when the cached banner and detail both fail to refresh', () => {
    const html = render(`/${open.id}`, true, [open], 'project_home', undefined, open, true, undefined, true);
    expect(html).toContain('Could not refresh health issues. Showing the last known list.');
    expect(html).toContain('Could not refresh this issue. Showing the last known details.');
    expect(html).toContain(open.detail);
    expect(html.match(/placeholder="What fixed it"/g)).toHaveLength(1);
    expect(html.match(/>Resolve issue<\/button>/g)).toHaveLength(1);
  });

  it('stores confirmed resolution in existing caches without changing other banner fields', () => {
    const list: HealthIssueList = {
      visible: true,
      operations_home_project_id: 'project_home',
      operators_configured: true,
      issues: [open],
      stuck_work: [],
    };
    const receipt = { ...open, state: 'resolved' as const, resolved_at: resolved.resolved_at };
    expect(applyConfirmedHealthResolution(list, receipt, true)).toEqual({ ...list, issues: [] });
    expect(applyConfirmedHealthResolution(list, receipt, false)).toEqual({
      ...list,
      issues: [receipt],
    });
    expect(applyConfirmedHealthResolution({ ...list, visible: false }, receipt, true)).toEqual({
      ...list,
      visible: false,
    });
  });

  it('shows an empty state and shows platform faults in every project the operator opens', () => {
    expect(render('', true, [resolved])).toContain('Nothing is wrong with FireController or its server.');
    expect(render('?status=resolved', true, [])).toContain('No resolved issues.');
    const foreignProject = render('?status=all', true, [open], 'project_other');
    expect(foreignProject).not.toContain('Health issues are unavailable in this project.');
    expect(foreignProject).toContain('The branch check failed.');
  });
});

describe('Health tiles', () => {
  const place = (host: string, state: Computer['state'], saw = `${host} changed.`): Computer => ({
    host,
    name: `PC ${host}`,
    state,
    since: '2026-12-12T08:00:00Z',
    seen_at: '2026-12-12T09:00:00Z',
    steps_on: false,
    reading: {
      name: host,
      memory_total_mb: 1000,
      memory_free_mb: 500,
      disk_total_mb: 1000,
      disk_free_mb: 500,
      users: [],
      groups: [],
    },
    events: [{ at: '2026-12-12T08:00:00Z', state: 'quiet', saw, did: 'The user is alerted too. It may be off.' }],
  });
  const quiet: HealthIssue = { ...open, kind: 'computer_quiet', subject: 'desk', detail: 'No readings from desk.' };
  const warning: HealthIssue = {
    ...resolved,
    state: 'open',
    kind: 'disk_low',
    severity: 'warning',
    detail: '9% free.',
  };
  const page = (
    issues: HealthIssue[],
    computers: Computer[],
    path = '',
    visible = true,
    backups?: Partial<BackupHealth>,
  ) =>
    render(
      path,
      true,
      issues,
      'project_home',
      undefined,
      undefined,
      false,
      undefined,
      false,
      false,
      visible,
      computers,
      backups,
    );
  const tiles = (html: string) =>
    [
      ...html.matchAll(
        /<button[^>]*health-tile[^>]*aria-pressed="(\w+)".*?<strong>(.*?)<\/strong><span>(.*?)<\/span>/gu,
      ),
    ].map(([, pressed, name, text]) => `${name}: ${text}${pressed === 'true' ? ' *' : ''}`);

  it('opens on the worst place and shows only that one', () => {
    const desk = place('desk', 'quiet', 'It went quiet. More about it.');
    const html = page([quiet, warning], [place('spare', 'ok'), desk]);
    expect(tiles(html)).toEqual([
      'FireController: 1 warning',
      'Backups: Current',
      'PC desk: Gone quiet *',
      'PC spare: Fine',
    ]);
    expect(html).toContain('<strong>It went quiet.</strong>');
    expect(html).toContain('<p>It may be off.</p>');
    expect(html).toMatch(new RegExp(`health/${quiet.id}"[^>]*>Open this issue`, 'u'));
    expect(html).not.toContain(warning.detail);
    expect(html).not.toContain(quiet.detail);
  });

  it('puts FireController first when it has a critical issue, or is what the address asks about', () => {
    const critical = { ...open, subject: 'project_one main' };
    const html = page([critical, warning], [place('desk', 'worse')]);
    expect(tiles(html)).toEqual(['FireController: 1 critical, 1 warning *', 'Backups: Current', 'PC desk: Very tight']);
    expect(html).toContain('<h4>GitHub</h4>');
    expect(html).toContain('<h4>FireController’s server</h4>');
    expect(html).toContain('<strong>Branch CI is red (main)</strong>');
    expect(html).not.toContain('project_one');
    expect(tiles(page([warning], [place('desk', 'worse')], '?status=resolved'))).toEqual([
      'FireController: 1 warning *',
      'Backups: Current',
      'PC desk: Very tight',
    ]);
    expect(tiles(page([warning], [place('desk', 'tight')]))[0]).toBe('FireController: 1 warning *');
    expect(tiles(page([], [place('desk', 'tight')]))[0]).toBe('FireController: Fine');
  });

  it('shows an issue about a computer that is not listed', () => {
    const gone = page([quiet], [place('spare', 'ok')]);
    expect(tiles(gone)).toEqual(['FireController: Fine *', 'Backups: Current', 'PC spare: Fine']);
    expect(gone).toContain(quiet.detail);
    expect(gone).toContain('Nothing is wrong with FireController or its server.');
  });

  it('still shows the computers to someone who may not see the issues', () => {
    const html = page([open], [place('spare', 'ok'), place('desk', 'tight')], '', false);
    expect(tiles(html)).toEqual(['Backups: Current', 'PC desk: Tight *', 'PC spare: Fine']);
    expect(html).toContain('Health issues are unavailable in this project.');
    expect(html).not.toContain(open.detail);
  });

  it('keeps backup problems on the backups tile', () => {
    const failed: HealthIssue = { ...warning, kind: 'backup_offsite', subject: 'b2', detail: 'The copy to B2 failed.' };
    const html = page([failed], [place('desk', 'tight')]);
    expect(tiles(html)).toEqual(['FireController: Fine', 'Backups: Needs attention *', 'PC desk: Tight']);
    expect(html).toContain(failed.detail);
    expect(html).toContain('On the server');
    expect(tiles(page([failed, warning], []))[0]).toBe('FireController: 1 warning *');
    expect(tiles(page([failed], [place('desk', 'worse')]))[2]).toBe('PC desk: Very tight *');
    expect(tiles(page([{ ...failed, severity: 'critical' }, warning], [place('desk', 'worse')]))[1]).toBe(
      'Backups: Needs attention *',
    );
    // A copy can be late before anything raises an issue.
    expect(tiles(page([], [], '', true, { local: { state: 'overdue' } }))[1]).toBe('Backups: Overdue *');
  });
});
