import { readFileSync } from 'node:fs';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter } from 'react-router';
import { expect, it } from 'vitest';
import { mergedSince, ProjectLanding, stepsOf } from './project-landing';
import type { ProjectMapEntry, ProjectMapOverview } from './types';
import type { VisitorParts } from './visitor-api';
import { WorkspaceContext, type Session } from './workspace';

const key = ['fc', 'fixture'];
const entry = (title: string, phases: [string, string, boolean?][], more: Partial<ProjectMapEntry> = {}) =>
  ({
    id: title,
    project_id: 'project_1',
    kind: 'workstream',
    title,
    description: '',
    state: '',
    next: '',
    phases: phases.map(([name, state, archived = false]) => ({ id: '', name, state, archived })),
    links: [],
    archived: false,
    ...more,
  }) as unknown as ProjectMapEntry;

const full: ProjectMapOverview = {
  project_id: 'project_1',
  goal: entry(
    'First walk',
    [
      ['Log in', 'done'],
      ['Walk', 'now: being joined up'],
      ['Fly', 'later', true],
    ],
    {
      state: 'Draft',
      links: [{ label: 'Code', url: 'https://example.com/code' }],
    },
  ),
  areas: [
    entry('World', [
      ['Rooms', 'not started'],
      ['Doors', 'proven'],
      ['Weather', 'partly built'],
      ['Old', 'finished', true],
    ]),
    entry('Players', [['Names', 'finished']]),
  ],
  pieces: [
    entry(
      'Movement',
      [
        ['Build it', 'done'],
        ['Join it up', 'now'],
      ],
      { next: 'Walk through a door.' },
    ),
  ],
  updated_at: '2026-12-25T00:00:00Z',
  active_jobs: 7,
  pulls: {
    open: 1,
    merged: 3308,
    merged_30_days: 131,
    first_merge_at: '2025-04-03T00:00:00Z',
    weeks: [
      { monday: '2026-12-14', merged: 25 },
      { monday: '2026-12-21', merged: 54 },
    ],
    counted_at: '2026-12-25T00:00:00Z',
  },
};

function draw(overview: ProjectMapOverview | undefined, visitor?: Partial<VisitorParts>): string {
  const client = new QueryClient();
  client.setQueryData([...key, 'map-overview'], overview);
  const session = {
    controller: new AbortController(),
    projectController: new AbortController(),
    project: { id: 'project_1', repository: 'example/project' },
    visitor,
  } as unknown as Session;
  try {
    return renderToStaticMarkup(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <WorkspaceContext.Provider value={{ session, key, home: '/projects/example', fail: () => {} }}>
            <ProjectLanding plain={<p>Only the words</p>} rest={<p>The rest</p>} />
          </WorkspaceContext.Provider>
        </QueryClientProvider>
      </MemoryRouter>,
    ).replaceAll('<!-- -->', '');
  } finally {
    client.clear();
  }
}

it('starts with the compact Project banner while the overview is pending', () => {
  expect(draw(undefined)).toContain('<div class="landing"><div class="page-skeleton"');
  expect(draw(full)).toContain('<div class="landing">');
});

it('shows the goal, the areas and the big pieces with live numbers', () => {
  const html = draw(full);
  for (const text of [
    'First walk',
    'Draft',
    'Being joined up',
    'Split into 4 parts across 2 areas.',
    '<strong>3</strong><span>of 4 parts under way',
    '<strong>2</strong><span>proven by tests so far',
    'Doors: Partly built and proven',
    '1 of 2 done',
    'Walk through a door.',
    'merged since April 2025',
    '3,308',
    'open pull request<',
    'active jobs',
    'Week of 21 Dec: 54',
    'https://example.com/code',
    'The rest',
  ])
    expect(html).toContain(text);
  // Archived steps and parts are gone from the page and from its counts.
  expect(html).not.toMatch(/Fly|Old:|Only the words/u);
});

