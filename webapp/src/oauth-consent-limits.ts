// Mirrors the project and explicit worker selection caps in internal/core/oauth.go.
// The service remains authoritative, including for the separate All workers choice.
const maxProjects = 16;
const maxWorkers = 16;

type Choice = { all: boolean; workers: string[] };

export function consentSelectionLimits(selected: readonly (readonly [string, Choice])[]) {
  const tooManyProjects = selected.length > maxProjects;
  const workerLimitProjects = selected.filter(([, choice]) => !choice.all && choice.workers.length > maxWorkers)
    .map(([id]) => id);
  return {
    maxProjects,
    maxWorkers,
    tooManyProjects,
    workerLimitProjects,
    ready: selected.length > 0 && !tooManyProjects && workerLimitProjects.length === 0
      && selected.every(([, choice]) => choice.all || choice.workers.length > 0),
  };
}
