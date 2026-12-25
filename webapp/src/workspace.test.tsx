import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it, vi } from 'vitest';
import { Pager, useSelectedWorkerName, type Session } from './workspace';
import { QueryClient, QueryClientProvider, QueryObserver } from '@tanstack/react-query';
import { BrowserActionMemory } from './browser-actions';
import { Api, ApiError } from './api';
import { refreshProjectMetadata } from './project-metadata';

describe('cursor pagination during browser updates', () => {
  it.each(['workers', 'worker sidebar', 'checklist history', 'updates', 'checkpoints', 'thread', 'review queue'])(
    'guards the in-memory %s page only after advancing past the first page',
    (label) => {
      const nav = { previous: vi.fn(), next: vi.fn() };
      const marker = (number: number) =>
        renderToStaticMarkup(<Pager paging={{ ...nav, number }} label={label} busy={false} />);
      expect(marker(1)).toContain('data-browser-window-unsafe="false"');
      expect(marker(2)).toContain('data-browser-window-unsafe="true"');
    },
  );
});


it('refreshes the selected worker display name from the exact detail cache without changing session custody',async()=>{
 const client=new QueryClient({defaultOptions:{queries:{retry:false,staleTime:Infinity}}});
 const selected={id:'worker_one',project_id:'project_one',name:'Original name'};
 const fresh={...selected,name:'Verified renamed worker'};
 const api=new Api('fixture-token-never-sent',selected.project_id);
 const read=vi.spyOn(api,'worker').mockResolvedValue(fresh);
 const actions=new BrowserActionMemory(()=> 'original-key');
 const input={actor:selected.id,body:'Retained request'};
 await expect(actions.run('fixture',input,async()=>{throw new ApiError('connection_failed','lost',0,true);},new AbortController().signal)).rejects.toMatchObject({outcomeUnknown:true});
 const controller=new AbortController(), projectController=new AbortController();
 const session={api,worker:selected,project:{id:selected.project_id},actions,controller,projectController,nonce:'same-nonce'} as Session;
 const key=['fc',session.nonce,'instance_one',selected.project_id,selected.id];
 const workerKey=[...key,'worker',selected.id];
 client.setQueryData(workerKey,selected);
 client.setQueryData([...key,'worker','worker_two'],{...fresh,id:'worker_two',name:'Unrelated worker'});
 const Probe=()=> <p>{useSelectedWorkerName(session,key)}</p>;
 const view=()=>renderToStaticMarkup(<QueryClientProvider client={client}><Probe/></QueryClientProvider>);
 expect(view()).toContain('Original name');
 const observer=new QueryObserver(client,{queryKey:workerKey,queryFn:({signal})=>api.worker(selected.id,signal),staleTime:Infinity});
 const detach=observer.subscribe(()=>{});
 try{
  await refreshProjectMetadata(client,key,{items:[{event_type:'workers.renamed',resource_id:selected.id,revision:1,event_cursor:'cursor'}],event_cursor:'cursor',has_more:false},controller.signal);
  expect(view()).toContain('Verified renamed worker');
  expect(view()).not.toContain('Unrelated worker');
  expect(read).toHaveBeenCalledTimes(1);
  expect(session.worker).toBe(selected);
  expect(session.actions).toBe(actions);
  expect(session.controller).toBe(controller);
  expect(session.projectController).toBe(projectController);
  expect(actions.get('fixture')).toMatchObject({key:'original-key',input,uncertain:true});
  expect(controller.signal.aborted).toBe(false);
 }finally{detach();client.clear();api.close();}
});
