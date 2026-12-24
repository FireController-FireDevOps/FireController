import { describe, expect, it } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import {
  closedText,
  cardsOf,
  editRefusal,
  needsAuthorizingWorker,
  SettingRow,
  settingGroup,
  settingLabels,
  settingText,
  shortDescription,
} from './review-operator-settings';
import type { SettingDescriptor, SettingDetail } from './api';
import { BrowserActionMemory } from './browser-actions';
import { WorkspaceContext, type Session } from './workspace';

const restack: SettingDescriptor = {
  key: 'settings.review.auto_restack',
  type: 'enum',
  description: 'Automatically restack stacked review PRs.',
  default: 'off',
  values: ['on', 'off'],
  scopes: ['instance', 'project'],
  write_authority: { instance: 'operations_manager', project: 'project_admin' },
};
const paused: SettingDescriptor = {
  ...restack,
  key: 'settings.review.paused',
  scopes: ['project'],
  write_authority: { project: 'project_write' },
};
const slots: SettingDescriptor = { ...restack, key: 'settings.review.cli_slots', scopes: ['instance'] };

describe('operator setting edit authority', () => {
  it('lets a manager edit without a selected worker', () => {
    expect(editRefusal(restack, { allow_writes: true, can_edit_presentation: true })).toBeUndefined();
  });
  it('follows the descriptor write authority', () => {
    const writer = { allow_writes: true, can_edit_presentation: false };
    expect(editRefusal(paused, writer)).toBeUndefined();
    expect(editRefusal(restack, writer)).toMatch(/needs a project manager/u);
    expect(editRefusal({ ...restack, write_authority: undefined }, writer)).toMatch(/needs a project manager/u);
  });
  it('explains read-only sign-ins and instance-only settings', () => {
    expect(editRefusal(paused, { allow_writes: false, can_edit_presentation: false })).toMatch(/can only read/u);
    const manager = { allow_writes: true, can_edit_presentation: true };
    expect(editRefusal(slots, manager)).toMatch(/manager of the operations home project.*fc settings set/u);
    expect(editRefusal({ ...slots, write_authority: { instance: 'instance_admin' } }, manager)).toMatch(
      /instance administrator/u,
    );
  });
});

