import { renderToStaticMarkup } from 'react-dom/server';
import { beforeEach, expect, it, vi } from 'vitest';
import type { BrowserMessageReceipt } from './api';
import { AskAboutThis } from './page-questions';

const fixture = vi.hoisted(() => ({ notice: '', sent: [] as ((receipt: unknown) => Promise<void>)[] }));
// The page's own notice is the first state; the others follow it.
vi.mock('react', async (original) => {
  const react = await original<typeof import('react')>();
  let first = true;
  return {
    ...react,
    useState: (initial: unknown) => {
      if (!first) return [typeof initial === 'function' ? initial() : initial, vi.fn()];
      first = false;
      queueMicrotask(() => (first = true));
      return [fixture.notice, (value: string) => (fixture.notice = value)];
    },
  };
});
vi.mock('./browser-actions', () => ({
  useActionRevision: () => {},
  ActionNotice: ({ children }: { children?: unknown }) => children ?? null,
  useBrowserAction: (_slot: string, _send: unknown, sent: (receipt: unknown) => Promise<void>) => {
    fixture.sent.push(sent);
    return { locked: false, busy: false };
  },
}));
vi.mock('@tanstack/react-query', () => ({
  useQuery: () => ({
    data: {
      to: { kind: 'holder', worker_name: 'Scout' },
      items: [
        {
          conversation_id: 'c',
          mine: true,
          questions: [{ id: 'q', question: 'Why?', state: 'answered', replies: [] }],
        },
      ],
    },
  }),
  useQueryClient: () => ({ invalidateQueries: vi.fn() }),
}));
vi.mock('./workspace', () => ({
  ReadState: ({ children }: { children: unknown }) => children,
  signalFor: vi.fn(),
  useWorkspace: () => ({
    session: {
      api: { browserCapabilities: { allow_writes: true } },
      project: { id: 'p' },
      actions: { get: () => undefined },
    },
    key: ['k'],
  }),
}));
vi.mock('./relative-time', () => ({ RelativeTime: () => null }));

const receipt: BrowserMessageReceipt = { id: 'm', conversation_id: 'c', outcome: 'sent' };
const render = async () => {
  fixture.sent = [];
  const html = renderToStaticMarkup(<AskAboutThis page="job" pageId="12" />);
  await Promise.resolve();
  return html;
};
beforeEach(() => {
  fixture.notice = '';
});

it('says that the agent is asleep, until the next message reaches somebody', async () => {
  expect(await render()).not.toContain('Message sent.');
  const worker_notice = { worker_id: 'w', state: 'paused' as const, message: 'The agent on this job is paused.' };
  await fixture.sent[0]({ ...receipt, worker_notice });
  expect(await render()).toContain('Message sent. The agent on this job is paused.');
  await fixture.sent[0](receipt);
  expect(await render()).not.toContain('Message sent.');
});
