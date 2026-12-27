import { expect, it, vi } from 'vitest';
import type { ProjectCredential } from './api';
import { CredentialAccessEditor } from './project-lifecycle';

const editor = vi.hoisted(() => ({ state: [] as unknown[], index: 0, run: vi.fn() }));
// Keep the same row mounted across grant reads and exercise its actual form callbacks.
vi.mock('react', async (load) => ({
  ...(await load<typeof import('react')>()),
  useEffect: vi.fn(),
  useState(initial: unknown) {
    const index = editor.index++;
    if (!(index in editor.state)) editor.state[index] = initial;
    return [editor.state[index], (value: unknown) => (editor.state[index] = value)];
  },
}));
vi.mock('@tanstack/react-query', () => ({ useQueryClient: () => ({}) }));
vi.mock('./workspace', () => ({ useWorkspace: () => ({ session: {}, key: [] }) }));
vi.mock('./browser-actions', () => ({
  useBrowserAction: () => ({ run: editor.run, clearNotice: vi.fn() }),
  credentialAccessChanged: () => false,
  ActionNotice: () => null,
}));

it('keeps the permissions seen when Change access opened through a grant refresh', () => {
  let item: ProjectCredential = { id: 'connector_one', kind: 'connector', permissions: ['read', 'write', 'manage'] };
  const render = () => {
    editor.index = 0;
    return CredentialAccessEditor({ item });
  };
  const original = item.permissions;
  render().props.onClick();
  render().props.children[0].props.onChange({ target: { value: 'write' } });
  // Another manager reduced this grant while our downgrade was still a draft.
  item = { ...item, permissions: ['read'] };
  const form = render();
  form.props.onSubmit({ preventDefault: vi.fn() });
  expect(editor.run).toHaveBeenCalledWith({
    expected: original,
    permissions: ['read', 'write'],
    actsAs: '',
    actor: '',
  });

  form.props.children
    .find((child: React.ReactElement<{ children: string }>) => child?.props?.children === 'Cancel')
    .props.onClick();
  render().props.onClick();
  render().props.children[0].props.onChange({ target: { value: 'write' } });
  render().props.onSubmit({ preventDefault: vi.fn() });
  expect(editor.run).toHaveBeenLastCalledWith(expect.objectContaining({ expected: ['read'] }));
});
