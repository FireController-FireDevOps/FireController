import { afterEach, expect, it, vi } from 'vitest';
import { Api } from './api';
import { actionErrorText } from './browser-actions';

const project={id:'project_one',name:'Project one',github_repository_id:1,repository:'owner/project'};
const at='2026-12-23T01:00:00Z';
const clients:Api[]=[];
function json(value:unknown,status=200){return new Response(JSON.stringify(value),{status,headers:{'content-type':'application/json'}});}
async function connected(writes=true){
 vi.stubGlobal('location',{origin:'https://service.example'});
 vi.stubGlobal('fetch',vi.fn(async(input:RequestInfo|URL,init?:RequestInit)=>{
  if(String(input).endsWith('/instance'))return json({instance_id:'instance_one'});
  if(String(input).endsWith('/browser-session')){const body=JSON.parse(String(init?.body));return json({session_id:body.session_id,instance_id:'instance_one',project_id:project.id,expires_at:new Date(Date.now()+3600000).toISOString(),allow_writes:writes,can_edit_presentation:false});}
  return json(project);
 }));
 const api=new Api('synthetic-token',project.id);clients.push(api);await api.connect();await api.startBrowserSession(undefined,writes);return api;
}
afterEach(()=>{for(const c of clients.splice(0))c.close();vi.unstubAllGlobals();});
it('validates exact presence, role brief, roles and role history in the selected project',async()=>{
 const api=await connected();
 const presence={project_id:project.id,evaluated_at:at,observed_since:at,complete:false,items:[{worker_id:'worker_one',attached:false,last_seen_at:null}]};
 const role={role:'contact',worker_id:'worker_one',state:'held',revision:1,updated_at:at};
 vi.stubGlobal('fetch',vi.fn(async(input:RequestInfo|URL)=>{
  const path=String(input);if(path.includes('/workers/presence'))return json(presence);
  if(path.endsWith('/role-brief'))return json({worker_id:'worker_one',revision:0,body:''});
  if(path.endsWith('/roles'))return json({project_id:project.id,items:[role]});
  return json({role:'contact',items:[{revision:1,worker_id:'worker_one',actor_id:'principal_one',actor_worker_id:'worker_one',created_at:at}],cursor:'',has_more:false});
 }));
 await expect(api.workerPresence(['worker_one'])).resolves.toEqual(presence);
 await expect(api.workerRoleBrief('worker_one')).resolves.toMatchObject({revision:0});
 await expect(api.projectRoles()).resolves.toMatchObject({items:[role]});
 await expect(api.projectRoleHistory('contact')).resolves.toMatchObject({items:[{revision:1}]});
 vi.stubGlobal('fetch',vi.fn(async()=>json({...presence,project_id:'other'})));
 await expect(api.workerPresence(['worker_one'])).rejects.toMatchObject({code:'invalid_response'});
});
it('preserves exact guarded writes and denies a wrong resolved role receipt',async()=>{
 const api=await connected();const requests:RequestInit[]=[];
 vi.stubGlobal('fetch',vi.fn(async(input:RequestInfo|URL,init?:RequestInit)=>{
  requests.push(init!);const path=String(input);
  if(path.endsWith('/role-brief'))return json({id:'worker_two',revision:2,outcome:'updated'});
  if(path.endsWith('/roles/contact'))return json({role:'contact',worker_id:'worker_two',state:'held',revision:2,updated_at:at});
  if(path.endsWith('/rename'))return json({id:'worker_two',name:'Renamed'});
  if(path.endsWith('/workers'))return json({id:'worker_three',revision:1,outcome:'created'});
  return json({id:'msg_1',conversation_id:'conv_1',outcome:'sent',recipient_worker_id:'worker_two'},201);
 }));
 await api.replaceWorkerRoleBrief('worker_two','worker_one',1,'Exact\n\tbrief','brief-original');
 await api.setProjectRole('worker_one','contact','worker_two',1,'role-original');
 await api.renameWorker('worker_two','worker_one','Retained','Renamed','rename-original');
 await api.createWorker('worker_one','Created','create-original');
 await expect(api.sendMessage('worker_one','role:contact','Body','','send-original')).resolves.toMatchObject({recipient_worker_id:'worker_two'});
 expect(requests.map(r=>new Headers(r.headers).get('Idempotency-Key'))).toEqual(['brief-original','role-original','rename-original','create-original','send-original']);
 expect(JSON.parse(String(requests[0].body))).toEqual({expected_revision:1,body:'Exact\n\tbrief'});
 vi.stubGlobal('fetch',vi.fn(async()=>json({role:'contact',worker_id:'worker_wrong',state:'held',revision:2,updated_at:at})));
 await expect(api.setProjectRole('worker_one','contact','worker_two',1,'same')).rejects.toMatchObject({code:'invalid_response',outcomeUnknown:true});
});
it('does not dispatch worker creation or role writes for a read-only connection',async()=>{
 const api=await connected(false);const fetchMock=vi.fn();vi.stubGlobal('fetch',fetchMock);
 await expect(api.createWorker('worker_one','New','key')).rejects.toMatchObject({code:'forbidden'});
 await expect(api.setProjectRole('worker_one','contact','worker_two',1,'key')).rejects.toMatchObject({code:'forbidden'});
 expect(fetchMock).not.toHaveBeenCalled();
});

