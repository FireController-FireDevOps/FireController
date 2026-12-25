import { describe, expect, it, vi } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { QueryClient, QueryClientProvider, QueryObserver } from '@tanstack/react-query';
import { ApiError } from './api';
import { BrowserActionMemory, MessageComposer, RecipientActions, actionEndsAccess } from './browser-actions';
import type { InboxItem, Worker } from './types';
import { WorkerNameEditor, readCurrentWorkerName, reloadWorkerNameDraft } from './worker-name-editor';
import { ProjectRolesPanel } from './project-roles';
import { WorkerRoleBriefPanel } from './worker-role-brief';

const context = vi.hoisted(() => ({ value: {} as Record<string, unknown>, composerDraft: [] as Array<[unknown, unknown]>, effects: [] as Array<{run:()=>unknown; deps?:readonly unknown[]}> }));
vi.mock('react', async original => {
  const react = await original<typeof import('react')>();
  return { ...react, useEffect: (run:()=>unknown, deps?:readonly unknown[]) => { context.effects.push({run,deps}); }, useState: <T,>(initial?: T) => {
    const next = context.composerDraft[0];
    const value = next && Object.is(initial, next[0]) ? context.composerDraft.shift()?.[1] as T : initial;
    return react.useState(value);
  } };
});
vi.mock('./workspace', () => ({ useWorkspace: () => context.value, ReadState: ({children}: {children: React.ReactNode}) => children, signalFor: (session: { controller: AbortController }, signal: AbortSignal) => AbortSignal.any([session.controller.signal, signal]) }));
function workspace(allowWrites = true, worker = 'worker_one', actions = new BrowserActionMemory(() => 'test_key'), retired = false) {
  const api = { browserCapabilities: { allow_writes: allowWrites, can_edit_presentation: false }, sendMessage: vi.fn(), markMessageSeen: vi.fn(), acknowledgeMessage: vi.fn() };
  context.value = { session: { api, actions, controller: new AbortController(), worker: worker ? { id: worker, name: 'Worker', retired } : null }, key: ['test', worker], home: '/projects/project_one', fail: vi.fn() };
  return api;
}
function render(value: React.ReactNode) { return renderToStaticMarkup(<QueryClientProvider client={new QueryClient()}>{value}</QueryClientProvider>); }
const item: InboxItem = { id: 'message_one', conversation_id: 'conversation_one', sender_worker_id: 'worker_sender', recipient_worker_id: 'worker_one', preview: 'Read only', preview_truncated: false, seen: false, acknowledged: false, created_at: '2026-10-17T01:00:00Z' };

