import { describe, expect, it, vi } from 'vitest';
import { expectEnabledRetry } from './retry-button.test-support';
import { renderToStaticMarkup } from 'react-dom/server';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { ApiError } from './api';
import {
  ActionRecoveryDetails,
  BrowserActionMemory,
  DetachedActionNotice,
  MessageComposer,
  actionEndsAccess,
  detachBrowserActions,
  keepActions,
  keptActionCount,
  keptActionsOf,
  nothingKept,
  OtherLoginActionNotice,
  takeKeptActions,
  recoverBrowserActions,
} from './browser-actions';
import type { InboxItem, Message } from './types';

const context = vi.hoisted(() => ({ value: {} as Record<string, unknown> }));
vi.mock('./workspace', () => ({
  useWorkspace: () => context.value,
  signalFor: (session: { controller: AbortController }, signal: AbortSignal) =>
    AbortSignal.any([session.controller.signal, signal]),
}));
function workspace(
  allowWrites = true,
  worker = 'worker_one',
  actions = new BrowserActionMemory(() => 'test_key'),
  retired = false,
) {
  const api = {
    browserCapabilities: { allow_writes: allowWrites, can_edit_presentation: false },
    sendMessage: vi.fn(),
  };
  context.value = {
    session: {
      project: { id: 'project_one' },
      nonce: 'session',
      instanceId: 'instance_one',
      api,
      actions,
      controller: new AbortController(),
      worker: worker ? { id: worker, name: 'Worker', retired } : null,
    },
    key: ['test', worker],
    home: '/projects/project_one',
    fail: vi.fn(),
  };
  return api;
}
function render(value: React.ReactNode, client = new QueryClient()) {
  return renderToStaticMarkup(<QueryClientProvider client={client}>{value}</QueryClientProvider>);
}
const item: InboxItem = {
  kind: 'report',
  id: 'message_one',
  conversation_id: 'conversation_one',
  sender_worker_id: 'worker_sender',
  recipient_worker_id: 'worker_one',
  preview: 'Read only',
  preview_truncated: false,
  seen: false,
  acknowledged: false,
  created_at: '2026-10-17T01:00:00Z',
};

