import { publicContent, publicTimestamp, type PublicContent, type PublicLink } from './public-site-api';
import type { Project } from './types';

/** Which pages a signed-out visitor can open. Each is off until a manager turns it on. */
export const visitorSwitches = {
  project: [
    'Project page',
    'The goal, areas and big pieces of work. When an agent edits them, visitors see it straight away.',
  ],
  reviews: ['Review queue and PR pages', 'Open and recent PRs, with their reviews, CI and scores.'],
  hosted_findings: ['Findings from Hosted reviews', 'These are already on GitHub.'],
  cli_findings: ['Findings from CLI reviews', 'Each one shows once it’s fixed.'],
  changes: ['What changed', 'The notes agents already write when something goes live.'],
  jobs: ['Jobs', 'Title, status and who has it. Nothing else from the job.'],
  workers: ['Workers', 'Name, role and current jobs.'],
} as const;
export type VisitorSwitch = keyof typeof visitorSwitches;
const switchNames = Object.keys(visitorSwitches) as VisitorSwitch[];
export type PublicVisitors = Partial<Record<VisitorSwitch, boolean>> & { hidden_jobs?: string[] };

/** The approved public text the server stores; private references stay as they are. */
export type PublicManifest = Omit<PublicContent, 'reviews'> & {
  reviews: { number: number; title: string; url: string }[];
  job_refs?: unknown[];
  map_refs?: unknown[];
  worker_refs?: unknown[];
  visitors?: PublicVisitors;
};
export type Publication = {
  revision: number;
  enabled: boolean;
  manifest: PublicManifest | null;
  refresh_error: string;
  confirmed_at: string;
};
export type PublicationInput = { expected_revision: number; enabled: boolean; manifest: PublicManifest };
export type PublicationPreview = PublicationInput & { content: PublicContent; preview_sha256: string };
export type PublicationReceipt = { revision: number; outcome: string };

const object = (value: unknown): value is Record<string, unknown> =>
  typeof value === 'object' && value !== null && !Array.isArray(value);
const revision = (value: unknown): value is number => Number.isSafeInteger(value) && Number(value) >= 0;

const validVisitors = (value: unknown): value is PublicVisitors | undefined =>
  value === undefined ||
  (object(value) &&
    Object.entries(value).every(([name, on]) =>
      name === 'hidden_jobs'
        ? Array.isArray(on) && on.every((job) => typeof job === 'string')
        : switchNames.includes(name as VisitorSwitch) && typeof on === 'boolean',
    ));

function validManifest(value: unknown): value is PublicManifest {
  if (!object(value) || typeof value.slug !== 'string' || !Array.isArray(value.reviews)) return false;
  const { job_refs = [], map_refs = [], worker_refs = [], reviews, visitors, ...text } = value;
  return (
    validVisitors(visitors) &&
    [job_refs, map_refs, worker_refs].every(Array.isArray) &&
    reviews.every((item) => object(item) && typeof item.title === 'string') &&
    publicContent({ ...text, reviews: [] }, value.slug)
  );
}
export function validPublication(value: unknown): value is Publication {
  return (
    object(value) &&
    revision(value.revision) &&
    typeof value.enabled === 'boolean' &&
    typeof value.refresh_error === 'string' &&
    (value.confirmed_at === '' ? !value.enabled : publicTimestamp(value.confirmed_at)) &&
    (value.manifest === null ? value.revision === 0 && !value.enabled : validManifest(value.manifest))
  );
}
export function validPublicationPreview(value: unknown): value is PublicationPreview {
  return (
    object(value) &&
    revision(value.expected_revision) &&
    typeof value.enabled === 'boolean' &&
    validManifest(value.manifest) &&
    publicContent(value.content, value.manifest.slug) &&
    typeof value.preview_sha256 === 'string' &&
    /^[a-f0-9]{64}$/u.test(value.preview_sha256)
  );
}
export const validPublicationReceipt = (value: unknown): value is PublicationReceipt =>
  object(value) && revision(value.revision) && (value.outcome === 'updated' || value.outcome === 'unchanged');

const month = 31 * 24 * 60 * 60 * 1000;
export const publicTextDue = (value: Publication, now = Date.now()): boolean =>
  value.enabled && now - Date.parse(value.confirmed_at) > month;

/** The words a person edits in Settings. */
export type PublicText = {
  name: string;
  tagline: string;
  about: string;
  links: PublicLink[];
  visitors: VisitorSwitch[];
};

/** Leaves out what is off, as the service stores it. */
function withVisitors(on: VisitorSwitch[], hidden: string[] = []): Pick<PublicManifest, 'visitors'> {
  if (!on.length && !hidden.length) return {};
  return {
    visitors: {
      ...Object.fromEntries(on.map((name) => [name, true])),
      ...(hidden.length ? { hidden_jobs: hidden } : {}),
    },
  };
}

/** The same page with one job hidden from visitors, or shown to them again. */
export function hideJob(manifest: PublicManifest, job: string, hide: boolean): PublicManifest {
  const { visitors, ...rest } = manifest;
  const others = (visitors?.hidden_jobs ?? []).filter((id) => id !== job);
  return {
    ...rest,
    ...withVisitors(
      switchNames.filter((name) => visitors?.[name]),
      hide ? [...others, job] : others,
    ),
  };
}

/** Starts the form from what is published, or from the project itself the first time. */
export function newPublicManifest(current: PublicManifest | null, project: Pick<Project, 'id' | 'name' | 'handle'>) {
  const text: PublicText = {
    name: current?.presentation.name ?? project.name,
    tagline: current?.presentation.tagline ?? '',
    about: current?.description ?? '',
    links: current?.links ?? [],
    visitors: switchNames.filter((name) => current?.visitors?.[name]),
  };
  return {
    text,
    leavesOut: Boolean(
      current &&
      [
        current.project_map,
        current.progress,
        current.worker_lanes,
        current.reviews,
        current.job_refs ?? [],
        current.map_refs ?? [],
        current.worker_refs ?? [],
      ].some((items) => items.length > 0),
    ),
    link: (links: PublicLink[]): PublicLink => {
      let number = 1;
      while (links.some((item) => item.key === `link-${number}`)) number++;
      return { key: `link-${number}`, label: '', url: '' };
    },
    manifest: (edited: PublicText): PublicManifest => ({
      slug: current?.slug ?? project.handle ?? project.id,
      presentation: {
        name: edited.name.trim(),
        brand_name: current?.presentation.brand_name ?? 'FireController',
        tagline: edited.tagline.trim(),
        headings: {},
        theme: current?.presentation.theme ?? {},
      },
      description: edited.about.trim(),
      links: edited.links.map((item) => ({ ...item, label: item.label.trim(), url: item.url.trim() })),
      project_map: [],
      progress: [],
      worker_lanes: [],
      reviews: [],
      ...withVisitors(edited.visitors, current?.visitors?.hidden_jobs),
    }),
  };
}
