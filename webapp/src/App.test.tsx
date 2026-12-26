import { describe, expect, it, vi } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { ApiError } from './api';
import { forwardTerminalHealthFailure, readJobPanel, restoredWorker, withBrowserSessionCleanupGuard } from './App';
import { browserUpdateSafe } from './browser-update';
import { CapturedComparisonRefusal, CapturedComparisonResult } from './review-workspace';

describe('job panel session ownership', () => {
  it('forwards only terminal errors from a current read', async () => {
    const scope = new AbortController().signal;
    const fail = vi.fn();
    const local = new ApiError('not_found', 'missing panel', 404);
    const denied = new ApiError('forbidden', 'access ended', 403);
    const read = vi.fn(async (_signal: AbortSignal) => {
      throw local;
    });
    await expect(readJobPanel(scope, read, fail)).rejects.toBe(local);
    expect(read).toHaveBeenCalledExactlyOnceWith(scope);
    expect(fail).not.toHaveBeenCalled();
    await expect(
      readJobPanel(
        scope,
        async () => {
          throw denied;
        },
        fail,
      ),
    ).rejects.toBe(denied);
    expect(fail).toHaveBeenCalledExactlyOnceWith(denied);
  });

  it.each(['request', 'project'] as const)(
    'keeps a terminal failure local when the %s no longer owns the read',
    async (owner) => {
      const request = new AbortController();
      const project = new AbortController();
      const signal = AbortSignal.any([request.signal, project.signal]);
      const denied = new ApiError('forbidden', 'access ended', 403);
      const fail = vi.fn();
      await expect(
        readJobPanel(
          signal,
          async () => {
            (owner === 'request' ? request : project).abort();
            throw denied;
          },
          fail,
        ),
      ).rejects.toBe(denied);
      expect(fail).not.toHaveBeenCalled();
    },
  );
});

describe('captured comparison refusal presentation', () => {
  it('explains the repository binding refusal without suggesting a refresh', () => {
    const html = renderToStaticMarkup(<CapturedComparisonRefusal code="review_held" />);
    expect(html).toContain('role="alert"');
    expect(html).toContain('project repository no longer matches this captured comparison');
    expect(html).toContain('administrator to verify the repository binding');
    expect(html).not.toMatch(/refresh|sufficient|merge.ready|PRIVATE_|<script>/iu);
  });
  it('explains a retained-history capacity refusal without suggesting a refresh', () => {
    const html = renderToStaticMarkup(<CapturedComparisonRefusal code="review_capacity" />);
    expect(html).toContain('role="alert"');
    expect(html).toContain('supported review-history capacity');
    expect(html).toContain('operator to address the retained history limit');
    expect(html).not.toMatch(/refresh|sufficient|merge.ready|PRIVATE_|<script>/iu);
  });
});

const assessmentContext = vi.hoisted(() => ({ data: {} as Record<string, unknown> }));
vi.mock('@tanstack/react-query', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useQuery: () => ({ data: assessmentContext.data, isPending: false }),
}));
vi.mock('./workspace', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useWorkspace: () => ({ session: {}, key: ['test'] }),
  ReadState: ({ children }: { children: React.ReactNode }) => <>{children}</>,
}));
describe('carried captured assessment presentation', () => {
  it.each([false, true])('shows carried holds and configured round completion %s', (complete) => {
    assessmentContext.data = {
      state: 'held',
      source_obligations_pending: 2,
      incoming_routes_pending: 1,
      policy_revision: 1,
      anchor: { pull_number: 7, observed_at: '2026-01-01T00:00:00Z' },
      evaluated_at: '2026-01-01T00:01:00Z',
      channels: [
        { channel: 'hosted', covered: true, pending: false, rounds_configured: true, rounds_complete: complete },
      ],
    };
    const html = renderToStaticMarkup(<CapturedComparisonResult evidenceId="test" />);
    expect(html).toContain('2 carried source obligation(s) remain pending.');
    expect(html).toContain('1 incoming routed finding obligation(s) remain pending.');
    expect(html).toContain(`<dt>Review rounds</dt><dd>${complete ? 'Finished' : 'More required'}</dd>`);
  });
  it('preserves unconfigured status alongside carried obligations', () => {
    assessmentContext.data = {
      state: 'unconfigured',
      source_obligations_pending: 1,
      policy_revision: 0,
      anchor: { pull_number: 7, observed_at: '2026-01-01T00:00:00Z' },
      evaluated_at: '2026-01-01T00:01:00Z',
      channels: [],
    };
    const html = renderToStaticMarkup(<CapturedComparisonResult evidenceId="test" />);
    expect(html).toContain('Project review requirements are unconfigured.');
    expect(html).toContain('1 carried source obligation(s) remain pending.');
    expect(html).not.toContain('<dt>Review rounds</dt>');
  });
});