describe('explicit browser actions', () => {
  it('deduplicates simultaneous submission and retains exact worker/body/key across unknown retry', async () => {
    let count = 0;
    const actions = new BrowserActionMemory(() => `key_${++count}`);
    const input = { worker: 'worker_one', recipient: 'worker_two', body: 'Original <literal>', replyTo: 'message_one', config: { name: 'Frozen' } };
    let reject!: (error: unknown) => void;
    const execute = vi.fn(() => new Promise<unknown>((_, fail) => { reject = fail; }));
    const signal = new AbortController().signal;
    const first = actions.run('worker_one/reply', input, execute, signal);
    const second = actions.run('worker_one/reply', { ...input, body: 'Changed double click' }, execute, signal);
    expect(first).toBe(second);
    input.body = 'Later draft'; input.config.name = 'Later setting';
    await Promise.resolve();
    reject(new ApiError('connection_failed', 'PRIVATE_TRANSPORT_DETAIL', 0, true));
    await expect(first).rejects.toMatchObject({ outcomeUnknown: true });
    expect(execute).toHaveBeenCalledTimes(1);
    expect(actions.get('worker_one/reply')).toMatchObject({ key: 'key_1', input: { worker: 'worker_one', body: 'Original <literal>', config: { name: 'Frozen' } }, uncertain: true });
    const retry = vi.fn(async (value: typeof input, key: string) => ({ value, key }));
    const result = await actions.run('worker_one/reply', { ...input, worker: 'worker_wrong', body: 'Must not replace' }, retry, signal);
    expect(result).toMatchObject({ key: 'key_1', value: { worker: 'worker_one', recipient: 'worker_two', body: 'Original <literal>', replyTo: 'message_one' } });
    expect(count).toBe(1); expect(actions.get('worker_one/reply')).toBeUndefined();
  });
  it('notifies a remounted view when a deferred pending action becomes uncertain without changing the unresolved count', async () => {
    const actions = new BrowserActionMemory(() => 'original_key');
    const slot = JSON.stringify(['worker_one', 'send', 'new']);
    const input = { worker: 'worker_one', recipient: 'worker_two', body: 'Original pending message', replyTo: '' };
    let reject!: (error: unknown) => void;
    const firstView = vi.fn();
    const unmount = actions.subscribe(firstView);
    const pending = actions.run(slot, input, () => new Promise((_, fail) => { reject = fail; }), new AbortController().signal);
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
    const html = render(<MessageComposer />);
    expect(html).toContain('Retry exact send');
    expect(html).not.toContain('Sending…');
    expect(html).toContain('Original pending message');
    const retry = vi.fn(async (value: typeof input, key: string) => ({ value, key }));
    await expect(actions.run(slot, { ...input, body: 'Replacement draft' }, retry, new AbortController().signal)).resolves.toEqual({ value: input, key: 'original_key' });
    expect(remountedView).toHaveBeenCalledTimes(3);
    expect(actions.unresolved).toBe(0);
    unsubscribe();
  });
  it('isolates worker slots, retains canceled possible commits and never invokes work for an already closed view', async () => {
    const actions = new BrowserActionMemory(() => 'retained_key');
    const controller = new AbortController();
    const failure = new ApiError('cancelled', 'Detached', 0, true);
    await expect(actions.run('worker_one/send', { worker: 'worker_one', body: 'Private' }, async () => { controller.abort(); throw failure; }, controller.signal)).rejects.toBe(failure);
    expect(actions.get('worker_one/send')).toMatchObject({ uncertain: true });
    expect(actions.get('worker_two/send')).toBeUndefined();
    const never = vi.fn(async () => null);
    await expect(actions.run('worker_two/send', {}, never, controller.signal)).rejects.toMatchObject({ code: 'cancelled' });
    expect(never).not.toHaveBeenCalled(); expect(actions.get('worker_one/send')).toBeDefined();
    const differentProject = new BrowserActionMemory(); expect(differentProject.get('worker_one/send')).toBeUndefined();
  });
  it('bounds unresolved memory and releases known refusals without treating action403 as logout', async () => {
    const actions = new BrowserActionMemory(() => 'key');
    const signal = new AbortController().signal;
    await expect(actions.run('denied', {}, async () => { throw new ApiError('forbidden', 'Recipient denied', 403); }, signal)).rejects.toMatchObject({ status: 403 });
    expect(actions.get('denied')).toBeUndefined();
    expect(actionEndsAccess(new ApiError('forbidden', 'No action permission', 403))).toBe(false);
    expect(actionEndsAccess(new ApiError('unauthorized', 'Revoked', 401))).toBe(true);
    expect(actionEndsAccess(new ApiError('instance_mismatch', 'Changed', 409))).toBe(true);
    for (let i = 0; i < 32; i++) await actions.run(`slot_${i}`, {}, async () => { throw new ApiError('connection_failed', 'Uncertain', 0, true); }, signal).catch(() => {});
    const never = vi.fn(async () => null);
    await expect(actions.run('overflow', {}, never, signal)).rejects.toMatchObject({ code: 'action_capacity' });
    expect(never).not.toHaveBeenCalled();
  });
  it('renders no mutation controls or calls for read-only or unselected workers', () => {
    const api = workspace(false); expect(render(<><MessageComposer /><RecipientActions item={item} /></>)).toBe(''); expect(api.sendMessage).not.toHaveBeenCalled(); expect(api.markMessageSeen).not.toHaveBeenCalled();
    workspace(true, ''); expect(render(<><MessageComposer /><RecipientActions item={item} /></>)).toBe('');
    workspace(true, 'worker_other'); expect(render(<RecipientActions item={item} />)).toBe('');
    workspace(); const html = render(<RecipientActions item={item} />); expect(html).toContain('Mark seen'); expect(html).toContain('Acknowledge');
  });
  it('does not offer new message or reply from a retired historical selection', () => {
    const api = workspace(true, 'worker_one', undefined, true);
    const reply = { id: item.id, conversation_id: item.conversation_id, sender_worker_id: 'worker_sender', recipient_worker_id: 'worker_one', body: 'History', created_at: item.created_at };
    expect(render(<><MessageComposer /><MessageComposer reply={reply} /></>)).toBe('');
    expect(api.sendMessage).not.toHaveBeenCalled();
    expect(render(<RecipientActions item={item} />)).toContain('Mark seen');
  });
  it('restores locked retry content in its original worker view, including seen state updated by live reads', async () => {
    const actions = new BrowserActionMemory(() => 'original_key');
    const input = { worker: 'worker_one', recipient: 'worker_two', body: 'Exact <script>literal</script>', replyTo: '' };
    await actions.run(JSON.stringify(['worker_one', 'send', 'new']), input, async () => { throw new ApiError('connection_failed', 'PRIVATE_ERROR', 0, true); }, new AbortController().signal).catch(() => {});
    workspace(true, 'worker_one', actions);
    const html = render(<MessageComposer />);
    expect(html).toContain('Retry exact send'); expect(html).toContain('Exact &lt;script&gt;literal&lt;/script&gt;'); expect(html).toContain('disabled=""'); expect(html).not.toContain('PRIVATE_ERROR'); expect(html).not.toContain('<script>');
    await actions.run(JSON.stringify(['worker_one', 'seen', item.id]), { worker: 'worker_one', id: item.id }, async () => { throw new ApiError('connection_failed', 'Unknown', 0, true); }, new AbortController().signal).catch(() => {});
    expect(render(<RecipientActions item={{ ...item, seen: true }} />)).toContain('Retry exact seen');
  });
});