it.each([
 ['no_role_holder','This role has no active holder.','role:contact'],
 ['job_unassigned','This job has no assigned worker.','job:job_one'],
 ['ambiguous_recipient','This address is ambiguous.','role:contact'],
])('keeps the exact known %s recipient refusal without exposing service text',async(code,message,address)=>{
 const api=await connected();
 vi.stubGlobal('fetch',vi.fn(async()=>json({request_id:'request_one',error:{code,message:'PRIVATE_DETAILS'}},409)));
 const error=await api.sendMessage('worker_one',address,'Body','','send-original').catch(e=>e);
 expect(error).toMatchObject({code,status:409,outcomeUnknown:false});
 expect(actionErrorText(error)).toContain(message);
 expect(actionErrorText(error)).not.toContain('PRIVATE_DETAILS');
});
it('keeps name conflicts distinct from stale renames',async()=>{
 const api=await connected();
 vi.stubGlobal('fetch',vi.fn(async()=>json({request_id:'request_one',error:{code:'worker_already_configured',message:'PRIVATE_DETAILS'}},409)));
 const duplicate=await api.createWorker('worker_one','Existing','create-original').catch(e=>e);
 expect(duplicate).toMatchObject({code:'worker_already_configured',outcomeUnknown:false});
 expect(actionErrorText(duplicate)).toContain('An active worker already uses this name.');
 vi.stubGlobal('fetch',vi.fn(async()=>json({request_id:'request_one',error:{code:'worker_name_changed',message:'PRIVATE_DETAILS'}},409)));
 await expect(api.renameWorker('worker_two','worker_one','Old','New','rename-original')).rejects.toMatchObject({code:'worker_name_changed',outcomeUnknown:false});
});

it.each([
 ['role_limit','role_limit','Reuse an existing role name'],
 ['worker_retired','worker_retired','Select an active worker'],
 ['unknown_conflict','service_error','The record changed.'],
])('keeps known %s role refusals distinct without exposing service text',async(code,expected,message)=>{
 const api=await connected();
 vi.stubGlobal('fetch',vi.fn(async()=>json({request_id:'request_one',error:{code,message:'PRIVATE_DETAILS'}},409)));
 const error=await api.setProjectRole('worker_one','contact','worker_two',1,'role-original').catch(e=>e);
 expect(error).toMatchObject({code:expected,status:409,outcomeUnknown:false});
 expect(actionErrorText(error)).toContain(message);
 expect(actionErrorText(error)).not.toContain('PRIVATE_DETAILS');
});

it('accepts exact bounded retained holder IDs only in role and indirect send responses',async()=>{
 const api=await connected();
 for(const holder of ['legacy%dispatcher','legacy worker','role:old','雪'.repeat(85)+'a','legacy\tworker','\ufeffold']){
  const role={role:'contact',worker_id:holder,state:'held',revision:1,updated_at:at};
  const roleHistory={role:'contact',items:[{revision:1,worker_id:holder,actor_id:'principal_one',actor_worker_id:'worker_one',created_at:at}],cursor:'',has_more:false};
  const receipt={id:'msg_one',conversation_id:'conv_one',outcome:'sent',recipient_worker_id:holder};
  const fetchMock=vi.fn(async(input:RequestInfo|URL)=>{
   const path=String(input);
   if(path.endsWith('/roles'))return json({project_id:project.id,items:[role]});
   if(path.includes('/history'))return json(roleHistory);
   return json(receipt,201);
  });
  vi.stubGlobal('fetch',fetchMock);
  await expect(api.projectRoles()).resolves.toMatchObject({items:[role]});
  await expect(api.projectRoleHistory('contact')).resolves.toEqual(roleHistory);
  await expect(api.sendMessage('worker_one','job:job_one','Exact','','send-original')).resolves.toEqual(receipt);
  await expect(api.sendMessage('worker_one','role:contact','Exact','','send-role')).resolves.toEqual(receipt);
 }
 for(const holder of ['', ' legacy', 'legacy\u0085', '雪'.repeat(86), '\ud800']){
  const role={role:'contact',worker_id:holder,state:'held',revision:1,updated_at:at};
  vi.stubGlobal('fetch',vi.fn(async(input:RequestInfo|URL)=>String(input).endsWith('/roles')?
   json({project_id:project.id,items:[role]}):json({id:'msg_one',conversation_id:'conv_one',outcome:'sent',recipient_worker_id:holder},201)));
  await expect(api.projectRoles()).rejects.toMatchObject({code:'invalid_response'});
  await expect(api.sendMessage('worker_one','job:job_one','Exact','','send-original')).rejects.toMatchObject({code:'invalid_response',outcomeUnknown:true});
 }
 const fetchMock=vi.fn(async()=>json({id:'msg_one',conversation_id:'conv_one',outcome:'sent',recipient_worker_id:'legacy%dispatcher'},201));
 vi.stubGlobal('fetch',fetchMock);
 await expect(api.sendMessage('worker_one','legacy%dispatcher','Exact','','send-original')).rejects.toMatchObject({code:'invalid_request'});
 await expect(api.setProjectRole('worker_one','contact','legacy%dispatcher',1,'role-original')).rejects.toMatchObject({code:'invalid_request'});
 expect(fetchMock).not.toHaveBeenCalled();
 await expect(api.sendMessage('worker_one','worker_two','Exact','','send-original')).rejects.toMatchObject({code:'invalid_response',outcomeUnknown:true});
 vi.stubGlobal('fetch',vi.fn(async()=>json({id:'msg_one',conversation_id:'conv_one',outcome:'sent'},201)));
 await expect(api.sendMessage('worker_one','job:job_one','Exact','','send-original')).rejects.toMatchObject({code:'invalid_response',outcomeUnknown:true});
});
