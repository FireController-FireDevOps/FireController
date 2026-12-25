import { beforeEach, expect, it, vi } from 'vitest';
import { isValidElement, type ReactElement, type ReactNode } from 'react';
import { WorkerCreatePanel } from './worker-management';
import { ProjectRolesPanel } from './project-roles';
import { WorkerRoleBriefPanel } from './worker-role-brief';
import { ApiError } from './api';

const fixture = vi.hoisted(() => ({
  setName: vi.fn(), clearNotice: vi.fn(), run: vi.fn(),
  draft: undefined as {expectedRevision:number;body:string}|undefined,
  query: {} as Record<string,unknown>,
  queryState: {} as Record<string,unknown>,
  getAction: vi.fn(), refetch: vi.fn(), controller: new AbortController(),
  action: {} as { retained?: { input: { name?: string; role?: string; worker?: string; revision?: number; expectedRevision?: number; body?: string; actor?: string }; key: string; uncertain: boolean }; error?: unknown; locked: boolean; busy: boolean; done: boolean },
}));
vi.mock('react', async original => {
  const actual = await original<typeof import('react')>();
  return { ...actual, useEffect: vi.fn(), useState: <T,>(initial: T) => [initial === undefined ? fixture.draft : initial, fixture.setName] };
});
vi.mock('@tanstack/react-query', () => ({
  useQuery: () => ({ data: { items: [] }, isPending: false, ...fixture.query }), useQueryClient: () => ({ invalidateQueries: vi.fn(), getQueryState: () => fixture.queryState }),
}));
vi.mock('./workspace', () => ({
  useWorkspace: () => ({ session: { worker: { id: 'worker_one' }, controller: fixture.controller, actions: {get: fixture.getAction}, api: { browserCapabilities: { allow_writes: true } } }, key: ['test'], home: '/projects/project_one' }),
  ReadState: () => null, Pager: () => null, signalFor: vi.fn(), usePaging: vi.fn(),
}));
vi.mock('./browser-actions', () => ({
  useBrowserAction: () => ({ ...fixture.action, clearNotice: fixture.clearNotice, run: fixture.run }),
  ActionNotice: () => null,
}));

type InputProps = { children?: ReactNode; onChange?: (event: { target: { value: string } }) => void; disabled?: boolean; value?: string };
function inputOf(value: ReactNode): ReactElement<InputProps> | undefined {
  if (Array.isArray(value)) {
    for (const child of value) { const input = inputOf(child); if (input) return input; }
  } else if (isValidElement<InputProps>(value)) {
    if (value.type === 'input') return value;
    return inputOf(value.props.children);
  }
}

beforeEach(() => {
  fixture.setName.mockClear(); fixture.run.mockClear();
  fixture.clearNotice.mockReset().mockImplementation(() => { fixture.action.error = undefined; fixture.action.done = false; });
  fixture.action = { locked: false, busy: false, done: false };
  fixture.draft = undefined; fixture.query = {}; fixture.queryState = {};
  fixture.getAction.mockReset(); fixture.refetch.mockReset();
  fixture.controller = new AbortController();
});

// Invoke the actual component's returned input callback, not a duplicate of
// its handler. The action hook's independent custody tests cover real memory.
it.each([
  ['worker creation', WorkerCreatePanel, 'worker_already_configured', 'Another worker'],
  ['role assignment', () => ProjectRolesPanel({workerId:'worker_one',editable:true}), 'role_limit', 'existing-role'],
] as const)('clears a known refusal when correcting %s without submitting', (_name, component, code, corrected) => {
  fixture.action.error = new ApiError(code,'Known refusal',409);
  const input = inputOf(component());
  expect(input?.props.disabled).toBe(false);
  input?.props.onChange?.({ target: { value: corrected } });
  expect(fixture.setName).toHaveBeenCalledWith(corrected);
  expect(fixture.clearNotice).toHaveBeenCalledOnce();
  expect(fixture.action.error).toBeUndefined();
  expect(fixture.run).not.toHaveBeenCalled();
});

it.each([
  ['worker creation', WorkerCreatePanel, {name:'Original worker'}],
  ['role assignment', () => ProjectRolesPanel({workerId:'worker_one',editable:true}), {role:'old-role',worker:'worker_one',revision:1}],
] as const)('keeps %s recovery locked against name edits', (_name, component, frozen) => {
  const retained = { key: 'original-key', input: frozen, uncertain: true };
  fixture.action = { locked: true, busy: false, done: false, retained, error:new ApiError('connection_failed','Unknown',0,true) };
  const input = inputOf(component());
  expect(input?.props.disabled).toBe(true);
  expect(fixture.action.retained).toEqual(retained);
  expect(fixture.clearNotice).not.toHaveBeenCalled();
  expect(fixture.run).not.toHaveBeenCalled();
});