it('keeps the reload guard on a collapsed unsent draft without retaining a guard for the last sent recipient', () => {
  const api = workspace();
  const collapsed = (recipient: string, body: string, sentRecipient: string) => {
    context.composerDraft = [[false, false], ['', recipient], ['', body], ['', sentRecipient]];
    try {
      const html = render(<MessageComposer />);
      expect(context.composerDraft).toHaveLength(0);
      expect(html).toContain('aria-expanded="false"');
      expect(html).not.toContain('<form');
      return html;
    } finally {
      context.composerDraft = [];
    }
  };
  expect(collapsed('worker_two', '', '')).toContain('data-browser-dirty="true"');
  expect(collapsed('', 'Draft message', '')).toContain('data-browser-dirty="true"');
  expect(collapsed('worker_two', '', 'worker_two')).not.toContain('data-browser-dirty');
  expect(collapsed('', '', '')).not.toContain('data-browser-dirty');
  expect(api.sendMessage).not.toHaveBeenCalled();
});

it('retains a possible committed action when a later exact retry is refused after permission downgrade', async () => {
  const actions = new BrowserActionMemory(() => 'original_key');
  const slot = JSON.stringify(['worker_one','send','new']);
  const input = {worker:'worker_one',recipient:'worker_two',body:'Original draft',replyTo:''};
  const signal = new AbortController().signal;
  await actions.run(slot,input,async()=>{throw new ApiError('connection_failed','lost',0,true);},signal).catch(()=>{});
  await actions.run(slot,{...input,body:'replace'},async()=>{throw new ApiError('forbidden','denied',403);},signal).catch(()=>{});
  expect(actions.get(slot)).toMatchObject({key:'original_key',input,uncertain:true});
  const api = workspace(false,'worker_one',actions);
  const html = render(<MessageComposer />);
  expect(html).toContain('Original draft');
  expect(html).toContain('original_key');
  expect(html).toContain('disabled=""');
  expect(html).toContain('no longer permits sending');
  expect(api.sendMessage).not.toHaveBeenCalled();
});

