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

// The first element in the tree that fits, so the form's layout can change.
const find = (node: unknown, fits: (item: React.ReactElement<any>) => boolean): React.ReactElement<any> | undefined => {
  if (Array.isArray(node)) {
    for (const child of node) {
      const found = find(child, fits);
      if (found) return found;
    }
    return undefined;
  }
  const item = node as React.ReactElement<any> | undefined;
  return item?.props ? (fits(item) ? item : find(item.props.children, fits)) : undefined;
};
const button = (node: unknown, label: string) =>
  find(node, (item) => item.type === 'button' && item.props.children === label)!;
const choose = (node: unknown, value: string) =>
  find(node, (item) => item.type === 'select')!.props.onChange({ target: { value } });

it('keeps the permissions seen when Change access opened through a grant refresh', () => {
  let item: ProjectCredential = { id: 'connector_one', kind: 'connector', permissions: ['read', 'write', 'manage'] };
  const render = () => {
    editor.index = 0;
    return CredentialAccessEditor({ item });
  };
  const original = item.permissions;
  button(render(), 'Change access').props.onClick();
  choose(render(), 'write');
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

  button(form, 'Cancel').props.onClick();
  button(render(), 'Change access').props.onClick();
  choose(render(), 'write');
  render().props.onSubmit({ preventDefault: vi.fn() });
  expect(editor.run).toHaveBeenLastCalledWith(expect.objectContaining({ expected: ['read'] }));
});
