import { useState } from 'react';
import type { BrowserSessionBinding } from './browser-session';

// Unsent text survives losing the connection in this tab. It never enters
// browser storage, a different login, or the automatic action retry path.
const drafts = new Map<string, { text: string }>();
export type DraftOwner = Pick<BrowserSessionBinding, 'instanceID' | 'projectID'> & { login?: string };

function key(owner: DraftOwner, slot: string) {
  return JSON.stringify([owner.instanceID, owner.projectID, owner.login, slot]);
}

export function readDraft(owner: DraftOwner, slot: string) {
  return owner?.login ? (drafts.get(key(owner, slot))?.text ?? '') : '';
}

export function saveDraft(owner: DraftOwner, slot: string, text: string) {
  if (!owner?.login) return;
  if (text) drafts.set(key(owner, slot), { text });
  else drafts.delete(key(owner, slot));
}

// A receipt can arrive after the composer unmounts. Remove only the
// entries that existed at submission, even if a new draft has identical text.
export function draftConfirmation(owner: DraftOwner | undefined, slot: string) {
  if (!owner?.login) return;
  const submitted = [slot, slot + '-recipient']
    .map((field) => key(owner, field))
    .map((id) => [id, drafts.get(id)] as const);
  return () => {
    for (const [id, draft] of submitted) {
      if (draft && drafts.get(id) === draft) drafts.delete(id);
    }
  };
}

export function clearBrowserDrafts() {
  drafts.clear();
}
export function hasBrowserDrafts() {
  return drafts.size > 0;
}

export function useBrowserDraft(owner: DraftOwner, slot: string) {
  const [text, setText] = useState('');
  function write(value: string) {
    saveDraft(owner, slot, value);
    setText(value);
  }
  // Reconnecting while a send is running can mount a new view before
  // the receipt. Its action subscription re-renders when the send completes.
  return [owner?.login ? readDraft(owner, slot) : text, write] as const;
}