it('shows the retained rename refusal even when the worker already has a different name', async()=>{
 const actions=new BrowserActionMemory(()=> 'rename-original');
 const slot=JSON.stringify(['rename-worker','worker_two']);
 const input={actor:'worker_one',expectedName:'Old',name:'New'};
 const signal=new AbortController().signal;
 await expect(actions.run(slot,input,async()=>{throw new ApiError('connection_failed','Private',0,true);},signal)).rejects.toMatchObject({outcomeUnknown:true});
 await expect(actions.run(slot,input,async()=>{throw new ApiError('worker_name_changed','Private',409);},signal)).rejects.toMatchObject({code:'worker_name_changed'});
 workspace(true,'worker_one',actions);
 const html=render(<WorkerNameEditor worker={{id:'worker_two',name:'Changed'} as Worker}/>);
 expect(html).toContain('Retry rename');
 expect(html).toContain('earlier rename result is unknown');
 expect(html).toContain('rename-original');
 expect(html).toContain('latest retry was refused because the worker name changed.');
 expect(html).not.toContain('Reload current name</button>');
 expect(actions.get(slot)).toMatchObject({input,key:'rename-original',uncertain:true});
});
it('renders a valid browser-v role-name pattern and explicit initial invalid-state guard',()=>{
 workspace();
 const client=new QueryClient();
 client.setQueryData(['test','worker_one','project-roles'],{items:[]});
 const html=renderToStaticMarkup(<QueryClientProvider client={client}><ProjectRolesPanel workerId="worker_one" editable/></QueryClientProvider>);
 const pattern=html.match(/pattern="([^"]+)"/)?.[1];
 expect(pattern).toBeDefined();
 const browserPattern=new RegExp(pattern!,'v');
 expect(browserPattern.test('review-lead')).toBe(true);
 expect(browserPattern.test('a')).toBe(true);
 expect(browserPattern.test('bad\\role')).toBe(false);
 expect(browserPattern.test('A')).toBe(false);
 expect(browserPattern.test('a'.repeat(64))).toBe(false);
 expect(html).toContain('disabled="">Assign role');
 context.composerDraft.push(['','bad name']);
 const invalid=renderToStaticMarkup(<QueryClientProvider client={client}><ProjectRolesPanel workerId="worker_one" editable/></QueryClientProvider>);
 expect(invalid).toContain('Use a lowercase letter followed by');
 expect(invalid).toContain('aria-invalid="true"');
 expect(invalid).toContain('disabled="">Assign role');
});

it('keeps a local worker name draft visible while the exact worker read refreshes', () => {
  workspace();
  const worker = {id:'worker_two',name:'Old'} as Worker;
  context.composerDraft.push([undefined,{expectedName:'Old',name:'Unsent name'}]);
  const stale = render(<WorkerNameEditor worker={worker} editable={false}/>);
  expect(stale).toContain('value="Unsent name"');
  expect(stale).toContain('data-browser-dirty="true"');
  expect(stale).toContain('disabled="">Save name');
  context.composerDraft.push([undefined,{expectedName:'Old',name:'Unsent name'}]);
  const current = render(<WorkerNameEditor worker={worker} editable/>);
  expect(current).toContain('value="Unsent name"');
  expect(current).not.toContain('disabled="">Save name');
});
it('retains an entered role name while worker details are stale, without enabling submission',()=>{
  workspace();
  const client=new QueryClient();
  client.setQueryData(['test','worker_one','project-roles'],{items:[]});
  context.composerDraft.push(['','review-lead']);
  const html=renderToStaticMarkup(<QueryClientProvider client={client}><ProjectRolesPanel workerId="worker_one" editable={false}/></QueryClientProvider>);
  expect(html).toContain('value="review-lead"');
  expect(html).toContain('data-browser-dirty="true"');
  expect(html).toContain('disabled="">Assign role');
});

it('keeps role brief and retained rename recovery visible but cannot write while worker details are stale', async () => {
  const actions = new BrowserActionMemory(()=> 'rename-original');
  const input = {actor:'worker_one',expectedName:'Old',name:'New'};
  await actions.run(JSON.stringify(['rename-worker','worker_two']),input,async()=>{throw new ApiError('connection_failed','lost',0,true);},new AbortController().signal).catch(()=>{});
  workspace(true,'worker_one',actions);
  const rename=render(<WorkerNameEditor worker={{id:'worker_two',name:'Old'} as Worker} editable={false}/>);
  expect(rename).toContain('rename-original');
  expect(rename).toContain('disabled="">Retry rename');
  context.composerDraft.push([undefined,{expectedRevision:1,body:'Unsent role brief'}]);
  const brief=render(<WorkerRoleBriefPanel workerId="worker_two" editable={false}/>);
  expect(brief).toContain('Unsent role brief');
  expect(brief).toContain('data-browser-dirty="true"');
  expect(brief).toContain('disabled="">Save role brief');
});

