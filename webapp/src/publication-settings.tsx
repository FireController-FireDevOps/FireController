import { records } from './project-reads';
import { useState } from 'react';
import type { FormEvent } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Link } from 'react-router';
import { ActionNotice, actionErrorText, useBrowserAction } from './browser-actions';
import {
  newPublicManifest,
  publicTextDue,
  validPublication,
  validPublicationPreview,
  validPublicationReceipt,
  visitorSwitches,
} from './publication-model';
import type { Publication, PublicationInput, PublicationPreview, PublicText, VisitorSwitch } from './publication-model';
import { PublicSnapshotView } from './public-site';
import { RelativeTime } from './relative-time';
import { ReadState, signalFor, useWorkspace } from './workspace';
import type { Session } from './workspace';

const publicationQuery = (session: Session, key: readonly unknown[]) => ({
  queryKey: [...key, 'publication'],
  queryFn: ({ signal }: { signal: AbortSignal }) =>
    session.api.publication(validPublication, signalFor(session, signal)),
  staleTime: 300_000,
});

export function PublicationSettings() {
  const { session, key } = useWorkspace();
  const query = useQuery(publicationQuery(session, key));
  return (
    <ReadState error={query.error} loading={query.isPending} empty={false} retained={Boolean(query.data)}>
      {query.data && <PublicationEditor key={query.data.revision} current={query.data} />}
    </ReadState>
  );
}

type Publish = { worker: string; input: PublicationInput; sha: string };

