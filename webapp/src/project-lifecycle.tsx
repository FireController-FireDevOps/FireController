import { ConfirmButton, FormButtons } from './form-actions';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { useEffect, useState } from 'react';
import type { ProjectCredential } from './api';
import type { WorkerType } from './types';
import { WorkerTypeSelect } from './worker-type';
import { ActionNotice, credentialAccessChanged, useBrowserAction } from './browser-actions';
import { DetailJoin } from './detail-separator';
import { RelativeTime } from './relative-time';
import { ReadState, signalFor, useWorkspace } from './workspace';

// Manager controls for the project itself, its workers and who can reach it.
// The owning contract is docs/project-lifecycle.md.

export function WorkerCreatePanel() {
  const { session, key } = useWorkspace();
  const client = useQueryClient();
  const [name, setName] = useState('');
  const [workerType, setWorkerType] = useState<WorkerType | ''>('');
  const action = useBrowserAction<{ name: string; workerType: WorkerType; actor: string }, { id: string }>(
    JSON.stringify(['worker-create']),
    (input, actionKey, signal) =>
      session.api.createWorker(input.name, input.workerType, input.actor, actionKey, signal),
    async () => {
      setName('');
      setWorkerType('');
      await client.invalidateQueries({ queryKey: [...key, 'workers'] });
    },
  );
  const shownName = action.retained?.input.name ?? name;
  const trimmed = shownName.trim();
  const type = action.retained?.input.workerType ?? workerType;
  return (
    <section className="panel panel-padded" aria-label="Add a worker">
      <h3>Add a worker</h3>
      <p>A worker is an agent identity with its own inbox and jobs. Give its agent a credential separately.</p>
      <form
        onChangeCapture={action.clearNotice}
        className="worker-create"
        onSubmit={(event) => {
          event.preventDefault();
          if (trimmed && type) void action.run({ name: trimmed, workerType: type, actor: session.worker?.id ?? '' });
        }}
      >
        <label>
          Name{' '}
          <input
            value={shownName}
            disabled={action.locked}
            maxLength={200}
            onChange={(event) => setName(event.target.value)}
          />
        </label>
        <WorkerTypeSelect value={type} onChange={setWorkerType} disabled={action.locked} />
        <FormButtons
          reason={
            !action.locked && !action.done && (!trimmed ? 'Enter a name first.' : !type && 'Choose a worker type.')
          }
          notice={
            <ActionNotice action={action} error={action.error} done={action.done}>
              Worker added.
            </ActionNotice>
          }
        >
          <button className="primary" type="submit" disabled={action.locked || !trimmed || !type}>
            {action.busy ? 'Adding…' : 'Add worker'}
          </button>
        </FormButtons>
      </form>
    </section>
  );
}

export function CredentialsPanel() {
  const { session, key } = useWorkspace();
  const query = useQuery({
    queryKey: [...key, 'project-credentials'],
    queryFn: ({ signal }) => session.api.projectCredentials(signalFor(session, signal)),
    staleTime: 0,
  });
  const workers = useAllWorkers(Boolean(query.data?.some((item) => item.worker_ids?.some((id) => id !== '*'))));
  const names = new Map(workers.data?.items.map((worker) => [worker.id, worker.name]));
  return (
    <div className="setting-cards">
      <section className="panel setting-card" aria-label="Access">
        <h3>Access</h3>
        <p>
          Logins and connectors that can reach this project. Revoking removes access here only; their other projects
          keep working. Last use covers all projects and updates about once an hour.
        </p>
        <ReadState
          read={query}
          error={query.error}
          loading={query.isPending}
          empty={query.data?.length === 0 && 'No logins or connectors reach this project.'}
        >
          <ul className="credential-list">
            {query.data?.map((item) => (
              <CredentialRow key={item.id} item={item} names={names} />
            ))}
          </ul>
        </ReadState>
      </section>
      <section className="panel setting-card" aria-label="Add an existing login or connector">
        <AddCredentialForm />
      </section>
    </div>
  );
}

