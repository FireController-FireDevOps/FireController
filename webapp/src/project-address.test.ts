import { describe, expect, it } from 'vitest';
import { canonicalProjectLocation, projectMatches } from './project-address';
describe('verified project handle navigation', () => {
  const project = {id:'project.β',handle:'known'};
  it('preserves a recognized detail route, query and fragment when canonicalizing', () => {
    expect(canonicalProjectLocation(project,{pathname:'/projects/known/jobs/j',search:'?view=all',hash:'#note'})).toBe('/projects/project.%CE%B2/jobs/j?view=all#note');
    expect(projectMatches(project,'project.β')).toBe(true);
  });
  it('drops an unverified alias or malformed route rather than attaching another project detail', () => {
    for (const pathname of ['/projects/other/jobs/private','/projects/%','/projects/known-extra/jobs/private'])
      expect(canonicalProjectLocation(project,{pathname,search:'?secret=other',hash:'#other'})).toBe('/projects/project.%CE%B2');
  });
});