function PublicationEditor({ current }: { current: Publication }) {
  const { session, key, home } = useWorkspace();
  const cache = useQueryClient();
  const worker = session.worker && !session.worker.retired ? session.worker.id : '';
  const start = newPublicManifest(current.manifest, session.project);
  const [draft, setText] = useState<PublicText>(start.text);
  const [preview, setPreview] = useState<PublicationPreview>();
  const [checking, setChecking] = useState(false);
  const [refused, setRefused] = useState<unknown>();
  const [confirming, setConfirming] = useState(false);
  const refresh = async () => {
    setPreview(undefined);
    setConfirming(false);
    await cache.invalidateQueries({ queryKey: [...key, 'publication'] });
  };
  const publish = useBrowserAction<Publish, unknown>(
    'publication',
    ({ worker, input, sha }, actionKey, signal) =>
      session.api.applyPublication(worker, input, sha, actionKey, validPublicationReceipt, signal),
    refresh,
  );
  const remove = useBrowserAction<{ worker: string; revision: number }, unknown>(
    'publication-remove',
    ({ worker, revision }, actionKey, signal) =>
      session.api.unpublish(worker, revision, actionKey, validPublicationReceipt, signal),
    refresh,
  );
  const locked = publish.locked || remove.locked || checking;
  const retry = publish.retained?.input;
  const text = retry ? newPublicManifest(retry.input.manifest, session.project).text : draft;
  const dirty = JSON.stringify(draft) !== JSON.stringify(start.text);
  const change = (next: Partial<PublicText>) => {
    setText({ ...text, ...next });
    setPreview(undefined);
    setRefused(undefined);
    publish.clearNotice();
    remove.clearNotice();
  };
  const check = async (input: PublicationInput) => {
    setChecking(true);
    setRefused(undefined);
    try {
      return await session.api.previewPublication(
        worker,
        input,
        validPublicationPreview,
        signalFor(session, session.controller.signal),
      );
    } catch (error) {
      setRefused(error);
      return undefined;
    } finally {
      setChecking(false);
    }
  };
  const show = async (event: FormEvent) => {
    event.preventDefault();
    if (locked) return;
    setPreview(await check({ expected_revision: current.revision, enabled: true, manifest: start.manifest(text) }));
  };
  // Publishing exactly what is there already changes nothing but the date.
  const stillRight = async () => {
    const input = { expected_revision: current.revision, enabled: true, manifest: current.manifest! };
    const checked = await check(input);
    if (checked) await publish.run({ worker, input, sha: checked.preview_sha256 });
  };
  const opened = (Object.keys(visitorSwitches) as VisitorSwitch[])
    .filter((name) => preview?.manifest.visitors?.[name] && !name.endsWith('_findings'))
    .map((name) => visitorSwitches[name][0]);
  const link = (index: number, next: Partial<PublicText['links'][number]>) =>
    change({ links: text.links.map((item, at) => (at === index ? { ...item, ...next } : item)) });
  return (
    <div className="setting-cards">
      <section className="panel panel-padded" aria-label="Public page">
        <h3>Public page</h3>
        {current.enabled ? (
          <p>
            Anyone can see <Link to={`/public/${current.manifest!.slug}`}>this project’s public page</Link> without
            signing in. Its text was last checked <RelativeTime value={current.confirmed_at} />.
          </p>
        ) : (
          <p>Only people who sign in can see this project. Publish a page to show anyone what it is.</p>
        )}
        {publicTextDue(current) && (
          <div className="notice public-text-due" role="status">
            <p>Nobody has checked this text for over a month.</p>
            <button type="button" disabled={locked || dirty} onClick={() => void stillRight()}>
              It’s still right
            </button>
          </div>
        )}
        <form
          className="browser-action-form"
          data-browser-draft
          data-browser-dirty={dirty}
          onSubmit={(event) => void show(event)}
        >
          <label>
            Name
            <input
              value={text.name}
              maxLength={200}
              required
              disabled={locked}
              onChange={(event) => change({ name: event.target.value })}
            />
          </label>
          <label>
            What it is, in one line
            <input
              value={text.tagline}
              maxLength={120}
              required
              disabled={locked}
              onChange={(event) => change({ tagline: event.target.value })}
            />
          </label>
          <label>
            About
            <textarea
              value={text.about}
              rows={5}
              maxLength={4000}
              disabled={locked}
              onChange={(event) => change({ about: event.target.value })}
            />
          </label>
          <fieldset className="public-link-editor" disabled={locked}>
            <legend>Links</legend>
            {text.links.map((item, index) => (
              <div key={item.key}>
                <input
                  aria-label={`Link ${index + 1} name`}
                  placeholder="Name"
                  value={item.label}
                  maxLength={120}
                  required
                  onChange={(event) => link(index, { label: event.target.value })}
                />
                <input
                  aria-label={`Link ${index + 1} address`}
                  placeholder="https://"
                  type="url"
                  value={item.url}
                  maxLength={2048}
                  required
                  onChange={(event) => link(index, { url: event.target.value })}
                />
                <button
                  type="button"
                  aria-label={`Remove link ${index + 1}`}
                  onClick={() => change({ links: text.links.filter((_, at) => at !== index) })}
                >
                  Remove
                </button>
              </div>
            ))}
            {text.links.length < 12 && (
              <button type="button" onClick={() => change({ links: [...text.links, start.link(text.links)] })}>
                Add a link
              </button>
            )}
          </fieldset>
          <fieldset className="visitor-switches" disabled={locked}>
            <legend>What visitors can look at</legend>
            {(Object.keys(visitorSwitches) as VisitorSwitch[]).map((name) => {
              // Findings are read on the PR pages, so they need those.
              const waits = name.endsWith('_findings') && !text.visitors.includes('reviews');
              return (
                <label key={name}>
                  <input
                    type="checkbox"
                    checked={text.visitors.includes(name) && !waits}
                    disabled={waits}
                    onChange={(event) =>
                      change({
                        visitors: event.target.checked
                          ? [...text.visitors, name]
                          : text.visitors.filter(
                              (other) => other !== name && !(name === 'reviews' && other.endsWith('_findings')),
                            ),
                      })
                    }
                  />
                  <span>
                    {visitorSwitches[name][0]}
                    <small>{visitorSwitches[name][1]}</small>
                  </span>
                </label>
              );
            })}
          </fieldset>
          {start.leavesOut && (
            <p className="field-note">
              Publishing from here also removes the old review list, progress and worker lanes from the public page.
            </p>
          )}
          <div className="action-buttons">
            <button type="submit" className={preview ? undefined : 'primary'} disabled={locked}>
              {checking ? 'Loading…' : 'Preview'}
            </button>
            {retry && !preview && (
              <button type="button" className="primary" disabled={publish.busy} onClick={() => void publish.run(retry)}>
                {publish.busy ? 'Publishing…' : 'Try publishing again'}
              </button>
            )}
            {(current.enabled || remove.locked) &&
              (confirming || remove.locked ? (
                <>
                  <button
                    type="button"
                    disabled={remove.busy || publish.locked || checking}
                    onClick={() => void remove.run(remove.retained?.input ?? { worker, revision: current.revision })}
                  >
                    {remove.busy ? 'Taking it down…' : remove.locked ? 'Try taking down again' : 'Confirm take down'}
                  </button>
                  <button type="button" disabled={locked} onClick={() => setConfirming(false)}>
                    Cancel
                  </button>
                </>
              ) : (
                <button type="button" disabled={locked} onClick={() => setConfirming(true)}>
                  Take down
                </button>
              ))}
          </div>
          {refused !== undefined && (
            <p className="notice" role="alert">
              {actionErrorText(refused)}
            </p>
          )}
          <ActionNotice error={publish.error ?? remove.error} done={publish.done || remove.done}>
            {remove.done ? 'The public page is down.' : 'Published.'}
          </ActionNotice>
        </form>
      </section>
      {preview && (
        <section className="panel panel-padded" aria-label="Preview">
          <h3>What visitors will see</h3>
          {opened.length > 0 && <p>They can also open: {opened.join(', ')}.</p>}
          <div className="publication-preview">
            <PublicSnapshotView
              embedded
              home={home}
              snapshot={{
                slug: preview.manifest.slug,
                generation: '',
                revision: 1,
                published_at: new Date().toISOString(),
                cursor: '',
                content: preview.content,
              }}
            />
          </div>
          <button
            type="button"
            className="primary"
            disabled={publish.busy || remove.locked || checking}
            onClick={() =>
              void publish.run(
                retry ?? {
                  worker,
                  input: { expected_revision: preview.expected_revision, enabled: true, manifest: preview.manifest },
                  sha: preview.preview_sha256,
                },
              )
            }
          >
            {publish.busy ? 'Publishing…' : publish.locked ? 'Try publishing again' : 'Publish'}
          </button>
        </section>
      )}
    </div>
  );
}

