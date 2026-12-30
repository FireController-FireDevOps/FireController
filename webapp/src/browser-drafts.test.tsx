import { afterEach, expect, it, vi } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { clearBrowserDrafts, saveDraft } from './browser-drafts';
import { BrowserActionMemory, MessageComposer } from './browser-actions';

const fixture = vi.hoisted(() => ({ states: [] as unknown[], session: {} as Record<string, unknown> }));
vi.mock('react', async (original) => ({
  ...(await original<typeof import('react')>()),
  useState: (initial: unknown) => [
    fixture.states.length ? fixture.states.shift() : typeof initial === 'function' ? initial() : initial,
    vi.fn(),
  ],
}));
vi.mock('@tanstack/react-query', () => ({
  useQueryClient: () => ({ invalidateQueries: vi.fn() }),
  useQuery: () => ({ data: undefined }),
}));
vi.mock('./workspace', () => ({
  useWorkspace: () => ({ session: fixture.session, key: ['fixture'], home: '/projects/fixture', fail: vi.fn() }),
  signalFor: (_session: unknown, signal: AbortSignal) => signal,
}));
afterEach(() => {
  fixture.states = [];
  clearBrowserDrafts();
});
it('retains the update guard when an unsent message composer is collapsed without storing its content', () => {
  fixture.session = {
    api: { browserCapabilities: { allow_writes: true } },
    actions: new BrowserActionMemory(),
    controller: new AbortController(),
  };
  fixture.states = [false, 'recipient', 'Private unsent draft', ''];
  const html = renderToStaticMarkup(<MessageComposer worker={{ worker_id: 'worker', name: 'Builder' }} />);
  expect(html).toContain('data-browser-dirty="true"');
  expect(html).not.toContain('<form');
  expect(html).not.toContain('Private unsent draft');
});
it('leaves a pristine collapsed composer safe for automatic updates', () => {
  fixture.session = {
    api: { browserCapabilities: { allow_writes: true } },
    actions: new BrowserActionMemory(),
    controller: new AbortController(),
  };
  expect(renderToStaticMarkup(<MessageComposer worker={{ worker_id: 'worker', name: 'Builder' }} />)).toContain(
    'data-browser-dirty="false"',
  );
});

it('does not treat a recipient retained after a confirmed send as another unsent message', () => {
  fixture.session = {
    api: { browserCapabilities: { allow_writes: true } },
    actions: new BrowserActionMemory(),
    controller: new AbortController(),
  };
  fixture.states = [false, 'recipient', '', 'recipient'];
  expect(renderToStaticMarkup(<MessageComposer worker={{ worker_id: 'worker', name: 'Builder' }} />)).toContain(
    'data-browser-dirty="false"',
  );
});

it('restores the message and recipient after reconnecting only with the same login', () => {
  const binding = { instanceID: 'service', projectID: 'project', login: 'writer' };
  const slot = JSON.stringify(['worker', 'send', 'new']);
  saveDraft(binding, slot, 'Unsent text');
  saveDraft(binding, slot + '-recipient', 'other-worker');
  const reconnect = (login: string) => {
    fixture.session = {
      project: { id: binding.projectID },
      binding: { ...binding, login },
      api: { browserCapabilities: { allow_writes: true } },
      actions: new BrowserActionMemory(),
      controller: new AbortController(),
    };
    return renderToStaticMarkup(<MessageComposer expanded worker={{ worker_id: 'worker', name: 'Builder' }} />);
  };
  expect(reconnect('another')).not.toMatch(/Unsent text|other-worker/u);
  expect(reconnect('writer')).toContain('Unsent text');
  expect(reconnect('writer')).toContain('other-worker');
  clearBrowserDrafts();
  expect(reconnect('writer')).not.toMatch(/Unsent text|other-worker/u);
});
