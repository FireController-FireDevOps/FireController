import {renderToStaticMarkup} from 'react-dom/server';
import {describe,expect,it} from 'vitest';
import {HostedAttemptObservation,hostedAttemptLabel,ReviewAttemptState} from './hosted-attempt-diagnostic';
import type {HostedAttemptDiagnostic,ReviewAttemptSummary} from './types';

const head='a'.repeat(40);
const attempt:ReviewAttemptSummary={source_attempt_id:`review_attempt_${'1'.repeat(32)}`,channel:'hosted',head_sha:head,state:'active',started_at:'',finished_at:'',duration_seconds:null,source_run_id:'',trigger_id:'',provider_review_id:''};
const result:HostedAttemptDiagnostic={attempt_id:attempt.source_attempt_id,pull_number:10,head_sha:head,state:'not_observed'};
describe('original Hosted attempt',()=>{
  it('does not show an older-head active attempt as running on the visible head',()=>{
    expect(hostedAttemptLabel(attempt,'b'.repeat(40))).toBe('Pending on an older head');
    expect(hostedAttemptLabel(attempt,head)).toBe('Awaiting result');
    expect(hostedAttemptLabel({...attempt,state:'cancelled'},head)).toBe('Cancelled locally');
    expect(hostedAttemptLabel({...attempt,state:'uncertain',reason:'hosted_finished_inventory_unproven'},head)).toBe('Result not imported');
  });
  it('uses Hosted display labels for history rows without changing CLI state labels',()=>{
    const olderHead='b'.repeat(40);
    expect(renderToStaticMarkup(<ReviewAttemptState attempt={attempt} head={olderHead}/>)).toBe('<strong>Pending on an older head</strong>');
    expect(renderToStaticMarkup(<ReviewAttemptState attempt={{...attempt,state:'cancelled'}} head={head}/>)).toBe('<strong>Cancelled locally</strong>');
    expect(renderToStaticMarkup(<ReviewAttemptState attempt={{...attempt,channel:'cli',state:'active'}} head={olderHead}/>)).toBe('<strong>active</strong>');
    expect(renderToStaticMarkup(<ReviewAttemptState attempt={{...attempt,channel:'cli',state:'cancelled'}} head={head}/>)).toBe('<strong>cancelled</strong>');
  });
  it('labels check activity as historical without claiming an imported result',()=>{
    const html=renderToStaticMarkup(<HostedAttemptObservation value={{...result,state:'check_observed',check_state:'active_when_observed',check_observed_at:'2026-12-14T09:05:03Z'}}/>);
    expect(html).toContain('was active');
    expect(html).toContain('at the last observation');
    expect(html).toContain('2026-12-14T09:05:03Z');
    expect(html).toContain('does not confirm a review result');
    expect(html).not.toContain('is running');
  });
  it('does not expose active badges, claim provider stop or invent a missing observer result',()=>{
    const html=renderToStaticMarkup(<HostedAttemptObservation value={{...result,state:'abandoned_locally'}}/>);
    expect(html).toContain('Abandoned locally');
    expect(html).toContain('current status is unknown');
    expect(html).not.toMatch(/running|stopped|completed review/iu);
    expect(renderToStaticMarkup(<HostedAttemptObservation value={result}/>)).toBe('');
  });
});