/** What it is, and which workers and other projects it reaches. */
function CredentialFacts({ item, names }: { item: ProjectCredential; names: Map<string, string> }) {
  const kind = item.oauth_client
    ? item.label
      ? `${item.oauth_client} (OAuth app)`
      : 'OAuth app'
    : item.kind === 'connector'
      ? 'Connector'
      : 'Login';
  const workers = item.worker_ids?.map((id) => (id === '*' ? 'every worker' : (names.get(id) ?? id)));
  return (
    <DetailJoin
      parts={[
        kind,
        Boolean(workers?.length) && `Acts as ${workers?.join(', ')}`,
        Boolean(item.other_projects?.length) && `Also in ${item.other_projects?.join(', ')}`,
      ]}
    />
  );
}

function CredentialRow({ item, names }: { item: ProjectCredential; names: Map<string, string> }) {
  const { session, key } = useWorkspace();
  const client = useQueryClient();
  const action = useBrowserAction<{ actor: string }, unknown>(
    JSON.stringify(['credential-revoke', item.id]),
    (input, actionKey, signal) => session.api.revokeProjectCredential(item.id, input.actor, actionKey, signal),
    async () => {
      await client.invalidateQueries({ queryKey: [...key, 'project-credentials'] });
    },
  );
  const level = accessLevels.find(({ value }) => value === accessLevel(item.permissions)) ?? accessLevels[0];
  return (
    <li>
      <div>
        <strong>{item.label || item.oauth_client || (item.kind === 'connector' ? 'Connector' : 'Login')}</strong>
        {item.yours && <span className="setting-changed">This is you</span>}
        <p>
          <CredentialFacts item={item} names={names} />
        </p>
        <p className="credential-dates">
          <DetailJoin
            parts={[
              item.created_at ? (
                <span>
                  Created <RelativeTime value={item.created_at} />
                </span>
              ) : (
                'Creation date unknown'
              ),
              item.last_used_at ? (
                <span>
                  Last used <RelativeTime value={item.last_used_at} />
                </span>
              ) : (
                'Last use unknown'
              ),
            ]}
          />
        </p>
        <code>{item.id}</code>
      </div>
      <span className={`credential-level credential-level-${level.value}`}>{level.label}</span>
      <div className="credential-actions small-buttons">
        <CredentialLabelEditor item={item} />
        {!item.yours && <CredentialAccessEditor item={item} />}
        {!item.yours && (
          <ConfirmButton
            className="credential-revoke"
            label="Revoke"
            confirm="Confirm revoke"
            busyLabel="Revoking…"
            action={action}
            run={() => void action.run({ actor: session.worker?.id ?? '' })}
          />
        )}
      </div>
      <ActionNotice action={action} error={action.error} done={action.done}>
        Access revoked.
      </ActionNotice>
    </li>
  );
}

// Access levels a manager can pick; each implies the ones before it, the way the
// server stores them (manage implies read and write).
const accessLevels = [
  { value: 'read', label: 'Read', permissions: ['read'] },
  { value: 'write', label: 'Read and write', permissions: ['read', 'write'] },
  { value: 'manage', label: 'Manage', permissions: ['read', 'write', 'manage'] },
] as const;

function accessLevel(permissions: string[]): string {
  if (permissions.includes('manage')) return 'manage';
  return permissions.includes('write') ? 'write' : 'read';
}

