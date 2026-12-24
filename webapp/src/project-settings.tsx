import { useState } from 'react';
import { Link, useSearchParams } from 'react-router';
import { CredentialsPanel, ProjectLifecyclePanel, WorkerCreatePanel } from './project-lifecycle';
import type { FormEvent, ReactNode } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { ApiError } from './api';
import type { BrowserPresentationConfig, BrowserPresentationReceipt } from './api';
import { Pager, ReadState, signalFor, usePaging, useWorkspace } from './workspace';
import { ActionNotice, useBrowserAction } from './browser-actions';
import { QueueSortingSettings } from './queue-sorting-settings';
import { SettingGroup, settingGroup, settingGroups, useSettingsCatalog } from './review-operator-settings';
import { WorkStylePanel } from './work-style';
import { PublicationSettings } from './publication-settings';
import { validPresentationConfig } from './presentation';
import type { Presentation, ReviewGroup } from './types';

export type PresentationDraft = {
  name: string;
  brand_name: string;
  tagline: string;
  headings: string;
  theme: string;
  review_groups?: ReviewGroup[];
  worker_order?: string[];
  suggested_max_pr_files?: number;
};
function copyReviewGroups(groups: ReviewGroup[]): ReviewGroup[] {
  return groups.map((group) => ({ ...group, pull_numbers: [...group.pull_numbers] }));
}
export function presentationDraft(value: BrowserPresentationConfig): PresentationDraft {
  return {
    name: value.name,
    brand_name: value.brand_name,
    tagline: value.tagline,
    headings: JSON.stringify(value.headings, null, 2),
    theme: JSON.stringify(value.theme, null, 2),
    ...(value.review_groups === undefined ? {} : { review_groups: copyReviewGroups(value.review_groups) }),
    ...(value.worker_order === undefined ? {} : { worker_order: [...value.worker_order] }),
    ...(value.suggested_max_pr_files === undefined ? {} : { suggested_max_pr_files: value.suggested_max_pr_files }),
  };
}
export function decodePresentationDraft(draft: PresentationDraft): BrowserPresentationConfig {
  if (draft.headings.length > 16 << 10 || draft.theme.length > 16 << 10)
    throw new ApiError('invalid_request', 'Appearance overrides exceed their supported size.');
  let headings: unknown, theme: unknown;
  try {
    headings = JSON.parse(draft.headings);
    theme = JSON.parse(draft.theme);
  } catch {
    throw new ApiError('invalid_request', 'Use JSON objects for heading and theme overrides.');
  }
  // Match server-side input normalization without relaxing snapshot checks.
  if (typeof theme === 'object' && theme !== null && !Array.isArray(theme)) {
    theme = Object.fromEntries(
      Object.entries(theme).map(([token, color]) => [
        token,
        typeof color === 'string' && color.length === 7 && /^#[0-9A-Fa-f]{6}$/u.test(color)
          ? color.toLowerCase()
          : color,
      ]),
    );
  }
  const value = {
    name: draft.name,
    brand_name: draft.brand_name,
    tagline: draft.tagline,
    headings,
    theme,
    ...(Object.hasOwn(draft, 'review_groups') ? { review_groups: draft.review_groups } : {}),
    ...(Object.hasOwn(draft, 'worker_order') ? { worker_order: draft.worker_order } : {}),
    ...(Object.hasOwn(draft, 'suggested_max_pr_files') ? { suggested_max_pr_files: draft.suggested_max_pr_files } : {}),
  };
  if (!validPresentationConfig(value))
    throw new ApiError('invalid_request', 'Use supported headings, colors, contrast and bounded text.');
  return {
    ...value,
    ...(value.review_groups === undefined ? {} : { review_groups: copyReviewGroups(value.review_groups) }),
    ...(value.worker_order === undefined ? {} : { worker_order: [...value.worker_order] }),
    ...(value.suggested_max_pr_files === undefined ? {} : { suggested_max_pr_files: value.suggested_max_pr_files }),
  };
}
type PresentationAction = { worker: string; config: BrowserPresentationConfig; revision: number };

type Section = { slug: string; title: string; body: ReactNode };

