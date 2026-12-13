import { describe, expect, it } from 'vitest';
import { consentSelectionLimits } from './oauth-consent-limits';

const workers = Array.from({ length: 16 }, (_, i) => 'worker_' + i);
const project = (index: number, all = false): [string, { all: boolean; workers: string[] }] =>
  ['project_' + index, { all, workers }];

describe('OAuth consent approval selection', () => {
  it('accepts the supported project and explicit worker boundaries', () => {
    const selected = Array.from({ length: 16 }, (_, i) => project(i));
    expect(consentSelectionLimits(selected)).toMatchObject({ ready: true, tooManyProjects: false, workerLimitProjects: [] });
  });

  it('keeps All workers valid independently of a retained individual draft', () => {
    const all = project(0, true);
    all[1].workers = [...workers, 'worker_extra'];
    expect(consentSelectionLimits([all])).toMatchObject({ ready: true, workerLimitProjects: [] });
  });

  it('identifies which consent selections are too large before approval', () => {
    const projects = Array.from({ length: 17 }, (_, i) => project(i));
    expect(consentSelectionLimits(projects)).toMatchObject({ ready: false, tooManyProjects: true, workerLimitProjects: [] });
    projects[0][1].workers = [...workers, 'worker_extra'];
    expect(consentSelectionLimits(projects.slice(0, 1))).toMatchObject({ ready: false, tooManyProjects: false, workerLimitProjects: ['project_0'] });
  });
});
