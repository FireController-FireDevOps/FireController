import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router';
import { WorkerChooser } from './worker-list';
import { WorkspaceContext, type Session } from './workspace';
import { renderToStaticMarkup } from 'react-dom/server';
import { expect, it } from 'vitest';
import type { Computer } from './generated/api-types';
import { ClaudeReading, CodexReading } from './codex-usage';

it('can show an expected Claude reset after the measured window expires without guessing usage', () => {
  const now = Math.floor(Date.now() / 1000);
  const computer = { claude_expected: { weekly: now + 86400, extra: [now - 10, now + 100] } } as Computer;
  const page = renderToStaticMarkup(<ClaudeReading computer={computer} />);
  expect(page).toContain('Claude');
  expect(page).not.toContain('% left');
  expect(page.match(/Expected/g)).toHaveLength(2);
  expect(page.indexOf('Extra reset')).toBeLessThan(page.indexOf('Weekly reset'));
  expect(renderToStaticMarkup(<ClaudeReading computer={{ ...computer, claude_expected: { weekly: now } }} />)).toBe('');
});

it('keeps measured Codex availability and age separate from expected extras', () => {
  const now = Math.floor(Date.now() / 1000);
  const computer = {
    codex: { sampled: now - 3600, windows: [{ left: 9, minutes: 10080, reset: now + 7200 }], held: true },
    codex_expected: { extra: [now + 120] },
  } as Computer;
  const page = renderToStaticMarkup(<CodexReading computer={computer} />);
  for (const part of ['Last reading', '9% left', 'Resets', 'Extra reset', 'Expected']) expect(page).toContain(part);
  expect(page).not.toContain('Out of usage');
});

it('offers usage only in the signed-in Workers list and keeps the sidebar unchanged', () => {
  function render(visitor: boolean, selected?: string) {
    const client = new QueryClient();
    const key = ['fc', 'test'];
    const session = { visitor: visitor ? {} : undefined } as Session;
    client.setQueryData([...key, 'worker-inboxes'], {
      items: [{ worker_id: 'worker_one', name: 'Helper', roles: [] }],
    });
    try {
      return renderToStaticMarkup(
        <MemoryRouter>
          <QueryClientProvider client={client}>
            <WorkspaceContext.Provider
              value={{ session, key, home: '/projects/one', ready: true, selectWorker: () => {}, fail: () => {} }}
            >
              <WorkerChooser selected={selected} />
            </WorkspaceContext.Provider>
          </QueryClientProvider>
        </MemoryRouter>,
      );
    } finally {
      client.clear();
    }
  }
  expect(render(false)).toContain('<summary>Usage</summary>');
  expect(render(true)).not.toContain('<summary>Usage</summary>');
  expect(render(false, 'worker_one')).not.toContain('<summary>Usage</summary>');
});
