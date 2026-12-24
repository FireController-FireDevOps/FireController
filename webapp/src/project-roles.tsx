import { useState } from 'react';
import type { FormEvent } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { ApiError } from './api';
import { ActionNotice, useBrowserAction } from './browser-actions';
import type { ProjectRole } from './types';
import { DetailGap } from './detail-separator';
import { RelativeTime } from './relative-time';
import { Pager, ReadState, signalFor, usePaging, useWorkspace } from './workspace';

const roleNamePattern = /^[a-z][a-z0-9-]{0,62}$/u;

type MoveInput = { actor: string; role: string; expectedRevision: number; workerId: string };

const stateLabel: Record<ProjectRole['state'], string> = {
  held: 'held',
  vacant: 'vacant',
  vacant_holder_retired: 'vacant (holder retired)',
};

// Project roles: named responsibilities that each point at one worker; see
// docs/project-roles.md. Shown on a worker's details with a move control.
export function ProjectRolesPanel({ workerId, editable }: { workerId: string; editable: boolean }) {
  const { session, key } = useWorkspace();
  const client = useQueryClient();
  const queryKey = [...key, 'project-roles'];
  const roles = useQuery({
    queryKey,
    queryFn: ({ signal }) => session.api.projectRoles(signalFor(session, signal)),
    staleTime: Infinity,
  });
  const [name, setName] = useState('');
  const [history, setHistory] = useState('');
  const action = useBrowserAction<MoveInput, ProjectRole>(
    JSON.stringify(['project-roles', workerId]),
    (input, actionKey, signal) =>
      session.api.setProjectRole(input.role, input.actor, input.expectedRevision, input.workerId, actionKey, signal),
    async (result) => {
      setName('');
      await Promise.all([
        client.invalidateQueries({ queryKey }),
        client.invalidateQueries({ queryKey: [...key, 'project-role-history', result.role] }),
      ]);
    },
  );
  const conflict = action.error instanceof ApiError && action.error.code === 'role_revision_conflict';
  const actor = session.worker?.id ?? '';
  const move = (role: ProjectRole | undefined, roleName: string, target: string) => {
    if (!editable) return;
    action.clearNotice();
    void action.run({ actor, role: roleName, expectedRevision: role?.revision ?? 0, workerId: target });
  };
  function submit(event: FormEvent) {
    event.preventDefault();
    const roleName = name.trim();
    if (!roleNamePattern.test(roleName)) return;
    move(
      roles.data?.find((role) => role.role === roleName),
      roleName,
      workerId,
    );
  }
  const held = roles.data?.filter((role) => role.worker_id === workerId) ?? [];
  return (
    <section className="panel project-roles">
      <p className="eyebrow">Roles</p>
      <ReadState error={roles.error} loading={roles.isPending} empty={false}>
        {roles.data && (
          <>
            {held.length === 0 && <p className="empty-line">This worker holds no project role.</p>}
            <ul className="project-role-list">
              {roles.data.map((role) => (
                <li key={role.role}>
                  <strong>{role.role}</strong>{' '}
                  {role.state !== 'held' && <span className="badge">{stateLabel[role.state]}</span>}
                  {role.worker_id && <span className="item-meta">{role.worker_id}</span>}
                  {editable && role.worker_id !== workerId && (
                    <button type="button" disabled={action.busy} onClick={() => move(role, role.role, workerId)}>
                      Move to this worker
                    </button>
                  )}
                  {editable && role.worker_id === workerId && (
                    <button type="button" disabled={action.busy} onClick={() => move(role, role.role, '')}>
                      Vacate
                    </button>
                  )}
                  <button
                    type="button"
                    aria-expanded={history === role.role}
                    onClick={() => setHistory(history === role.role ? '' : role.role)}
                  >
                    {history === role.role ? 'Hide history' : 'Role history'}
                  </button>
                  {history === role.role && <RoleHistory key={role.role} role={role.role} />}
                </li>
              ))}
            </ul>
            {(editable || name !== '') && (
              <form
                className="browser-action-form"
                data-browser-dirty={name !== ''}
                data-browser-busy={action.busy}
                onSubmit={submit}
              >
                <label>
                  Give this worker a role
                  <input
                    value={name}
                    placeholder="coordinator, review-queue-owner…"
                    pattern="[a-z][a-z0-9\-]{0,62}"
                    aria-invalid={name.trim() !== '' && !roleNamePattern.test(name.trim())}
                    disabled={action.busy}
                    onChange={(event) => {
                      action.clearNotice();
                      setName(event.target.value);
                    }}
                  />
                </label>
                {name.trim() !== '' && !roleNamePattern.test(name.trim()) && (
                  <p className="notice" role="alert">
                    Use a lowercase letter followed by up to 62 lowercase letters, digits or hyphens.
                  </p>
                )}
                <button
                  className="primary"
                  type="submit"
                  disabled={!editable || action.busy || !roleNamePattern.test(name.trim())}
                >
                  {action.busy ? 'Saving…' : 'Assign role'}
                </button>
              </form>
            )}
          </>
        )}
      </ReadState>
      {conflict && (
        <p className="notice" role="alert">
          That role changed since this page loaded. Refresh and try again.
        </p>
      )}
      <ActionNotice error={conflict ? undefined : action.error} done={action.done}>
        Role updated.
      </ActionNotice>
    </section>
  );
}

function RoleHistory({ role }: { role: string }) {
  const { session, key } = useWorkspace();
  const paging = usePaging();
  const query = useQuery({
    queryKey: [...key, 'project-role-history', role, paging.cursor],
    queryFn: ({ signal }) =>
      session.api.projectRoleHistory(
        role,
        { limit: 20, ...(paging.cursor ? { cursor: paging.cursor } : {}) },
        signalFor(session, signal),
      ),
    staleTime: Infinity,
    gcTime: 0,
    refetchOnMount: 'always',
  });
  return (
    <div className="brief">
      <h3>{role} role history</h3>
      <ReadState error={query.error} loading={query.isPending} empty={!query.data?.items.length}>
        <ul>
          {query.data?.items.map((row) => (
            <li key={row.revision}>
              <strong>Revision {row.revision}</strong>: {row.worker_id || 'Vacant'}{' '}
              <span className="item-meta">
                Changed by {row.actor_worker_id || row.actor_id}
                <DetailGap />
                <RelativeTime value={row.created_at} />
              </span>
            </li>
          ))}
        </ul>
      </ReadState>
      <Pager paging={paging} page={query.data} label="role history" busy={query.isFetching} />
    </div>
  );
}
