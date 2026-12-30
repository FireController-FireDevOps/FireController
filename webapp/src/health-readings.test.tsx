import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter } from 'react-router';
import { expect, it } from 'vitest';
import { ApiError } from './api';
import { PhoneAlertsPanel } from './phone-alerts';
import WorkerUsage from './worker-usage';
import { WorkspaceContext, type Session } from './workspace';

function render(panel: 'phone-alerts' | 'computers', items: unknown[], error?: ApiError) {
  const client = new QueryClient({ defaultOptions: { queries: { refetchOnMount: false } } });
  const session = { nonce: 'test', instanceId: 'one', project: { id: 'p' } } as Session;
  const key = ['fc', session.nonce, session.instanceId, session.project.id];
  const queryKey = [...key, panel];
  const workspace = { session, key, home: '/projects/p', ready: true, selectWorker: () => {}, fail: () => {} };
  try {
    client.setQueryData(queryKey, { items });
    if (error) client.getQueryCache().find({ queryKey })!.setState({ status: 'error', error });
    return renderToStaticMarkup(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <WorkspaceContext.Provider value={workspace}>
            {panel === 'phone-alerts' ? <PhoneAlertsPanel /> : <WorkerUsage />}
          </WorkspaceContext.Provider>
        </QueryClientProvider>
      </MemoryRouter>,
    );
  } finally {
    client.clear();
  }
}

const alerts = [{ id: 1, title: 'Cached alert', body: 'Example', sent_at: '2026-12-24T01:00:00Z' }];

it.each([new ApiError('forbidden', '', 403), new ApiError('instance_mismatch', '', 409)])(
  'hides cached phone alerts on terminal $code',
  (error) => {
    const page = render('phone-alerts', alerts, error);
    expect(page).toContain('role="alert"');
    expect(page).not.toContain('Cached alert');
    expect(page).not.toContain('last known list');
  },
);

it('retains the phone list and warning for a temporary failure', () => {
  const page = render('phone-alerts', alerts, new ApiError('timeout', '', 503));
  expect(page).toContain('Cached alert');
  expect(page).toContain('last known list');
});

it('removes expired Claude-only computers and shows the empty state after the last reset', () => {
  const now = Math.floor(Date.now() / 1000);
  const expired = {
    host: 'expired-host',
    claude: { sampled: now - 60, windows: [{ minutes: 300, left: 4, reset: now }] },
    claude_expected: { weekly: now - 1, extra: [now] },
  };
  const empty = render('computers', [expired]);
  expect(empty).not.toContain(expired.host);
  expect(empty).toContain('No usage readings yet.');
  const mixed = render('computers', [
    expired,
    { host: 'expected-host', claude_expected: { extra: [now + 600] } },
    { host: 'measured-host', claude: { sampled: now, windows: [{ minutes: 300, left: 5, reset: now + 600 }] } },
    { host: 'codex-host', codex: { sampled: now, windows: [] } },
  ]);
  expect(mixed).not.toContain(expired.host);
  for (const text of ['expected-host', 'Extra reset', 'measured-host', '5% left', 'codex-host', 'Credits'])
    expect(mixed).toContain(text);
});
