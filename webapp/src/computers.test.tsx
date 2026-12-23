import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it } from 'vitest';
import { ComputerList } from './computers';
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
  renderToStaticMarkup(<ComputerList computers={{ project_id: 'project', items: [{ ...computer, ...change }] }} />);

describe('computers', () => {
  it('accepts a reading with a decimal stall', () => {
    expect(conforms({ project_id: 'project', items: [computer] }, 'Computers')).toBe(true);
  });

  it('shows the reading, its memory group and what was done', () => {
    const page = html();
    for (const text of [
      'Tight',
      'Report only',
      '900 MB of 10.0 GB memory free',
      'Stalled 12%',
      '512 GB of 1024 GB disk free',
      'chats.service uses 3.0 GB of its 4.0 GB limit',
      'Held back 3 times since the last reading',
      'java 3.0 GB in a Claude chat',
      'title="Chat chat-1"',
      'postgres 300 MB',
      'Nothing was done.',
    ])
      expect(page).toContain(text);
    expect(page.indexOf('Earlier')).toBeLessThan(page.indexOf('It recovered.'));
  });

  it('says when steps are on, a computer is quiet, or stall is not measured', () => {
    const { stall_percent: _, ...reading } = computer.reading;
    const page = html({ state: 'quiet', steps_on: true, reading: { ...reading, groups: [] }, events: [] });
    expect(page).toContain('Gone quiet since');
    expect(page).toContain('Acts when tight');
    expect(page).not.toContain('Stalled');
  });
});
