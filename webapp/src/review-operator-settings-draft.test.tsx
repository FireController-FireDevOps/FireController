import { expect, it, vi } from 'vitest';
import { ApiError, type SettingDetail } from './api';
import { SettingControls } from './review-operator-settings';

const editor = vi.hoisted(() => ({
  draft: undefined as unknown,
  run: vi.fn(),
  error: undefined as unknown,
  clearNotice: vi.fn(),
}));
vi.mock('react', async (load) => ({
  ...(await load<typeof import('react')>()),
  // Carry the draft across reads of the same setting.
  useState: (initial: unknown) =>
    initial === undefined
      ? [editor.draft, (next: unknown) => (editor.draft = typeof next === 'function' ? next(editor.draft) : next)]
      : [initial, vi.fn()],
}));
vi.mock('@tanstack/react-query', () => ({ useQueryClient: () => ({}) }));
vi.mock('./workspace', () => ({
  useWorkspace: () => ({
    session: { api: { browserCapabilities: { allow_writes: true, can_edit_presentation: true } } },
    key: [],
  }),
}));
vi.mock('./review-scheduling', () => ({ useReviewScheduling: () => ({}) }));
vi.mock('./browser-actions', () => ({
  useBrowserAction: () => editor,
  ActionNotice: () => null,
  useRefreshOnConflict: (action: typeof editor, refresh: () => void) => {
    if (action.error instanceof ApiError && action.error.status === 409) refresh();
  },
}));

it.each(['text', 'integer', 'enum'] as const)(
  'keeps the first %s edit revision until a conflict is reloaded',
  async (type) => {
    editor.draft = undefined;
    editor.error = undefined;
    editor.run.mockClear();
    const reload = vi.fn<() => Promise<SettingDetail | undefined>>();
    const render = (revision: number) => {
      const value = String(revision);
      const detail: SettingDetail = {
        descriptor: {
          key: 'settings.example',
          type,
          description: 'Example',
          default: '1',
          values: ['1', '2', '3', '4'],
          minimum: 1,
          maximum: 4,
          scopes: ['project'],
        },
        project: { revision, value },
        value,
        scope: 'project',
        vetoed: false,
        instance: { revision: 0 },
      };
      reload.mockResolvedValue(detail);
      const controls = SettingControls({ detail, title: 'Example', open: true, reload });
      const body = controls.props.children[1].props.children;
      const field = body[2].props.children[0];
      const buttons = body[3].props.children;
      const input = type === 'integer' ? field : field.props.children[1];
      return {
        change: (next: string) => input.props.onChange(type === 'integer' ? next : { target: { value: next } }),
        save: buttons[0].props.onClick,
        reset: buttons[1].props.onClick,
        value: input.props.value,
      };
    };
    render(1).change('3');
    render(2).change('4');
    render(2).save();
    expect(editor.run).toHaveBeenLastCalledWith({ worker: '', value: '4', revision: 1 });
    render(2).reset();
    expect(editor.run).toHaveBeenLastCalledWith({ worker: '', value: null, revision: 1 });

    editor.error = new ApiError('setting_revision_conflict', 'Changed', 409);
    render(2);
    await Promise.resolve();
    expect(reload).toHaveBeenCalledOnce();
    editor.error = undefined;
    expect(render(2).value).toBe('4');
    render(2).change('3');
    render(2).save();
    expect(editor.run).toHaveBeenLastCalledWith({ worker: '', value: '3', revision: 2 });
  },
);
