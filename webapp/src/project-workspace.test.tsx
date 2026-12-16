import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it, vi } from 'vitest';
import { Api } from './api';
import { BrowserActionMemory } from './browser-actions';
import { PresentationContext } from './presentation-context';
import { ProjectSettings } from './project-settings';
import { ProjectSwitcher } from './project-workspace';
import type { Presentation, Project } from './types';
import { WorkspaceContext, type WorkspaceValue } from './workspace';

const first = { id: 'project_' + '1'.repeat(32), handle: 'first', name: 'Former name' };
const second = { id: 'project_' + '2'.repeat(32), handle: 'second', name: 'Live workspace' };
const project: Project = { ...first, repository: 'example/repository', github_repository_id: 42 };
const presentation: Presentation = {
  project_id: first.id, revision: 3, name: 'Live workspace', brand_name: '', tagline: '',
  headings: {}, theme: {}, updated_at: '2026-12-17T01:20:00Z',
};

describe('project workspace switcher', () => {
  it('uses the active live name over the original catalog name and keeps immutable option IDs', () => {
    const html = renderToStaticMarkup(<ProjectSwitcher projectID={first.id} activeName={presentation.name}
      projects={[first, second]} busy={false} select={vi.fn()} />);
    expect(html).toContain('aria-label="Switch project"');
    expect(html).toContain(`value="${first.id}" selected=""`);
    expect(html).toContain('Live workspace (first)');
    expect(html).toContain('Live workspace (second)');
    expect(html).not.toContain('Former name');
    expect(html).not.toContain('disabled');
    expect(html).not.toContain('value="first"');
  });

  it('keeps busy selection inert and omits the switcher without a verified alternate', () => {
    const switcher = (projects: typeof first[], busy = false) => renderToStaticMarkup(<ProjectSwitcher
      projectID={first.id} activeName={presentation.name} projects={projects} busy={busy} select={vi.fn()} />);
    expect(switcher([first, second], true)).toMatch(/<select[^>]*aria-busy="true"[^>]*disabled/u);
    expect(switcher([first])).toBe('');
    expect(switcher([second, { ...second, id: 'project_' + '3'.repeat(32) }])).toBe('');
  });
});

describe('project settings workspace identity', () => {
  it('shows verified project metadata and connection status without exposing mutation controls', () => {
    const api = new Api('fixture-token-never-sent', first.id);
    const read = vi.spyOn(api, 'presentation');
    const controller = new AbortController();
    const sessionID = 'f'.repeat(32), instanceID = 'instance_' + 'f'.repeat(32);
    const value: WorkspaceValue = {
      session: {
        api, project, instanceId: instanceID, nonce: 'fixture-session', controller, projectController: new AbortController(),
        presentationSnapshot: { presentation, event_cursor: 'fixture' }, worker: null,
        binding: { version: 1, projectID: first.id, instanceID, sessionID, expiresAt: '2026-12-17T23:00:00Z', selectedworkerID: '' },
        actions: new BrowserActionMemory(),
      },
      key: ['fixture'], home: '/projects/' + first.id, selectWorker: vi.fn(), fail: vi.fn(), ready: true,
    };
    const html = renderToStaticMarkup(<QueryClientProvider client={new QueryClient()}>
      <PresentationContext.Provider value={presentation}><WorkspaceContext.Provider value={value}>
        <ProjectSettings metadataStatus="reconnecting" />
      </WorkspaceContext.Provider></PresentationContext.Provider>
    </QueryClientProvider>);
    expect(html).toContain('Project settings');
    expect(html).toContain('Live workspace');
    expect(html).toContain('example/repository');
    expect(html).toContain('Project handle');
    expect(html).toContain('Read only');
    expect(html).toContain('Reconnecting project updates…');
    expect(html).toContain('does not permit project appearance changes');
    expect(html).not.toContain('<form');
    expect(html).not.toContain('Save appearance');
    expect(read).not.toHaveBeenCalled();
    api.close();
  });
});
