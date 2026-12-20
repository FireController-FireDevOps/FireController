import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it } from 'vitest';
import { HealthBanner, healthIssueLabel } from './health-banner';
import type { HealthIssue, HealthIssueList } from './api';

describe('health banner', () => {
  it('announces grouped critical review severity and labels the linked primary row', () => {
    const since = '2026-01-01T00:00:00Z';
    for (const projected of [false, true]) {
      for (const severity of ['warning', 'critical'] as const) {
        const list: HealthIssueList = {
          visible: true,
          operations_home_project_id: 'project_home',
          operators_configured: true,
          issues: [{ id: 'review_severity', kind: 'stuck_review_operation', state: 'open',
            severity, first_seen_at: since, last_seen_at: since, occurrences: 1,
            reminders: 0, detail: 'Primary stuck review.' }],
          stuck_work: projected ? [{ kind: 'stuck_review_operation', issue_id: 'review_severity',
            project_id: 'project_home', project_name: 'Home', channel: 'hosted',
            operation_id: 'review_operation_severity', pull_number: 210,
            since, reminders: 0, detail: 'Primary stuck review.' }] : [],
        };
        const html = renderToStaticMarkup(<HealthBanner list={list} projectID="project_home" />);
        const critical = severity === 'critical';
        const summary = '1 stuck work item' + (critical ? ' (critical)' : '');
        expect(html).toContain('aria-atomic="true">' + summary + '</p>');
        expect(html).toContain('<summary>' + summary + '</summary>');
        expect(html).toContain('<strong>' + (critical ? 'Critical: ' : '') +
          '<a href="/projects/project_home/health/review_severity">Review needs attention</a>');
        expect(html.match(/Primary stuck review[.]/g)).toHaveLength(1);
        expect(html).not.toContain('instance health issue');
      }
    }
  });

  it('keeps the missing-operator warning on exactly one available summary', () => {
    const stamp = '2026-01-01T00:00:00Z';
    const stuck: HealthIssue = {
      id: 'stuck', kind: 'stuck_review_operation', state: 'open', severity: 'warning',
      first_seen_at: stamp, last_seen_at: stamp, occurrences: 1, reminders: 0, detail: 'Review.',
    };
    const list: HealthIssueList = {
      visible: true, operations_home_project_id: 'project_home', operators_configured: false,
      issues: [stuck],
    };
    const render = (value: HealthIssueList) =>
      renderToStaticMarkup(<HealthBanner list={value} projectID="project_home" />);
    const grouped = render(list);
    expect(grouped).toContain('<summary>1 stuck work item · No operator assigned</summary>');
    expect(grouped.match(/No operator assigned/g)).toHaveLength(1);

    const mixed = render({ ...list, issues: [stuck, { ...stuck, id: 'disk', kind: 'disk_low' }] });
    expect(mixed).toContain('<summary>1 instance health issue is open · No operator assigned</summary>');
    expect(mixed).toContain('<summary>1 stuck work item</summary>');
    expect(mixed.match(/No operator assigned/g)).toHaveLength(1);
    expect(render({ ...list, operators_configured: true })).not.toContain('No operator assigned');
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
    } as unknown as HealthIssueList;
    const html = renderToStaticMarkup(<HealthBanner list={list} projectID="project_home" />);
    const text = html.replace(/<[^>]+>/g, '');
    expect(text).toContain('Review needs attention.');
    expect(html).toContain('<a href="/projects/project_home/health/issue_1">Review needs attention</a>');
    expect(text).not.toContain('review_operation_');
    expect(text).not.toContain('stuck_review_operation');
    expect(text).not.toContain(firstSeen);
    expect(text).toContain('3h 0m ago');
  });

  it('keeps critical severity and count outside the loaded rows', () => {
    const list: HealthIssueList = {
      visible: true, operations_home_project_id: 'project_home', operators_configured: false,
      open_count: 101, open_critical_count: 1, issues: [],
    };
    const html = renderToStaticMarkup(<HealthBanner list={list} projectID="project_home" />);
    expect(html).toContain('health-banner-critical');
    expect(html).toContain('101 instance health issues are open');
    expect(html).toContain('No operator assigned');
  });

  it('groups only exact reported faults and retains unseen health counts', () => {
    const since = '2026-12-18T10:00:00Z';
    const issue = (id: string, kind: string, detail: string): HealthIssue => ({
      id, kind, detail, state: 'open', severity: 'warning',
      first_seen_at: since, last_seen_at: since, occurrences: 1, reminders: 0,
    });
    const list: HealthIssueList = {
      visible: true, operations_home_project_id: 'project_home', operators_configured: true,
      open_count: 5, open_critical_count: 0,
      issues: [
        issue('detector', 'stuck_review_operation', 'Detector text'),
        issue('related', 'controller_fault', 'Exact attempt report'),
        issue('independent', 'controller_fault', 'Independent report'),
      ],
      stuck_work: [{
        kind: 'stuck_review_operation', project_id: 'project_home', project_name: 'Home',
        pull_number: 12, since, reminders: 0, detail: 'Detector text', channel: 'hosted',
        operation_id: 'exact', issue_id: 'detector', related_issue_ids: ['related'],
      }],
    };
    const html = renderToStaticMarkup(<HealthBanner list={list} projectID="project_home" />);
    expect(html).toContain('3 instance health issues are open');
    expect(html).toContain('1 stuck work item');
    expect(html.match(/Detector text/g)).toHaveLength(1);
    expect(html.match(/Exact attempt report/g)).toHaveLength(1);
    expect(html).toContain('href="/projects/project_home/health/related"');
    expect(html).toContain('<a href="/projects/project_home/health/detector">Review needs attention</a>');
    for (const healthStatus of ['all', 'resolved'] as const) {
      const filtered = renderToStaticMarkup(<HealthBanner list={list} projectID="project_home" healthStatus={healthStatus} />);
      expect(filtered).toContain(`href="/projects/project_home/health/detector?status=${healthStatus}"`);
      expect(filtered).toContain(`href="/projects/project_home/health/related?status=${healthStatus}"`);
      expect(filtered.match(/Exact attempt report/g)).toHaveLength(1);
    }
    const withoutRelated: HealthIssueList = {
      ...list,
      issues: [],
      stuck_work: list.stuck_work?.map(work => ({ ...work, related_issue_ids: [] })),
    };
    expect(renderToStaticMarkup(<HealthBanner list={withoutRelated} projectID="project_home" />))
      .toContain('<a href="/projects/project_home/health/detector">Review needs attention</a>');
    expect(html.match(/Independent report/g)).toHaveLength(1);
    expect(renderToStaticMarkup(<HealthBanner list={list} projectID="other" />)).not.toContain('Detector text');
  });

  it('counts projected open issues outside the ordinary page without inventing independent issues', () => {
    const since = '2026-12-18T10:00:00Z';
    const primary = (i: number): HealthIssue => ({
      id: `review_${i}`, kind: 'stuck_review_operation', detail: 'Stuck review.',
      state: 'open', severity: 'warning', first_seen_at: since, last_seen_at: since,
      occurrences: 1, reminders: 0,
    });
    const issues = Array.from({ length: 100 }, (_, i) => primary(i));
    const list: HealthIssueList = {
      visible: true, operations_home_project_id: 'project_home', operators_configured: true,
      issues,
      stuck_work: [0, 100].map(i => ({
        kind: 'stuck_review_operation', issue_id: primary(i).id,
        project_id: 'project_home', project_name: 'Home', channel: 'hosted',
        operation_id: `review_operation_${i}`, pull_number: i + 1,
        since, reminders: 0, detail: 'Stuck review.',
      })),
    };
    const render = (value: HealthIssueList) =>
      renderToStaticMarkup(<HealthBanner list={value} projectID="project_home" />);

    for (const open_count of [101, undefined]) {
      const html = render({ ...list, open_count });
      expect(html).toContain('<summary>101 stuck work items</summary>');
      expect(html).not.toContain('instance health issue');
    }
    expect(render({ ...list, open_count: 102 })).toContain('<summary>1 instance health issue is open</summary>');
    const mixed = {
      ...list,
      issues: [...issues.slice(0, 99), { ...primary(99), id: 'disk', kind: 'disk_low', detail: 'Disk low.' }],
    };
    for (const open_count of [101, undefined]) {
      const html = render({ ...mixed, open_count });
      expect(html).toContain('<summary>100 stuck work items</summary>');
      expect(html).toContain('<summary>1 instance health issue is open</summary>');
      expect(html).toContain('Disk low.');
    }
  });

  it('labels issue kinds without using their subject', () => {
    expect(healthIssueLabel({ kind: 'backup_offsite' })).toBe('Offsite backup');
    expect(healthIssueLabel({ kind: 'wake_failed' })).toBe('Worker wake failed');
    expect(healthIssueLabel({ kind: 'something_new' })).toBe('Instance issue');
  });
});
