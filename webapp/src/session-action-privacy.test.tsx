import { expect, it } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import {
  BrowserActionMemory,
  DetachedActionNotice,
  detachBrowserActions,
  keptActionsOf,
  keepActions,
  nothingKept,
  takeKeptActions,
} from './browser-actions';

it('does not render private action details on the signed-out page', async () => {
  const actions = new BrowserActionMemory(() => 'secret-key');
  await actions
    .run(
      'private-slot',
      { body: 'only for one' },
      async () => {
        throw Error('lost');
      },
      new AbortController().signal,
    )
    .catch(() => {});
  const recovery = detachBrowserActions({ actions, login: 'one', instanceId: 'service', project: { id: 'project' } })!;
  const html = renderToStaticMarkup(<DetachedActionNotice recovery={recovery} discard={() => {}} />);
  expect(html).toContain('Access ended');
  expect(html).not.toMatch(/only for one|secret-key|private-slot|Show what is waiting/);
});

it('never treats a missing login as proof of the same identity', async () => {
  const actions = new BrowserActionMemory(() => 'secret-key');
  await actions
    .run(
      'private-slot',
      { body: 'only for one' },
      async () => {
        throw Error('lost');
      },
      new AbortController().signal,
    )
    .catch(() => {});
  const recovery = detachBrowserActions({
    actions,
    login: undefined,
    instanceId: 'service',
    project: { id: 'project' },
  })!;
  const kept = keepActions(nothingKept, undefined, recovery);
  expect(keptActionsOf(kept, undefined)).toBeNull();
  expect(takeKeptActions(kept, undefined).others).toContain(recovery);
});
