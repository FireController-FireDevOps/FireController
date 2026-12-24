import { useState } from 'react';
import type { FormEvent } from 'react';
import { useQuery,useQueryClient } from '@tanstack/react-query';
import { Link } from 'react-router';
import { ActionNotice,useBrowserAction } from './browser-actions';
import { ProjectRolesPanel } from './project-roles';
import { WorkerNameEditor } from './worker-name-editor';
import { WorkerRoleBriefPanel } from './worker-role-brief';
import { ReadState,signalFor,useWorkspace } from './workspace';
import type { Worker } from './types';

export function WorkerManagement({worker,current}:{worker:Worker;current:boolean}){
 const {session}=useWorkspace();const [open,setOpen]=useState(false);
 const editable=Boolean(current&&session.api.browserCapabilities.allow_writes&&session.worker&&!session.worker.retired&&!worker.retired);
 return <section className="panel" aria-label="Worker management">
 <button type="button" onClick={()=>setOpen(true)} disabled={open}>Worker management and contact</button>
 {open&&<><WorkerContact worker={worker.id}/>{!current&&<p className="notice">Worker details are being refreshed. Your draft is retained; saving is unavailable until the current details are verified.</p>}<WorkerNameEditor worker={worker} editable={editable}/><WorkerRoleBriefPanel workerId={worker.id} editable={editable}/><ProjectRolesPanel workerId={worker.id} editable={editable}/></>}
 </section>;
}
function WorkerContact({worker}:{worker:string}){
 const {session,key}=useWorkspace();const query=useQuery({queryKey:[...key,'worker-presence',worker],queryFn:({signal})=>session.api.workerPresence([worker],signalFor(session,signal)),retry:false});
 const value=query.data?.items[0];
 return <section aria-label="Client contact"><h3>Client contact</h3><button type="button" disabled={query.isFetching} onClick={()=>void query.refetch()}>Refresh contact</button><ReadState error={query.error} loading={query.isPending} empty={false}>{value&&<><p>{value.attached?'Client attached':value.last_seen_at?'No client attached at observation':'Contact unknown'}{value.last_seen_at&&<> · Last contact {new Date(value.last_seen_at).toLocaleString()}</>}</p>{!query.data?.complete&&<p>Contact coverage incomplete.</p>}<p>Client contact is not proof of agent execution.</p></>}</ReadState></section>;
}
export function WorkerCreatePanel(){
 const {session,key,home}=useWorkspace(),client=useQueryClient();const [name,setName]=useState(''),[created,setCreated]=useState('');
 const actor=session.worker?.id??'',editable=Boolean(session.api.browserCapabilities.allow_writes&&actor&&!session.worker?.retired);
 const action=useBrowserAction<{actor:string;name:string},{id:string;revision:number;outcome:string}>('create-worker',
 (input,originalKey,signal)=>session.api.createWorker(input.actor,input.name,originalKey,signal),async(result)=>{setName('');setCreated(result.id);await client.invalidateQueries({queryKey:[...key,'workers']});});
 if(!editable&&!action.locked)return null;
 const submit=(event:FormEvent)=>{event.preventDefault();if(editable)void action.run(action.retained?.input??{actor,name});};
 return <section className="panel" aria-label="Create a worker"><h3>Create a worker</h3><form className="browser-action-form" data-browser-dirty={name!==''?'true':undefined} onSubmit={submit}><label>New worker name<input required maxLength={200} value={action.retained?.input.name??name} disabled={action.locked||!editable} onChange={e=>{setName(e.target.value);action.clearNotice();}}/></label><button type="submit" disabled={action.busy||!editable}>{action.locked?'Retry exact creation':'Create worker'}</button></form>
 {action.retained?.uncertain&&<p>Recovery key: <code>{action.retained.key}</code>.</p>}<ActionNotice error={action.error} done={action.done}>Worker created.</ActionNotice>{created&&<Link to={home+'/workers/'+encodeURIComponent(created)}>Open created worker</Link>}<p>Creates a worker record only; it does not launch an agent or grant credentials.</p></section>;
}