/** The menu's two parts, in order, with each section's icon (a 24 by 24 outline). */
const menu = [
  {
    title: 'Way of working',
    icons: {
      'how-you-work': 'M4 18V9l4-4 4 4v9M12 18v-6l4-4 4 4v6M2 18h20',
      reviews: 'M4 5h16v11H11l-5 4v-4H4zM8 11l2.5 2.5L16 8',
      'queue-sorting': 'M4 6h13M4 12h9M4 18h5M18 10v9m-3-3 3 3 3-3',
      ci: 'M12 3a9 9 0 1 0 9 9M8 12l3 3 9-10',
      jobs: 'M4 8h16v11H4zM9 8V5h6v3M4 13h16',
      reminders: 'M6 16V11a6 6 0 0 1 12 0v5l2 2H4zM10 21h4',
    },
  },
  {
    title: 'Project',
    icons: {
      'public-page': 'M12 21a9 9 0 1 0 0-18 9 9 0 0 0 0 18M3 12h18M12 3c5 5 5 13 0 18M12 3c-5 5-5 13 0 18',
      appearance: 'M4 20l4-1L19 8l-3-3L5 16zM14 7l3 3',
      access: 'M8 15a4 4 0 1 1 3.5-6H21v4h-2v3h-3v-3h-4.5A4 4 0 0 1 8 15',
      'add-worker': 'M10 11a4 4 0 1 0 0-8 4 4 0 0 0 0 8M3 20c0-8 14-8 14 0M19 8v6M16 11h6',
      health: 'M3 12h4l3-7 4 14 3-7h4',
      retention: 'M12 21a9 9 0 1 0 0-18 9 9 0 0 0 0 18M12 7v5l4 2',
      archive: 'M3 5h18v4H3zM5 9v11h14V9M10 13h4',
    },
  },
];

/** A menu down the side; on a narrow screen, one box to pick from. */
function SettingsMenu({ sections, current }: { sections: Section[]; current: string }) {
  const [, setParams] = useSearchParams();
  const parts = menu.map(({ title, icons }) => ({
    title,
    items: Object.entries(icons).flatMap(([slug, icon]) =>
      sections.filter((section) => section.slug === slug).map((section) => ({ slug, icon, title: section.title })),
    ),
  }));
  return (
    <>
      <nav className="settings-menu" aria-label="Settings sections">
        {parts.map(({ title, items }) => (
          <div key={title}>
            <p>{title}</p>
            {items.map((item) => (
              <Link
                key={item.slug}
                to={{ search: `?section=${item.slug}` }}
                aria-current={item.slug === current ? 'page' : undefined}
              >
                <svg viewBox="0 0 24 24" aria-hidden="true">
                  <path d={item.icon} />
                </svg>
                {item.title}
              </Link>
            ))}
          </div>
        ))}
      </nav>
      <label className="settings-picker">
        Section
        <select aria-label="Section" value={current} onChange={(event) => setParams({ section: event.target.value })}>
          {parts.map(({ title, items }) => (
            <optgroup key={title} label={title}>
              {items.map((item) => (
                <option key={item.slug} value={item.slug}>
                  {item.title}
                </option>
              ))}
            </optgroup>
          ))}
        </select>
      </label>
    </>
  );
}

/** Everyone who can read the project can look; each section says what this sign-in may change. */
export function ProjectSettings() {
  const { session } = useWorkspace();
  const manager = session.api.browserCapabilities.can_edit_presentation;
  const [params] = useSearchParams();
  const catalog = useSettingsCatalog();
  const sections: Section[] = [
    { slug: 'how-you-work', title: 'How you work', body: <WorkStylePanel /> },
    ...settingGroups
      .filter(({ slug }) => !catalog.data || catalog.data.some(({ key }) => settingGroup(key) === slug))
      .map(({ slug, title }) => ({ slug, title, body: <SettingGroup slug={slug} title={title} /> })),
    { slug: 'queue-sorting', title: 'Queue sorting', body: <QueueSortingSettings /> },
    ...(manager
      ? [
          { slug: 'public-page', title: 'Public page', body: <PublicationSettings /> },
          { slug: 'appearance', title: 'Appearance', body: <AppearanceSettings /> },
          { slug: 'add-worker', title: 'Add a worker', body: <WorkerCreatePanel /> },
          { slug: 'access', title: 'Access', body: <CredentialsPanel /> },
          { slug: 'archive', title: 'Archive or delete', body: <ProjectLifecyclePanel /> },
        ]
      : []),
  ];
  const current = (sections.find(({ slug }) => slug === params.get('section')) ?? sections[0]).slug;
  // A section stays mounted once opened, so moving between sections keeps
  // anything typed but not yet saved.
  const [opened, setOpened] = useState([current]);
  if (!opened.includes(current)) setOpened([...opened, current]);
  return (
    <>
      <div className="page-heading tab-heading">
        <h2>Settings</h2>
      </div>
      <div className="settings-layout">
        <SettingsMenu sections={sections} current={current} />
        <div className="settings-section">
          {sections
            .filter(({ slug }) => slug === current || opened.includes(slug))
            .map(({ slug, body }) => (
              <div key={slug} hidden={slug !== current}>
                {body}
              </div>
            ))}
        </div>
      </div>
    </>
  );
}

