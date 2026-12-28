// Lantern's published page, as a visitor without a sign-in sees it.
import type { PublicCard, PublicRound, PublicSnapshot } from '../../src/public-site-api';
import { ago, days, hours, id, repositoryOwner } from './build';
import { lantern } from './lantern';

export const publicProject = 'lantern';
const generation = id('public_generation', publicProject);
const card = (key: string, title: string, description: string, phase: string, status: string): PublicCard => ({
  key,
  title,
  description,
  phase,
  status,
  links: [],
});
const lifecycle = (state: string) => (state === 'open' || state === 'merged' || state === 'closed' ? state : 'unknown');

export function publicSnapshot(revision: number): PublicSnapshot {
  const rounds = (item: (typeof lantern.pulls)[number], channel: 'hosted' | 'cli'): PublicRound[] =>
    item.runs
      .filter((run) => run.channel === channel)
      .map((run) => ({
        key: id('public_round', run.id),
        found: run.found,
        accepted: run.accepted,
        routed: run.routed,
        complete: run.complete,
        observed_at: run.finished_at,
        duration_milliseconds: Date.parse(run.finished_at) - Date.parse(run.started_at),
      }));
  return {
    slug: publicProject,
    generation,
    revision,
    published_at: ago(revision === 1 ? 8 * days : 3 * hours),
    cursor: `${generation}:${revision}`,
    content: {
      slug: publicProject,
      presentation: {
        name: lantern.project.name,
        brand_name: 'FireController',
        tagline: lantern.tagline,
        headings: lantern.headings ?? {},
        theme: {},
      },
      description: lantern.description,
      links: [{ key: 'guide', label: 'Reading guide', url: 'https://example.com/lantern/guide' }],
      project_map: [
        card('reading', 'Reading', 'Everything on the article page.', 'Being built', 'Offline reading is being built.'),
        card('search', 'Search', 'Finding something you read before.', 'In review', 'The new layout is in review.'),
      ],
      progress: lantern.jobs
        .filter((job) => job.published)
        .map((job) =>
          card(`job-${job.key}`, job.title, job.published!, '', job.status === 'completed' ? 'Done' : 'In progress'),
        ),
      worker_lanes: [
        {
          key: 'lane-builder',
          label: 'Builder',
          headline: 'Offline reading mode',
          status: 'Working',
          milestones: ['Save article text', 'Open a saved article offline'],
        },
        {
          key: 'lane-designer',
          label: 'Designer',
          headline: 'Search results and filters',
          status: 'In review',
          milestones: [],
        },
      ],
      reviews: lantern.pulls.map((item) => ({
        number: item.pull.number,
        title: item.pull.title,
        url: `https://github.com/${repositoryOwner}/${publicProject}/pull/${item.pull.number}`,
        lifecycle: lifecycle(item.pull.state),
        cli: rounds(item, 'cli'),
        hosted: rounds(item, 'hosted'),
      })),
    },
  };
}
