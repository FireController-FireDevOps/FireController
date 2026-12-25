import { useState } from 'react';
import type { FormEvent } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Link } from 'react-router';
import { ActionNotice, actionErrorText, useBrowserAction } from './browser-actions';
import {
  hideJob,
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

type Publish = { input: PublicationInput; sha: string };

function PublicationEditor({ current }: { current: Publication }) {
  const { session, key, home } = useWorkspace();
  const cache = useQueryClient();
  const worker = session.worker && !session.worker.retired ? session.worker.id : '';
  const start = newPublicManifest(current.manifest, session.project);
  const [text, setText] = useState<PublicText>(start.text);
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
    ({ input, sha }, actionKey, signal) =>
      session.api.applyPublication(worker, input, sha, actionKey, validPublicationReceipt, signal),
    refresh,
  );
  const remove = useBrowserAction<{ revision: number }, unknown>(
    'publication-remove',
    ({ revision }, actionKey, signal) =>
      session.api.unpublish(worker, revision, actionKey, validPublicationReceipt, signal),
    refresh,
  );
  const locked = publish.locked || remove.locked || checking;
  const dirty = JSON.stringify(text) !== JSON.stringify(start.text);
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
    setPreview(await check({ expected_revision: current.revision, enabled: true, manifest: start.manifest(text) }));
  };
  // Publishing exactly what is there already changes nothing but the date.
  const stillRight = async () => {
    const input = { expected_revision: current.revision, enabled: true, manifest: current.manifest! };
    const checked = await check(input);
    if (checked) await publish.run({ input, sha: checked.preview_sha256 });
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
            {current.enabled &&
              (confirming ? (
                <>
                  <button
                    type="button"
                    disabled={remove.busy}
                    onClick={() => void remove.run({ revision: current.revision })}
                  >
                    {remove.busy ? 'Taking it down…' : 'Confirm take down'}
                  </button>
                  <button type="button" disabled={remove.locked} onClick={() => setConfirming(false)}>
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
            disabled={publish.busy}
            onClick={() =>
              void publish.run({
                input: { expected_revision: preview.expected_revision, enabled: true, manifest: preview.manifest },
                sha: preview.preview_sha256,
              })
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
export function JobVisitors({ jobId }: { jobId: string }) {
  const { session, key } = useWorkspace();
  const manager = session.api.browserCapabilities?.can_edit_presentation === true;
  const { data } = useQuery({ ...publicationQuery(session, key), enabled: manager });
  const visitors = data?.enabled ? data.manifest?.visitors : undefined;
  if (!manager || !visitors || !(visitors.jobs || visitors.workers || visitors.changes)) return null;
  return <JobVisibility jobId={jobId} publication={data!} />;
}

function JobVisibility({ jobId, publication }: { jobId: string; publication: Publication }) {
  const { session, key } = useWorkspace();
  const cache = useQueryClient();
  const worker = session.worker && !session.worker.retired ? session.worker.id : '';
  const save = useBrowserAction<{ input: PublicationInput }, unknown>(
    `job-visitors-${jobId}`,
    async ({ input }, actionKey, signal) => {
      const { preview_sha256 } = await session.api.previewPublication(worker, input, validPublicationPreview, signal);
      return session.api.applyPublication(worker, input, preview_sha256, actionKey, validPublicationReceipt, signal);
    },
    () => cache.invalidateQueries({ queryKey: [...key, 'publication'] }),
  );
  const manifest = publication.manifest!;
  const hidden = manifest.visitors?.hidden_jobs?.includes(jobId) === true;
  const input = {
    expected_revision: publication.revision,
    enabled: true,
    manifest: hideJob(manifest, jobId, !hidden),
  };
  return (
    <div>
      <dt>Visitors</dt>
      <dd className="job-visitors">
        {hidden ? 'Can’t see this job' : 'Can see its title'}
        <button type="button" disabled={save.busy} onClick={() => void save.run({ input })}>
          {save.busy ? 'Saving…' : hidden ? 'Show to visitors' : 'Hide from visitors'}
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