function AppearanceSettings() {
  const { session, key } = useWorkspace();
  const [reload, setReload] = useState(0);
  const query = useQuery({
    queryKey: [...key, 'settings', 'presentation'],
    queryFn: ({ signal }) => session.api.presentation(signalFor(session, signal)),
    staleTime: Infinity,
  });
  return (
    <ReadState error={query.error} loading={query.isPending} empty={false}>
      {query.data && (
        <PresentationEditor
          key={`${session.nonce}:${reload}`}
          initial={query.data.presentation}
          reload={async () => {
            const fresh = await query.refetch();
            if (!fresh.error && !session.controller.signal.aborted) setReload((value) => value + 1);
          }}
        />
      )}
    </ReadState>
  );
}

function WorkerOrderEditor({
  value,
  change,
  disabled,
}: {
  value: string[];
  change(value: string[]): void;
  disabled: boolean;
}) {
  const { session, key } = useWorkspace();
  const client = useQueryClient();
  const paging = usePaging(JSON.stringify(value));
  const query = useQuery({
    queryKey: [...key, 'workers', 'ordering', paging.cursor],
    queryFn: ({ signal }) =>
      session.api.workers(
        { limit: 100, ...(paging.cursor ? { cursor: paging.cursor } : {}) },
        signalFor(session, signal),
      ),
    staleTime: Infinity,
  });
  const names = new Map(
    client
      .getQueriesData<{ items: { id: string; name: string }[] }>({ queryKey: [...key, 'workers'] })
      .flatMap(([, page]) => page?.items ?? [])
      .map((worker) => [worker.id, worker.name]),
  );
  const move = (index: number, offset: number) => {
    const next = [...value];
    [next[index], next[index + offset]] = [next[index + offset], next[index]];
    change(next);
  };
  return (
    <fieldset className="worker-order-editor" disabled={disabled}>
      <legend>Worker order</legend>
      <p className="field-note">Pinned workers appear first. Other workers follow alphabetically.</p>
      {value.length > 0 && (
        <ol className="worker-order-list">
          {value.map((id, index) => (
            <li key={id}>
              <div>
                <strong>{names.get(id) ?? id}</strong>
                <span>
                  <button
                    type="button"
                    aria-label={`Move ${names.get(id) ?? id} up`}
                    disabled={index === 0}
                    onClick={() => move(index, -1)}
                  >
                    ↑
                  </button>
                  <button
                    type="button"
                    aria-label={`Move ${names.get(id) ?? id} down`}
                    disabled={index === value.length - 1}
                    onClick={() => move(index, 1)}
                  >
                    ↓
                  </button>
                  <button
                    type="button"
                    aria-label={`Unpin ${names.get(id) ?? id}`}
                    onClick={() => change(value.filter((item) => item !== id))}
                  >
                    Unpin
                  </button>
                </span>
              </div>
            </li>
          ))}
        </ol>
      )}
      <label>
        Pin a worker
        <select
          aria-label="Pin a worker"
          value=""
          disabled={query.isPending || value.length >= 100}
          onChange={(event) => {
            if (event.target.value) change([...value, event.target.value]);
          }}
        >
          <option value="">Choose a worker</option>
          {query.data?.items
            .filter((worker) => !value.includes(worker.id))
            .map((worker) => (
              <option key={worker.id} value={worker.id}>
                {worker.name}
              </option>
            ))}
        </select>
      </label>
      {query.error && <p className="notice">Worker choices could not be loaded.</p>}
      {(paging.number > 1 || query.data?.has_more) && (
        <Pager paging={paging} page={query.data} label="worker choices" busy={query.isFetching} />
      )}
    </fieldset>
  );
}