describe('saved inbox worker restoration', () => {
  it('uses the exact worker detail and preserves a retired historical selection', async () => {
    const retired = { id: 'worker_one', project_id: 'project_one', name: 'Archive', retired: true };
    const worker = vi.fn().mockResolvedValue(retired);
    const signal = new AbortController().signal;
    await expect(restoredWorker({ worker }, retired.id, signal)).resolves.toEqual(retired);
    expect(worker).toHaveBeenCalledExactlyOnceWith(retired.id, signal);
  });

  it('clears only a missing worker and preserves other failures', async () => {
    const worker = vi
      .fn()
      .mockRejectedValueOnce(new ApiError('not_found', 'Missing', 404))
      .mockRejectedValueOnce(new ApiError('forbidden', 'Forbidden', 403))
      .mockRejectedValueOnce(new ApiError('invalid_response', 'Invalid'));
    const signal = new AbortController().signal;
    await expect(restoredWorker({ worker }, 'worker_one', signal)).resolves.toBeNull();
    await expect(restoredWorker({ worker }, 'worker_one', signal)).rejects.toMatchObject({ code: 'forbidden' });
    await expect(restoredWorker({ worker }, 'worker_one', signal)).rejects.toMatchObject({ code: 'invalid_response' });
  });
});

it.each([false, true])(
  'keeps reload parked until document-owned session cleanup settles (failure=%s)',
  async (fails) => {
    const root = { visibilityState: 'visible', querySelector: () => null, activeElement: null } as unknown as Document;
    const target = new EventTarget();
    const safety = vi.fn();
    target.addEventListener('firecontroller:browser-update-safety', safety);
    vi.stubGlobal('window', target);
    let finish!: () => void;
    let fail!: (reason: Error) => void;
    const logout = new Promise<void>((resolve, reject) => {
      finish = resolve;
      fail = reject;
    });
    try {
      expect(browserUpdateSafe(root)).toBe(true);
      const settled = withBrowserSessionCleanupGuard(async () => {
        expect(browserUpdateSafe(root)).toBe(false);
        await logout;
      });
      expect(browserUpdateSafe(root)).toBe(false);
      expect(safety).not.toHaveBeenCalled();
      if (fails) {
        const failure = new Error('inert sign-out failure');
        const rejected = expect(settled).rejects.toBe(failure);
        fail(failure);
        await rejected;
      } else {
        finish();
        await settled;
      }
      expect(browserUpdateSafe(root)).toBe(true);
      expect(safety).toHaveBeenCalledOnce();
    } finally {
      vi.unstubAllGlobals();
    }
  },
);

it('keeps reload parked when canceled-switch and connection-clear cleanup overlap', async () => {
  const root = { visibilityState: 'visible', querySelector: () => null, activeElement: null } as unknown as Document;
  const target = new EventTarget();
  const observedSafety: boolean[] = [];
  target.addEventListener('firecontroller:browser-update-safety', () => {
    observedSafety.push(browserUpdateSafe(root));
  });
  vi.stubGlobal('window', target);
  let finishSwitch!: () => void;
  let finishClear!: () => void;
  const switchCleanup = new Promise<void>((resolve) => {
    finishSwitch = resolve;
  });
  const clearCleanup = new Promise<void>((resolve) => {
    finishClear = resolve;
  });
  const canceledSwitch = withBrowserSessionCleanupGuard(() => switchCleanup);
  const clearedConnection = withBrowserSessionCleanupGuard(() => clearCleanup);
  try {
    expect(browserUpdateSafe(root)).toBe(false);
    finishSwitch();
    await canceledSwitch;
    expect(browserUpdateSafe(root)).toBe(false);
    expect(observedSafety).toEqual([false]);

    finishClear();
    await clearedConnection;
    expect(browserUpdateSafe(root)).toBe(true);
    expect(observedSafety).toEqual([false, true]);
  } finally {
    finishSwitch();
    finishClear();
    await Promise.all([canceledSwitch, clearedConnection]);
    vi.unstubAllGlobals();
  }
});

describe('health poll session ownership', () => {
  it('forwards an authoritative terminal failure only to the active owner', () => {
    const fail = vi.fn();
    const session = new AbortController();
    const temporary = new ApiError('store_unavailable', 'Synthetic temporary health failure', 503);
    const ended = new ApiError('unauthorized', 'Synthetic ended session', 401);
    forwardTerminalHealthFailure(undefined, session.signal, fail);
    forwardTerminalHealthFailure(temporary, session.signal, fail);
    expect(fail).not.toHaveBeenCalled();
    forwardTerminalHealthFailure(ended, session.signal, fail);
    expect(fail).toHaveBeenCalledExactlyOnceWith(ended);
    session.abort();
    forwardTerminalHealthFailure(ended, session.signal, fail);
    expect(fail).toHaveBeenCalledTimes(1);
  });
});
