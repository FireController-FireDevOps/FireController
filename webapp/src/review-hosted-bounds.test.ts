import { Api } from './api';
import { reviewProviderText } from './review-provider-text';
import { afterEach, expect, it, vi } from 'vitest';

afterEach(() => vi.unstubAllGlobals());

it('accepts the server byte limits for carried details, but nothing larger', async () => {
  const project = { id: 'project_one', name: 'Project', repository: 'owner/repo', github_repository_id: 17 };
  const id = 'adoption_obligation_' + 'a'.repeat(32);
  const at = '2026-11-01T01:00:00Z';
  const value = {
    id,
    project_id: project.id,
    source_revision: 1,
    affected_pull_numbers: [27],
    source: { namespace: 'é'.repeat(100), repository_id: 17, snapshot_sha256: 'b'.repeat(64) },
    original: {
      source_key: 'original-route',
      kind: 'route',
      original_status: 'open',
      affected_pull_numbers: [27],
      summary: 'Summary',
      evidence: [],
    },
    retarget: { target_pull_number: 27, reason: 'é'.repeat(2048), changed_at: at },
    resolution: { reason: 'é'.repeat(2048), resolved_at: at, evidence: [] },
    status: 'resolved',
    revision: 2,
    actor_id: 'principal_one',
    worker_id: 'worker_one',
    created_at: at,
  };
  vi.stubGlobal('location', { origin: 'https://service.example' });
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      return Response.json(
        url.endsWith(id) ? value : url.endsWith('/instance') ? { instance_id: 'instance_one' } : project,
      );
    }),
  );
  const api = new Api('synthetic-token', project.id);
  try {
    await api.connect();
    expect(await api.reviewObligation(id)).toEqual(value);
    for (const [object, key] of [
      [value.source, 'namespace'],
      [value.retarget, 'reason'],
      [value.resolution, 'reason'],
    ] as const) {
      const fields: Record<string, unknown> = object;
      const original = fields[key];
      fields[key] = String(original) + 'x';
      await expect(api.reviewObligation(id)).rejects.toMatchObject({ code: 'invalid_response' });
      fields[key] = original;
    }
  } finally {
    api.close();
  }
});

it.each(['', '> '])('keeps a deeper quote-prefixed fence literal in its enclosing fence (%s)', (prefix) => {
  const fence = ['~~~html', '> ~~~', '<img src="example">', '~~~'].map((line) => prefix + line).join('\n');
  const value = reviewProviderText('Rationale.\n\n' + fence, 'Title');
  expect(value.full).toContain(fence);
  expect(value.rationale).not.toContain('<img');
});
