import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it } from 'vitest';
import { ComputerCard } from './computers';
import { conforms } from './shape';
import type { Computer } from './generated/api-types';

const computer: Computer = {
  host: 'desk',
  name: 'WSL on DESK',
  state: 'tight',
  since: '2026-12-24T01:00:00Z',
  seen_at: '2026-12-24T01:05:00Z',
  steps_on: false,
  reading: {
    name: 'WSL on DESK',
    memory_total_mb: 10240,
    memory_free_mb: 900,
    stall_percent: 12.4,
    disk_total_mb: 1048576,
    disk_free_mb: 524288,
    users: [
      { program: 'java', memory_mb: 3072, chat_kind: 'claude', chat_id: 'chat-1' },
      { program: 'postgres', memory_mb: 300 },
    ],
    groups: [{ name: 'chats.service', memory_mb: 3072, limit_mb: 4096, stall_percent: 20, limit_hits: 3 }],
  },
  events: [
    { at: '2026-12-24T01:00:00Z', state: 'tight', saw: 'WSL on DESK is getting tight.', did: 'Nothing was done.' },
    { at: '2026-12-23T01:00:00Z', state: 'ok', saw: 'It recovered.', did: 'New workers can start.' },
  ],
};
const html = (change: Partial<Computer> = {}) =>
  renderToStaticMarkup(<ComputerCard computer={{ ...computer, ...change }} />);

describe('computers', () => {
  it('accepts a reading with a decimal stall', () => {
    expect(conforms({ project_id: 'project', items: [computer] }, 'Computers')).toBe(true);
  });

  it('shows the reading, its memory group and what was done', () => {
    const page = html();
    for (const text of [
      'Tight',
      'It lets workers start and chats carry on.',
      '<strong>91%</strong><span>Memory used</span><span>900 MB free</span>',
      '<strong>12%</strong><span>Stalled, waiting for memory</span>',
      '<strong>50%</strong><span>Disk used</span><span>512 GB free</span>',
      'chats.service',
      '3.0 of 4.0 GB',
      'Stalled 20%',
      'cached files',
      'Held back 3 times since the last reading',
      'java</span><span>3.0 GB</span>',
      'In a Claude chat',
      'title="Chat chat-1"',
      'postgres</span><span>300 MB</span>',
      'Nothing was done.',
    ])
      expect(page).toContain(text);
    expect(page.indexOf('What happened')).toBeLessThan(page.indexOf('It recovered.'));
  });

  it('keeps group names, units, stalls and limit hits visible without showing zero stalls', () => {
    const group = { memory_mb: 8400, limit_mb: 9011, stall_percent: 0, limit_hits: 0 };
    const groups = [
      { ...group, name: 'app.slice' },
      { ...group, name: 'codex-wsl-sharing.service', memory_mb: 600, limit_mb: 3072 },
      { ...group, name: 'claude-rc.service', memory_mb: 5100, limit_mb: 4096, stall_percent: 0.2, limit_hits: 1 },
    ];
    const page = html({ reading: { ...computer.reading, groups } });
    expect(page).toContain('title="app.slice">All apps');
    expect(page).toContain('8.2 of 8.8 GB');
    expect(page).toContain('title="codex-wsl-sharing.service">Codex chats');
    expect(page).toContain('600 MB of 3.0 GB');
    expect(page).toContain('title="claude-rc.service">Claude chats');
    expect(page).toContain('5.0 of 4.0 GB');
    expect(page).toContain('Stalled &lt;1%');
    expect(page).not.toContain('Stalled 0%');
    expect(page).toContain('Held back once since the last reading');
    expect(page.indexOf('Memory limits')).toBeLessThan(page.indexOf('Using the most'));
  });

  it('says when steps are on, a computer is quiet, or stall is not measured', () => {
    const { stall_percent: _, ...reading } = computer.reading;
    const acts = html({ steps_on: true, reading: { ...reading, groups: [] } });
    expect(acts).toContain('holds new workers and asks chats to slow down');
    expect(acts).not.toContain('Stalled');
    const quiet = html({ state: 'quiet' });
    expect(quiet).toContain('Gone quiet since');
    expect(quiet).toContain('These are from its last reading.');
    expect(quiet).not.toContain('Using the most');
  });

  it('says what is wrong only while something is', () => {
    expect(html()).toContain('<strong>WSL on DESK is getting tight.</strong>');
    expect(html({ state: 'ok' })).not.toContain('<strong>WSL on DESK is getting tight.</strong>');
  });
});

it('shows both Codex windows, credits and the actual hold', () => {
  const now = Math.floor(Date.now() / 1000);
  const codex = {
    sampled: now - 60,
    windows: [
      { minutes: 10080, left: 62 },
      { minutes: 300, left: 0, reset: now + 3600 },
    ],
    balance: '12.5',
    has_credits: true,
    unlimited: false,
    reached: true,
    held: true,
    expected: now + 3600,
  };
  const current = { codex, hold_until: now + 240, waiting_workers: ['w'] };
  expect(conforms({ ...computer, ...current }, 'Computer')).toBe(true);
  const text = html(current);
  for (const part of ['5-hour', '0% left', 'Weekly', '62% left', '12.5', 'Out of usage', 'Resets'])
    expect(text).toContain(part);
  expect(text.indexOf('0% left')).toBeLessThan(text.indexOf('Resets'));
  expect(text.indexOf('Resets')).toBeLessThan(text.indexOf('62% left'));
  expect(text.indexOf('62% left')).toBeLessThan(text.indexOf('Credits'));
  expect(text).toContain(new Date((now + 3600) * 1000).toLocaleString());
  expect(html({ ...current, hold_until: now - 10 })).not.toContain('Out of usage');
  expect(html({ codex: { ...codex, held: false } })).toContain('Wakes use credits');
});

it('keeps the age of the last Claude reply and drops each expired limit without holding work', () => {
  const now = Math.floor(Date.now() / 1000);
  const claude = {
    sampled: now - 7200,
    windows: [
      { minutes: 300, left: 76.5, reset: now + 100 },
      { minutes: 10080, left: 0, reset: now + 3000 },
    ],
  };
  expect(conforms({ ...computer, claude }, 'Computer')).toBe(true);
  const active = html({ claude });
  for (const part of ['Claude usage', 'Last reading', '2h 0m ago', '76.5% left', '0% left', 'Weekly', '5-hour'])
    expect(active).toContain(part);
  expect(active).not.toContain('Out of usage');
  expect(active).not.toContain('Credits');
  expect(active.indexOf('0% left')).toBeLessThan(active.indexOf('76.5% left'));
  claude.windows[0]!.reset = now - 1;
  expect(html({ claude })).not.toContain('76.5% left');
  expect(html({ claude })).toContain('Weekly');
  claude.windows[1]!.reset = now;
  expect(html({ claude })).not.toContain('Claude usage');
});
