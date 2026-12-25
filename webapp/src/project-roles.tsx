import { useEffect, useState } from 'react';
import type { FormEvent } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { ApiError } from './api';
import { ActionNotice, useBrowserAction } from './browser-actions';
import type { ProjectRole } from './types';
import { DetailGap } from './detail-separator';
import { WorkerLink, WorkerName } from './record-names';
import { RelativeTime } from './relative-time';
import { roleWords } from './worker-inboxes';
import { Pager, ReadState, signalFor, usePaging, useWorkspace } from './workspace';

const roleNamePattern = /^[a-z][a-z0-9-]{0,62}$/u;

type MoveInput = { actor: string; role: string; expectedRevision: number; workerId: string };

// What each built-in role receives, and who does when it is empty.
const roleReceives: Record<string, string> = {
  coordinator:
    'Gets messages to the coordinator, alerts about shared branches, and anything in the project that nobody else owns.',
  'review-queue-owner':
    'Gets the review notices for this project’s PRs. When empty, they go to whoever last worked on the PR’s reviews, then the coordinator.',
};

// The two roles every project should fill are listed even before they are first set.
export function listedRoles(roles: ProjectRole[]): ProjectRole[] {
  const unset = ['coordinator', 'review-queue-owner'].filter((name) => !roles.some((role) => role.role === name));
  return [
    ...unset.map((role): ProjectRole => ({ role, worker_id: '', state: 'vacant', revision: 0, updated_at: '' })),
    ...roles,
  ];
}

// Project roles: named responsibilities that each point at one worker; see
// docs/project-roles.md. Shows this worker's; the project's others are folded, to move here.
export function ProjectRolesPanel({
  workerId,
  name: workerName = 'this worker',
  editable,
}: {
  workerId: string;
  name?: string;
  editable: boolean;
}) {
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
  const refetch = roles.refetch;
  // The change was refused because the role changed, so read it again: the event feed may have missed it.
  useEffect(() => {
    if (conflict) void refetch();
  }, [conflict, action.error, refetch]);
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
  const listed = roles.data && listedRoles(roles.data);
  const held = listed?.filter((role) => role.worker_id === workerId) ?? [];
  const others = listed?.filter((role) => role.worker_id !== workerId) ?? [];
  const row = (role: ProjectRole, mine: boolean) => (
    <li key={role.role}>
      <div className="project-role">
        <div>
          <strong>{roleWords(role.role)}</strong>
          {/* A retired worker keeps its name on a role that nobody covers now. */}
          {(!mine || role.state !== 'held') && (
            <p className="item-meta">
              {role.state === 'held' ? (
                <span>
                  Held by <WorkerLink id={role.worker_id} />
                </span>
              ) : (
                'Nobody'
              )}
              {role.state === 'vacant_holder_retired' && ', its worker was retired'}
            </p>
          )}
          {roleReceives[role.role] && <p className="item-meta">{roleReceives[role.role]}</p>}
        </div>
        <div className="project-role-actions">
          {editable && (
            <button type="button" disabled={action.busy} onClick={() => move(role, role.role, mine ? '' : workerId)}>
              {mine ? 'Remove' : 'Move here'}
              <span className="visually-hidden"> {roleWords(role.role)}</span>
            </button>
          )}
          {role.revision > 0 && (
            <button
              type="button"
              className="text-button"
              aria-expanded={history === role.role}
              onClick={() => setHistory(history === role.role ? '' : role.role)}
            >
              {history === role.role ? 'Hide history' : 'History'}
              <span className="visually-hidden"> of {roleWords(role.role)}</span>
            </button>
          )}
        </div>
      </div>
      {history === role.role && <RoleHistory key={role.role} role={role.role} />}
    </li>
  );
  return (
    <section className="panel project-roles">
      <h3>Roles</h3>
      <ReadState error={roles.error} loading={roles.isPending} empty={false}>
        {roles.data && (
          <>
            {held.length ? (
              <ul className="project-role-list">{held.map((role) => row(role, true))}</ul>
            ) : (
              <p className="empty-line">None</p>
            )}
            {(editable || others.length > 0 || name !== '') && (
              <details className="project-role-others">
                <summary>{editable ? `Give ${workerName} a role` : 'Other roles in this project'}</summary>
                <ul className="project-role-list">{others.map((role) => row(role, false))}</ul>
                {(editable || name !== '') && (
                  <form
                    className="browser-action-form"
                    data-browser-dirty={name !== ''}
                    data-browser-busy={action.busy}
                    onSubmit={submit}
                  >
                    <label>
                      New role
                      <input
                        value={name}
                        placeholder="review-queue-owner"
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
                      {action.busy ? 'Saving…' : 'Add role'}
                    </button>
                  </form>
                )}
              </details>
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
    <div className="project-role-history">
      <h4>History of {roleWords(role)}</h4>
      <ReadState error={query.error} loading={query.isPending} empty={!query.data?.items.length}>
        <ul>
          {query.data?.items.map((row) => (
            <li key={row.revision}>
              <strong>{row.worker_id ? <WorkerName id={row.worker_id} /> : 'Nobody'}</strong>{' '}
              <span className="item-meta">
                by {row.actor_worker_id ? <WorkerName id={row.actor_worker_id} /> : row.actor_id}
                <DetailGap />
                <RelativeTime value={row.created_at} />
              </span>
            </li>
          ))}
        </ul>
      </ReadState>
      {(paging.number > 1 || query.data?.has_more) && (
        <Pager paging={paging} page={query.data} label="role history" busy={query.isFetching} />
      )}
    </div>
  );
}