// Your own row has no access control: lowering it could lock you out of these panels.
export function CredentialAccessEditor({ item }: { item: ProjectCredential }) {
  const { session, key } = useWorkspace();
  const client = useQueryClient();
  const current = accessLevel(item.permissions);
  // A list refresh can change the grant while this edit is open. Keep its original precondition.
  const [original, setOriginal] = useState<string[]>();
  const [draftLevel, setLevel] = useState(current);
  const [draftWorker, setActsAs] = useState('');
  const action = useBrowserAction<
    { expected: string[]; permissions: string[]; actsAs: string; actor: string },
    unknown
  >(
    JSON.stringify(['credential-access', item.id]),
    (input, actionKey, signal) =>
      session.api.updateProjectCredentialPermissions(
        item.id,
        input.expected,
        input.permissions,
        input.actsAs,
        input.actor,
        actionKey,
        signal,
      ),
    async () => {
      setOriginal(undefined);
      await client.invalidateQueries({ queryKey: [...key, 'project-credentials'] });
    },
  );
  const retained = action.retained?.input;
  const level = retained ? accessLevel(retained.permissions) : draftLevel;
  const actsAs = retained?.actsAs ?? draftWorker;
  const expected = retained?.expected ?? original;
  const stale = credentialAccessChanged(action.error);
  useEffect(() => {
    // Someone else changed this grant first: show its current access.
    if (stale) void client.invalidateQueries({ queryKey: [...key, 'project-credentials'] });
  }, [stale, client, key]);
  if (!expected)
    return (
      <>
        <button
          type="button"
          onClick={() => {
            action.clearNotice();
            setLevel(current);
            setActsAs('');
            setOriginal([...item.permissions]);
          }}
        >
          Change access
        </button>
        <ActionNotice action={action} error={action.error} done={action.done} />
      </>
    );
  // A read-only login names no worker; giving it write means choosing one.
  const choosing = item.kind === 'personal' && accessLevel(expected) === 'read' && level === 'write';
  const chosen = accessLevels.find((option) => option.value === level) ?? accessLevels[0];
  return (
    <form
      onChangeCapture={action.clearNotice}
      className="inline-form"
      onSubmit={(event) => {
        event.preventDefault();
        void action.run({
          expected,
          permissions: [...chosen.permissions],
          actsAs: choosing ? actsAs : '',
          actor: session.worker?.id ?? '',
        });
      }}
    >
      <select
        aria-label="Access"
        disabled={action.locked}
        value={level}
        onChange={(event) => setLevel(event.target.value)}
      >
        {accessLevels.map((option) => (
          <option key={option.value} value={option.value}>
            {option.label}
          </option>
        ))}
      </select>
      {level === 'manage' && <small>Manage also lets it give others access, and archive or delete this project.</small>}
      {choosing && <ActsAsChoice item={item} disabled={action.locked} value={actsAs} onChange={setActsAs} />}
      <FormButtons
        reason={
          !action.locked &&
          (level === current ? 'No changes yet.' : choosing && !actsAs && 'Choose who it acts as first.')
        }
        notice={<ActionNotice action={action} error={action.error} />}
      >
        <button
          className="primary"
          type="submit"
          disabled={action.locked || level === current || (choosing && !actsAs)}
        >
          {action.busy ? 'Saving…' : 'Save'}
        </button>
        <button
          type="button"
          disabled={action.locked}
          onClick={() => {
            action.clearNotice();
            setOriginal(undefined);
          }}
        >
          Cancel
        </button>
      </FormButtons>
    </form>
  );
}

/** Every worker's name, read page by page. */
function useAllWorkers(enabled: boolean) {
  const { session, key } = useWorkspace();
  return useQuery({
    queryKey: [...key, 'workers', 'acts-as'],
    enabled,
    queryFn: async ({ signal }) => {
      const items: { id: string; name: string }[] = [];
      let cursor: string | undefined;
      do {
        const page = await session.api.workers(
          { limit: 100, ...(cursor ? { cursor } : {}) },
          signalFor(session, signal),
        );
        items.push(...page.items);
        cursor = page.has_more ? page.cursor : undefined;
      } while (cursor);
      return { items, has_more: false };
    },
  });
}

// Tying a login to one worker would cut off its other projects, so a login that
// has some can only act as every worker.
export function ActsAsChoice({
  item,
  value,
  onChange,
  disabled,
}: {
  disabled?: boolean;
  item: ProjectCredential;
  value: string;
  onChange: (value: string) => void;
}) {
  const shared = Boolean(item.other_projects?.length);
  const workers = useAllWorkers(!shared);
  return (
    <>
      <select
        aria-label="Acts as"
        disabled={disabled}
        required
        value={value}
        onChange={(event) => onChange(event.target.value)}
      >
        <option value="">Acts as…</option>
        {!shared &&
          workers.data?.items.map((worker) => (
            <option key={worker.id} value={worker.id}>
              {worker.name}
            </option>
          ))}
        {disabled &&
          value &&
          value !== '*' &&
          (shared || !workers.data?.items.some((worker) => worker.id === value)) && (
            <option value={value}>{value}</option>
          )}
        <option value="*">Every worker</option>
      </select>
      {shared && (
        <small>
          This login is used in other projects, so it can't be tied to one worker. Give the agent its own login.
        </small>
      )}
      {value !== '' && value !== '*' && <small>It will no longer be able to sign in to this website.</small>}
      {workers.error && <small>Worker choices could not be loaded.</small>}
    </>
  );
}