const composing = { worker_id: 'worker_one', name: 'Builder' };
describe('explicit browser actions', () => {
  it('deduplicates simultaneous submission and retains exact worker/body/key across unknown retry', async () => {
    let count = 0;
    const actions = new BrowserActionMemory(() => `key_${++count}`);
    const input = {
      worker: 'worker_one',
      recipient: 'worker_two',
      body: 'Original <literal>',
      replyTo: 'message_one',
      config: { name: 'Frozen' },
    };
    let reject!: (error: unknown) => void;
    const execute = vi.fn(
      () =>
        new Promise<unknown>((_, fail) => {
          reject = fail;
        }),
    );
    const signal = new AbortController().signal;
    const first = actions.run('worker_one/reply', input, execute, signal);
    const second = actions.run('worker_one/reply', { ...input, body: 'Changed double click' }, execute, signal);
    expect(first).toBe(second);
    input.body = 'Later draft';
    input.config.name = 'Later setting';
    await Promise.resolve();
    reject(new ApiError('connection_failed', 'PRIVATE_TRANSPORT_DETAIL', 0, true));
    await expect(first).rejects.toMatchObject({ outcomeUnknown: true });
    expect(execute).toHaveBeenCalledTimes(1);
    expect(actions.get('worker_one/reply')).toMatchObject({
      key: 'key_1',
      input: { worker: 'worker_one', body: 'Original <literal>', config: { name: 'Frozen' } },
      uncertain: true,
    });
    const retry = vi.fn(async (value: typeof input, key: string) => ({ value, key }));
    const result = await actions.run(
      'worker_one/reply',
      { ...input, worker: 'worker_wrong', body: 'Must not replace' },
      retry,
      signal,
    );
    expect(result).toMatchObject({
      key: 'key_1',
      value: { worker: 'worker_one', recipient: 'worker_two', body: 'Original <literal>', replyTo: 'message_one' },
    });
    expect(count).toBe(1);
    expect(actions.get('worker_one/reply')).toBeUndefined();
  });
  it('retains original action custody when a retry is refused after an unknown outcome', async () => {
    const memory = new BrowserActionMemory(() => 'original_key');
    const signal = new AbortController().signal;
    const input = { body: 'original' };
    await expect(
      memory.run(
        'send',
        input,
        async () => {
          throw new ApiError('connection_failed', 'lost response', 0, true);
        },
        signal,
      ),
    ).rejects.toMatchObject({ outcomeUnknown: true });
    await expect(
      memory.run(
        'send',
        { body: 'new draft' },
        async () => {
          throw new ApiError('forbidden', 'refused', 403);
        },
        signal,
      ),
    ).rejects.toMatchObject({ status: 403 });
    expect(memory.get('send')).toMatchObject({ key: 'original_key', input, uncertain: true });
    const execute = vi.fn(async (value, key) => ({ value, key }));
    await expect(memory.run('send', { body: 'new draft' }, execute, signal)).resolves.toEqual({
      value: input,
      key: 'original_key',
    });
    expect(memory.unresolved).toBe(0);
  });

  it('releases an uncertain access change only when the server confirms the grant changed', async () => {
    const memory = new BrowserActionMemory(() => 'access_key');
    const signal = new AbortController().signal;
    const slot = JSON.stringify(['credential-access', 'credential_one']);
    const input = { expected: ['read'], permissions: ['manage'], actsAs: '', actor: '' };
    const refuse = (error: ApiError) =>
      expect(memory.run(slot, input, () => Promise.reject(error), signal)).rejects.toBe(error);
    await refuse(new ApiError('connection_failed', 'lost', 0, true));
    const original = memory.get(slot);
    expect(original?.uncertain).toBe(true);
    await refuse(new ApiError('idempotency_conflict', 'conflict', 409));
    expect(memory.get(slot)).toBe(original);
    await refuse(new ApiError('credential_permissions_changed', 'uncertain', 409, true));
    expect(memory.get(slot)).toBe(original);
    await refuse(new ApiError('credential_permissions_changed', 'changed', 409));
    expect(memory.unresolved).toBe(0);
  });

  it('notifies a remounted view when a deferred pending action becomes uncertain without changing the unresolved count', async () => {
    const actions = new BrowserActionMemory(() => 'original_key');
    const slot = JSON.stringify(['worker_one', 'send', 'new']);
    const input = { worker: 'worker_one', recipient: 'worker_two', body: 'Original pending message', replyTo: '' };
    let reject!: (error: unknown) => void;
    const firstView = vi.fn();
    const unmount = actions.subscribe(firstView);
    const pending = actions.run(
      slot,
      input,
      () =>
        new Promise((_, fail) => {
          reject = fail;
        }),
      new AbortController().signal,
    );
    await Promise.resolve();
    expect(firstView).toHaveBeenCalledTimes(1);
    expect(actions.get(slot)?.running).toBe(true);
    const mountedRevision = actions.revision;
    unmount();
    const remountedView = vi.fn();
    const unsubscribe = actions.subscribe(remountedView);
    reject(new ApiError('connection_failed', 'Unknown after view change', 0, true));
    await expect(pending).rejects.toMatchObject({ outcomeUnknown: true });
    expect(actions.unresolved).toBe(1);
    expect(actions.revision).toBeGreaterThan(mountedRevision);
    expect(firstView).toHaveBeenCalledTimes(1);
    expect(remountedView).toHaveBeenCalledTimes(1);
    expect(actions.get(slot)).toMatchObject({ running: false, uncertain: true, key: 'original_key', input });
    workspace(true, 'worker_one', actions);
    const html = render(<MessageComposer worker={composing} />);
    expectEnabledRetry(html);
    expect(html).not.toContain('Sending…');
    expect(html).toContain('Original pending message');
    const retry = vi.fn(async (value: typeof input, key: string) => ({ value, key }));
    await expect(
      actions.run(slot, { ...input, body: 'Replacement draft' }, retry, new AbortController().signal),
    ).resolves.toEqual({ value: input, key: 'original_key' });
    expect(remountedView).toHaveBeenCalledTimes(3);
    expect(actions.unresolved).toBe(0);
    unsubscribe();
  });
  it('isolates worker slots, retains canceled possible commits and never invokes work for an already closed view', async () => {
    const actions = new BrowserActionMemory(() => 'retained_key');
    const controller = new AbortController();
    const failure = new ApiError('cancelled', 'Detached', 0, true);
    await expect(
      actions.run(
        'worker_one/send',
        { worker: 'worker_one', body: 'Private' },
        async () => {
          controller.abort();
          throw failure;
        },
        controller.signal,
      ),
    ).rejects.toBe(failure);
    expect(actions.get('worker_one/send')).toMatchObject({ uncertain: true });
    expect(actions.get('worker_two/send')).toBeUndefined();
    const never = vi.fn(async () => null);
    await expect(actions.run('worker_two/send', {}, never, controller.signal)).rejects.toMatchObject({
      code: 'cancelled',
    });
    expect(never).not.toHaveBeenCalled();
    expect(actions.get('worker_one/send')).toBeDefined();
    const differentProject = new BrowserActionMemory();
    expect(differentProject.get('worker_one/send')).toBeUndefined();
  });
  it('bounds unresolved memory and releases known refusals without treating action403 as logout', async () => {
    const actions = new BrowserActionMemory(() => 'key');
    const signal = new AbortController().signal;
    await expect(
      actions.run(
        'denied',
        {},
        async () => {
          throw new ApiError('forbidden', 'Recipient denied', 403);
        },
        signal,
      ),
    ).rejects.toMatchObject({ status: 403 });
    expect(actions.get('denied')).toBeUndefined();
    expect(actionEndsAccess(new ApiError('forbidden', 'No action permission', 403))).toBe(false);
    expect(actionEndsAccess(new ApiError('unauthorized', 'Revoked', 401))).toBe(true);
    expect(actionEndsAccess(new ApiError('instance_mismatch', 'Changed', 409))).toBe(true);
    for (let i = 0; i < 32; i++)
      await actions
        .run(
          `slot_${i}`,
          {},
          async () => {
            throw new ApiError('connection_failed', 'Uncertain', 0, true);
          },
          signal,
        )
        .catch(() => {});
    const never = vi.fn(async () => null);
    await expect(actions.run('overflow', {}, never, signal)).rejects.toMatchObject({ code: 'action_capacity' });
    expect(never).not.toHaveBeenCalled();
  });
  it('renders no mutation controls or calls for a read-only sign-in', () => {
    const api = workspace(false);
    expect(render(<MessageComposer worker={composing} />)).toBe('');
    expect(api.sendMessage).not.toHaveBeenCalled();
  });
  it('does not offer new message or reply from a retired historical selection', () => {
    const api = workspace(true, 'worker_one', undefined, true);
    const reply = {
      kind: 'report',
      id: item.id,
      conversation_id: item.conversation_id,
      sender_worker_id: 'worker_sender',
      recipient_worker_id: 'worker_one',
      body: 'History',
      created_at: item.created_at,
    } as Message;
    expect(
      render(
        <>
          <MessageComposer worker={{ ...composing, retired: true }} />
          <MessageComposer reply={reply} worker={{ ...composing, retired: true }} />
        </>,
      ),
    ).toBe('');
    expect(api.sendMessage).not.toHaveBeenCalled();
  });
  it('restores locked retry content in its original worker view', async () => {
    const actions = new BrowserActionMemory(() => 'original_key');
    const input = {
      worker: 'worker_one',
      recipient: 'worker_two',
      body: 'Exact <script>literal</script>',
      replyTo: '',
    };
    await actions
      .run(
        JSON.stringify(['worker_one', 'send', 'new']),
        input,
        async () => {
          throw new ApiError('connection_failed', 'PRIVATE_ERROR', 0, true);
        },
        new AbortController().signal,
      )
      .catch(() => {});
    workspace(true, 'worker_one', actions);
    const client = new QueryClient();
    const show = (id: string) => {
      client.setQueryData(['fc', 'session', 'instance_one', 'project_one', 'computers'], {
        items: [{ codex: { held: true }, hold_until: Math.floor(Date.now() / 1000) + 60, waiting_workers: [id] }],
      });
      return render(<MessageComposer worker={composing} />, client);
    };
    expect(show('worker_one')).not.toContain('Codex is out of usage');
    const html = show('worker_two');
    expect(html).toContain('Codex is out of usage');
    expectEnabledRetry(html);
    expect(html).toContain('Exact &lt;script&gt;literal&lt;/script&gt;');
    expect(html).toContain('disabled=""');
    expect(html).not.toContain('PRIVATE_ERROR');
    expect(html).not.toContain('<script>');
  });
});

