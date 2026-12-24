// The addresses worth opening in the demo, for its index page and for anything
// that walks every page.
import { id, type DemoProject } from './data/build';
import { gallery } from './data/gallery';
import { lantern } from './data/lantern';
import { publicProject } from './data/public';
import { projects, switcherProjects } from './data/world';

export type DemoLink = [text: string, href: string];
export type DemoSection = { title: string; note?: string; links: DemoLink[] };

const home = (at: DemoProject) => `/projects/${at.project.handle}`;
const main: DemoLink[] = [
  ['Delivery', ''],
  ['Project', '/project'],
  ['Jobs', '/jobs'],
  ['What changed', '/changes'],
  ['Search', '/search?q=offline'],
  ['Workers', '/workers'],
  ['Notes', '/notes'],
  ['Inbox', '/inbox'],
  ['Review queue', '/reviews'],
  ['Review history', '/reviews/history'],
  ['Health', '/health'],
  ['Settings', '/settings'],
];
const pagesOf = (at: DemoProject): DemoLink[] => main.map(([text, path]) => [text, home(at) + path]);
const named = (at: DemoProject, kind: string, key: string) => id(kind, `${at.project.handle}/${key}`);

export function demoPages(): DemoSection[] {
  const [first] = lantern.map;
  const run = gallery.pulls.flatMap((item) => item.runs).sort((a, b) => b.found - a.found)[0];
  const issues = (gallery.reads['health/issues'] as { issues: { id: string; detail: string }[] }).issues;
  return [
    { title: lantern.project.name, note: 'A made-up project, the way a busy one looks.', links: pagesOf(lantern) },
    {
      title: 'One of each',
      links: [
        ...lantern.jobs.map((job): DemoLink => [
          `Job: ${job.title}`,
          `${home(lantern)}/jobs/${named(lantern, 'job', job.key)}`,
        ]),
        ...lantern.workers.map((item): DemoLink => [
          `Worker: ${item.name}`,
          `${home(lantern)}/workers/${named(lantern, 'worker', item.key)}`,
        ]),
        ['Note', `${home(lantern)}/notes/${named(lantern, 'note', 'slow-phone')}`],
        [
          'Conversation',
          `${home(lantern)}/workers/${named(lantern, 'worker', 'builder')}?conversation=${named(lantern, 'conversation', 'handoff')}`,
        ],
        ['Project entry', `${home(lantern)}/project/entries/${first.id}`],
        ['Review run', `${home(gallery)}/reviews/runs/${run.id}`],
        [
          'Health alert',
          `${home(gallery)}/health/${issues.find((item) => item.detail.startsWith('A review was imported'))!.id}`,
        ],
        ['Published page', `/public/${publicProject}`],
        ['Page not found', `${home(lantern)}/no-such-page`],
      ],
    },
    {
      title: gallery.project.name,
      note: 'One of everything that can go wrong, wait or finish.',
      links: pagesOf(gallery),
    },
    {
      title: 'One PR for each review state',
      links: gallery.pulls.map(({ pull }) => [
        `#${pull.number} ${pull.title}`,
        `${home(gallery)}/reviews/pulls/${pull.number}`,
      ]),
    },
    {
      title: 'The front of the queue',
      note: 'Only one PR can be first, so each of these is a small project of its own.',
      links: projects.slice(switcherProjects).map((at) => [at.project.name, `${home(at)}/reviews`]),
    },
    ...projects
      .slice(0, switcherProjects)
      .filter((at) => at !== lantern && at !== gallery)
      .map((at) => ({ title: at.project.name, links: pagesOf(at) })),
  ];
}