type BriefControl = { children?: ReactNode; onClick?:()=>void; onChange?:(e:{target:{value:string}})=>void; onSubmit?:(e:{preventDefault:()=>void})=>void; disabled?:boolean; value?:string };
function findControl(value:ReactNode, predicate:(el:ReactElement<BriefControl>)=>boolean):ReactElement<BriefControl>|undefined {
  if(Array.isArray(value)){
    for(const child of value){const found=findControl(child,predicate);if(found)return found;}
  }else if(isValidElement<BriefControl>(value)){
    if(predicate(value))return value;
    return findControl(value.props.children,predicate);
  }
}
const briefView=()=>WorkerRoleBriefPanel({workerId:'worker_two',editable:true});
const control=(tree:ReactNode,type:string,text?:string)=>findControl(tree,e=>e.type===type&&(text===undefined||(Array.isArray(e.props.children)?e.props.children.join(''):String(e.props.children))===text));
function readyBrief(revision:number,body:string){
  const value={worker_id:'worker_two',revision,body};
  fixture.query={data:value,isSuccess:true,isFetching:false,isStale:false,isPlaceholderData:false,refetch:fixture.refetch};
  fixture.queryState={data:value,status:'success',fetchStatus:'idle',isInvalidated:false};
}
it('reconciles the displayed verified revision only on explicit choice, then submits preserved edited text',()=>{
  fixture.draft={expectedRevision:1,body:'My unsent draft'};
  fixture.action.error=new ApiError('role_brief_revision_conflict','changed',409);
  readyBrief(1,'Original current text');
  let tree=briefView();
  expect(control(tree,'button','Use revision 2 and keep my draft')).toBeUndefined();
  expect(control(tree,'button','Save role brief')?.props.disabled).toBe(true);
  control(tree,'form')?.props.onSubmit?.({preventDefault:vi.fn()});
  expect(fixture.run).not.toHaveBeenCalled();
  control(tree,'button','Reload current text')?.props.onClick?.();
  expect(fixture.refetch).toHaveBeenCalledOnce();
  expect(fixture.setName).not.toHaveBeenCalled();
  readyBrief(2,'Latest independent text');
  tree=briefView();
  expect(control(tree,'textarea')?.props.value).toBe('My unsent draft');
  control(tree,'textarea')?.props.onChange?.({target:{value:'My reconciled draft'}});
  expect(fixture.setName).toHaveBeenCalledWith({expectedRevision:1,body:'My reconciled draft'});
  expect(fixture.clearNotice).not.toHaveBeenCalled();
  fixture.draft={expectedRevision:1,body:'My reconciled draft'};
  tree=briefView();
  const reconcile=control(tree,'button','Use revision 2 and keep my draft');
  expect(reconcile).toBeDefined();
  // A new cache read/invalidated state must prevent adopting a revision
  // that differs from the text and revision the user was shown.
  const observed=fixture.queryState;
  fixture.queryState={...observed,isInvalidated:true};
  fixture.setName.mockClear();
  reconcile?.props.onClick?.();
  expect(fixture.setName).not.toHaveBeenCalled();
  fixture.queryState=observed;
  fixture.getAction.mockReturnValue({uncertain:true}); // a concurrent exact action must retain custody
  reconcile?.props.onClick?.();
  expect(fixture.setName).not.toHaveBeenCalled();
  fixture.getAction.mockReturnValue(undefined);
  reconcile?.props.onClick?.();
  expect(fixture.setName).toHaveBeenCalledOnce();
  expect(fixture.setName).toHaveBeenCalledWith({expectedRevision:2,body:'My reconciled draft'});
  expect(fixture.run).not.toHaveBeenCalled();
  fixture.draft={expectedRevision:2,body:'My reconciled draft'};
  tree=briefView();
  expect(control(tree,'button','Save role brief')?.props.disabled).toBe(false);
  control(tree,'form')?.props.onSubmit?.({preventDefault:vi.fn()});
  expect(fixture.run).toHaveBeenCalledExactlyOnceWith({actor:'worker_one',expectedRevision:2,body:'My reconciled draft'});
});
it('never offers reconciliation to an uncertain brief action after a later known conflict',()=>{
  const input={actor:'worker_one',expectedRevision:1,body:'Original retained brief'};
  const retained={input,key:'original-key',uncertain:true};
  fixture.draft={expectedRevision:1,body:'Different local draft'};
  fixture.action={locked:true,busy:false,done:false,retained,error:new ApiError('role_brief_revision_conflict','changed',409)};
  fixture.getAction.mockReturnValue(retained);
  readyBrief(2,'New current brief');
  const tree=briefView();
  expect(control(tree,'button','Use revision 2 and keep my draft')).toBeUndefined();
  expect(control(tree,'textarea')?.props.value).toBe(input.body);
  expect(control(tree,'textarea')?.props.disabled).toBe(true);
  expect(control(tree,'button','Retry save')?.props.disabled).toBe(false);
  control(tree,'button','Reload current text')?.props.onClick?.();
  expect(fixture.refetch).toHaveBeenCalledOnce();
  control(tree,'form')?.props.onSubmit?.({preventDefault:vi.fn()});
  expect(fixture.run).toHaveBeenCalledExactlyOnceWith(input);
  expect(fixture.action.retained).toEqual(retained);
  expect(fixture.setName).not.toHaveBeenCalled();
});