function CredentialLabelEditor({ item }: { item: ProjectCredential }) {
  const { session, key } = useWorkspace();
  const client = useQueryClient();
  const [editing, setEditing] = useState(false);
  const [label, setLabel] = useState(item.label ?? '');
  const action = useBrowserAction<{ label: string; actor: string }, unknown>(
    JSON.stringify(['credential-label', item.id]),
    (input, actionKey, signal) =>
      session.api.labelProjectCredential(item.id, input.label, input.actor, actionKey, signal),
    async () => {
      setEditing(false);
      await client.invalidateQueries({ queryKey: [...key, 'project-credentials'] });
    },
  );
  if (!editing && !action.locked)
    return (
      <>
        <button
          type="button"
          onClick={() => {
            action.clearNotice();
            setEditing(true);
          }}
        >
          {item.label ? 'Rename' : 'Add label'}
        </button>
        <ActionNotice action={action} error={action.error} done={action.done} />
      </>
    );
  return (
    <form
      onChangeCapture={action.clearNotice}
      className="inline-form"
      onSubmit={(event) => {
        event.preventDefault();
        void action.run({ label: label.trim(), actor: session.worker?.id ?? '' });
      }}
    >
      <input
        aria-label="Label"
        maxLength={80}
        disabled={action.locked}
        value={action.retained?.input.label ?? label}
        onChange={(event) => setLabel(event.target.value)}
      />
      <FormButtons notice={<ActionNotice action={action} error={action.error} />}>
        <button className="primary" type="submit" disabled={action.locked}>
          {action.busy ? 'Saving…' : 'Save'}
        </button>
        <button
          type="button"
          disabled={action.locked}
          onClick={() => {
            action.clearNotice();
            setEditing(false);
          }}
        >
          Cancel
        </button>
      </FormButtons>
    </form>
  );
}

function AddCredentialForm() {
  const { session, key } = useWorkspace();
  const client = useQueryClient();
  const [credential, setCredential] = useState('');
  const [write, setWrite] = useState(true);
  const [workers, setWorkers] = useState('');
  const action = useBrowserAction<
    { credential: string; permissions: string[]; workers: string[]; actor: string },
    unknown
  >(
    JSON.stringify(['credential-add']),
    (input, actionKey, signal) =>
      session.api.addProjectCredential(
        input.credential,
        input.permissions,
        input.workers,
        input.actor,
        actionKey,
        signal,
      ),
    async () => {
      setCredential('');
      await client.invalidateQueries({ queryKey: [...key, 'project-credentials'] });
    },
  );
  const retained = action.retained?.input;
  const workerList = workers
    .split(/[\s,]+/)
    .map((value) => value.trim())
    .filter(Boolean);
  return (
    <form
      onChangeCapture={action.clearNotice}
      className="credential-add"
      onSubmit={(event) => {
        event.preventDefault();
        void action.run({
          credential: credential.trim(),
          permissions: write ? ['read', 'write'] : ['read'],
          workers: workerList,
          actor: session.worker?.id ?? '',
        });
      }}
    >
      <h3>Add an existing login or connector</h3>
      <p>
        Use a credential ID from the Access list of another project you manage. A connector also needs the workers it
        may act as here (worker IDs, or * for all). A login that names no worker needs * to write. Its token stays the
        same.
      </p>
      <label>
        Credential ID{' '}
        <input
          disabled={action.locked}
          value={retained?.credential ?? credential}
          onChange={(event) => setCredential(event.target.value)}
        />
      </label>
      <label className="checkbox-label">
        <input
          type="checkbox"
          disabled={action.locked}
          checked={retained?.permissions.includes('write') ?? write}
          onChange={(event) => setWrite(event.target.checked)}
        />{' '}
        Can write
      </label>
      <label>
        Workers{' '}
        <input
          disabled={action.locked}
          value={retained?.workers.join(', ') ?? workers}
          onChange={(event) => setWorkers(event.target.value)}
        />
      </label>
      <FormButtons
        reason={!action.locked && !action.done && !credential.trim() && 'Enter a credential ID first.'}
        notice={
          <ActionNotice action={action} error={action.error} done={action.done}>
            Access added. A browser sign-in sees the project after signing in again.
          </ActionNotice>
        }
      >
        <button className="primary" type="submit" disabled={action.locked || !credential.trim()}>
          {action.busy ? 'Adding…' : 'Add access'}
        </button>
      </FormButtons>
    </form>
  );
}

