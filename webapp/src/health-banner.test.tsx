import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it } from 'vitest';
import { HealthBannerView, healthIssueLabel } from './health-banner';
import type { HealthIssue, HealthIssueList } from './api';
import type { Session } from './workspace';

describe('health banner', () => {
  it('puts the missing-operator warning on the platform line only', () => {
    const stamp = '2026-01-01T00:00:00Z';
    const disk: HealthIssue = {
      id: 'disk',
      kind: 'disk_low',
      state: 'open',
      severity: 'warning',
      first_seen_at: stamp,
      last_seen_at: stamp,
      occurrences: 1,
      reminders: 0,
      detail: 'Disk.',
    };
    const work = { project_id: 'p', pull_number: 7, detail: 'PR #7 needs attention.', since: stamp, reminders: 3 };
    const list = {
      visible: true,
      operations_home_project_id: 'project_home',
      operators_configured: false,
      issues: [disk],
      stuck_work: [work],
    } as unknown as HealthIssueList;
    const render = (value: HealthIssueList) => renderToStaticMarkup(<HealthBannerView list={value} />);
    const mixed = render(list);
    expect(mixed).toContain('<summary>1 instance health issue is open - no operator assigned</summary>');
    expect(mixed).toContain('<summary>1 PR has stuck work</summary>');
    expect(mixed.match(/no operator assigned/g)).toHaveLength(1);
    expect(render({ ...list, issues: [] })).not.toContain('no operator assigned');
  });

  it("shows a project's stuck work to a reader who cannot see platform faults", () => {
    const stamp = '2026-01-01T00:00:00Z';
    const html = renderToStaticMarkup(
      <HealthBannerView
        list={
          {
            visible: false,
            operators_configured: false,
            issues: [],
            stuck_work: [
              {
                project_id: 'p',
                job_id: 'job_a',
                kind: 'job_quiet',
                detail: 'Ship it: No recent progress.',
                since: stamp,
                reminders: 1,
              },
            ],
          } as unknown as HealthIssueList
        }
      />,
    );
    expect(html).toContain('1 stuck work item');
    expect(html).toContain('Ship it: No recent progress.');
    expect(html).not.toContain('instance health issue');
    const linked = renderToStaticMarkup(
      <HealthBannerView
        session={{ project: { id: 'p', handle: 'p' } } as unknown as Session}
        list={
          {
            visible: false,
            operators_configured: false,
            issues: [],
            stuck_work: [
              {
                project_id: 'p',
                job_id: 'job_a',
                kind: 'job_quiet',
                detail: 'Ship it: No recent progress.',
                since: stamp,
                reminders: 0,
              },
            ],
          } as unknown as HealthIssueList
        }
      />,
    );
    expect(linked).toContain('<a href="/projects/p/jobs/job_a">Ship it: No recent progress.</a>');
    expect(
      renderToStaticMarkup(<HealthBannerView list={{ visible: false, operators_configured: false, issues: [] }} />),
    ).toBe('');
  });

  it('shows plain labels and relative times, never raw kinds, IDs or timestamps', () => {
    const firstSeen = new Date(Date.now() - 3 * 3600000).toISOString();
    const list = {
      visible: true,
      operations_home_project_id: 'project_home',
      operators_configured: true,
      issues: [
        {
          id: 'issue_1',
          kind: 'stuck_review_operation',
          subject: 'review_operation_0123456789abcdef0123456789abcdef',
          severity: 'warning',
          state: 'open',
          first_seen_at: firstSeen,
          last_seen_at: firstSeen,
          occurrences: 1,
          detail: 'FireMUD PR #3525: a Hosted review that finished 2 days ago could not be read.',
          reminders: 0,
        },
      ],
      stuck_work: [
        {
          kind: 'stuck_review_operation',
          issue_id: 'issue_1',
          project_id: 'project_x',
          pull_number: 3525,
          since: firstSeen,
          reminders: 0,
          detail: 'FireMUD PR #3525: a Hosted review that finished 2 days ago could not be read.',
        },
      ],
    } as unknown as HealthIssueList;
    const html = renderToStaticMarkup(<HealthBannerView list={list} />);
    const text = html.replace(/<[^>]+>/g, '');
    expect(text).toContain('Review needs attention.');
    expect(html).toContain('stuck-work');
    expect(text).not.toContain('instance health issue');
    expect(text).not.toContain('review_operation_');
    expect(text).not.toContain('stuck_review_operation');
    expect(text).not.toContain(firstSeen);
    expect(text).toContain('3h 0m ago');
  });

  it('announces and labels an open critical review without duplicating its grouped row', () => {
    const since = '2026-01-01T00:00:00Z';
    const issue = {
      id: 'health_issue_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',
      kind: 'stuck_review_operation',
      state: 'open' as const,
      first_seen_at: since,
      last_seen_at: since,
      occurrences: 1,
      detail: 'Primary review issue.',
      reminders: 0,
    };
    const work = {
      kind: 'stuck_review_operation' as const,
      channel: 'hosted' as const,
      operation_id: 'review_operation_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb',
      project_id: 'project_x',
      project_name: 'FireMUD',
      pull_number: 3525,
      issue_id: issue.id,
      since,
      reminders: 0,
      detail: issue.detail,
    };
    {
      for (const severity of ['warning', 'critical'] as const) {
        const list: HealthIssueList = {
          visible: true,
          operations_home_project_id: 'home',
          operators_configured: true,
          issues: [{ ...issue, severity }],
          stuck_work: [work],
        };
        const html = renderToStaticMarkup(<HealthBannerView list={list} />);
        expect(html).toContain(
          'role="status"><summary>1 stuck work item' + (severity === 'critical' ? ' (critical)' : '') + '</summary>',
        );
        expect(html).toContain(
          '<strong>' + (severity === 'critical' ? 'Critical: ' : '') + 'Review needs attention.</strong>',
        );
        expect(html.match(/Primary review issue[.]/g)).toHaveLength(1);
        expect(html).not.toContain('instance health issue');
      }
    }
  });

  it('keeps a canonical review operation in Stuck Work once, alongside real Health issues', () => {
    const since = new Date(Date.now() - 2 * 3600000).toISOString();
    const review = {
      id: 'health_issue_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',
      kind: 'stuck_review_operation',
      severity: 'warning' as const,
      state: 'open' as const,
      first_seen_at: since,
      last_seen_at: since,
      occurrences: 1,
      detail: 'Old review copy.',
      reminders: 0,
    };
    const list: HealthIssueList = {
      visible: true,
      operations_home_project_id: 'project_home',
      operators_configured: true,
      issues: [
        review,
        { ...review, id: 'backup_issue', kind: 'backup_local', detail: 'Snapshot failed.' },
        {
          ...review,
          id: 'health_issue_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb',
          kind: 'controller_fault',
          detail: 'Exact related report detail.',
        },
        {
          ...review,
          id: 'health_issue_cccccccccccccccccccccccccccccccc',
          kind: 'controller_fault',
          detail: 'Unrelated fault stays in Health.',
        },
      ],
      stuck_work: [
        {
          kind: 'stuck_review_operation',
          channel: 'hosted',
          operation_id: 'review_operation_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb',
          project_id: 'project_x',
          project_name: 'FireMUD',
          pull_number: 3525,
          issue_id: review.id,
          related_issue_ids: ['health_issue_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb'],
          since,
          reminders: 0,
          detail: 'FireMUD PR #3525 Hosted review stopped.',
        },
      ],
    };
    const html = renderToStaticMarkup(<HealthBannerView list={list} />);
    expect(html).toContain('2 instance health issues are open');
    expect(html).toContain('Unrelated fault stays in Health.');
    expect(html.match(/Exact related report detail[.]/g)).toHaveLength(1);
    const stuck = html.indexOf('stuck-work');
    expect(html.indexOf('Exact related report detail.')).toBeGreaterThan(stuck);
    expect(html).toContain('Local backup.');
    expect(html).toContain('1 stuck work item');
    expect(html).toContain('FireMUD PR #3525 Hosted review stopped.');
    expect(html).not.toContain('Old review copy.');
    for (const placement of ['badges', 'menu'] as const) {
      const header = renderToStaticMarkup(<HealthBannerView list={list} placement={placement} />);
      expect(header.match(/FireMUD PR #3525 Hosted review stopped[.]/g)).toHaveLength(1);
      expect(header.match(/Exact related report detail[.]/g)).toHaveLength(1);
      expect(header).not.toContain('Old review copy.');
    }
  });

  it('puts both notices in the header as exclusive badges, or one Notices button on phones', () => {
    const at = new Date(Date.now() - 3600000).toISOString();
    const list = {
      visible: true,
      operations_home_project_id: 'project_home',
      operators_configured: true,
      issues: [{ id: 'i1', kind: 'wake_failed', severity: 'critical', state: 'open', first_seen_at: at, detail: '' }],
      stuck_work: [{ project_id: 'p', pull_number: 7, detail: 'PR #7 needs attention.', since: at, reminders: 1 }],
    } as unknown as HealthIssueList;
    const render = (placement: 'bars' | 'badges' | 'menu') =>
      renderToStaticMarkup(<HealthBannerView list={list} placement={placement} />);
    const badges = render('badges');
    expect(badges).toContain('class="mast-notices" role="group" aria-label="Health and stuck work"');
    expect(badges.match(/<details name="header-popover" class="[^"]*mast-notice"/gu)).toHaveLength(2);
    // Instance health is the rightmost badge, and reads last too.
    expect(badges.indexOf('stuck work')).toBeLessThan(badges.indexOf('instance health issue is open'));
    const menu = render('menu');
    expect(menu).toContain('class="header-menu mobile-notices mobile-notices-new"');
    // The number is every notice in the panel: one health issue and one PR.
    expect(menu.replace(/<[^>]+>/gu, '')).toContain('Notices 2 need attention, new');
    expect(menu.match(/name="header-popover"/gu)).toHaveLength(1);
    const bars = render('bars');
    expect(bars).not.toMatch(/header-popover|mast-notice|Notices/u);
    expect(bars.match(/<details class="health-banner/gu)).toHaveLength(2);
  });

  it('leaves out a bad restart once an hour passes without another', () => {
    const render = (minutes: number) => {
      const at = new Date(Date.now() - minutes * 60000).toISOString();
      const list = {
        visible: true,
        operators_configured: true,
        issues: [
          {
            id: 'i1',
            kind: 'unclean_restart',
            severity: 'warning',
            state: 'open',
            first_seen_at: at,
            last_seen_at: at,
          },
        ],
      } as unknown as HealthIssueList;
      return renderToStaticMarkup(<HealthBannerView list={list} placement="menu" />);
    };
    expect(render(30)).toContain('Unclean restart');
    expect(render(61)).toBe('');
  });

  it('shows front-of-queue stuck work as its own non-critical line, without health issues', () => {
    const since = new Date(Date.now() - 10 * 3600000).toISOString();
    const list = {
      visible: true,
      operations_home_project_id: 'project_home',
      operators_configured: true,
      issues: [],
      stuck_work: [
        {
          project_id: 'project_x',
          project_name: 'FireMUD',
          pull_number: 7,
          detail: 'FireMUD PR #7 at aaaaaaaaaaaa still needs attention: decide findings.',
          since,
          reminders: 3,
        },
      ],
    } as unknown as HealthIssueList;
    const html = renderToStaticMarkup(<HealthBannerView list={list} />);
    const text = html.replace(/<[^>]+>/g, '');
    expect(html).toContain('stuck-work');
    expect(html).not.toContain('health-banner-critical');
    expect(text).toContain('1 PR has stuck work');
    expect(text).toContain('owner reminded 3+ times');
    expect(text).not.toContain('instance health issue');
    expect(text).toContain('10h 0m ago');
  });

  it('shows quiet jobs and startup checks in stuck work without a fault banner', () => {
    const since = new Date(Date.now() - 2 * 3600000).toISOString();
    const list: HealthIssueList = {
      visible: true,
      operations_home_project_id: 'project_home',
      operators_configured: true,
      issues: [],
      stuck_work: [
        {
          project_id: 'project_x',
          project_name: 'Demo',
          job_id: 'job_one',
          kind: 'job_quiet',
          detail: 'Ready daily report: No recent progress.',
          since,
          reminders: 1,
        },
        {
          project_id: 'project_x',
          project_name: 'Demo',
          job_id: 'job_two',
          kind: 'worker_startup_missing',
          detail: 'Update help: Startup receipt missing.',
          since,
          reminders: 0,
        },
      ],
    };
    const html = renderToStaticMarkup(<HealthBannerView list={list} />);
    expect(html).toContain('2 stuck work items');
    expect(html).toContain('No recent progress.');
    expect(html).toContain('Startup receipt missing.');
    expect(html).not.toContain('instance health issue');
    expect(html).not.toContain('job_one');
  });

  it('keeps only an offsite backup label as subject', () => {
    expect(healthIssueLabel({ kind: 'backup_offsite', subject: 'b2' })).toBe('Offsite backup (b2)');
    expect(healthIssueLabel({ kind: 'wake_failed', subject: 'project_x/worker_y' })).toBe('Worker wake failed');
    expect(healthIssueLabel({ kind: 'overload', subject: 'webhooks' })).toBe('GitHub webhooks refused');
    expect(healthIssueLabel({ kind: 'coderabbit_chat_limit', subject: 'account 2026-12-23T05:08:31Z' })).toBe(
      'CodeRabbit chat limit',
    );
    expect(healthIssueLabel({ kind: 'something_new', subject: '' })).toBe('Instance issue');
  });

  it('keeps the Health filter in view on grouped stuck-work detail links', () => {
    const stamp = '2026-01-01T00:00:00Z';
    const issue = (id: string, kind: string): HealthIssue => ({
      id,
      kind,
      state: 'open',
      severity: 'warning',
      first_seen_at: stamp,
      last_seen_at: stamp,
      occurrences: 1,
      reminders: 0,
      detail: `${id} detail.`,
    });
    const list = {
      visible: true,
      operations_home_project_id: 'project_home',
      operators_configured: true,
      issues: [issue('detector', 'stuck_review_operation'), issue('related', 'controller_fault')],
      stuck_work: [
        {
          kind: 'stuck_review_operation',
          issue_id: 'detector',
          related_issue_ids: ['related'],
          project_id: 'project_x',
          pull_number: 7,
          since: stamp,
          reminders: 0,
          detail: 'PR #7 review stopped.',
        },
      ],
    } as unknown as HealthIssueList;
    const session = { project: { id: 'project_home' } } as unknown as Session;
    const plain = renderToStaticMarkup(<HealthBannerView list={list} session={session} />);
    expect(plain).toContain('href="/projects/project_home/health/related"');
    // The stuck row itself opens its own issue.
    expect(plain).toContain('href="/projects/project_home/health/detector">Review needs attention</a>');
    for (const healthStatus of ['all', 'resolved'] as const) {
      const filtered = renderToStaticMarkup(
        <HealthBannerView list={list} session={session} healthStatus={healthStatus} />,
      );
      expect(filtered).toContain(`href="/projects/project_home/health/related?status=${healthStatus}"`);
      expect(filtered).toContain(`href="/projects/project_home/health/detector?status=${healthStatus}"`);
      expect(filtered.match(/related detail[.]/g)).toHaveLength(1);
    }
  });
});
