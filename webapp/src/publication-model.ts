import { publicContent, publicTimestamp, type PublicContent, type PublicLink } from './public-site-api';
import type { Project } from './types';

/** The approved public text the server stores; private references stay as they are. */
export type PublicManifest = Omit<PublicContent, 'reviews'> & {
  reviews: { number: number; title: string; url: string }[];
  job_refs?: unknown[];
  map_refs?: unknown[];
  worker_refs?: unknown[];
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

function validManifest(value: unknown): value is PublicManifest {
  if (!object(value) || typeof value.slug !== 'string' || !Array.isArray(value.reviews)) return false;
  const { job_refs = [], map_refs = [], worker_refs = [], reviews, ...text } = value;
  return (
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
export type PublicText = { name: string; tagline: string; about: string; links: PublicLink[] };

/** Starts the form from what is published, or from the project itself the first time. */
export function newPublicManifest(current: PublicManifest | null, project: Pick<Project, 'id' | 'name' | 'handle'>) {
  const text: PublicText = {
    name: current?.presentation.name ?? project.name,
    tagline: current?.presentation.tagline ?? '',
    about: current?.description ?? '',
    links: current?.links ?? [],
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
    }),
  };
}
