import { describe, expect, it } from 'vitest';
import { LatestReload, ViewOwnership, retainedWorkerChoices, workerDraftFromProject } from './oauth-editor-state';

describe('connected apps editor state', () => {
  it('retains the newest successful snapshot when an earlier read completes later', async () => {
    const reload = new LatestReload();
    const snapshots: string[][] = [];
    let resolveEarlier!: (workers: string[]) => void;
    const earlier = new Promise<string[]>((resolve) => { resolveEarlier = resolve; });
    const append = (workers: string[]) => snapshots.push(workers);
    const unexpected = (error: unknown) => { throw error; };
    const pending = reload.run(() => earlier, append, unexpected);
    await reload.run(async () => ['worker_current'], append, unexpected);
    resolveEarlier(['worker_previous']);
    await pending;
    expect(snapshots).toEqual([['worker_current']]);
  });

  it('keeps a disconnected app absent while waiting for the post-change page', async () => {
    const reload = new LatestReload();
    let visible = ['second-app'];
    let finishOld!: (apps: string[]) => void;
    let finishNew!: (apps: string[]) => void;
    const older = new Promise<string[]>((resolve) => { finishOld = resolve; });
    const current = new Promise<string[]>((resolve) => { finishNew = resolve; });
    const accept = (apps: string[]) => { visible = apps; };
    const unexpected = (error: unknown) => { throw error; };
    const pending = reload.run(() => older, accept, unexpected);
    const refresh = reload.run(() => current, accept, unexpected);
    finishOld(['disconnected-app', 'second-app']);
    await pending;
    expect(visible).toEqual(['second-app']);
    finishNew(['second-app', 'third-app']);
    await refresh;
    expect(visible).toEqual(['second-app', 'third-app']);
  });

  it('ignores delayed callbacks after loading a fresh view', async () => {
    const ownership = new ViewOwnership();
    const previous = ownership.capture();
    let completePrevious!: (value: string) => void;
    const delayed = new Promise<string>((resolve) => { completePrevious = resolve; });
    const visible: string[] = [];
    const former = delayed.then((value) => {
      if (ownership.owns(previous)) visible.push(value);
    });

    ownership.invalidate();
    const current = ownership.capture();
    if (ownership.owns(current)) visible.push('current');
    completePrevious('previous');
    await former;
    expect(visible).toEqual(['current']);
  });

  it('shows selected workers absent from the loaded list only until removed', () => {
    const loaded = [{ id: 'active' }];
    const ids = ['active', 'unlisted'];
    const names = ['Active worker', 'Previously selected worker'];
    expect(retainedWorkerChoices(ids, loaded, ids, names)).toEqual([{ id: 'unlisted', name: names[1] }]);
    expect(retainedWorkerChoices(['active'], loaded, ids, names)).toEqual([]);
  });

  it('initializes the next draft from refreshed props without altering an open draft', () => {
    const previous = { all_workers: false, worker_ids: ['worker_previous'] };
    const current = { all_workers: true, worker_ids: ['worker_current'] };
    const open = workerDraftFromProject(previous);
    const next = workerDraftFromProject(current);
    expect(open).toEqual({ all: false, chosen: ['worker_previous'] });
    expect(next).toEqual({ all: true, chosen: ['worker_current'] });
    next.chosen.push('worker_draft');
    expect(current.worker_ids).toEqual(['worker_current']);
  });
});
