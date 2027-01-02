import { createContext, useContext, useEffect, useState } from 'react';
import type { ReactNode } from 'react';
import { useQuery } from '@tanstack/react-query';
import { ApiError } from './api';
import type { Api } from './api';
import type { BrowserSessionBinding } from './browser-session';
import type { BrowserActionMemory } from './browser-actions';
import type { Page, PresentationSnapshot, Project, Worker } from './types';

export type Session = {
  visitor?: { workers?: boolean };
  api: Api;
  project: Project;
  instanceId: string;
  nonce: string;
  controller: AbortController;
  projectController: AbortController;
  presentationSnapshot: PresentationSnapshot;
  worker: Worker | null;
  binding: BrowserSessionBinding;
  actions: BrowserActionMemory;
};
export type WorkspaceValue = {
  session: Session;
  displayProject?: Project;
  key: readonly string[];
  home: string;
  selectWorker(worker: Worker): void;
  selectedWorkerName?: string;
  fail(error: unknown): void;
  ready: boolean;
};
export const WorkspaceContext = createContext<WorkspaceValue | null>(null);
export const useVisitor = () => useContext(WorkspaceContext)?.session.visitor;
export function useWorkspace(): WorkspaceValue {
  const value = useContext(WorkspaceContext);
  if (!value) throw new Error('Workspace unavailable');
  return value;
}

// Display-only repository metadata must not replace the Session object that
// owns retained pagination, action memory, credentials and cancellation.
export function workspaceDisplayProps(
  session: Session,
  metadata?: { lifetime: AbortController; repository: string },
): { session: Session; displayProject: Project } {
  const displayProject =
    metadata?.lifetime === session.projectController && metadata.repository !== session.project.repository
      ? { ...session.project, repository: metadata.repository }
      : session.project;
  return { session, displayProject };
}

export function signalFor(session: Session, signal: AbortSignal): AbortSignal {
  return AbortSignal.any([session.controller.signal, signal]);
}

// Display metadata shares the exact worker detail cache, so rename or metadata
// replay updates the selected label without replacing the binding, session,
// inbox lifetime, selected identity, or BrowserActionMemory.
export function useSelectedWorkerName(session: Session, key: readonly string[]): string | undefined {
  const selected = session.worker;
  const detail = useQuery({
    queryKey: [...key, 'worker', selected?.id ?? ''],
    queryFn: ({ signal }) => session.api.worker(selected!.id, signalFor(session, signal)),
    enabled: selected !== null,
    staleTime: Infinity,
  });
  if (!selected) return undefined;
  return !session.controller.signal.aborted &&
    !session.projectController.signal.aborted &&
    !detail.isPlaceholderData &&
    detail.data?.id === selected.id &&
    detail.data.project_id === session.project.id
    ? detail.data.name
    : selected.name;
}

export function errorText(error: unknown): string {
  if (error instanceof ApiError) {
    if (error.status === 401 || error.status === 403 || error.code === 'unauthorized' || error.code === 'forbidden')
      return 'Access ended. Connect again with a credential that can read this project.';
    if (error.code === 'instance_mismatch')
      return 'The service identity changed. Connect again to verify this project.';
    if (error.code === 'browser_lock_unavailable' || error.code === 'browser_lock_timeout') return error.message;
    if (error.status === 409 && error.code === 'browser_switch_capacity')
      return 'Disconnect from FireController in another tab and try again. If those tabs are closed, clear this site’s browser data in this profile, then sign back in.';
    if (error.code === 'invalid_binding') return 'Enter a valid project ID and project credential.';
    if (error.code === 'browser_storage_unavailable')
      return 'Enable session storage for this site to retain this tab’s connection across reloads.';
    if (error.status === 404) return 'This item is unavailable in the connected project.';
    if (error.code === 'connection_failed' || error.code === 'deadline_exceeded')
      return 'The service could not be reached in time. Try again when the connection is available.';
  }
  return 'This information could not be loaded. Try refreshing this view.';
}

export function usePaging() {
  const [state, setState] = useState({ trail: [''], index: 0 });
  return {
    cursor: state.trail[state.index],
    number: state.index + 1,
    reset: () => setState({ trail: [''], index: 0 }),
    previous: () => setState((value) => ({ ...value, index: Math.max(0, value.index - 1) })),
    next: (cursor: string) =>
      setState((value) => ({
        trail: [...value.trail.slice(0, value.index + 1), cursor],
        index: value.index + 1,
      })),
  };
}
export function Pager({
  paging,
  page,
  label,
  busy,
}: {
  paging: Pick<ReturnType<typeof usePaging>, 'number' | 'previous' | 'next'>;
  page?: Page<unknown>;
  label: string;
  busy: boolean;
}) {
  return (
    <div className="pager" data-browser-window-unsafe={paging.number > 1}>
      <span>
        Page {paging.number}
        {page ? ` · ${page.items.length} shown` : ''}
        {page && <small>{page.has_more ? 'More available' : 'End of list'}</small>}
      </span>
      <div>
        <button
          type="button"
          aria-label={`Previous ${label}`}
          disabled={paging.number === 1 || busy}
          onClick={paging.previous}
        >
          Previous
        </button>
        <button
          type="button"
          aria-label={`Next ${label}`}
          disabled={!page?.has_more || !page.cursor || busy}
          onClick={() => {
            if (page?.cursor) paging.next(page.cursor);
          }}
        >
          Next
        </button>
      </div>
    </div>
  );
}
export function ReadState({
  error,
  loading,
  empty,
  emptyText = 'Nothing here yet.',
  children,
}: {
  error: unknown;
  loading: boolean;
  empty: boolean;
  emptyText?: string;
  children: ReactNode;
}) {
  const { fail } = useWorkspace();
  useEffect(() => {
    if (error) fail(error);
  }, [error, fail]);
  if (error)
    return (
      <div className="notice" role="alert" data-fc-read-error="true">
        {errorText(error)}
      </div>
    );
  if (loading)
    return (
      <p className="empty" role="status">
        Loading…
      </p>
    );
  if (empty) return <p className="empty">{emptyText}</p>;
  return children;
}
