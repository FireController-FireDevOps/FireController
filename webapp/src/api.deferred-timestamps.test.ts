import { afterEach, expect, it, vi } from 'vitest';
import { Api, validTimestamp } from './api';
import { relativeAge } from './relative-time';
import { retainedTimestampMillis } from './retained-timestamp';

afterEach(() => vi.unstubAllGlobals());

it('accepts retained Go timestamp spellings without rewriting deferred findings', async () => {
  const project = {
    id: 'project_one',
    name: 'Deferred findings',
    github_repository_id: 17,
    repository: 'owner/project',
  };
  const timestamps = [
    '0001-01-01T00:00:00Z',
    '0001-01-01T01:00:00+01:00',
    '2026-11-01T01:00:00,1Z',
    '2026-11-01T1:00:00.123456789Z',
    '2026-11-01T1:00:00,123456789-01:00',
    '2026-11-01T1:00:00,' + '1'.repeat(44) + 'Z',
    '2026-11-02T01:00:00+24:00',
    '2026-11-01T1:00:00,1+24:00',
    '2026-10-31T1:00:00,1-24:00',
    '2026-11-02T01:30:00+24:30',
    '2026-10-31T1:00:00,1-23:60',
    '2026-11-02T02:00:00+24:60',
  ];
  const items = timestamps.map((decided_at, finding) => ({
    pull_number: 27,
    run_id: `review_run_${'a'.repeat(32)}`,
    source_run_id: 'run-one',
    source: 'native',
    channel: 'hosted',
    source_finding_id: `finding-${finding}`,
    severity: 'low',
    title: 'Deferred',
    reason: 'Reason',
    finding,
    actor: 'principal_one',
    decided_at,
  }));
  const body = { project_id: project.id, pull_number: 27, total: items.length, items, has_more: false };
  const json = (value: unknown) =>
    new Response(JSON.stringify(value), { headers: { 'content-type': 'application/json' } });
  vi.stubGlobal('location', { origin: 'https://service.example' });
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL) =>
      String(input).endsWith('/instance') ? json({ instance_id: 'instance_one' }) : json(project),
    ),
  );
  const api = new Api('synthetic-private-token', project.id);
  try {
    await api.connect();
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => json(body)),
    );
    await expect(api.reviewDeferredFindings({ pullNumber: 27 })).resolves.toEqual(body);
    const route = 'review_route_' + 'a'.repeat(32);
    const entry = { ...items[0], source: 'route_entry', route_id: route, run_id: route };
    // Imported run sources are free text and can also be named route_entry.
    const imported = { ...items[0], source: 'route_entry' };
    const withEntry = { ...body, items: [entry, imported, ...items], total: items.length + 2 };
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => json(withEntry)),
    );
    await expect(api.reviewDeferredFindings({ pullNumber: 27 })).resolves.toEqual(withEntry);
    const projectPage = { project_id: project.id, items: [{ ...entry, pull_number: 0 }], total: 1, has_more: false };
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => json(projectPage)),
    );
    await expect(api.reviewDeferredFindings()).resolves.toEqual(projectPage);
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => json({ ...projectPage, pull_number: 27 })),
    );
    await expect(api.reviewDeferredFindings({ pullNumber: 27 })).rejects.toMatchObject({ code: 'invalid_response' });
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => json(withEntry)),
    );
    entry.route_id = 'review_route_' + 'b'.repeat(32);
    await expect(api.reviewDeferredFindings({ pullNumber: 27 })).rejects.toMatchObject({ code: 'invalid_response' });
    for (const decided_at of [
      '2026-11-01T1:00:00,' + '1'.repeat(45) + 'Z',
      '2026-02-30T1:00:00,1Z',
      '2026-11-01T24:00:00,1Z',
      '2026-11-01T1:00:00,1',
      '2026-02-30T01:00:00+24:00',
      '2026-11-01T01:00:00+25:00',
      '2026-11-01T01:00:00+24:61',
    ]) {
      vi.stubGlobal(
        'fetch',
        vi.fn(async () => json({ ...body, total: 1, items: [{ ...items[0], decided_at }] })),
      );
      await expect(api.reviewDeferredFindings({ pullNumber: 27 })).rejects.toMatchObject({ code: 'invalid_response' });
    }
  } finally {
    api.close();
  }
});

it('keeps the canonical timestamp bound at 64 characters', () => {
  expect(validTimestamp('2026-11-01T01:00:00.' + '1'.repeat(43) + 'Z')).toBe(true);
  expect(validTimestamp('2026-11-01T01:00:00.' + '1'.repeat(44) + 'Z')).toBe(false);
});

it('renders retained spellings as relative ages, including a numeric offset', () => {
  const now = Date.parse('2026-11-01T02:03:00.123Z');
  expect(relativeAge('2026-11-02T01:00:00+24:00', now)).toBe('1h 3m ago');
  expect(relativeAge('2026-11-02T01:30:00+24:30', now)).toBe('1h 3m ago');
  expect(relativeAge('2026-10-31T1:00:00,1-23:60', now)).toBe('1h 3m ago');
  expect(relativeAge('2026-11-02T02:00:00+24:60', now)).toBe('1h 3m ago');
  expect(relativeAge('2026-10-31T1:00:00,1-24:00', now)).toBe('1h 3m ago');
  expect(relativeAge('2026-11-01T01:00:00,1Z', now)).toBe('1h 3m ago');
  expect(relativeAge('2026-11-01T1:00:00.123456789Z', now)).toBe('1h 3m ago');
  expect(relativeAge('2026-11-01T1:00:00,123456789-01:00', now)).toBe('3m ago');
});

it('maps the exact retained Go offset example to the same UTC instant', () => {
  const value = '2026-11-01T1:00:00,1+24:00';
  const utc = Date.parse('2026-10-31T01:00:00.100Z');
  expect(retainedTimestampMillis(value)).toBe(utc);
  expect(relativeAge(value, utc + 3 * 60_000)).toBe('3m ago');
});
