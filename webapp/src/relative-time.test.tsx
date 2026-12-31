import { readFileSync, readdirSync } from 'node:fs';
import { describe, expect, it, vi } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { RelativeTime, UpcomingTime, exactTime, relativeAge, relativeMoment, subscribeMinute } from './relative-time';
const now = Date.parse('2026-10-19T08:00:00Z');
describe('relative review ages', () => {
  it('uses a valid HTML instant for retained spellings and no time element for invalid dates', () => {
    expect(renderToStaticMarkup(<RelativeTime value="2026-11-02T01:00:00+24:00" />)).toContain(
      'dateTime="2026-11-01T01:00:00Z"',
    );
    expect(renderToStaticMarkup(<RelativeTime value="not a timestamp" />)).toBe('<span>Date unknown</span>');
  });
  it('keeps a positive local year and valid offset when UTC is year zero', () => {
    expect(renderToStaticMarkup(<RelativeTime value="0001-01-01T00:00:00+01:00" label="Decided" />)).toContain(
      '<time dateTime="0001-01-01T00:00:00+01:00" title="Decided: ',
    );
    expect(renderToStaticMarkup(<RelativeTime value="0001-01-01T0:00:00,123456+01:00" />)).toContain(
      'dateTime="0001-01-01T00:00:00.123+01:00"',
    );
    expect(renderToStaticMarkup(<RelativeTime value="0001-01-01T00:00:00+24:00" label="Decided" />)).toMatch(
      /^<span title="Decided: [^"]+">[^<]+<\/span>$/u,
    );
  });
  it('says how long until a coming time, with the exact time on hover', () => {
    expect(relativeMoment(Date.parse('2026-10-19T08:15:30Z'), now)).toBe('in 16m');
    expect(relativeMoment(Date.parse('2026-10-19T09:20:00Z'), now)).toBe('in 1h 20m');
    expect(relativeMoment(Date.parse('2026-10-19T07:57:00Z'), now)).toBe('3m ago');
    const value = '2099-01-01T00:00:00Z';
    expect(renderToStaticMarkup(<UpcomingTime value={value} />)).toMatch(
      /^<time dateTime="2099-01-01T00:00:00Z" title="[^"]+">in \d+d \d+h<\/time>$/u,
    );
    expect(exactTime(Date.parse(value))).toBe(new Date(value).toLocaleString());
  });
  it('normalizes a supported upcoming timestamp without changing its label or invalid fallback', () => {
    const value = '2026-12-20T00:00:00.123456789Z';
    const normalized = '2026-12-20T00:00:00.123Z';
    const clock = vi.spyOn(Date, 'now').mockReturnValue(now);
    try {
      const html = renderToStaticMarkup(<UpcomingTime value={value} />);
      expect(html).toContain(`dateTime="${normalized}"`);
      expect(html).toBe(renderToStaticMarkup(<UpcomingTime value={normalized} />));
    } finally {
      clock.mockRestore();
    }
    expect(renderToStaticMarkup(<UpcomingTime value="not a timestamp" />)).toBe('<span>Date unknown</span>');
    expect(renderToStaticMarkup(<UpcomingTime value="0001-01-01T00:00:00+24:00" />)).toMatch(
      /^<span title="[^"]+">[^<]+<\/span>$/u,
    );
  });
  it('distinguishes unknown, future, recent and older dates', () => {
    expect(relativeAge('', now)).toBe('Date unknown');
    expect(relativeAge('2026-10-19T08:01:00Z', now)).toBe('Future date');
    expect(relativeAge('2026-10-19T08:00:00.001Z', now)).toBe('just now');
    expect(relativeAge('2026-10-19T08:00:59Z', now)).toBe('just now');
    expect(relativeAge('2026-10-19T07:59:40Z', now)).toBe('just now');
    expect(relativeAge('2026-10-19T07:57:00Z', now)).toBe('3m ago');
    expect(relativeAge('2026-10-19T06:30:00Z', now)).toBe('1h 30m ago');
    expect(relativeAge('2026-10-17T07:00:00Z', now)).toBe('2d 1h ago');
  });
});

// Behaviour B05: pages show ages through this module. A new place that writes a
// date or clock time itself fails here; show an age and put the exact time in `title`.
it('keeps every other page from writing its own clock times', () => {
  const folder = new URL('./', import.meta.url);
  const writes = /toLocale(?:Date|Time)String|DateTimeFormat|new Date\([^)]*\)\.to(?:Locale|UTC)?String/gu;
  const found = readdirSync(folder)
    .filter((name) => /\.tsx?$/u.test(name) && !/\.test/u.test(name) && name !== 'relative-time.tsx')
    .flatMap(
      (name) =>
        readFileSync(new URL(name, folder), 'utf8')
          .match(writes)
          ?.map(() => name) ?? [],
    );
  // This intermediate slice retains the #269 clock writers and adds the intended
  // calendar headings and public review hover/spoken label. Pin this exact inventory until
  // the remaining clock-formatting source modules compose. The full canonical
  // six-entry inventory remains in #45.
  expect(found.sort()).toEqual([
    'App.tsx', // two inherited clock writers
    'App.tsx',
    'changes-page.tsx', // day headings, no clock time
    'changes-page.tsx', // the day an undated change happened by, no clock time
    'coordination.tsx',
    'hosted-attempt-diagnostic.tsx',
    'oauth.tsx', // hover text only, checked below
    'project-landing.tsx', // the day a week on the chart starts, no clock time
    'project-landing.tsx', // the month of the first merge
    'project-map.tsx',
    'project-roles.tsx',
    'public-reviews.tsx', // hover text and its spoken label
    'public-site.tsx',
    'worker-delivery-console.tsx',
    'worker-management.tsx',
  ]);
  const oauth = readFileSync(new URL('oauth.tsx', folder), 'utf8');
  expect(oauth.match(/\bwhen\(/gu)).toHaveLength(1 + (oauth.match(/title=\{when\(/gu)?.length ?? 0));
});

it('shares one minute timer across a full page and stops when the page closes', () => {
  vi.useFakeTimers();
  const ticks = Array<number>(100).fill(0);
  const leave = ticks.map((_, i) => subscribeMinute(() => ticks[i]++));
  try {
    expect(vi.getTimerCount()).toBe(1);
    vi.advanceTimersByTime(60_000);
    expect(ticks.every((count) => count === 1)).toBe(true);
    leave[0]();
    vi.advanceTimersByTime(60_000);
    expect(ticks[0]).toBe(1);
    expect(ticks.slice(1).every((count) => count === 2)).toBe(true);
    for (const unsubscribe of leave) unsubscribe();
    expect(vi.getTimerCount()).toBe(0);
  } finally {
    for (const unsubscribe of leave) unsubscribe();
    vi.useRealTimers();
  }
});
