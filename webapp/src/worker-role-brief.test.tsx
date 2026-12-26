import { beforeEach, expect, it, vi } from 'vitest';
import { isValidElement, type ReactElement, type ReactNode } from 'react';
import { ApiError } from './api';
import { WorkerRoleBriefPanel } from './worker-role-brief';

const view = vi.hoisted(() => ({
  draft: undefined as { expectedRevision: number; body: string } | undefined,
  revision: 1,
  error: undefined as unknown,
  readError: null as unknown,
  refetch: vi.fn(),
  run: vi.fn(),
}));
vi.mock('react', async (original) => ({
  ...(await original<typeof import('react')>()),
  useEffect: vi.fn(),
  useState: () => [view.draft, (value: typeof view.draft) => void (view.draft = value)],
}));
vi.mock('@tanstack/react-query', () => ({
  useQueryClient: () => ({}),
  useQuery: () => ({
    data: { worker_id: 'worker_two', revision: view.revision, body: 'Newer text' },
    error: view.readError,
    isFetching: false,
    refetch: view.refetch,
  }),
}));
vi.mock('./workspace', () => ({
  ReadState: () => null,
  useWorkspace: () => ({ session: { worker: { id: 'worker_one' } }, key: [] }),
}));
vi.mock('./browser-actions', () => ({
  ActionNotice: () => null,
  useBrowserAction: () => ({
    run: view.run,
    error: view.error,
    locked: false,
    busy: false,
    clearNotice: () => void (view.error = undefined),
  }),
}));

type Props = {
  children?: ReactNode;
  value?: string;
  disabled?: boolean;
  onClick?: () => void;
  onChange?: (event: { target: { value: string } }) => void;
  onSubmit?: (event: { preventDefault: () => void }) => void;
};
function find(node: ReactNode, match: (element: ReactElement<Props>) => boolean): Props | undefined {
  if (Array.isArray(node)) {
    for (const child of node) {
      const found = find(child, match);
      if (found) return found;
    }
  } else if (isValidElement<Props>(node)) return match(node) ? node.props : find(node.props.children, match);
}
const part = (type: string, text?: string) =>
  find(
    WorkerRoleBriefPanel({ workerId: 'worker_two', editable: true }),
    (element) => element.type === type && (text === undefined || element.props.children === text),
  );
const submit = () => part('form')?.onSubmit?.({ preventDefault: () => undefined });

beforeEach(() => {
  view.draft = { expectedRevision: 1, body: 'My draft' };
  view.revision = 1;
  view.error = new ApiError('role_brief_revision_conflict', 'changed', 409);
  view.readError = null;
  view.refetch.mockClear();
  view.run.mockClear();
});

it('saves a refused draft over the newer text only after that text was shown and the draft was kept', () => {
  expect(part('button', 'Keep my draft instead')).toBeUndefined();
  part('textarea')?.onChange?.({ target: { value: 'My edited draft' } });
  submit();
  expect(view.error).toBeDefined();
  expect(view.run).not.toHaveBeenCalled();

  view.revision = 2;
  part('button', 'Keep my draft instead')?.onClick?.();
  expect(part('button', 'Save instructions')?.disabled).toBe(false);
  submit();
  expect(view.run).toHaveBeenCalledExactlyOnceWith({
    actor: 'worker_one',
    expectedRevision: 2,
    body: 'My edited draft',
  });
});

it('offers to load the current text again when that read failed, and keeps the draft', () => {
  expect(part('button', 'Load the current text')).toBeUndefined();
  view.readError = new ApiError('connection_failed', 'offline', 0);
  part('button', 'Load the current text')?.onClick?.();
  expect(view.refetch).toHaveBeenCalledOnce();
  expect(part('textarea')?.value).toBe('My draft');

  view.readError = null;
  view.revision = 2;
  expect(part('button', 'Load the current text')).toBeUndefined();
  part('button', 'Keep my draft instead')?.onClick?.();
  submit();
  expect(view.run).toHaveBeenCalledExactlyOnceWith({ actor: 'worker_one', expectedRevision: 2, body: 'My draft' });
});