it('preserves the unknown role brief outcome and exact recovery details when a retry conflicts', async () => {
  const actions = new BrowserActionMemory(() => 'brief-original');
  const slot = JSON.stringify(['worker-role-brief', 'worker_two']);
  const input = {actor:'worker_one',expectedRevision:1,body:'Original role brief'};
  const signal = new AbortController().signal;
  await expect(actions.run(slot,input,async()=>{throw new ApiError('connection_failed','Private',0,true);},signal)).rejects.toMatchObject({outcomeUnknown:true});
  await expect(actions.run(slot,input,async()=>{throw new ApiError('role_brief_revision_conflict','Private',409);},signal)).rejects.toMatchObject({code:'role_brief_revision_conflict'});
  workspace(true,'worker_one',actions);
  const html = render(<WorkerRoleBriefPanel workerId="worker_two" editable/>);
  expect(html).toContain('Retry save');
  expect(html).toContain('earlier role brief save result is unknown');
  expect(html).toContain('brief-original');
  expect(html).toContain('Original role brief');
  expect(html).toContain('latest retry was refused because the role brief changed.');
  expect(html).not.toContain('Cancel and edit');
  expect(html).not.toContain('>Cancel</button>');
  expect(actions.get(slot)).toMatchObject({input,key:'brief-original',uncertain:true});
});

it('keeps ordinary role brief conflict guidance unlocked', () => {
  workspace();
  context.composerDraft.push(
    [undefined, {expectedRevision:1,body:'Unsent role brief'}],
    [undefined, new ApiError('role_brief_revision_conflict','Private',409)],
  );
  try {
    const html = render(<WorkerRoleBriefPanel workerId="worker_two" editable/>);
    expect(html).toContain('Reload the current text before editing again.');
    expect(html).toContain('>Cancel</button>');
    expect(html).not.toContain('earlier role brief save result is unknown');
  } finally {
    context.composerDraft = [];
  }
});

it('applies a pending name reload only to the identical current draft', async () => {
  const old = {expectedName:'Old',name:'Unsent name'};
  let current: typeof old | undefined = old;
  const apply = vi.fn((draft: typeof old) => {current = draft;});
  let resolve!: (name: string) => void;
  const reload = () => reloadWorkerNameDraft(old, () => new Promise<string>(done => {resolve = done;}), () => current, apply);

  const cancelled = reload();
  current = undefined;
  resolve('Now');
  await cancelled;
  expect(current).toBeUndefined();
  expect(apply).not.toHaveBeenCalled();

  current = old;
  const edited = reload();
  const newer = {...old,name:'New edit'};
  current = newer;
  resolve('Now');
  await edited;
  expect(current).toBe(newer);
  expect(apply).not.toHaveBeenCalled();

  current = old;
  const reopened = reload();
  current = {...old};
  resolve('Now');
  await reopened;
  expect(current).not.toBe(old);
  expect(apply).not.toHaveBeenCalled();

  current = old;
  const unchanged = reload();
  resolve('Now');
  await unchanged;
  expect(current).toEqual({expectedName:'Now',name:'Unsent name'});
  expect(apply).toHaveBeenCalledTimes(1);
});

it('keeps the rename conflict and draft when the exact worker detail reload fails or never runs', async () => {
  const client = new QueryClient({defaultOptions:{queries:{retry:false,staleTime:Infinity}}});
  const detailKey = ['test','worker_one','worker','worker_two'];
  const detail = {id:'worker_two',project_id:'project_one',name:'Old'} as Worker;
  client.setQueryData(detailKey, detail);
  const queryFn = vi.fn<() => Promise<Worker>>().mockRejectedValueOnce(new Error('offline')).mockResolvedValueOnce({...detail,name:'Fresh'});
  const observer = new QueryObserver(client, {queryKey:detailKey,queryFn});
  const unsubscribe = observer.subscribe(() => {});
  const draft = {expectedName:'Old',name:'Unsent name'};
  let current = draft;
  const clearNotice = vi.fn();
  const apply = vi.fn((next: typeof draft) => {current = next; clearNotice();});
  const reload = () => reloadWorkerNameDraft(current, () => readCurrentWorkerName(client, detailKey), () => current, apply);
  try {
    await reload();
    expect(queryFn).toHaveBeenCalledTimes(1);
    expect(client.getQueryState(detailKey)?.status).toBe('error');
    expect(client.getQueryData(detailKey)).toEqual(detail);
    expect(current).toBe(draft);
    expect(apply).not.toHaveBeenCalled();
    expect(clearNotice).not.toHaveBeenCalled();

    await reload();
    expect(queryFn).toHaveBeenCalledTimes(2);
    expect(current).toEqual({expectedName:'Fresh',name:'Unsent name'});
    expect(clearNotice).toHaveBeenCalledTimes(1);

    unsubscribe();
    const retained = current;
    await reload();
    expect(queryFn).toHaveBeenCalledTimes(2);
    expect(current).toBe(retained);
    expect(clearNotice).toHaveBeenCalledTimes(1);
  } finally {
    unsubscribe();
    client.clear();
  }
});

