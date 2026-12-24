import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter } from 'react-router';
import { describe, expect, it } from 'vitest';
import type { ProjectRole } from './types';
import { MissingContactsView, missingContacts } from './missing-contacts';
import { listedRoles } from './project-roles';

const role = (name: string, state: ProjectRole['state']): ProjectRole => ({
  role: name,
  worker_id: state === 'vacant' ? '' : 'worker_one',
  state,
  revision: 1,
  updated_at: '2026-12-24T00:00:00Z',
});
const health = (visible: boolean, operators_configured: boolean) => ({ visible, operators_configured, issues: [] });

describe('missing contacts', () => {
  it('counts an unset, vacant or retired coordinator as missing, and nothing while loading', () => {
    expect(missingContacts(undefined, undefined)).toEqual({ coordinator: false, operators: false });
    expect(missingContacts([], undefined).coordinator).toBe(true);
    expect(missingContacts([role('coordinator', 'vacant')], undefined).coordinator).toBe(true);
    expect(missingContacts([role('coordinator', 'vacant_holder_retired')], undefined).coordinator).toBe(true);
    expect(missingContacts([role('coordinator', 'held')], undefined).coordinator).toBe(false);
  });

  it('mentions health operators only to people who can see health', () => {
    expect(missingContacts(undefined, health(true, false)).operators).toBe(true);
    expect(missingContacts(undefined, health(true, true)).operators).toBe(false);
    expect(missingContacts(undefined, health(false, false)).operators).toBe(false);
  });

  it('links each notice to where the contact is set', () => {
    const show = (coordinator: boolean, operators: boolean) =>
      renderToStaticMarkup(
        <MemoryRouter>
          <MissingContactsView missing={{ coordinator, operators }} home="/projects/p" />
        </MemoryRouter>,
      );
    expect(show(false, false)).toBe('');
    expect(show(true, false)).toContain('href="/projects/p/workers"');
    expect(show(false, true)).toContain('href="/projects/p/settings?section=health"');
  });

  it('lists the coordinator and review queue owner before they are first set', () => {
    expect(listedRoles([]).map((item) => [item.role, item.revision])).toEqual([
      ['coordinator', 0],
      ['review-queue-owner', 0],
    ]);
    expect(listedRoles([role('coordinator', 'held')]).map((item) => item.role)).toEqual([
      'review-queue-owner',
      'coordinator',
    ]);
  });
});
