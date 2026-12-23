import type { Project } from './types';

// Canonical IDs remain the cache and URL identity in this stack. A server-
// verified stable handle may identify the same project when opening a link.
export function projectMatches(project: Pick<Project, 'id'|'handle'>, selector: string | undefined): boolean {
  return selector === project.id || (project.handle !== undefined && selector === project.handle);
}
export function projectHome(project: Pick<Project, 'id'>): string {
  return '/projects/' + encodeURIComponent(project.id);
}
export function canonicalProjectLocation(project: Pick<Project, 'id'|'handle'>, location: {pathname:string;search:string;hash:string}): string {
  const prefix = /^\/projects\/([^/]+)(?=\/|$)/u.exec(location.pathname);
  let selected: string | undefined;
  try { if (prefix) selected = decodeURIComponent(prefix[1]); } catch { /* malformed route has no verified alias */ }
  if (!prefix || !projectMatches(project, selected)) return projectHome(project);
  return projectHome(project) + location.pathname.slice(prefix[0].length) + location.search + location.hash;
}
