import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it } from 'vitest';
import { HealthBanner, healthIssueLabel } from './health-banner';
import type { HealthIssueList } from './api';

describe('health banner', () => {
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

  it('labels issue kinds without using their subject', () => {
    expect(healthIssueLabel({ kind: 'backup_offsite' })).toBe('Offsite backup');
    expect(healthIssueLabel({ kind: 'wake_failed' })).toBe('Worker wake failed');
    expect(healthIssueLabel({ kind: 'something_new' })).toBe('Instance issue');
  });
});