export function ProjectLifecyclePanel() {
  const { session, key } = useWorkspace();
  const client = useQueryClient();
  const [confirm, setConfirm] = useState('');
  const project = useQuery({
    queryKey: [...key, 'project-record'],
    queryFn: ({ signal }) => session.api.projectRecord(signalFor(session, signal)),
    staleTime: 0,
  });
  const archive = useBrowserAction<{ archive: boolean; actor: string }, unknown>(
    JSON.stringify(['project-archive']),
    (input, actionKey, signal) => session.api.setProjectArchived(input.archive, input.actor, actionKey, signal),
    async () => {
      await client.invalidateQueries({ queryKey: [...key, 'project-record'] });
    },
  );
  const remove = useBrowserAction<{ handle: string; actor: string }, { snapshot: string }>(
    JSON.stringify(['project-delete']),
    (input, actionKey, signal) => session.api.deleteProject(input.handle, input.actor, actionKey, signal),
    () => undefined,
  );
  const archived = Boolean(project.data?.archived_at);
  const willArchive = archive.retained?.input.archive ?? !archived;
  const changeArchive = (next: boolean) => void archive.run({ archive: next, actor: session.worker?.id ?? '' });
  return (
    <section className="panel panel-padded danger-zone" aria-label="Archive or delete this project">
      <h3>Archive or delete</h3>
      <ReadState read={project} error={project.error} loading={project.isPending} empty={false}>
        {project.data && !remove.done && (
          <>
            <p>
              {project.data.archived_at ? (
                <>
                  Archived <RelativeTime value={project.data.archived_at} />. It is hidden from project lists and
                  read-only until restored.
                </>
              ) : (
                'Archiving hides the project and makes it read-only. Everything is kept, including its repository, and it can be restored.'
              )}
            </p>
            <FormButtons
              notice={
                <ActionNotice action={archive} error={archive.error} done={archive.done}>
                  {archived ? 'Project archived.' : 'Project restored.'}
                </ActionNotice>
              }
            >
              {willArchive ? (
                <ConfirmButton
                  label="Archive project"
                  confirm="Confirm archive"
                  busyLabel="Saving…"
                  action={archive}
                  run={() => changeArchive(true)}
                />
              ) : (
                <button type="button" disabled={archive.locked} onClick={() => changeArchive(false)}>
                  {archive.busy ? 'Saving…' : 'Restore project'}
                </button>
              )}
            </FormButtons>
            <h4>Delete permanently</h4>
            <p>
              Deletion removes every job, message, note, review and worker in this project and frees its repository. The
              server saves a full database snapshot first. Type <code>{project.data.handle}</code> to confirm.
            </p>
            <input
              aria-label="Project handle"
              disabled={remove.locked}
              value={remove.retained?.input.handle ?? confirm}
              onChange={(event) => {
                remove.clearNotice();
                setConfirm(event.target.value);
              }}
            />
            <button
              type="button"
              className="danger"
              disabled={remove.locked || confirm !== project.data.handle}
              onClick={() => void remove.run({ handle: confirm, actor: session.worker?.id ?? '' })}
            >
              {remove.busy ? 'Deleting…' : 'Delete project'}
            </button>
          </>
        )}
      </ReadState>
      <ActionNotice action={remove} error={remove.error} done={remove.done}>
        Project deleted. Its snapshot is kept on the server under project-deletions.
      </ActionNotice>
    </section>
  );
}
