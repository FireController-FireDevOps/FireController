// Scope asynchronous callbacks to the view or sign-in that started them.
export class ViewOwnership {
  private revision = 0;

  capture() { return this.revision; }
  owns(revision: number) { return revision === this.revision; }
  invalidate() { this.revision++; }
}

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

// A selected worker can be outside the loaded roster (or retired). Keep
// enough information to remove it without offering it as a new choice.
export function retainedWorkerChoices(
  chosen: string[], loaded: { id: string }[], retainedIDs: string[], retainedNames: string[],
) {
  const loadedIDs = new Set(loaded.map(({ id }) => id));
  const names = new Map(retainedIDs.map((id, index) => [id, retainedNames[index]]));
  return chosen.filter((id) => !loadedIDs.has(id)).map((id) => ({ id, name: names.get(id) || id }));
}
