import { beforeEach, expect, it, vi } from 'vitest';
import { isValidElement, type ReactElement, type ReactNode } from 'react';
import { WorkerCreatePanel } from './worker-management';
import { ProjectRolesPanel } from './project-roles';
import { ApiError } from './api';

const fixture = vi.hoisted(() => ({
  setName: vi.fn(), clearNotice: vi.fn(), run: vi.fn(),
  action: {} as { retained?: { input: { name?: string; role?: string; worker?: string; revision?: number }; key: string; uncertain: boolean }; error?: unknown; locked: boolean; busy: boolean; done: boolean },
}));
vi.mock('react', async original => {
  const actual = await original<typeof import('react')>();
  return { ...actual, useEffect: vi.fn(), useState: <T,>(initial: T) => [initial, fixture.setName] };
});
vi.mock('@tanstack/react-query', () => ({
  useQuery: () => ({ data: { items: [] }, isPending: false }), useQueryClient: () => ({ invalidateQueries: vi.fn() }),
}));
vi.mock('./workspace', () => ({
  useWorkspace: () => ({ session: { worker: { id: 'worker_one' }, api: { browserCapabilities: { allow_writes: true } } }, key: ['test'], home: '/projects/project_one' }),
  ReadState: () => null, Pager: () => null, signalFor: vi.fn(), usePaging: vi.fn(),
}));
vi.mock('./browser-actions', () => ({
  useBrowserAction: () => ({ ...fixture.action, clearNotice: fixture.clearNotice, run: fixture.run }),
  ActionNotice: () => null,
}));

type InputProps = { children?: ReactNode; onChange?: (event: { target: { value: string } }) => void; disabled?: boolean; value?: string };
function inputOf(value: ReactNode): ReactElement<InputProps> | undefined {
  if (Array.isArray(value)) {
    for (const child of value) { const input = inputOf(child); if (input) return input; }
  } else if (isValidElement<InputProps>(value)) {
    if (value.type === 'input') return value;
    return inputOf(value.props.children);
  }
}

beforeEach(() => {
  fixture.setName.mockClear(); fixture.run.mockClear();
  fixture.clearNotice.mockReset().mockImplementation(() => { fixture.action.error = undefined; fixture.action.done = false; });
  fixture.action = { locked: false, busy: false, done: false };
});

// Invoke the actual component's returned input callback, not a duplicate of
// its handler. The action hook's independent custody tests cover real memory.
it.each([
  ['worker creation', WorkerCreatePanel, 'worker_already_configured', 'Another worker'],
  ['role assignment', () => ProjectRolesPanel({workerId:'worker_one',editable:true}), 'role_limit', 'existing-role'],
] as const)('clears a known refusal when correcting %s without submitting', (_name, component, code, corrected) => {
  fixture.action.error = new ApiError(code,'Known refusal',409);
  const input = inputOf(component());
  expect(input?.props.disabled).toBe(false);
  input?.props.onChange?.({ target: { value: corrected } });
  expect(fixture.setName).toHaveBeenCalledWith(corrected);
  expect(fixture.clearNotice).toHaveBeenCalledOnce();
  expect(fixture.action.error).toBeUndefined();
  expect(fixture.run).not.toHaveBeenCalled();
});

it.each([
  ['worker creation', WorkerCreatePanel, {name:'Original worker'}],
  ['role assignment', () => ProjectRolesPanel({workerId:'worker_one',editable:true}), {role:'old-role',worker:'worker_one',revision:1}],
] as const)('keeps %s recovery locked against name edits', (_name, component, frozen) => {
  const retained = { key: 'original-key', input: frozen, uncertain: true };
  fixture.action = { locked: true, busy: false, done: false, retained, error:new ApiError('connection_failed','Unknown',0,true) };
  const input = inputOf(component());
  expect(input?.props.disabled).toBe(true);
  expect(fixture.action.retained).toEqual(retained);
  expect(fixture.clearNotice).not.toHaveBeenCalled();
  expect(fixture.run).not.toHaveBeenCalled();
});
