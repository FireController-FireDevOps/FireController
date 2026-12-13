import { useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Link } from 'react-router';
import { ApiError, validSettingValue } from './api';
import type { SettingDescriptor, SettingDetail, SettingScope } from './api';
import { ActionNotice, useBrowserAction } from './browser-actions';
import { Pager, ReadState, signalFor, usePaging, useWorkspace } from './workspace';

const hostedDispatch = 'settings.review.hosted_dispatch';
const cliDispatch = 'settings.review.cli_dispatch';
const labels: Record<string, string> = {
  'settings.review.auto_restack': 'Auto-restack',
  'settings.jobs.quiet_timeout_seconds': 'Quiet job threshold',
  'settings.workers.launch_deadline_seconds': 'Worker startup deadline',
  'settings.contact.feed': 'Contact feed',
  [hostedDispatch]: 'Hosted dispatch',
  [cliDispatch]: 'CLI dispatch',
};

function useReviewSetting(name: string) {
  const { session, key } = useWorkspace();
  return useQuery({
    queryKey: [...key, 'operator-settings', name],
    queryFn: ({ signal }) => session.api.setting(name, signalFor(session, signal)),
    staleTime: 30_000,
    refetchInterval: 60_000,
  });
}

function collision(error: unknown) {
  return error instanceof ApiError && error.code === 'setting_key_collision';
}

export function DispatchHoldNotice() {
  const { home, session } = useWorkspace();
  const hosted = useReviewSetting(hostedDispatch);
  const cli = useReviewSetting(cliDispatch);
  const held = [
    { label: 'Hosted', query: hosted },
    { label: 'CLI', query: cli },
  ].filter(({ query }) => query.data?.value === 'hold' || collision(query.error));
  if (!held.length) return null;
  return (
    <p className="notice" role="status">
      {held
        .map(({ label, query }) =>
          collision(query.error)
            ? `${label} dispatch held by a legacy configuration conflict.`
            : `${label} dispatch on hold (${query.data?.scope}).`,
        )
        .join(' ')}{' '}
      {session.api.browserCapabilities.allow_writes && <Link to={`${home}/settings`}>Review settings</Link>}
    </p>
  );
}

export function ReviewOperatorSettings() {
  const { session, key, home } = useWorkspace();
  const catalog = useQuery({
    queryKey: [...key, 'operator-settings', 'catalog'],
    queryFn: ({ signal }) => session.api.settings(signalFor(session, signal)),
    staleTime: Infinity,
  });
  return (
    <section className="panel operator-settings" aria-label="Operator settings">
      <h3>Operator settings</h3>
      {session.api.browserCapabilities.can_edit_presentation && (!session.worker || session.worker.retired) && (
        <p className="field-note">
          Choose an active worker in <Link to={`${home}/inbox`}>Inbox</Link> to edit these settings.
        </p>
      )}
      <ReadState error={catalog.error} loading={catalog.isPending} empty={catalog.data?.length === 0}>
        {catalog.data?.map((descriptor) => (
          <SettingRow key={descriptor.key} descriptor={descriptor} />
        ))}
      </ReadState>
    </section>
  );
}

function SettingRow({ descriptor }: { descriptor: SettingDescriptor }) {
  const query = useReviewSetting(descriptor.key);
  const title = labels[descriptor.key] ?? descriptor.key;
  return (
    <section className="browser-action-form operator-setting" aria-label={title}>
      <h4>{title}</h4>
      <p className="field-note">{descriptor.description}</p>
      {collision(query.error) ? (
        <p className="notice" role="alert">
          A legacy operator variable uses this key. Resolve the collision before editing the setting.
        </p>
      ) : (
        <ReadState error={query.error} loading={query.isPending} empty={false} retained={Boolean(query.data)}>
          {query.data && (
            <SettingControls
              detail={query.data}
              title={title}
              reload={async () => {
                await query.refetch();
              }}
            />
          )}
        </ReadState>
      )}
    </section>
  );
}

type SettingInput = { worker: string; value: string | null; revision: number };

