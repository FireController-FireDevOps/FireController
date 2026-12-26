import { useState } from 'react';
import type { BrowserSessionBinding } from './browser-session';

// Unsent text survives losing the connection in this tab. It never enters
// browser storage, a different login, or the automatic action retry path.
const drafts = new Map<string, string>();
type Owner = Pick<BrowserSessionBinding, 'instanceID' | 'projectID' | 'login'>;

function key(owner: Owner, slot: string) {
  return JSON.stringify([owner.instanceID, owner.projectID, owner.login, slot]);
}

export function readDraft(owner: Owner, slot: string) {
  return owner?.login ? (drafts.get(key(owner, slot)) ?? '') : '';
}

export function saveDraft(owner: Owner, slot: string, text: string) {
  if (!owner?.login) return;
  if (text) drafts.set(key(owner, slot), text);
  else drafts.delete(key(owner, slot));
}

export function clearBrowserDrafts() {
  drafts.clear();
}
export function hasBrowserDrafts() {
  return drafts.size > 0;
}

export function useBrowserDraft(owner: Owner, slot: string) {
  const [text, setText] = useState(() => readDraft(owner, slot));
  function write(value: string) {
    setText(value);
    saveDraft(owner, slot, value);
  }
  return [text, write] as const;
}
