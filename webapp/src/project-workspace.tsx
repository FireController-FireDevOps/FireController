import type { BrowserProjectOption } from './api';
import type { LiveStatus, Project } from './types';
import './project-workspace.css';

export function projectOptionLabels(projects: readonly BrowserProjectOption[]): string[] {
  // Native option labels strip and collapse ASCII whitespace before display.
  const names = projects.map(project => {
    const label = project.name.replace(/[\t\n\f\r ]+/g, ' ').replace(/^ | $/g, '');
    return /^\p{White_Space}*$/u.test(label) ? project.handle : label;
  });
  const counts = new Map<string, number>();
  for (const name of names) counts.set(name, (counts.get(name) ?? 0) + 1);
  const labels = projects.map((project, index) => counts.get(names[index]!) === 1 ? names[index]! : `${names[index]} (${project.handle})`);
  // A name can itself look like a disambiguated label. In that case put
  // verified unique IDs first, where display names cannot create a collision.
  return new Set(labels).size === labels.length ? labels : projects.map((project, index) => `${project.id}: ${names[index]}`);
}

function selectedOptions(projectID: string, activeName: string, projects: readonly BrowserProjectOption[]) {
  if (projects.length < 2 || !projects.some(project => project.id === projectID)) return [];
  return projects.map(project => project.id === projectID ? { ...project, name: activeName } : project);
}

export function ProjectSwitcher({ projectID, activeName, projects, busy, select }: {
  projectID: string;
  activeName: string;
  projects: readonly BrowserProjectOption[];
  busy: boolean;
  select(projectID: string): void;
}) {
  const options = selectedOptions(projectID, activeName, projects);
  if (options.length === 0) return null;
  const labels = projectOptionLabels(options);
  return <label className="project-workspace-switcher">
    <span>Project</span>
    <select aria-label="Switch project" aria-busy={busy} disabled={busy} value={projectID}
      onChange={event => {
        const target = event.target.value;
        if (!busy && target !== projectID && options.some(project => project.id === target)) select(target);
      }}>
      {options.map((project, index) => <option key={project.id} value={project.id}>{labels[index]}</option>)}
    </select>
  </label>;
}

const metadataLabels: Record<LiveStatus, string> = {
  connecting: 'Connecting to project updates…',
  live: 'Project updates connected',
  reconnecting: 'Reconnecting project updates…',
  closed: 'Project updates disconnected',
};

export function ProjectWorkspaceOverview({ project, displayName, metadataStatus, allowsWrites }: {
  project: Project;
  displayName: string;
  metadataStatus?: LiveStatus;
  allowsWrites: boolean;
}) {
  return <section className="panel project-workspace-overview" aria-label="Project overview">
    <h3>{displayName}</h3>
    <dl>
      <div><dt>Repository</dt><dd>{project.repository}</dd></div>
      {project.handle && <div><dt>Project handle</dt><dd>{project.handle}</dd></div>}
      <div><dt>Project ID</dt><dd>{project.id}</dd></div>
      <div><dt>Browser connection</dt><dd>{allowsWrites ? 'Changes enabled' : 'Read only'}</dd></div>
    </dl>
    {metadataStatus && <p className="muted" role="status">{metadataLabels[metadataStatus]}</p>}
    <p className="muted">Project archive and restore are managed outside this browser workspace.</p>
  </section>;
}
