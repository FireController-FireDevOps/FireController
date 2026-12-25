import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter } from 'react-router';
import { afterEach, expect, it, vi } from 'vitest';
import type { HealthIssueList } from './api';
import { keyboardOpen, ProjectTabs, tabAt } from './project-tabs';
import { WorkspaceContext } from './workspace';

const home = '/projects/lantern';
const all = [
  'Delivery',
  'Review queue',
  'Jobs',
  'Inbox',
  'Workers',
  'Project',
  'What changed',
  'Search',
  'Health',
  'Settings',
];
const healthy = { visible: true, operators_configured: true, issues: [] } as unknown as HealthIssueList;
const unwell = {
  ...healthy,
  issues: [{ id: 'issue', kind: 'backup_offsite', severity: 'warning', state: 'open' }],
} as unknown as HealthIssueList;

function tabs(page: string, { phone = false, notices = false, health = healthy, questions = 0 } = {}) {
  vi.stubGlobal('window', {
    matchMedia: (query: string) => ({
      matches:
        (phone && query === '(max-width: 650px)') ||
        (notices && query === (phone ? '(min-width: 375px) and (max-width: 650px)' : '(min-width: 900px)')),
    }),
  });
  const client = new QueryClient();
  client.setQueryData(['k', 'my-questions'], { needs_answer_count: questions });
  const html = renderToStaticMarkup(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <WorkspaceContext.Provider value={{ session: { api: {} }, key: ['k'] } as never}>
          <ProjectTabs
            home={home}
            pathname={home + page}
            reviewsSelected={page.startsWith('/reviews')}
            health={health}
          />
        </WorkspaceContext.Provider>
      </QueryClientProvider>
    </MemoryRouter>,
  );
  const [bar, more = ''] = html.split('<details');
  const names = (part: string) =>
    [...part.matchAll(/<a [^>]*>.*?<span class="tab-label">(.*?)<\/span>/gu)].map((match) => match[1]);
  return { html, more, bar: names(bar), behind: names(more), summary: more.split('</summary>')[0] };
}
afterEach(() => vi.unstubAllGlobals());

it('keeps every tab one click away on a computer, at the address it always had', () => {
  const { html, bar } = tabs('');
  expect(bar).toEqual(all);
  expect(html).not.toContain('<details');
  expect([...html.matchAll(/href="([^"]*)"/gu)].map((match) => match[1])).toEqual(
    ['', '/reviews', '/jobs', '/inbox', '/workers', '/project', '/changes', '/search', '/health', '/settings'].map(
      (page) => home + page,
    ),
  );
});

it('keeps four tabs in the phone bar and the others behind More', () => {
  const { bar, behind, summary } = tabs('', { phone: true });
  expect(bar).toEqual(['Delivery', 'Review queue', 'Workers', 'Inbox']);
  expect([...bar, ...behind].sort()).toEqual([...all].sort());
  expect(summary).toContain('>More</span>');
  expect(summary).not.toContain('active');
});

it('opens Delivery and the review queue below the banner on a phone', () => {
  const { html } = tabs('', { phone: true });
  expect(html).toContain('href="/projects/lantern#delivery-title"');
  // The queue's jump rides on the tap, so a reload of this address keeps the reader's place.
  expect(html).toContain('href="/projects/lantern/reviews"');
});

it('says which tab is open, also when it is behind More', () => {
  expect(tabs('/workers/worker_one', { phone: true }).html).toMatch(
    /class="active" aria-current="location"[^>]*href="\/projects\/lantern\/workers"/u,
  );
  const jobs = tabs('/jobs', { phone: true });
  expect(jobs.summary).toContain('class="active" aria-current="true"');
  expect(jobs.summary).toContain('More: </span><span class="tab-label">Jobs</span>');
  for (const phone of [true, false])
    expect(tabs('/jobs', { phone }).html.match(/aria-current="page"/gu)).toHaveLength(1);
});

it('matches pages to tabs by whole names', () => {
  expect(tabAt(home, home, false)).toBe('delivery');
  expect(tabAt(home, home, true)).toBe('reviews');
  expect(tabAt(home, `${home}/project/entries/one`, false)).toBe('project');
  expect(tabAt(home, `${home}/notes`, false)).toBeUndefined();
  expect(tabAt(home, `${home}/jobsite`, false)).toBeUndefined();
  expect(tabAt(home, `${home}/delivery`, false)).toBeUndefined();
});

it('shows the Inbox number and an open Health issue without opening anything', () => {
  const { bar, html, summary } = tabs('', { phone: true, health: unwell, questions: 2 });
  expect(bar).toContain('Inbox');
  expect(html.split('<details')[0]).toContain('2 questions need your answer');
  expect(summary).toContain('1 instance health issue is open');
  expect(tabs('', { health: unwell }).html).toContain('1 instance health issue is open');
  expect(tabs('', { phone: true }).html).not.toContain('health-mark');
});

it('leaves the Health mark out where the header already shows the issue', () => {
  for (const phone of [true, false]) {
    const { html, bar, behind } = tabs('', { phone, notices: true, health: unwell });
    expect([...bar, ...behind]).toContain('Health');
    expect(html).not.toContain('health-mark');
  }
});

it('leaves Health out for people who may not see it', () => {
  const hidden = { ...unwell, visible: false };
  for (const phone of [true, false]) {
    const { html, bar, behind } = tabs('', { phone, health: hidden });
    expect([...bar, ...behind]).not.toContain('Health');
    expect(html).not.toContain('health-mark');
  }
});

it('makes room for the keyboard only while a field has the focus and the screen is much shorter', () => {
  const open = (field: boolean, height: number, scale = 1) => {
    vi.stubGlobal('window', { visualViewport: { height, scale } });
    vi.stubGlobal('document', {
      activeElement: { matches: () => field },
      documentElement: { clientHeight: 800 },
    });
    return keyboardOpen();
  };
  expect(open(true, 480)).toBe(true);
  // Search puts the focus in its field by itself, without a keyboard.
  expect(open(true, 800)).toBe(false);
  // A browser's own bars, a pinch zoom, and iOS 26 keeping the old height after the keyboard closes.
  expect(open(true, 700)).toBe(false);
  expect(open(true, 400, 2)).toBe(false);
  expect(open(false, 480)).toBe(false);
});
