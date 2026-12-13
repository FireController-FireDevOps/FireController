// Only the latest reload owns the connected-apps view and its error.
export class LatestReload {
  private generation = 0;

  invalidate() {
    this.generation++;
  }

  async run<T>(read: () => Promise<T>, accept: (value: T) => void, fail: (error: unknown) => void) {
    const generation = ++this.generation;
    let value: T;
    try {
      value = await read();
    } catch (error) {
      if (generation === this.generation) fail(error);
      return;
    }
    if (generation === this.generation) accept(value);
  }
}

// Take a new snapshot only on opening the editor. Later prop updates must
// not overwrite an in-progress user draft.
export function workerDraftFromProject(project: { all_workers: boolean; worker_ids: string[] }) {
  return { all: project.all_workers, chosen: [...project.worker_ids] };
}
