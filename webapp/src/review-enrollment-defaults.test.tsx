import { afterEach, describe, expect, it, vi } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { Api, validEffectiveReviewPolicy } from './api';
import type { EffectiveReviewPolicy } from './api';
import { ReviewEnrollmentDefaultsSummary } from './review-enrollment-defaults';

const project = { id: 'project_one', name: 'Synthetic settings', github_repository_id: 123, repository: 'owner/repository' };
const fallback = { cli: { minimum: 2, maximum: 6 }, hosted: { minimum: 2, maximum: 3 } };
const tiers = [
  { max_files: 10, cli_minimum: 1, cli_maximum: 1, hosted_minimum: 1, hosted_maximum: 1 },
  { max_files: 40, cli_minimum: 2, cli_maximum: 2, hosted_minimum: 1, hosted_maximum: 1 },
  { max_files: 100, cli_minimum: 2, cli_maximum: 3, hosted_minimum: 2, hosted_maximum: 2 },
];
const record: EffectiveReviewPolicy = {
  project_id: project.id, revision: 4, actor_id: 'principal_one', recorded_at: '2026-10-15T12:00:00Z',
  policy: { paused_channels: [], required_channels: ['cli', 'hosted'], max_review_files: 100 },
  round_size_tiers: tiers, effective_round_defaults: { mode: 'project_tiers', tiers, fallback },
};
function json(value: unknown, status = 200): Response {
  return new Response(JSON.stringify(value), { status, headers: { 'content-type': 'application/json' } });
}
async function connected(): Promise<Api> {
  vi.stubGlobal('location', { origin: 'https://service.example' });
  const client = new Api('synthetic-test-token', project.id);
  vi.stubGlobal('fetch', vi.fn().mockResolvedValueOnce(json({ instance_id: 'instance_one' })).mockResolvedValueOnce(json(project)));
  await client.connect();
  return client;
}
afterEach(() => vi.unstubAllGlobals());

describe('review enrollment settings', () => {
  it('reads a single bounded project policy snapshot without writing or requesting a review', async () => {
    const client = await connected();
    const fetchMock = vi.fn().mockResolvedValueOnce(json(record));
    vi.stubGlobal('fetch', fetchMock);
    expect(await client.effectiveReviewPolicy()).toEqual(record);
    expect(fetchMock).toHaveBeenCalledTimes(1);
    const [url, init] = fetchMock.mock.calls[0] as [string, RequestInit];
    expect(new URL(url).pathname).toBe('/api/v1/projects/project_one/reviews/policy');
    expect(new URL(url).search).toBe('?view=effective_round_defaults');
    expect(init).toMatchObject({ method: 'GET', cache: 'no-store', redirect: 'error' });
    expect(init.body).toBeUndefined();
    expect(new Headers(init.headers).get('x-fc-instance')).toBe('instance_one');
    client.close();
  });

  it('accepts only an exact project-scoped unconfigured response and renders the empty state', async () => {
    const client = await connected();
    const empty = { project_id: project.id, state: 'unconfigured' } as const;
    vi.stubGlobal('fetch', vi.fn()
      .mockResolvedValueOnce(json(empty))
      .mockResolvedValueOnce(json({ ...empty, project_id: 'project_other' }))
      .mockResolvedValueOnce(json({ ...empty, state: 'unknown' }))
      .mockResolvedValueOnce(json({ ...empty, revision: 1 }))
      .mockResolvedValueOnce(json({ ...record, effective_round_defaults: undefined }))
      .mockResolvedValueOnce(json({ error: {
        code: 'reviews_policy_unconfigured', message: 'No project policy.', action: 'Configure project policy.',
      } }, 409)));
    const result = await client.effectiveReviewPolicy();
    expect(result).toEqual(empty);
    const html = renderToStaticMarkup(<ReviewEnrollmentDefaultsSummary data={result} />);
    expect(html).toContain('No project review policy is configured.');
    expect(html).not.toContain('Policy revision');
    for (let i = 0; i < 4; i++) {
      await expect(client.effectiveReviewPolicy()).rejects.toMatchObject({ code: 'invalid_response' });
    }
    await expect(client.effectiveReviewPolicy()).rejects.toMatchObject({ code: 'reviews_policy_unconfigured', status: 409 });
    client.close();
  });

  it('rejects cross-project and internally inconsistent policies', () => {
    expect(validEffectiveReviewPolicy(record, project.id)).toBe(true);
    expect(validEffectiveReviewPolicy(record, 'project_other')).toBe(false);
    const differentTiers = [{ ...tiers[0], cli_minimum: 0 }, ...tiers.slice(1)];
    expect(validEffectiveReviewPolicy({ ...record, round_size_tiers: differentTiers }, project.id)).toBe(false);
    expect(validEffectiveReviewPolicy({ ...record, policy: { ...record.policy, paused_channels: ['cli','cli'] } }, project.id)).toBe(false);
  });

  it('allows a zero minimum but rejects invalid bounds even when both tier lists match', () => {
    function validTiers(updated: typeof tiers): boolean {
      return validEffectiveReviewPolicy({
        ...record,
        round_size_tiers: updated,
        effective_round_defaults: { ...record.effective_round_defaults, tiers: updated },
      }, project.id);
    }

    expect(validTiers([{ ...tiers[0], cli_minimum: 0 }, ...tiers.slice(1)])).toBe(true);
    for (const [cli_minimum, cli_maximum] of [[-1, 1], [0, 0], [2, 1], [0, 1001]]) {
      expect(validTiers([{ ...tiers[0], cli_minimum, cli_maximum }, ...tiers.slice(1)])).toBe(false);
    }
    expect(validTiers([tiers[0], tiers[1], tiers[1]])).toBe(false);
  });

  it('renders bounded defaults and thresholds with no form or editor', () => {
    const html = renderToStaticMarkup(<ReviewEnrollmentDefaultsSummary data={record} />);
    expect(html).toContain('Policy revision 4');
    expect(html).toContain('Fallback CLI: 2–6 rounds');
    expect(html).toContain('New PR round bounds by observed file count');
    expect(html).toContain('Existing PR allowances are not changed');
    expect(html).not.toMatch(/<form|<input|<select|<textarea/u);
  });
});
