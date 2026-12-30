import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter } from 'react-router';
import { describe, expect, it } from 'vitest';
import type { PhoneAlert } from './generated/api-types';
import { PhoneAlertRows } from './phone-alerts';
import { conforms } from './shape';

const alert = (id: number): PhoneAlert => ({
  id,
  sent_at: '2026-12-24T01:00:00Z',
  title: `Alert title ${id}`,
  priority: 'urgent',
  body: `Reason ${id}.`,
  issue_id: `health_issue_${id}`,
});
const html = (items: PhoneAlert[]) =>
  renderToStaticMarkup(
    <MemoryRouter>
      <PhoneAlertRows list={{ items }} issues="/projects/p/health" />
    </MemoryRouter>,
  );

describe('phone alerts', () => {
  it('accepts an alert with and without an issue', () => {
    const { issue_id: _, ...test } = alert(2);
    expect(conforms({ items: [alert(1), test] }, 'PhoneAlertList')).toBe(true);
  });

  it('shows what was sent and links its issue', () => {
    const page = html([alert(1)]);
    expect(page).toContain('href="/projects/p/health/health_issue_1"');
    expect(page).toContain('Reason 1.');
    expect(page).not.toContain('Earlier');
  });

  it('folds all but the newest five away', () => {
    const page = html([9, 8, 7, 6, 5, 4].map(alert));
    expect(page).toContain('Reason 5.');
    expect(page.indexOf('Reason 5.')).toBeLessThan(page.indexOf('Earlier'));
    expect(page.indexOf('Reason 4.')).toBeGreaterThan(page.indexOf('Earlier'));
  });

  it('says when nothing was sent', () => {
    expect(html([])).toContain('No phone alerts recorded yet');
  });
});
