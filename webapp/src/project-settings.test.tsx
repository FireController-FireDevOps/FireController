import { describe, expect, it } from 'vitest';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderToStaticMarkup } from 'react-dom/server';
import { createMemoryRouter, MemoryRouter, RouterProvider } from 'react-router';
import App, { leavesActionProject } from './App';
import { BrowserActionMemory } from './browser-actions';
import { decodePresentationDraft, presentationDraft, ProjectSettings } from './project-settings';
import type { ReviewGroup } from './types';
import { WorkspaceContext, type Session } from './workspace';

describe('browser connection and appearance input', () => {
  it('offers one login without a permission-mode checkbox', () => {
    const router = createMemoryRouter([{ path: '*', element: <App /> }]);
    const html = renderToStaticMarkup(
      <QueryClientProvider client={new QueryClient()}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    );
    expect(html).toContain('class="connect-layout"');
    expect(html).not.toMatch(/type="checkbox"/u);
    expect(html).not.toContain('Enable message and appearance changes');
    expect(html).not.toContain('Save appearance');
  });
  it('guards exits to another project, root and public routes while allowing same-project view changes', () => {
    for (const pathname of ['/', '/projects/project_two/inbox', '/public/showcase', '/public'])
      expect(leavesActionProject('project_one', pathname)).toBe(true);
    for (const pathname of [
      '/projects/project_one',
      '/projects/project_one/inbox',
      '/projects/project_one/inbox/conversation_one',
      '/projects/project_one/settings',
    ])
      expect(leavesActionProject('project_one', pathname)).toBe(false);
  });
  it.each([
    [false, false],
    [true, false],
    [true, true],
  ])('separates queue sorting (%s) from appearance changes (%s)', (writes, appearance) => {
    const client = new QueryClient();
    const key = ['project_one'];
    const session = {
      nonce: 'connection',
      worker: null,
      controller: new AbortController(),
      actions: new BrowserActionMemory(),
      api: { browserCapabilities: { allow_writes: writes, can_edit_presentation: appearance } },
    } as unknown as Session;
    client.setQueryData([...key, 'queue-sorting'], { mode: 'auto', writable: true, revision: 1 });
    client.setQueryData(
      [...key, 'project-credentials'],
      [
        {
          id: 'credential_me',
          kind: 'personal',
          permissions: ['read', 'write', 'manage'],
          yours: true,
          label: 'Laptop',
          created_at: '2026-10-11T00:00:00Z',
          last_used_at: '2026-10-12T00:00:00Z',
        },
        {
          id: 'credential_agent',
          kind: 'connector',
          permissions: ['read', 'write'],
          yours: false,
          worker_ids: ['worker_one', 'worker_gone'],
          other_projects: ['harbor'],
        },
      ],
    );
    client.setQueryData([...key, 'workers', 'acts-as'], { items: [{ id: 'worker_one', name: 'Builder' }] });
    client.setQueryData([...key, 'settings', 'presentation'], {
      presentation: {
        name: 'Project',
        brand_name: 'Brand',
        tagline: 'Workspace',
        headings: {},
        theme: {},
        revision: 1,
      },
    });
    try {
      const section = (slug: string) =>
        renderToStaticMarkup(
          <MemoryRouter initialEntries={[`/projects/project_one/settings?section=${slug}`]}>
            <QueryClientProvider client={client}>
              <WorkspaceContext.Provider
                value={{
                  session,
                  key,
                  home: '/projects/project_one',
                  fail: () => {},
                }}
              >
                <ProjectSettings />
              </WorkspaceContext.Provider>
            </QueryClientProvider>
          </MemoryRouter>,
        );
      const sorting = section('queue-sorting');
      expect(sorting.includes('>Save queue sorting</button>')).toBe(writes);
      expect(sorting).not.toContain('>Save appearance</button>');
      // A view-only visitor sees the value, and why there is nothing to save.
      expect(sorting).toContain('Project queue order');
      expect(sorting.includes('your sign-in can only read this project')).toBe(!writes);
      expect(section('appearance').includes('>Save appearance</button>')).toBe(appearance);
      // Nobody has to choose a worker first.
      expect(sorting + section('appearance')).not.toMatch(/disabled=""[^>]*>Save /u);
      if (appearance) {
        const access = section('access');
        expect(access).toContain('2026-10-11T00:00:00Z');
        expect(access).toContain('2026-10-12T00:00:00Z');
        expect(access).toContain('Creation date unknown');
        expect(access).toContain('Last use unknown');
        expect(access).toMatch(/Laptop<\/strong><span[^>]*>This is you<.*?>Manage<.*?>Rename</u);
        // Workers go by name where the name is known, and only other people's access can be revoked.
        expect(access).toContain('Acts as Builder, worker_gone');
        expect(access).toContain('Also in harbor');
        expect(access).toContain('>Read and write</span>');
        expect(access.match(/>Revoke</gu)).toHaveLength(1);
      }
      // Only a manager's menu lists the manager sections, and an unknown one opens the first.
      expect(sorting.includes('Archive or delete')).toBe(appearance);
      for (const name of ['Access', 'Add a worker', 'Appearance', 'Public page'])
        expect(sorting.includes(`>${name}</`)).toBe(appearance);
      expect(section('unknown')).toMatch(/aria-current="page"[^>]*><svg.*?<\/svg>How you work</u);
      // Every section has a place in the menu, under one of its two parts.
      const names = [...sorting.matchAll(/<\/svg>([^<]+)<\/a>/gu)].map(([, name]) => name);
      const own = ['Public page', 'Appearance', 'Access', 'Add a worker'];
      expect(names).toEqual([
        ...['How you work', 'Reviews', 'Queue sorting', 'CI', 'Jobs, workers and coordinator', 'Reminders'],
        ...(appearance ? own : []),
        ...['Health', 'Retention'],
        ...(appearance ? ['Archive or delete'] : []),
      ]);
      expect(sorting).toMatch(/<p>Way of working<\/p>.*<p>Project<\/p>/u);
    } finally {
      client.clear();
    }
  });
  it('round-trips complete settings with literal headings and default theme reset', () => {
    const config = {
      name: 'Project <literal>',
      brand_name: 'Project brand',
      tagline: 'Project workspace',
      headings: { hero_title: '<script>Literal text</script>' },
      theme: {},
    };
    const draft = presentationDraft(config);
    expect(decodePresentationDraft(draft)).toEqual(config);
    expect(Object.hasOwn(draft, 'review_groups')).toBe(false);
    expect(Object.hasOwn(decodePresentationDraft(draft), 'review_groups')).toBe(false);
    expect(decodePresentationDraft({ ...draft, headings: '{}', theme: '{}' })).toMatchObject({
      headings: {},
      theme: {},
    });
  });
  it('preserves optional suggested size without inventing a default', () => {
    const base = { name: 'Project', brand_name: 'Brand', tagline: 'Workspace', headings: {}, theme: {} };
    expect(presentationDraft(base).suggested_max_pr_files).toBeUndefined();
    const draft = presentationDraft({ ...base, suggested_max_pr_files: 80 });
    expect(decodePresentationDraft({ ...draft, name: 'Changed' }).suggested_max_pr_files).toBe(80);
    expect(decodePresentationDraft({ ...draft, suggested_max_pr_files: 0 }).suggested_max_pr_files).toBe(0);
    for (const count of [-1, 1.5, 100001])
      expect(() => decodePresentationDraft({ ...draft, suggested_max_pr_files: count })).toThrow();
  });
  it('preserves worker pins through appearance edits and rejects duplicate or malformed orders', () => {
    const config = {
      name: 'Project',
      brand_name: 'Brand',
      tagline: 'Workspace',
      headings: {},
      theme: {},
      worker_order: ['worker_two', 'worker_one'],
    };
    const draft = presentationDraft(config);
    config.worker_order.reverse();
    expect(decodePresentationDraft({ ...draft, name: 'Renamed' }).worker_order).toEqual(['worker_two', 'worker_one']);
    expect(decodePresentationDraft({ ...draft, worker_order: [] }).worker_order).toEqual([]);
    for (const order of [['worker_one', 'worker_one'], ['bad/id'], Array(101).fill('worker_one')])
      expect(() => decodePresentationDraft({ ...draft, worker_order: order })).toThrow();
  });
  it('retains independently owned review groups through unrelated appearance edits', () => {
    const config = {
      name: 'Project',
      brand_name: 'Brand',
      tagline: 'Workspace',
      headings: {},
      theme: {},
      review_groups: [{ title: 'Foundation', pull_numbers: [1, 3] }],
    };
    const draft = presentationDraft(config);
    expect(decodePresentationDraft(draft)).toEqual(config);
    config.review_groups[0].title = 'Source changed';
    config.review_groups[0].pull_numbers.push(99);
    expect(draft.review_groups).toEqual([{ title: 'Foundation', pull_numbers: [1, 3] }]);
    const decoded = decodePresentationDraft({ ...draft, name: 'Renamed', theme: '{"surface_text":"#000000"}' });
    expect(decoded).toMatchObject({
      name: 'Renamed',
      theme: { surface_text: '#000000' },
      review_groups: [{ title: 'Foundation', pull_numbers: [1, 3] }],
    });
    decoded.review_groups![0].title = 'Decoded changed';
    decoded.review_groups![0].pull_numbers.push(7);
    expect(draft.review_groups).toEqual([{ title: 'Foundation', pull_numbers: [1, 3] }]);
    expect(config.review_groups).toEqual([{ title: 'Source changed', pull_numbers: [1, 3, 99] }]);
  });
  it('refuses malformed or duplicate preserved groups through common config validation', () => {
    const draft = presentationDraft({
      name: 'Project',
      brand_name: 'Brand',
      tagline: 'Workspace',
      headings: {},
      theme: {},
    });
    for (const groups of [
      null,
      [{ title: 'One', pull_numbers: [1, 1] }],
      [
        { title: 'One', pull_numbers: [1] },
        { title: 'Two', pull_numbers: [1] },
      ],
      [{ title: 'One', pull_numbers: [0] }],
      [{ title: 'One', pull_numbers: [1], extra: true }],
    ]) {
      expect(() => decodePresentationDraft({ ...draft, review_groups: groups as unknown as ReviewGroup[] })).toThrow(
        'Use supported headings, colors, contrast and bounded text.',
      );
    }
    expect(decodePresentationDraft({ ...draft, review_groups: [] }).review_groups).toEqual([]);
  });
  it('normalizes supported uppercase merged colors in appearance drafts', () => {
    const draft = presentationDraft({
      name: 'Project',
      brand_name: 'Brand',
      tagline: 'Workspace',
      headings: {},
      theme: {},
    });
    const theme =
      '{"merged_background":"#F2EBF8","merged_text":"#392451","merged_rail":"#7042A0","merged_rail_text":"#FFFFFF"}';
    expect(decodePresentationDraft({ ...draft, theme }).theme).toEqual({
      merged_background: '#f2ebf8',
      merged_text: '#392451',
      merged_rail: '#7042a0',
      merged_rail_text: '#ffffff',
    });
  });
  it('rejects unknown fields, scalar/null objects, executable CSS, invalid contrast and oversized input locally', () => {
    const valid = presentationDraft({
      name: 'Project',
      brand_name: 'Brand',
      tagline: 'Workspace',
      headings: {},
      theme: {},
    });
    for (const change of [
      { headings: 'null' },
      { headings: '[]' },
      { headings: '{"unknown":"heading"}' },
      { theme: '{"canvas_text":"url(javascript:alert(1))"}' },
      { theme: '{"canvas_text":"#e8e7e4"}' },
      { theme: ' '.repeat((16 << 10) + 1) },
      { name: '' },
    ])
      expect(() => decodePresentationDraft({ ...valid, ...change })).toThrow();
  });
});