function SettingControls({ detail, title, reload }: { detail: SettingDetail; title: string; reload(): Promise<void> }) {
  const { session, key } = useWorkspace();
  const cache = useQueryClient();
  const worker = session.worker?.id ?? '';
  const canEdit =
    worker &&
    !session.worker?.retired &&
    session.api.browserCapabilities.can_edit_presentation &&
    detail.descriptor.scopes.includes('project');
  const [draft, setDraft] = useState<{ value: string; revision: number }>();
  const [history, setHistory] = useState(false);
  const action = useBrowserAction(
    JSON.stringify([worker, 'operator-setting', detail.descriptor.key]),
    (input: SettingInput, idempotency: string, signal: AbortSignal) =>
      session.api.replaceProjectSetting(
        input.worker,
        detail.descriptor,
        input.value,
        input.revision,
        idempotency,
        signal,
      ),
    async () => {
      setDraft(undefined);
      await cache.invalidateQueries({ queryKey: [...key, 'operator-settings', detail.descriptor.key] });
    },
  );
  const proposed = draft ?? { value: detail.project.value ?? detail.value, revision: detail.project.revision };
  return (
    <>
      <p>
        Effective{' '}
        <strong>
          {detail.value}
          {detail.descriptor.type === 'integer' && ' seconds'}
        </strong>{' '}
        ({detail.scope}).
        {detail.scope !== 'default' && ` Default ${detail.descriptor.default}.`}
        {detail.vetoed && ' The instance setting overrides this project.'}
      </p>
      <p className="field-note">
        {detail.descriptor.scopes.includes('instance') &&
          `Instance ${detail.instance.value ?? 'inherited'} · revision ${detail.instance.revision}. `}
        Project {detail.project.value ?? 'inherited'} · revision {detail.project.revision}.
      </p>
      {canEdit && (
        <div className="recipient-actions">
          <label>
            Project value
            {detail.descriptor.type === 'integer' ? (
              <input
                aria-label={`${title} project value in seconds`}
                type="number"
                min={1}
                max={detail.descriptor.max_seconds}
                value={proposed.value}
                disabled={action.locked}
                onChange={(event) => setDraft({ value: event.target.value, revision: detail.project.revision })}
              />
            ) : (
              <select
                aria-label={`${title} project value`}
                value={proposed.value}
                disabled={action.locked}
                onChange={(event) => setDraft({ value: event.target.value, revision: detail.project.revision })}
              >
                {detail.descriptor.values.map((value) => (
                  <option key={value}>{value}</option>
                ))}
              </select>
            )}
          </label>
          <button
            type="button"
            disabled={
              action.locked ||
              detail.project.value === proposed.value ||
              !validSettingValue(detail.descriptor, proposed.value)
            }
            onClick={() => void action.run({ worker, ...proposed })}
          >
            Save project value
          </button>
          <button
            type="button"
            disabled={action.locked || !detail.project.value}
            onClick={() => void action.run({ worker, revision: detail.project.revision, value: null })}
          >
            Reset project value
          </button>
          {action.retained && !action.busy && (
            <button type="button" onClick={() => action.retained && void action.run(action.retained.input)}>
              Retry retained action
            </button>
          )}
          {action.error instanceof ApiError && action.error.status === 409 && !action.locked && (
            <button
              type="button"
              onClick={() =>
                void reload().then(() => {
                  setDraft(undefined);
                  action.clearNotice();
                })
              }
            >
              Reload current value
            </button>
          )}
          <ActionNotice error={action.error} done={action.done}>
            Setting updated.
          </ActionNotice>
        </div>
      )}
      <button type="button" aria-expanded={history} onClick={() => setHistory(!history)}>
        {history ? 'Hide history' : 'Show history'}
      </button>
      {history && <SettingHistory name={detail.descriptor.key} title={title} scopes={detail.descriptor.scopes} />}
    </>
  );
}

function SettingHistory({ name, title, scopes }: { name: string; title: string; scopes: SettingScope[] }) {
  const { session, key } = useWorkspace();
  const [scope, setScope] = useState<SettingScope>(scopes.includes('project') ? 'project' : 'instance');
  const paging = usePaging(scope);
  const history = useQuery({
    queryKey: [...key, 'operator-settings', name, 'history', scope, paging.cursor],
    queryFn: ({ signal }) =>
      session.api.settingHistory(
        name,
        scope,
        { limit: 10, ...(paging.cursor ? { cursor: paging.cursor } : {}) },
        signalFor(session, signal),
      ),
  });
  return (
    <div className="operator-setting-history">
      <label>
        History scope
        <select
          aria-label={`${title} history scope`}
          value={scope}
          onChange={(event) => setScope(event.target.value as SettingScope)}
        >
          {scopes.map((value) => (
            <option key={value}>{value}</option>
          ))}
        </select>
      </label>
      <ReadState error={history.error} loading={history.isPending} empty={history.data?.items.length === 0}>
        <ul>
          {history.data?.items.map((entry) => (
            <li key={entry.revision}>
              Revision {entry.revision} · {entry.value ?? 'Reset'} ·{' '}
              <time dateTime={entry.created_at}>{new Date(entry.created_at).toLocaleString()}</time> · {entry.actor_id}
            </li>
          ))}
        </ul>
        {(history.data?.has_more || paging.number > 1) && (
          <Pager paging={paging} page={history.data} label={`${title} history`} busy={history.isFetching} />
        )}
      </ReadState>
    </div>
  );
}