/** On a job's page, whether visitors can see it, for someone who can change that. */
export function JobVisitors({ jobId, shown }: { jobId: string; shown: boolean }) {
  const { session, key } = useWorkspace();
  const manager = session.api.browserCapabilities?.can_edit_presentation === true;
  const { data } = useQuery({ ...publicationQuery(session, key), enabled: manager });
  const visitors = data?.enabled ? data.manifest?.visitors : undefined;
  const cache = useQueryClient();
  const save = useBrowserAction<{ show: boolean }, unknown>(
    `job-visitors-${jobId}`,
    ({ show }, actionKey, signal) => session.api.showJobToVisitors(jobId, show, actionKey, signal),
    () => cache.invalidateQueries({ queryKey: [...key, records.job.key, jobId] }),
  );
  if (!manager || (!save.locked && !(visitors?.jobs || visitors?.workers || visitors?.changes))) return null;
  const show = save.retained?.input.show ?? !shown;
  return (
    <div>
      <dt>Visitors</dt>
      <dd className="job-visitors">
        {shown ? 'Can see its title' : 'Can’t see this job'}
        <button type="button" disabled={save.busy} onClick={() => void save.run({ show })}>
          {save.busy
            ? 'Saving…'
            : save.locked
              ? show
                ? 'Retry showing to visitors'
                : 'Retry hiding from visitors'
              : show
                ? 'Show to visitors'
                : 'Hide from visitors'}
        </button>
        {save.error !== undefined && <span role="alert">{actionErrorText(save.error)}</span>}
      </dd>
    </div>
  );
}

/** Tells someone who manages the project, on its first page, that the public text needs a look. */
export function PublicTextNotice() {
  const { session, key, home } = useWorkspace();
  const manager = session.api.browserCapabilities.can_edit_presentation;
  const { data } = useQuery({ ...publicationQuery(session, key), enabled: manager });
  if (!manager || !data || !publicTextDue(data)) return null;
  return (
    <p className="public-text-notice">
      Nobody has checked the public page’s text for over a month.{' '}
      <Link to={`${home}/settings?section=public-page`}>Check it</Link>
    </p>
  );
}
