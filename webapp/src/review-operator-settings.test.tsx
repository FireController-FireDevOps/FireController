import { describe, expect, it } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { editRefusal, SettingRow, settingGroup, settingText } from './review-operator-settings';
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
              ready: true,
              fail: () => {},
              selectWorker: () => {},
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
  it('shows a name, a value and Change on one line, with the rest closed', () => {
    const html = row(restack);
    expect(html).toContain('<h4>Auto-restack</h4><span class="operator-setting-default">Off</span>');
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
    expect(html).toContain('<h4>Auto-restack</h4><span>On</span>');
    expect(html).toContain('Use the instance value (Off)');
    expect(html.indexOf('Needs a branch.')).toBeLessThan(html.indexOf('operator-setting-body'));
  });
  it('offers View where this page cannot change the setting', () => {
    const html = row(slots);
    expect(html).toContain('>View</button>');
    expect(html).not.toContain('>Save</button>');
  });
  it('writes values the way people read them and groups every key', () => {
    expect(settingText({ ...slots, type: 'integer', unit: 'seconds' }, '60')).toBe('60 seconds');
    expect(settingText({ ...slots, type: 'integer', unit: 'percent' }, '90')).toBe('90%');
    expect(settingText({ ...slots, type: 'integer', unit: 'count' }, '2')).toBe('2');
    expect(settingText({ ...slots, type: 'text' }, 'develop')).toBe('develop');
    expect(settingText({ ...slots, type: 'text' }, '')).toBe('Not set');
    expect(settingGroup('settings.inbox.reminder_first_seconds')).toBe('reminders');
    expect(settingGroup('settings.pages.pictures')).toBe('jobs');
  });
});
