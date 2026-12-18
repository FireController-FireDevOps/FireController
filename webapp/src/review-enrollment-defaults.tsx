import { useQuery } from '@tanstack/react-query';
import { ApiError } from './api';
import type { EffectiveReviewPolicy } from './api';
import { ReadState, signalFor, useWorkspace } from './workspace';

const modes = {
  legacy: 'Product fallback',
  fixed: 'Fixed project defaults',
  project_tiers: 'Project size tiers',
  product_tiers: 'Product size tiers',
};

export function ReviewEnrollmentDefaultsSummary({ data }: { data: EffectiveReviewPolicy }) {
  const defaults = data.effective_round_defaults;
  return <>
    <p>{modes[defaults.mode]} · Policy revision {data.revision}</p>
    <ul>
      <li>Fallback CLI: {defaults.fallback.cli.minimum}–{defaults.fallback.cli.maximum} rounds</li>
      <li>Fallback Hosted: {defaults.fallback.hosted.minimum}–{defaults.fallback.hosted.maximum} rounds</li>
    </ul>
    {defaults.tiers && <table>
      <caption>New PR round bounds by observed file count</caption>
      <thead><tr><th scope="col">Up to files</th><th scope="col">CLI rounds</th><th scope="col">Hosted rounds</th></tr></thead>
      <tbody>{defaults.tiers.map(tier => <tr key={tier.max_files}>
        <th scope="row">{tier.max_files}</th><td>{tier.cli_minimum}–{tier.cli_maximum}</td><td>{tier.hosted_minimum}–{tier.hosted_maximum}</td>
      </tr>)}</tbody>
    </table>}
    <p className="field-note">These defaults apply only to newly initialized review controls. If there is no exact size observation or matching tier, the fallback applies. Existing PR allowances are not changed.</p>
  </>;
}

export function ReviewEnrollmentDefaultsPanel() {
  const { session, key } = useWorkspace();
  const query = useQuery({
    queryKey: [...key, 'settings', 'review-enrollment-defaults'],
    queryFn: ({ signal }) => session.api.effectiveReviewPolicy(signalFor(session, signal)),
    staleTime: 30_000,
    retry: false,
  });
  const notConfigured = query.error instanceof ApiError && query.error.code === 'reviews_policy_unconfigured';
  return <section className="panel" aria-label="Review enrollment defaults">
    <h3>Review enrollment defaults</h3>
    {notConfigured ? <p>No project review policy is configured.</p> : <ReadState error={query.error} loading={query.isPending} empty={false}>
      {query.data && <ReviewEnrollmentDefaultsSummary data={query.data} />}
    </ReadState>}
    <p className="field-note">To change project defaults, an administrator can use <code>reviews policy-configure</code> or the bound <code>review_policy_configure</code> tool.</p>
    <button type="button" disabled={query.isFetching} onClick={() => { void query.refetch(); }}>{query.isFetching ? 'Checking policy…' : 'Refresh review defaults'}</button>
  </section>;
}
