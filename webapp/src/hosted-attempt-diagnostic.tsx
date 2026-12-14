import type { HostedAttemptDiagnostic, ReviewAttemptSummary } from './types';

export function hostedAttemptLabel(attempt: ReviewAttemptSummary, currentHead: string): string {
  if (attempt.state === 'cancelled') return 'Cancelled locally';
  if (attempt.state === 'uncertain' && attempt.reason === 'hosted_finished_inventory_unproven') return 'Result not imported';
  if (['posting','active','uncertain','preparing','prepared'].includes(attempt.state) && currentHead && attempt.head_sha && currentHead !== attempt.head_sha) return 'Pending on an older head';
  if (attempt.state === 'active') return 'Awaiting result';
  return attempt.state.replaceAll('_',' ');
}

export function ReviewAttemptState({attempt, head}: {attempt: ReviewAttemptSummary; head: string}) {
  return <strong>{attempt.channel === 'hosted' ? hostedAttemptLabel(attempt, head) : attempt.state.replaceAll('_', ' ')}</strong>;
}

export function HostedAttemptObservation({value}:{value?:HostedAttemptDiagnostic}) {
  if (!value || value.state === 'not_observed') return null;
  return <section className="panel" aria-label="Original Hosted attempt">
    <h3>Original Hosted attempt</h3>
    <p>Head <code>{value.head_sha.slice(0,12)}</code></p>
    {value.state === 'abandoned_locally' && <p>Abandoned locally. CodeRabbit’s current status is unknown.</p>}
    {value.state === 'closed_by_administrator' && <p>Closed by an administrator. This is not a completed review.</p>}
    {value.state === 'result_unavailable' && <p>CodeRabbit reported a finished result, but the findings weren’t imported.</p>}
    {value.state === 'check_observed' && value.check_observed_at && <p>{value.check_state === 'check_finished' ? 'The original check had finished' : 'The original check was active'} at the last observation, <time dateTime={value.check_observed_at}>{new Date(value.check_observed_at).toLocaleString()}</time>. This does not confirm a review result.</p>}
  </section>;
}