it('shows the merged total when the first merge date is unknown', () => {
  const html = draw({ ...full, pulls: { ...full.pulls!, first_merge_at: undefined } });
  expect(html).toContain('<dt>merged in total</dt><dd>3,308</dd>');
  expect(html).not.toContain('merged since');
});

it('keeps the closing text and links after any extra entries', () => {
  const html = draw(full);
  const entry = html.indexOf('<p>The rest</p>');
  expect(entry).toBeGreaterThan(html.indexOf('class="project-now"'));
  expect(html.indexOf('The rest is live.')).toBeGreaterThan(entry);
  expect(html.indexOf('href="https://example.com/code"')).toBeGreaterThan(entry);
});

it('keeps a project without a goal, areas or big pieces as it was', () => {
  const html = draw({ project_id: 'project_1', areas: [], pieces: [], active_jobs: 2 });
  expect(html).toBe('<p>Only the words</p>');
});

it('leaves out numbers it does not have, and jobs a visitor may not see', () => {
  const parts = { changes: true, jobs: false, reviews: false };
  const html = draw({ ...full, pulls: undefined, active_jobs: 0 }, parts);
  expect(html).toContain('First walk');
  expect(html).not.toMatch(/active job|merged|landing-stats/u);
  expect(draw(full, { ...parts, jobs: true })).toContain('active jobs');
});

it('shows visitors the links in the text as plain words', () => {
  const link = 'https://example.com/plan';
  const linked = (one: ProjectMapEntry) => ({ ...one, description: `See [the plan](${link}).` });
  const overview = {
    ...full,
    goal: linked(full.goal!),
    areas: full.areas.map(linked),
    pieces: full.pieces.map(linked),
  };
  expect(draw(overview).split(`href="${link}"`)).toHaveLength(5);
  const html = draw(overview, { changes: true, jobs: true, reviews: true });
  expect(html).toContain('See <span>the plan</span>.');
  expect(html).not.toContain(link);
  // The project's own links are chosen for the page, so they stay.
  expect(html).toContain('href="https://example.com/code"');
});

it('reads a step’s word and its note, and the month of the first merge', () => {
  expect(stepsOf(entry('Goal', [['Walk', 'now: built: being joined up']]))).toEqual([
    { name: 'Walk', state: 'now', note: 'built: being joined up' },
  ]);
  const now = new Date('2026-12-25T00:00:00Z');
  expect(mergedSince('2026-10-12T00:00:00Z', now)).toBe('October');
  expect(mergedSince('2025-04-03T00:00:00Z', now)).toBe('April 2025');
});

it('keeps count labels inside their percentage-height bars rather than beside them in the flex column', () => {
  const html = draw({
    ...full,
    pulls: {
      ...full.pulls!,
      weeks: [
        { monday: '2026-12-07', merged: 100 },
        { monday: '2026-12-14', merged: 99 },
        { monday: '2026-12-21', merged: 1 },
      ],
    },
  });
  expect(html).toContain('<i style="height:100%"><em aria-hidden="true">100</em></i>');
  expect(html).toContain('<i style="height:99%"></i>');
  expect(html).toContain('<i style="height:1%"><em aria-hidden="true">1</em></i>');
});

it('keeps week labels out of bar sizing and reserves room above the plot', () => {
  const css = readFileSync(new URL('./project-landing.css', import.meta.url), 'utf8');
  const bar = css.match(/\.landing-weeks li i \{([^}]+)\}/)?.[1];
  const label = css.match(/\.landing-weeks em \{([^}]+)\}/)?.[1];
  const plot = css.match(/\.landing \.landing-weeks ol \{([^}]+)\}/)?.[1];
  expect(bar).toContain('flex-shrink: 0;');
  expect(bar).toContain('position: relative;');
  expect(label).toContain('position: absolute;');
  expect(label).toContain('bottom: 100%;');
  expect(plot).toContain('margin-top: calc(1.5 * var(--text-m) + 8px);');
});
