import { expect, it } from 'vitest';
import { clearBrowserDrafts, hasBrowserDrafts, readDraft, saveDraft } from './browser-drafts';

it('restores unsent text only to the same login and target until sent or signed out', () => {
  const owner = { instanceID: 'one', projectID: 'p', login: 'me' };
  saveDraft(owner, 'send', 'hello');
  expect(readDraft({ ...owner }, 'send')).toBe('hello');
  for (const other of [{ instanceID: 'two' }, { projectID: 'q' }, { login: 'you' }, { login: undefined }]) {
    expect(readDraft({ ...owner, ...other }, 'send')).toBe('');
  }
  expect(readDraft(owner, 'reply')).toBe('');
  saveDraft(owner, 'send', '');
  expect(hasBrowserDrafts()).toBe(false);
  saveDraft(owner, 'send', 'new');
  clearBrowserDrafts();
  expect(readDraft(owner, 'send')).toBe('');
});