function PresentationEditor({ initial, reload }: { initial: Presentation; reload(): Promise<void> }) {
  const { session, key } = useWorkspace();
  const queryClient = useQueryClient();
  const worker = session.worker?.id ?? '';
  const slot = JSON.stringify([worker, 'presentation']);
  const previous = session.actions.get<PresentationAction>(slot)?.input;
  const [draft, setDraft] = useState(() => presentationDraft(previous?.config ?? initial));
  const [savedDraft, setSavedDraft] = useState(() => JSON.stringify(presentationDraft(previous?.config ?? initial)));
  const [revision, setRevision] = useState(previous?.revision ?? initial.revision);
  const [localError, setLocalError] = useState<unknown>();
  const [reloading, setReloading] = useState(false);
  const action = useBrowserAction<PresentationAction, BrowserPresentationReceipt>(
    slot,
    (input, actionKey, signal) =>
      session.api.replacePresentation(input.worker, input.config, input.revision, actionKey, signal),
    async (receipt) => {
      setSavedDraft(JSON.stringify(draft));
      setRevision(receipt.revision);
      await queryClient.invalidateQueries({ queryKey: [...key, 'settings', 'presentation'] });
    },
  );
  const change = <K extends Exclude<keyof PresentationDraft, 'review_groups'>>(
    field: K,
    value: PresentationDraft[K],
  ) => {
    setDraft((current) => ({ ...current, [field]: value }));
    setLocalError(undefined);
    action.clearNotice();
  };
  const submit = (event: FormEvent) => {
    event.preventDefault();
    setLocalError(undefined);
    try {
      void action.run({ worker, config: decodePresentationDraft(draft), revision });
    } catch (error) {
      setLocalError(error);
    }
  };
  return (
    <section className="panel panel-padded">
      <h3>Appearance</h3>
      <form
        className="browser-action-form appearance-editor"
        data-browser-draft
        data-browser-dirty={JSON.stringify(draft) !== savedDraft}
        onSubmit={submit}
      >
        <p className="field-note">Observed revision {revision}. Saving replaces the complete appearance record.</p>
        {!worker && <p className="notice">Choose a worker before saving appearance changes.</p>}
        <label>
          Project name
          <input
            value={draft.name}
            maxLength={200}
            required
            disabled={action.locked}
            onChange={(event) => change('name', event.target.value)}
          />
        </label>
        <label>
          Brand name
          <input
            value={draft.brand_name}
            maxLength={120}
            required
            disabled={action.locked}
            onChange={(event) => change('brand_name', event.target.value)}
          />
        </label>
        <label>
          Tagline
          <input
            value={draft.tagline}
            maxLength={120}
            required
            disabled={action.locked}
            onChange={(event) => change('tagline', event.target.value)}
          />
        </label>
        <label>
          Headings JSON
          <textarea
            value={draft.headings}
            rows={6}
            spellCheck={false}
            disabled={action.locked}
            onChange={(event) => change('headings', event.target.value)}
          />
        </label>
        <p className="field-note">An empty object keeps the default headings. Values render as literal text.</p>
        <label>
          Suggested maximum PR size
          <input
            aria-label="Suggested maximum PR size"
            type="number"
            min={1}
            max={100000}
            step={1}
            placeholder="Disabled"
            value={draft.suggested_max_pr_files || ''}
            disabled={action.locked}
            onChange={(event) =>
              change('suggested_max_pr_files', event.target.value === '' ? 0 : Number(event.target.value))
            }
          />
        </label>
        <p className="field-note">
          Optional warning in files. Leave blank to disable. This does not change the enforced maximum review size.
        </p>
        <WorkerOrderEditor
          value={draft.worker_order ?? []}
          change={(value) => change('worker_order', value)}
          disabled={action.locked}
        />
        <label>
          Theme JSON
          <textarea
            value={draft.theme}
            rows={6}
            spellCheck={false}
            disabled={action.locked}
            onChange={(event) => change('theme', event.target.value)}
          />
        </label>
        <p className="field-note">
          An empty object restores the default fire theme. Supported semantic colors and contrast are validated before
          saving.
        </p>
        <div className="action-buttons">
          <button className="primary" type="submit" disabled={!worker || action.busy || reloading}>
            {action.busy ? 'Saving…' : action.locked ? 'Retry exact appearance save' : 'Save appearance'}
          </button>
          <button
            type="button"
            disabled={action.locked || reloading}
            onClick={() => {
              setReloading(true);
              void reload().finally(() => setReloading(false));
            }}
          >
            {reloading ? 'Reloading…' : 'Reload current settings'}
          </button>
        </div>
        <ActionNotice error={localError ?? action.error} done={action.done}>
          Appearance saved.
        </ActionNotice>
        {action.retained?.uncertain && (
          <p className="field-note">
            Recovery key: <code>{action.retained.key}</code>. The displayed complete configuration, revision and
            selected worker are retained for exact retry. Keep this connection open until resolved.
          </p>
        )}
      </form>
    </section>
  );
}
