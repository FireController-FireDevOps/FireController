import { BrowserActionMemory } from './browser-actions';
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

it('clears the sent draft even if access ends before confirmation', async () => {
  const binding = { login: 'one', instanceID: 'service', projectID: 'project' };
  const actions = new BrowserActionMemory(() => 'sent-key');
  const signal = new AbortController();
  saveDraft(binding, 'slot', 'sent');
  saveDraft(binding, 'slot-recipient', 'recipient');
  const pending = actions.run('slot', { body: 'sent' }, async () => true, signal.signal, binding);
  signal.abort();
  await pending;
  expect(readDraft(binding, 'slot')).toBe('');
  expect(readDraft(binding, 'slot-recipient')).toBe('');
});

it('leaves uncertain drafts and newer edits intact', async () => {
  const owner = { login: 'one', instanceID: 'service', projectID: 'project' };
  const actions = new BrowserActionMemory(() => 'sent-key');
  const signal = new AbortController().signal;
  saveDraft(owner, 'slot', 'sent');
  await expect(
    actions.run(
      'slot',
      {},
      async () => {
        throw Error('lost');
      },
      signal,
      owner,
    ),
  ).rejects.toThrow('lost');
  expect(readDraft(owner, 'slot')).toBe('sent');
  const pending = actions.run('slot', {}, async () => true, signal, owner);
  clearBrowserDrafts();
  saveDraft(owner, 'slot', 'sent');
  await pending;
  expect(readDraft(owner, 'slot')).toBe('sent');
  clearBrowserDrafts();
});

it('retains a replacement draft created before an uncertain action is retried', async () => {
  const owner = { login: 'one', instanceID: 'service', projectID: 'retry-project' };
  const actions = new BrowserActionMemory(() => 'original-key');
  const signal = new AbortController().signal;
  saveDraft(owner, 'slot', 'original');
  await expect(
    actions.run(
      'slot',
      { body: 'original' },
      async () => {
        throw Error('lost');
      },
      signal,
      owner,
    ),
  ).rejects.toThrow('lost');
  saveDraft(owner, 'slot', 'replacement');
  await actions.run(
    'slot',
    { body: 'replacement' },
    async (input) => {
      expect(input.body).toBe('original');
      return true;
    },
    signal,
    owner,
  );
  expect(readDraft(owner, 'slot')).toBe('replacement');
  clearBrowserDrafts();
});
