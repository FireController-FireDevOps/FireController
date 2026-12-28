import { useQuery, type UseQueryOptions } from '@tanstack/react-query';
import type { Api } from './api';
import type { Page, PageOptions } from './types';
import { signalFor, usePaging, useWorkspace } from './workspace';

type ProjectRecord<T> = {
  key: string;
  read: (api: Api, id: string, signal: AbortSignal) => Promise<T>;
};

export const records = {
  worker: { key: 'worker', read: (api, ...args) => api.worker(...args) },
  pause: { key: 'worker-pause', read: (api, ...args) => api.workerPause(...args) },
  primary: { key: 'worker-primary', read: (api, ...args) => api.workerPrimary(...args) },
  brief: { key: 'worker-role-brief', read: (api, ...args) => api.workerRoleBrief(...args) },
  note: { key: 'note', read: (api, ...args) => api.note(...args) },
  job: { key: 'job', read: (api, ...args) => api.job(...args) },
  checklist: { key: 'checklist-current', read: (api, ...args) => api.jobChecklist(...args) },
  mapEntry: { key: 'map-entry', read: (api, ...args) => api.projectMapEntry(...args) },
  workstream: { key: 'job-workstream', read: (api, ...args) => api.jobWorkstream(...args) },
} satisfies Record<string, ProjectRecord<unknown>>;

export function useRecord<T>(
  record: ProjectRecord<T>,
  id: string,
  options?: Pick<UseQueryOptions<T>, 'refetchInterval' | 'gcTime' | 'refetchOnMount'>,
) {
  const { session, key } = useWorkspace();
  return useQuery({
    queryKey: [...key, record.key, id],
    queryFn: ({ signal }) => record.read(session.api, id, signalFor(session, signal)),
    staleTime: Infinity,
    ...options,
  });
}

type History<T> = {
  key: string;
  read: (api: Api, id: string, page: PageOptions, signal: AbortSignal) => Promise<Page<T>>;
};

// Metadata refresh uses the same prefix as the read, across every cursor for the record.
export const historyPages = {
  pause: { key: 'worker-pause-history', read: (api, ...args) => api.workerPauseHistory(...args) },
  primary: { key: 'worker-primary-history', read: (api, ...args) => api.workerPrimaryHistory(...args) },
  note: { key: 'note-history', read: (api, ...args) => api.noteHistory(...args) },
  role: { key: 'project-role-history', read: (api, ...args) => api.projectRoleHistory(...args) },
  checklist: { key: 'checklist-history', read: (api, ...args) => api.jobChecklistHistory(...args) },
  map: { key: 'map-history', read: (api, ...args) => api.projectMapHistory(...args) },
} satisfies Record<string, History<unknown>>;

export function useHistoryPage<T>(history: History<T>, id: string) {
  const { session, key, home } = useWorkspace();
  const paging = usePaging();
  const page = { limit: 20, ...(paging.cursor ? { cursor: paging.cursor } : {}) };
  const query = useQuery({
    queryKey: [...key, history.key, id, paging.cursor],
    queryFn: ({ signal }) => history.read(session.api, id, page, signalFor(session, signal)),
    staleTime: Infinity,
    gcTime: 0,
    refetchOnMount: 'always',
  });
  return { query, paging, home };
}
