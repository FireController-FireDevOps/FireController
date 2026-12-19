import { describe, expect, it } from 'vitest';
import { editRefusal } from './review-operator-settings';
import type { SettingDescriptor } from './api';

const restack: SettingDescriptor = {
  key: 'settings.review.auto_restack',
  type: 'enum',
  description: 'Automatically restack stacked review PRs.',
  default: 'off',
  values: ['on', 'off'],
  scopes: ['instance', 'project'],
  write_authority: { instance: 'instance_admin', project: 'project_admin' },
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
    expect(editRefusal(slots, { allow_writes: true, can_edit_presentation: true })).toMatch(/fc settings set/u);
  });
});
