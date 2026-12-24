import { describe, expect, it, vi } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter } from 'react-router';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { ConversationMessages, Inbox } from './App';
import { BrowserActionMemory } from './browser-actions';
import { WorkspaceContext, type Session } from './workspace';
import type { InboxItem, Message } from './types';

const at = '2026-10-15T12:00:00Z';
const controller: Message = {
  kind: 'report',
  origin_kind: 'controller',
  id: 'message_one',
  conversation_id: 'conversation_one',
  sender_worker_id: '',
  recipient_worker_id: 'worker_one',
  body: '**Review ready**\n\n[Read evidence](https://example.com/proof)\n\n<script>unsafe()</script>\n\n![Remote](https://example.com/image.png)',
  created_at: at,
};
function render(message: Message, inbox = false, writes = true, flags = { seen: false, acknowledged: false }) {
  const client = new QueryClient(),
    key = ['fc', 'session', 'instance_one', 'project_one', 'worker_one'];
  const item: InboxItem = {
    ...message,
    preview: '**Review ready** <script>literal</script>',
    preview_truncated: false,
    ...flags,
  };
  client.setQueryData([...key, 'thread', message.conversation_id, ''], {
    conversation_id: message.conversation_id,
    root_message_id: message.id,
    items: [message],
    has_more: false,
  });
  client.setQueryData([...key, 'inbox', ''], { items: [item], has_more: false });
  const older = {
    ...item,
    id: 'message_older',
    conversation_id: 'conversation_older',
    preview: 'Handled long ago',
    seen: true,
    acknowledged: true,
  };
  client.setQueryData([...key, 'inbox', '', 'all'], { items: [item, older], has_more: false });
  client.setQueryData([...key, 'workers', ''], {
    items: [{ id: 'worker_sender', project_id: 'project_one', name: 'Builder' }],
    has_more: false,
  });
  const api = {
    browserCapabilities: { allow_writes: writes, can_edit_presentation: false },
    sendMessage: vi.fn(),
  };
  const session = {
    project: { id: 'project_one' },
    worker: { id: 'worker_one', project_id: 'project_one', name: 'Recipient' },
    controller: new AbortController(),
    api,
    actions: new BrowserActionMemory(),
  } as unknown as Session;
  try {
    const html = renderToStaticMarkup(
      <MemoryRouter initialEntries={['/projects/project_one/inbox?worker_id=worker_one']}>
        <QueryClientProvider client={client}>
          <WorkspaceContext.Provider
            value={{ session, key, home: '/projects/project_one', selectWorker: vi.fn(), fail: vi.fn(), ready: true }}
          >
            {inbox ? <Inbox /> : <ConversationMessages id={message.conversation_id} />}
          </WorkspaceContext.Provider>
        </QueryClientProvider>
      </MemoryRouter>,
    );
    return { html, api };
  } finally {
    client.clear();
  }
}
describe('Controller notifications in existing message views', () => {
  it('labels the inbox author Controller without a fake worker identity, and only the agent clears its messages', () => {
    const { html, api } = render(controller, true);
    expect(html).toContain('<strong>Controller</strong>');
    expect(html).toContain('aria-label="Read conversation from Controller"');
    expect(html).toContain('>Report</span>');
    expect(html).toContain('>Unread</span>');
    expect(html).not.toMatch(/Mark seen|>Acknowledge</u);
    expect(html).toContain('**Review ready** &lt;script&gt;literal&lt;/script&gt;');
    expect(html).not.toContain('title=""');
    expect(html).not.toContain('>Reply</button>');
    expect(api.sendMessage).not.toHaveBeenCalled();
    const settled = render(controller, true, true, { seen: true, acknowledged: true }).html;
    expect(settled).toContain('Acknowledged');
  });
  it('lists waiting messages first, and each message once', () => {
    const { html } = render(controller, true);
    expect(html.match(/inbox\/conversation_one"/g)).toHaveLength(1);
    expect(html.indexOf('conversation_one')).toBeLessThan(html.indexOf('Other messages, newest first'));
    expect(html.indexOf('Handled long ago')).toBeGreaterThan(html.indexOf('Other messages, newest first'));
  });
  it('shows how long ago a message was sent, with the exact time on hover', () => {
    vi.useFakeTimers({ now: Date.parse(at) + 3 * 3600000 });
    try {
      for (const inbox of [true, false]) {
        const { html } = render(controller, inbox);
        expect(html).toContain(`title="Sent: ${new Date(at).toLocaleString()}">3h 0m ago</time>`);
      }
    } finally {
      vi.useRealTimers();
    }
  });
  it('renders a safe Markdown Controller conversation and recipient name with no reply composer for a writer', () => {
    const { html, api } = render(controller);
    expect(html).toContain('<strong>Controller<span class="message-direction">');
    expect(html).toContain('Recipient');
    expect(html).toContain('<strong>Review ready</strong>');
    expect(html).toContain('href="https://example.com/proof"');
    expect(html).toContain('&lt;script&gt;');
    expect(html).not.toMatch(/<script|<img|<textarea|>Reply</u);
    expect(api.sendMessage).not.toHaveBeenCalled();
  });
  it('identifies the retired worker and the actor in both message views', () => {
    const forwarded = {
      ...controller,
      forwarded_on_retirement: {
        from_worker_id: 'worker_retired',
        actor_worker_id: 'worker_one',
        actor_id: 'principal_one',
      },
    };
    for (const inbox of [false, true]) {
      const { html } = render(forwarded, inbox);
      expect(html).toContain('Forwarded when');
      expect(html).toContain('worker_retired');
      expect(html).toContain('was retired by');
      expect(html).toContain('worker_one');
    }
  });
  it('preserves worker author labels and reply controls, and respects read-only sessions', () => {
    const worker = { ...controller, sender_worker_id: 'worker_sender' };
    delete worker.origin_kind;
    const ordinary = render(worker).html;
    expect(ordinary).toContain('title="worker_sender">Builder');
    expect(ordinary).toContain('>Reply</button>');
    expect(render(worker, false, false).html).not.toContain('>Reply</button>');
    const readOnly = render(controller, true, false).html;
    expect(readOnly).toContain('Read conversation from Controller');
  });
  it.each(['open', 'answered', 'closed'] as const)('shows question state %s', (state) => {
    const question: Message = {
      ...controller,
      origin_kind: undefined,
      sender_worker_id: 'worker_sender',
      kind: 'question',
      question_state: state,
      ...(state === 'closed' ? { close_reason: 'Superseded by <later work>' } : {}),
    };
    for (const inbox of [true, false]) {
      const open = state === 'open';
      const { html } = render(question, inbox, true, { seen: !open, acknowledged: !open });
      expect(html).toContain(
        `Question<span class="review-detail-gap">, </span>${state[0].toUpperCase()}${state.slice(1)}`,
      );
      if (state === 'closed' && !inbox) expect(html).toContain('Superseded by &lt;later work&gt;');
      if (!inbox) expect(html).toContain('>Reply</button>');
    }
  });
});