describe('actions kept after access ends', () => {
  it('keeps a possibly committed action past the old connection and adopts it only on a matching connection with changes enabled', async () => {
    const actions = new BrowserActionMemory(() => 'retained_key');
    const slot = JSON.stringify(['worker_one', 'send', 'new']);
    const input = { worker: 'worker_one', recipient: 'worker_two', body: 'Original <literal>', replyTo: '' };
    const old = new AbortController();
    let reject!: (error: unknown) => void;
    const pending = actions.run(
      slot,
      input,
      () =>
        new Promise((_, fail) => {
          reject = fail;
        }),
      old.signal,
    );
    await Promise.resolve();
    const recovery = detachBrowserActions({
      project: { id: 'project_one', handle: 'one' },
      instanceId: 'instance_one',
      login: 'login_one',
      actions,
    });
    expect(recovery).not.toBeNull();
    old.abort();
    reject(new ApiError('cancelled', 'PRIVATE_OLD_TRANSPORT', 0, true));
    await expect(pending).rejects.toMatchObject({ outcomeUnknown: true });
    expect(recovery?.actions.get(slot)).toMatchObject({ key: 'retained_key', input, uncertain: true });
    for (const [project, instance, allowed] of [
      ['project_other', 'instance_one', true],
      ['project_one', 'instance_other', true],
      ['project_one', 'instance_one', false],
    ] as const) {
      expect(() => recoverBrowserActions(recovery, project, instance, allowed)).toThrow();
      expect(recovery?.actions.unresolved).toBe(1);
    }
    const fresh = recoverBrowserActions(recovery, 'project_one', 'instance_one', true);
    expect(fresh).toBe(actions);
    const send = vi.fn(async (value: typeof input, key: string) => ({ value, key }));
    await expect(
      fresh?.run(slot, { ...input, body: 'Wrong new draft' }, send, new AbortController().signal),
    ).resolves.toEqual({ value: input, key: 'retained_key' });
    expect(actions.unresolved).toBe(0);
  });

  it('has nothing to keep when every action finished', () => {
    const actions = new BrowserActionMemory();
    expect(
      detachBrowserActions({ project: { id: 'project_one' }, instanceId: 'instance_one', login: 'login_one', actions }),
    ).toBeNull();
    expect(recoverBrowserActions(null, 'project_one', 'instance_one', true)).toBeUndefined();
  });

  it('keeps each login its own actions and never offers them to another', async () => {
    const left = async (login: string, body: string) => {
      const actions = new BrowserActionMemory(() => 'key_' + login);
      const lost = async () => {
        throw new ApiError('connection_failed', 'lost', 0, true);
      };
      await actions.run('slot', { body }, lost, new AbortController().signal).catch(() => {});
      return detachBrowserActions({ project: { id: 'project_one' }, instanceId: 'instance_one', login, actions })!;
    };
    const one = await left('one', 'Text of one');
    const two = await left('two', 'Text of two');
    let kept = keepActions(nothingKept, 'one', one);
    expect(kept.shown).toBe(one);
    // Login two signs in: it gets nothing, and only hears that something waits.
    expect(keptActionsOf(kept, 'two')).toBeNull();
    kept = takeKeptActions(kept, 'two');
    expect(kept).toEqual({ shown: null, others: [one] });
    const html = render(<OtherLoginActionNotice kept={kept} discard={vi.fn()} />);
    expect(html).toContain('Another login left a change');
    expect(html).not.toMatch(/Text of one|key_one|slot/);
    // Two loses access with its own unknown result, then without any.
    expect(keepActions(kept, 'two', two)).toEqual({ shown: two, others: [one] });
    expect(keptActionCount(keepActions(kept, 'two', two))).toBe(2);
    expect(keepActions(kept, 'two', null)).toEqual({ shown: null, others: [one] });
    // One signs in again and takes back exactly its own.
    kept = keepActions(kept, 'two', two);
    expect(keptActionsOf(kept, 'one')).toBe(one);
    expect(takeKeptActions(kept, 'one')).toEqual({ shown: null, others: [two] });
    expect(render(<OtherLoginActionNotice kept={nothingKept} discard={vi.fn()} />)).toBe('');
  });

  it('shows the kept action without the old connection error', async () => {
    const actions = new BrowserActionMemory(() => 'retained_key');
    await actions
      .run(
        'slot',
        { body: 'Original <script>literal</script>' },
        async () => {
          throw new ApiError('connection_failed', 'PRIVATE_OLD_TRANSPORT', 0, true);
        },
        new AbortController().signal,
      )
      .catch(() => {});
    const recovery = detachBrowserActions({
      project: { id: 'project_one' },
      instanceId: 'instance_one',
      login: 'login_one',
      actions,
    })!;
    const notice = render(<DetachedActionNotice recovery={recovery} discard={vi.fn()} />);
    expect(notice).toContain('Access ended');
    expect(notice).toContain('Nothing is sent automatically');
    expect(notice).not.toMatch(/retained_key|Original|PRIVATE_OLD_TRANSPORT/);
    const restored = recoverBrowserActions(recovery, 'project_one', 'instance_one', true)!;
    const html = render(<ActionRecoveryDetails actions={restored} projectID="project_one" instanceID="instance_one" />);
    expect(html).toContain('retained_key');
    expect(html).toContain('Original &lt;script&gt;literal&lt;/script&gt;');
    expect(html).not.toMatch(/PRIVATE_OLD_TRANSPORT|<script>/);
  });
});