describe('setting rows', () => {
  const row = (descriptor: SettingDescriptor, change: Partial<SettingDetail> = {}) => {
    const client = new QueryClient();
    const key = ['project_one'];
    client.setQueryData([...key, 'operator-settings', descriptor.key], {
      descriptor,
      value: descriptor.default,
      scope: 'default',
      instance: { revision: 0 },
      project: { revision: 0 },
      ...change,
    });
    const session = {
      actions: new BrowserActionMemory(),
      controller: new AbortController(),
      api: { browserCapabilities: { allow_writes: true, can_edit_presentation: true } },
    } as unknown as Session;
    try {
      return renderToStaticMarkup(
        <QueryClientProvider client={client}>
          <WorkspaceContext.Provider
            value={{
              session,
              key,
              home: '/projects/project_one',
              fail: () => {},
            }}
          >
            <SettingRow descriptor={descriptor} />
          </WorkspaceContext.Provider>
        </QueryClientProvider>,
      );
    } finally {
      client.clear();
    }
  };
  it('shows a name, what it does, a value and Change, with the rest closed', () => {
    const html = row(restack);
    expect(html).toContain('<h4>Auto-restack</h4><p>Automatically restack stacked review PRs.</p>');
    expect(html).toContain('<span class="setting-default">Off</span>');
    expect(html).not.toContain('Changed here');
    expect(html).toMatch(/aria-label="Change Auto-restack" aria-expanded="false">Change</u);
    expect(html).toContain('<div class="operator-setting-body" hidden="">');
    expect(html).toContain('Use the default (Off)');
    expect(html).not.toMatch(/revision|inherited/iu);
  });
  it('marks a changed value, offers the value it falls back to, and keeps a notice in view', () => {
    const html = row(restack, {
      value: 'on',
      scope: 'project',
      project: { value: 'on', revision: 2 },
      instance: { value: 'off', revision: 1 },
      notice: 'Needs a branch.',
    });
    expect(html).toContain('<h4>Auto-restack<span class="setting-changed">Changed here</span></h4>');
    expect(html).toContain('<span>On</span>');
    expect(html).toContain('Use the instance value (Off)');
    expect(html.indexOf('Needs a branch.')).toBeLessThan(html.indexOf('operator-setting-body'));
    // A value set for the whole instance was not changed here.
    expect(row(restack, { value: 'on', scope: 'instance' })).not.toContain('Changed here');
  });
  it('offers View where this page cannot change the setting', () => {
    const html = row(slots);
    expect(html).toContain('>View</button>');
    expect(html).not.toContain('>Save</button>');
  });
  it('asks for the worker that automatic reviews start as, and for no other setting', () => {
    const hosted = { ...restack, key: 'settings.review.automatic_hosted' };
    const on = row(hosted, { value: 'on', scope: 'project', project: { value: 'on', revision: 3 } });
    expect(on).toContain('aria-label="Authorizing worker"');
    // Nothing can be saved until one is chosen.
    expect(on).toMatch(/disabled="">Save</u);
    expect(row(restack)).not.toContain('Authorizing worker');
    const needs = (key: string, value: string, automatic_hosted = false, automatic_cli = false) =>
      needsAuthorizingWorker(`settings.review.${key}`, value, {
        project_id: 'project_one',
        revision: 1,
        paused_pulls: [],
        automatic_hosted,
        automatic_cli,
      });
    expect(needs('automatic_hosted', 'on')).toBe(true);
    expect(needs('automatic_cli', 'on')).toBe(true);
    // Switching one off still needs a worker while the other stays on.
    expect(needs('automatic_hosted', 'off', true, true)).toBe(true);
    expect(needs('automatic_cli', 'off', true, true)).toBe(true);
    expect(needs('automatic_hosted', 'off', true, false)).toBe(false);
    expect(needs('automatic_cli', 'off', false, true)).toBe(false);
    expect(needs('auto_enroll_authors', '[{"author":"one"}]')).toBe(true);
    expect(needs('auto_enroll_authors', '')).toBe(false);
    expect(needs('paused', 'on')).toBe(false);
  });
  it('writes values the way people read them and groups every key', () => {
    const seconds = { ...slots, type: 'integer', unit: 'seconds' } as const;
    for (const [value, text] of [
      ['0', '0 seconds'],
      ['1', '1 second'],
      ['60', '1 minute'],
      ['90', '90 seconds'],
      ['14400', '4 hours'],
      ['5400', '90 minutes'],
    ])
      expect(settingText(seconds, value)).toBe(text);
    expect(settingText({ ...slots, type: 'integer', unit: 'days' }, '30')).toBe('30 days');
    expect(settingText({ ...slots, type: 'integer', unit: 'percent' }, '90')).toBe('90%');
    expect(settingText({ ...slots, type: 'integer', unit: 'count' }, '2')).toBe('2');
    expect(settingText({ ...slots, type: 'text' }, 'develop')).toBe('develop');
    expect(settingText({ ...slots, type: 'text' }, '')).toBe('Not set');
    expect(settingText({ ...slots, type: 'text' }, 'cli,hosted')).toBe('CLI, Hosted');
    expect(settingText({ ...slots, type: 'text' }, '{"hosted":1,"cli":2}')).toBe('{"hosted":1,"cli":2}');
    expect(closedText({ ...slots, type: 'text' }, '[{"max_files":10}]')).toBe('Custom');
    expect(closedText({ ...slots, type: 'text' }, 'cli,hosted')).toBe('CLI, Hosted');
    expect(settingGroup('settings.inbox.reminder_first_seconds')).toBe('reminders');
    expect(settingGroup('settings.pages.pictures')).toBe('jobs');
  });
  it('splits a long section into cards and drops no setting', () => {
    const catalog = [...Object.keys(settingLabels), 'settings.review.brand_new'].map((key) => ({ ...restack, key }));
    const reviews = catalog.filter(({ key }) => settingGroup(key) === 'reviews');
    const cards = cardsOf(catalog, 'reviews', 'Reviews');
    expect(cards.map(({ title }) => title)).toEqual([
      'Starting reviews',
      'What a PR needs',
      'Order, stacks and branches',
      'Timing and limits',
      'Other',
    ]);
    expect(new Set(cards.flatMap(({ rows }) => rows))).toEqual(new Set(reviews));
    // Only a setting nobody has placed lands in Other.
    expect(cards.at(-1)?.rows.map(({ key }) => key)).toEqual(['settings.review.brand_new']);
    expect(cardsOf(catalog, 'health', 'Health').map(({ title }) => title)).toEqual(['Health']);
  });
  it('says in a closed row what the setting does, not how to write it', () => {
    expect(shortDescription('Most files, for example 2.5. Zero means no limit.')).toBe('Most files, for example 2.5.');
    expect(shortDescription('Fixed limits for new PRs as JSON, for example {"a":1}. More.')).toBe(
      'Fixed limits for new PRs.',
    );
  });
});
