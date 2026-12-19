import { QueryClient } from '@tanstack/react-query';
import { expect, it } from 'vitest';
import { reviewSnapshotKey } from './review-workspace';

it('invalidates current review history without invalidating explicitly pinned snapshots', async () => {
  const client = new QueryClient();
  const key = ['fc', 'session', 'instance', 'project_one', 'worker_one'];
  const other = [...key.slice(0, 3), 'project_other', key[4]];
  const current = [reviewSnapshotKey(key, undefined, 'pull', 42), reviewSnapshotKey(key, undefined, 'run', 'run_1')];
  const keep = [
    reviewSnapshotKey(key, 'snapshot_fixture', 'pull', 42),
    reviewSnapshotKey(key, 'snapshot_fixture', 'run', 'run_1'),
    reviewSnapshotKey(key, 'current', 'pull', 42),
    reviewSnapshotKey(other, undefined, 'pull', 42),
  ];
  try {
    for (const queryKey of [...current, ...keep]) client.setQueryData(queryKey, 'inert');
    await client.invalidateQueries({ queryKey: [...key, 'reviews', 'current'], refetchType: 'none' });
    for (const queryKey of current) expect(client.getQueryState(queryKey)?.isInvalidated).toBe(true);
    for (const queryKey of keep) expect(client.getQueryState(queryKey)?.isInvalidated).toBe(false);
  } finally {
    client.clear();
  }
});
