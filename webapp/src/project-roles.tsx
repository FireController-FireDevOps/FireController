import { historyPages } from './project-reads';
import { useEffect, useState } from 'react';
import type { FormEvent } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { ApiError } from './api';
import { ActionNotice, useBrowserAction } from './browser-actions';
import { Pager, ReadState, signalFor, usePaging, useWorkspace } from './workspace';
import type { ProjectRole } from './generated/api-types';

const roleNamePattern = /^[a-z][a-z0-9\-]{0,62}$/u;
type MoveInput = { actor: string; role: string; revision: number; worker: string };
export function ProjectRolesPanel({ workerId, editable }: { workerId: string; editable: boolean }) {
  const { session, key } = useWorkspace(),
    client = useQueryClient();
  const queryKey = [...key, 'project-roles'];
  const roles = useQuery({
    queryKey,
    queryFn: ({ signal }) => session.api.projectRoles(signalFor(session, signal)),
    staleTime: Infinity,
  });
  const [name, setName] = useState(''),
    [history, setHistory] = useState('');
  const actor = session.worker?.id ?? '';
  const action = useBrowserAction<MoveInput, ProjectRole>(
    JSON.stringify(['project-roles', workerId]),
    (input, originalKey, signal) =>
      session.api.setProjectRole(input.actor, input.role, input.worker, input.revision, originalKey, signal),
    async () => {
      setName('');
      await client.invalidateQueries({ queryKey });
      await client.invalidateQueries({ queryKey: [...key, 'project-role-history'] });
    },
  );
  const conflict =
    action.error instanceof ApiError &&
    action.error.status === 409 &&
    action.error.code === 'role_revision_conflict' &&
    !action.error.outcomeUnknown;
  const refetchRoles = roles.refetch;
  // The role's revision can change even when metadata replay is disconnected.
  // Refresh reads independently; never change the original retained action.
  useEffect(() => {
    if (conflict) {
      void refetchRoles();
      void client.invalidateQueries({ queryKey: [...key, 'project-role-history'] });
    }
  }, [conflict, action.error, refetchRoles, client, key]);
  const canMove = editable && !action.locked && !roles.isFetching && !roles.isError;
  const move = (role: string, revision: number, worker: string) => {
    if (canMove) void action.run({ actor, role, revision, worker });
  };
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!roleNamePattern.test(name) || !roles.data) return;
    move(name, roles.data.items.find((r) => r.role === name)?.revision ?? 0, workerId);
  };
  return (
    <section aria-label="Project roles">
      <h3>Project roles</h3>
      <p>
        Named responsibilities route messages, not permissions. This project's built-in contact role is{' '}
        <code>contact</code>.
      </p>
      <ReadState error={roles.error} loading={roles.isPending} empty={false}>
        {roles.data && (
          <>
            <ul>
              {roles.data.items.map((role) => (
                <li key={role.role}>
                  <strong>{role.role}</strong> ·{' '}
                  {role.state === 'held'
                    ? role.worker_id
                    : role.state === 'vacant_holder_retired'
                      ? 'Vacant (holder retired)'
                      : 'Vacant'}{' '}
                  {editable && (
                    <button
                      type="button"
                      disabled={!canMove}
                      onClick={() => move(role.role, role.revision, role.worker_id === workerId ? '' : workerId)}
                    >
                      {role.worker_id === workerId ? 'Vacate' : 'Move to this worker'}
                    </button>
                  )}
                  <button type="button" onClick={() => setHistory(history === role.role ? '' : role.role)}>
                    {history === role.role ? 'Hide history' : 'Role history'}
                  </button>
                </li>
              ))}
            </ul>
            {(editable || name !== '') && (
              <form
                className="browser-action-form"
                data-browser-dirty={name !== '' ? 'true' : undefined}
                onSubmit={submit}
              >
                <label>
                  Give this worker a role
                  <input
                    value={name}
                    disabled={action.locked}
                    onChange={(e) => {
                      setName(e.target.value);
                      action.clearNotice();
                    }}
                    pattern={roleNamePattern.source}
                    required
                    aria-invalid={name !== '' && !roleNamePattern.test(name)}
                  />
                </label>
                {name !== '' && !roleNamePattern.test(name) && (
                  <p className="notice" role="alert">
                    Use a lowercase letter followed by up to 62 lowercase letters, digits or hyphens.
                  </p>
                )}
                <button type="submit" disabled={!canMove || !roleNamePattern.test(name)}>
                  Assign role
                </button>
              </form>
            )}
          </>
        )}
      </ReadState>
      {history && <ProjectRoleHistory key={history} role={history} />}
      {action.retained && (
        <div data-browser-busy={action.busy}>
          <p>
            Retained action: {action.retained.input.role} → {action.retained.input.worker || 'vacant'}, revision{' '}
            {action.retained.input.revision}. Recovery key: <code>{action.retained.key}</code>.
          </p>
          <button
            type="button"
            disabled={!editable || action.busy}
            onClick={() => {
              const input = action.retained?.input;
              if (input) void action.run(input);
            }}
          >
            Retry exact role change
          </button>
        </div>
      )}
      {conflict && (
        <div>
          <p className="notice" role="alert">
            {action.locked
              ? 'The latest role retry conflicted. Keep the original recovery key and input.'
              : 'The role changed. Review the refreshed role before assigning again.'}
          </p>
          <button type="button" disabled={roles.isFetching} onClick={() => void refetchRoles()}>
            Reload roles
          </button>
        </div>
      )}
      <ActionNotice error={conflict ? undefined : action.error} done={action.done}>
        Role updated.
      </ActionNotice>
    </section>
  );
}
function ProjectRoleHistory({ role }: { role: string }) {
  const { session, key } = useWorkspace(),
    paging = usePaging();
  const q = useQuery({
    queryKey: [...key, historyPages.role.key, role, paging.cursor],
    queryFn: ({ signal }) =>
      historyPages.role.read(
        session.api,
        role,
        { limit: 20, ...(paging.cursor ? { cursor: paging.cursor } : {}) },
        signalFor(session, signal),
      ),
    staleTime: Infinity,
  });
  return (
    <section aria-label={role + ' role history'}>
      <ReadState error={q.error} loading={q.isPending} empty={!q.data?.items.length}>
        <ol>
          {q.data?.items.map((row) => (
            <li key={row.revision}>
              Revision {row.revision}: {row.worker_id || 'vacant'} · {new Date(row.created_at).toLocaleString()}
            </li>
          ))}
        </ol>
      </ReadState>
      <Pager paging={paging} page={q.data} label="Role history" busy={q.isFetching} />
    </section>
  );
}