it.each([false,true])('refetches a conflicted role brief without replacing the draft or retained action (uncertain=%s)', async uncertain => {
  const actions = new BrowserActionMemory(() => 'brief-original');
  const slot = JSON.stringify(['worker-role-brief', 'worker_two']);
  const input = {actor:'worker_one',expectedRevision:1,body:'Original role brief'};
  const signal = new AbortController().signal;
  const conflict = new ApiError('role_brief_revision_conflict','Private',409);
  if (uncertain) {
    await expect(actions.run(slot,input,async()=>{throw new ApiError('connection_failed','Private',0,true);},signal)).rejects.toMatchObject({outcomeUnknown:true});
    await expect(actions.run(slot,input,async()=>{throw conflict;},signal)).rejects.toBe(conflict);
  }
  const api = workspace(true,'worker_one',actions);
  const fresh = {worker_id:'worker_two',revision:2,body:'Latest independent text'};
  const read = vi.fn(async ()=>fresh);
  Object.assign(api,{workerRoleBrief:read});
  const client = new QueryClient();
  const key = ['test','worker_one','worker-role-brief','worker_two'];
  client.setQueryData(key,{worker_id:'worker_two',revision:1,body:'Cached old text'});
  const view = () => {
    if (!uncertain) context.composerDraft = [[undefined,{expectedRevision:1,body:input.body}],[undefined,conflict]];
    try {
      return renderToStaticMarkup(<QueryClientProvider client={client}><WorkerRoleBriefPanel workerId="worker_two" editable/></QueryClientProvider>);
    } finally { context.composerDraft = []; }
  };
  context.effects = [];
  expect(view()).toContain('Original role brief');
  const effect = context.effects.find(e=>e.deps?.includes(conflict));
  expect(effect).toBeDefined();
  effect?.run();
  await vi.waitFor(()=>expect(client.getQueryData(key)).toEqual(fresh));
  expect(read).toHaveBeenCalledTimes(1);
  const html = view();
  expect(html).toContain('Latest independent text');
  expect(html).toContain('Original role brief');
  if (uncertain) {
    expect(html).toContain('brief-original');
    expect(actions.get(slot)).toMatchObject({input,key:'brief-original',uncertain:true});
  } else {
    expect(html).toContain('>Cancel</button>');
    expect(actions.get(slot)).toBeUndefined();
  }
  client.clear();
});
it('displays explicit role brief startup read guidance and admits the full job address in the composer', () => {
  workspace();
  const client = new QueryClient();
  client.setQueryData(['test','worker_one','worker-role-brief','worker_two'], {worker_id:'worker_two',revision:0,body:''});
  expect(renderToStaticMarkup(<QueryClientProvider client={client}><WorkerRoleBriefPanel workerId="worker_two" editable/></QueryClientProvider>)).toContain('reads it explicitly after starting a chat');
  context.composerDraft = [[false,true]];
  try { expect(render(<MessageComposer/>)).toContain('maxLength="132"'); } finally { context.composerDraft = []; }
  client.clear();
});

