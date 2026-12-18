import { afterEach, describe, expect, it, vi } from 'vitest';
import { Api } from './api';

const project = {
  id: 'project_one',
  name: 'Synthetic settings',
  github_repository_id: 123,
  repository: 'owner/repository',
};

function json(value: unknown): Response {
  return new Response(JSON.stringify(value), { headers: { 'content-type': 'application/json' } });
}

afterEach(() => vi.unstubAllGlobals());

describe('settings catalog', () => {
  it('accepts settings from every registry group', async () => {
    vi.stubGlobal('location', { origin: 'https://service.example' });
    const client = new Api('synthetic-private-token', project.id);
    const integer = (key: string) => ({
      key,
      type: 'integer',
      description: 'A number.',
      default: '30',
      values: [],
      scopes: ['instance'],
      minimum: 1,
      maximum: 3650,
      unit: 'days',
    });
    const catalog = {
      settings: [
        integer('settings.retention.capture_days'),
        integer('settings.health.restore_proof_max_age_days'),
        integer('settings.inbox.reminder_first_seconds'),
        {
          key: 'settings.review.auto_restack',
          type: 'enum',
          description: 'Restack.',
          default: 'off',
          values: ['on', 'off'],
          scopes: ['project'],
        },
      ],
    };
    vi.stubGlobal(
      'fetch',
      vi
        .fn()
        .mockResolvedValueOnce(json({ instance_id: 'instance_one' }))
        .mockResolvedValueOnce(json(project))
        .mockResolvedValueOnce(json(catalog)),
    );
    await client.connect();
    await expect(client.settings()).resolves.toHaveLength(4);
  });
});