it.each([false,true])('refetches changed role authority without changing local or retained input (uncertain=%s)',async uncertain=>{
 const actions=new BrowserActionMemory(()=> 'original-role-key');
 const slot=JSON.stringify(['project-roles','worker_two']);
 const input={actor:'worker_one',role:'contact',revision:1,worker:'worker_two'};
 const conflict=new ApiError('role_revision_conflict','changed',409);
 if(uncertain){
   await expect(actions.run(slot,input,async()=>{throw new ApiError('connection_failed','lost',0,true);},new AbortController().signal)).rejects.toMatchObject({outcomeUnknown:true});
   await expect(actions.run(slot,input,async()=>{throw conflict;},new AbortController().signal)).rejects.toBe(conflict);
 }
 const api=workspace(true,'worker_one',actions);
 const fresh={items:[{role:'contact',worker_id:'worker_three',state:'held',revision:2}]};
 const read=vi.fn(async()=>fresh);
 Object.assign(api,{projectRoles:read});
 const client=new QueryClient();
 const key=['test','worker_one','project-roles'];
 client.setQueryData(key,{items:[{role:'contact',worker_id:'worker_one',state:'held',revision:1}]});
 const view=()=>{
   context.composerDraft=[['','contact'],['','']];
   if(!uncertain)context.composerDraft.push([undefined,conflict]);
   try{return renderToStaticMarkup(<QueryClientProvider client={client}><ProjectRolesPanel workerId="worker_two" editable/></QueryClientProvider>);}
   finally{context.composerDraft=[];}
 };
 context.effects=[];
 expect(view()).toContain('Reload roles');
 const effect=context.effects.find(e=>e.deps?.includes(conflict));
 expect(effect).toBeDefined();
 effect?.run();
 await vi.waitFor(()=>expect(client.getQueryData(key)).toEqual(fresh));
 expect(read).toHaveBeenCalledTimes(1);
 const html=view();
 expect(html).toContain('worker_three');
 expect(html).toContain('value="contact"');
 if(uncertain){
   expect(html).toContain('original-role-key');
   expect(html).toContain('revision 1');
   expect(actions.get(slot)).toMatchObject({input,key:'original-role-key',uncertain:true});
 }else{
   expect(actions.get(slot)).toBeUndefined();
   expect(html).toContain('Assign role');
 }
 client.clear();
});

it('shows an exact opaque reply recipient but refuses reserved prefixes rather than re-resolving them',()=>{
 workspace();
 const reply={id:item.id,conversation_id:item.conversation_id,sender_worker_id:'worker_one',recipient_worker_id:'retained%worker',body:'Original indirect delivery',created_at:item.created_at};
 const view=(recipient_worker_id:string)=>{
   context.composerDraft=[[false,true]];
   try{return render(<MessageComposer reply={{...reply,recipient_worker_id}}/>);}
   finally{context.composerDraft=[];}
 };
 const allowed=view('retained%worker');
 expect(allowed).toContain('To retained%worker');
 expect(allowed).not.toContain('disabled="">Send reply');
 for(const target of ['role:contact','job:job_one']){
   const refused=view(target);
   expect(refused).toContain('cannot be addressed safely as an exact reply');
   expect(refused).toContain('disabled="">Send reply');
 }
});

it('a reconciled known-conflict brief gets a fresh action key, while uncertain recovery never rebases',async()=>{
  let next=0;
  const actions=new BrowserActionMemory(()=> 'brief-key-'+ ++next);
  const slot=JSON.stringify(['worker-role-brief','worker_two']);
  const original={actor:'worker_one',expectedRevision:1,body:'My preserved draft'};
  const signal=new AbortController().signal;
  const conflict=new ApiError('role_brief_revision_conflict','changed',409);
  const refused=vi.fn(async (_input:typeof original,_key:string)=>{throw conflict;});
  await expect(actions.run(slot,original,refused,signal)).rejects.toBe(conflict);
  expect(refused.mock.calls[0].slice(0,2)).toEqual([original,'brief-key-1']);
  expect(actions.get(slot)).toBeUndefined();
  const reconciled={...original,expectedRevision:2};
  const uncertain=vi.fn(async (_input:typeof original,_key:string)=>{throw new ApiError('connection_failed','lost',0,true);});
  await expect(actions.run(slot,reconciled,uncertain,signal)).rejects.toMatchObject({outcomeUnknown:true});
  expect(uncertain.mock.calls[0].slice(0,2)).toEqual([reconciled,'brief-key-2']);
  await expect(actions.run(slot,{...reconciled,expectedRevision:3,body:'New draft'},refused,signal)).rejects.toBe(conflict);
  expect(refused.mock.calls[1].slice(0,2)).toEqual([reconciled,'brief-key-2']);
  expect(actions.get(slot)).toMatchObject({input:reconciled,key:'brief-key-2',uncertain:true});
});
