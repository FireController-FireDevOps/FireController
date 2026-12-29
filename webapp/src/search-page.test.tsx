import { renderToStaticMarkup } from 'react-dom/server';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { Api, ApiError } from './api';
import { restartSearch, SearchPage } from './search-page';
import { highlightParts, searchTerms } from './search-words';
import type { SearchItem, SearchResults } from './types';
import { WorkspaceContext } from './workspace';

const fixture = vi.hoisted(() => ({
  draft: undefined as string | undefined,
  paging: undefined as { trail: string[]; index: number } | undefined,
  query: { data: undefined as unknown, error: null as unknown, isPending: false, isFetching: false, refetch: vi.fn() },
}));
vi.mock('@tanstack/react-query', async (load) => ({
  ...(await load<typeof import('@tanstack/react-query')>()),
  useQuery: () => fixture.query,
}));

// Simulate the controlled draft state in the actual SearchPage markup. The
// route remains the applied source during editing.
vi.mock('react', async (load) => {
  const react = await load<typeof import('react')>();
  return {
    ...react,
    useState: <T,>(initial: T) =>
      react.useState(
        fixture.draft !== undefined && typeof initial === 'string'
          ? (fixture.draft as T)
          : fixture.paging && typeof initial === 'object' && initial !== null && 'trail' in initial
            ? (fixture.paging as T)
            : initial,
      ),
  };
});

const at = '2026-12-20T00:00:00Z';
const runID = `review_run_${'a'.repeat(32)}`;
const job: SearchItem = {
  kind: 'job',
  id: 'job_one',
  title: 'Speed up <b>backups</b>',
  snippet: 'The backup took an hour',
  field: 'earlier_progress',
  status: 'completed',
  at,
};
const finding: SearchItem = {
  kind: 'finding',
  id: runID,
  finding: 2,
  source_finding_id: 'original-first',
  title: 'Backup lock is never released',
  snippet: 'Deferred as unlikely',
  field: 'decision',
  status: 'deferred',
  severity: 'high',
  pull_number: 203,
  channel: 'hosted',
  at,
};
const results = (value: Partial<SearchResults> = {}): SearchResults => ({
  project_id: 'project_one',
  query: 'backup',
  counts: { job: 31, note: 0, finding: 1 },
  items: [job, finding],
  has_more: false,
  ...value,
});
const page = (path: string) =>
  renderToStaticMarkup(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter initialEntries={[path]}>
        <WorkspaceContext.Provider
          value={
            {
              session: { project: { id: 'project_one' } },
              key: [],
              home: '/projects/project_one',
              fail: vi.fn(),
            } as never
          }
        >
          <SearchPage />
        </WorkspaceContext.Provider>
      </MemoryRouter>
    </QueryClientProvider>,
  );

describe('search page', () => {
  beforeEach(() => Object.assign(fixture.query, { data: results(), error: null, isPending: false, isFetching: false }));

  it('marks only unapplied search text as an unsafe read-only filter draft', () => {
    const path = '/projects/project_one/search?q=backup';
    const form = (html: string) => /<form[^>]*class="search-form"[^>]*>/.exec(html)?.[0];
    try {
      for (const [route, draft, dirty] of [
        ['/projects/project_one/search', '', false],
        [path, 'backup', false],
        [path, 'backup later', true],
        [path, '', true],
        [path, ' backup ', true],
      ] as const) {
        fixture.draft = draft;
        const html = page(route);
        expect(form(html)).toContain('data-browser-readonly-filter');
        expect(form(html)).toContain(`data-browser-dirty="${dirty}"`);
        expect(html).toContain(`value="${draft}"`);
      }
    } finally {
      fixture.draft = undefined;
    }
  });

  it('groups the best matches by kind, links each record and offers the rest', () => {
    const html = page('/projects/project_one/search?q=backup');
    expect(html).toContain('href="/projects/project_one/jobs/job_one"');
    expect(html).toContain(
      `href="/projects/project_one/reviews/runs/${runID}#finding-source-6f726967696e616c2d6669727374"`,
    );
    expect(html).toContain('href="/projects/project_one/reviews/pulls/203"');
    expect(html).toContain('Show all 31');
    expect(html).toContain('<mark>backups</mark>');
    expect(html).toContain('&lt;');
    expect(html).toContain('Major');
    expect(html).toContain('Earlier progress');
    expect(html).not.toContain('aria-label="Notes"');
    expect(html).not.toContain('class="pager"');
  });

  it('makes new finding links stable with safe source identity encoding', () => {
    const source_finding_id = 'manual: /#%🔒';
    fixture.query.data = results({ items: [job, { ...finding, source_finding_id }] });
    const html = page('/projects/project_one/search?q=backup');
    expect(html).toContain(
      `href="/projects/project_one/reviews/runs/${runID}#finding-source-6d616e75616c3a202f2325f09f9492"`,
    );
  });

  it('does not render retained data from another query or project', () => {
    fixture.query.data = results({ project_id: 'project_two' });
    expect(page('/projects/project_one/search?q=backup')).not.toContain('Backup lock is never released');
    fixture.query.data = results({ query: 'other words' });
    expect(page('/projects/project_one/search?q=backup')).not.toContain('Backup lock is never released');
  });

  it('pages one kind', () => {
    fixture.query.data = results({ kind: 'job', items: [job], has_more: true, cursor: 'next' });
    const html = page('/projects/project_one/search?q=backup&kind=job');
    expect(html).toContain('aria-label="Next matches"');
    expect(html).not.toContain('Show all');
    expect(html).not.toContain('aria-label="Findings"');
  });

  it('says when nothing matches, when older records are missing and when the words cannot be searched', () => {
    fixture.query.data = results({ counts: { job: 0, note: 0, finding: 0 }, items: [], indexing: true });
    expect(page('/projects/project_one/search?q=backup')).toContain('Nothing matches these words.');
    expect(page('/projects/project_one/search?q=backup')).toContain('still reading older records');
    expect(page('/projects/project_one/search?q=%22')).toContain('Search for 1 to 12 words.');
    expect(page('/projects/project_one/search')).not.toContain('Nothing matches');
  });

  it('explains terminal empty pages with positive indexed counts', () => {
    const message = 'No current matches on this page. The indexed count may include records that have changed.';
    const allPath = '/projects/project_one/search?q=backup';
    const kindPath = allPath + '&kind=job';
    fixture.query.data = results({ items: [], has_more: false });
    expect(page(allPath)).toContain(message);
    expect(page(allPath)).not.toContain('Nothing matches these words.');
    fixture.query.data = results({ kind: 'job', items: [], has_more: false });
    expect(page(kindPath)).toContain(message);
    expect(page(kindPath)).not.toContain('Nothing matches these words.');
  });

  it('keeps advancing empty pages pageable and distinct from terminal empty pages', () => {
    fixture.query.data = results({ kind: 'job', items: [], has_more: true, cursor: 'next' });
    const html = page('/projects/project_one/search?q=backup&kind=job');
    expect(html).not.toContain('No current matches on this page.');
    expect(html).not.toContain('Nothing matches these words.');
    expect(html).toContain('More available');
    const next = /<button[^>]*aria-label="Next matches"[^>]*>/.exec(html)?.[0];
    expect(next).toBeDefined();
    expect(next).not.toContain('disabled');
  });

  it('keeps zero-count and mixed current results distinct from terminal stale pages', () => {
    const allPath = '/projects/project_one/search?q=backup';
    fixture.query.data = results({ counts: { job: 0, note: 0, finding: 0 }, items: [] });
    expect(page(allPath)).toContain('Nothing matches these words.');
    expect(page(allPath)).not.toContain('No current matches on this page.');
    fixture.query.data = results({ kind: 'note', items: [] });
    expect(page(allPath + '&kind=note')).toContain('Nothing matches these words.');
    expect(page(allPath + '&kind=note')).not.toContain('No current matches on this page.');
    fixture.query.data = results({ items: [finding] });
    const mixed = page(allPath);
    expect(mixed).toContain('<mark>Backup</mark><span> lock is never released</span>');
    expect(mixed).not.toContain('No current matches on this page.');
    expect(mixed).not.toContain('Nothing matches these words.');
  });

  it('distinguishes too many UTF-8 bytes from an invalid word count', () => {
    fixture.query.data = results({ query: 'é'.repeat(100), items: [], counts: { job: 0, note: 0, finding: 0 } });
    const exact = page('/projects/project_one/search?q=' + encodeURIComponent('é'.repeat(100)));
    expect(exact).toContain('Nothing matches these words.');
    expect(exact).not.toContain('UTF-8 bytes');
    const over = page('/projects/project_one/search?q=' + encodeURIComponent('é'.repeat(101)));
    expect(over).toContain('Search text must be at most 200 UTF-8 bytes.');
    expect(over).not.toContain('Search for 1 to 12 words.');
    expect(over).not.toContain('Nothing matches these words.');
    const words = page('/projects/project_one/search?q=' + encodeURIComponent('a b c d e f g h i j k l m'));
    expect(words).toContain('Search for 1 to 12 words.');
    expect(words).not.toContain('UTF-8 bytes');
  });

  it('offers the previous cursor when a later search page cannot be loaded', () => {
    const path = '/projects/project_one/search?q=backup&kind=job';
    const button = (html: string, name: string) => new RegExp(`<button[^>]*aria-label="${name}"[^>]*>`).exec(html)?.[0];
    try {
      fixture.paging = { trail: ['', 'next'], index: 1 };
      fixture.query.error = new ApiError('search_unavailable', 'later', 503);
      const failed = page(path);
      expect(failed).toContain('>Retry</button>');
      expect(failed).toContain('Page 2');
      expect(failed).toContain('data-browser-window-unsafe="true"');
      expect(button(failed, 'Previous matches')).toBeDefined();
      expect(button(failed, 'Previous matches')).not.toContain('disabled');
      expect(button(failed, 'Next matches')).toContain('disabled');
      fixture.query.isFetching = true;
      const retrying = page(path);
      expect(button(retrying, 'Previous matches')).toContain('disabled');
      fixture.query.isFetching = false;
      fixture.query.error = new ApiError('unauthorized', 'expired', 401);
      const terminal = page(path);
      expect(terminal).not.toContain('Previous matches');
      expect(terminal).not.toContain('>Retry</button>');
      fixture.paging = { trail: [''], index: 0 };
      fixture.query.error = new ApiError('search_unavailable', 'later', 503);
      const first = page(path);
      expect(first).toContain('>Retry</button>');
      expect(first).not.toContain('Previous matches');
    } finally {
      fixture.paging = undefined;
    }
  });

  it('asks to restart an outdated rank cursor without retrying it', () => {
    fixture.query.error = new ApiError('search_cursor_changed', 'private upstream location', 409);
    const html = page('/projects/project_one/search?q=backup&kind=job');
    expect(html).toContain('Search results changed. Restart the search from the first page.');
    expect(html).toContain('Restart search');
    expect(html).not.toContain('>Retry</button>');
    expect(html).not.toContain('Previous matches');
    expect(html).not.toContain('private upstream location');
    const client = new QueryClient();
    const invalidate = vi.spyOn(client, 'invalidateQueries');
    const reset = vi.fn();
    restartSearch(client, ['scope'], 'backup', 'job', reset);
    expect(invalidate).toHaveBeenCalledWith({
      queryKey: ['scope', 'search', 'backup', 'job', ''],
      exact: true,
      refetchType: 'none',
    });
    expect(reset).toHaveBeenCalledTimes(1);
  });

  it('tells the reader to narrow a broad query instead of retrying', () => {
    fixture.query.error = new ApiError('search_too_broad', 'private upstream location', 400);
    const html = page('/projects/project_one/search?q=backup');
    expect(html).toContain('Too many matching documents. Narrow the query.');
    expect(html).not.toContain('>Retry</button>');
    expect(html).not.toContain('private upstream location');
  });

  it('offers a retry while search starts up', () => {
    fixture.query.error = new ApiError('search_unavailable', 'later', 503);
    const html = page('/projects/project_one/search?q=backup');
    expect(html).toContain('Search is starting up.');
    expect(html).toContain('>Retry</button>');
  });
});

describe('search words', () => {
  const marked = (text: string, query: string) =>
    highlightParts(text, query)
      .filter((part) => part.match)
      .map((part) => part.text);

  it('splits unquoted NEL and BOM with the same word tokenizer as Go', () => {
    expect(marked('backup release plan', 'backup\u0085plan')).toEqual(['backup', 'plan']);
    expect(searchTerms('backup\uFEFFplan')).toEqual([
      { words: ['backup'], phrase: false },
      { words: ['plan'], phrase: false },
    ]);
  });

  it('reads words, phrases and an unfinished quote', () => {
    expect(searchTerms('Deploy "backup lock" #203')).toEqual([
      { words: ['deploy'], phrase: false },
      { words: ['backup', 'lock'], phrase: true },
      { words: ['203'], phrase: false },
    ]);
    expect(searchTerms('"backup lo')).toEqual([
      { words: ['backup'], phrase: false },
      { words: ['lo'], phrase: false },
    ]);
  });

  it('treats punctuation and Unicode separators as independent unquoted words', () => {
    const expected = [
      { words: ['alpha'], phrase: false },
      { words: ['beta'], phrase: false },
    ];
    for (const query of [
      'alpha-beta',
      'alpha—beta',
      'alpha🚀beta',
      'alpha\u0085beta',
      'alpha\ufeffbeta',
      '"alpha-beta',
    ]) {
      expect(searchTerms(query)).toEqual(expected);
      expect(marked('Betamax then Alphabet', query)).toEqual(['Betamax', 'Alphabet']);
    }
    expect(searchTerms('"alpha-beta"')).toEqual([{ words: ['alpha', 'beta'], phrase: true }]);
    expect(marked('Betamax then Alphabet alpha beta', '"alpha-beta"')).toEqual(['alpha beta']);
    expect(marked('ΟΣΑ then café', 'CAFÉ—ος')).toEqual(['ΟΣΑ', 'café']);
    expect(marked('70 7 雪山 雪 étude e\u0301', '7-雪-e\u0301')).toEqual(['7', '雪', 'e\u0301']);
    expect(searchTerms(Array(13).fill('a').join('-'))).toHaveLength(13);
  });

  it('highlights unicode61 accent variants and sigma without altering source offsets', () => {
    expect(marked('caf\u00e9 closes', 'cafe')).toEqual(['caf\u00e9']);
    expect(marked('cafe closes', 'caf\u00e9')).toEqual(['cafe']);
    expect(marked('cafe\u0301 closes', 'cafe')).toEqual(['cafe\u0301']);
    expect(marked('Study e\u0301tude', '\u00e9tude')).toEqual(['e\u0301tude']);
    expect(marked('e \u00e9tude e\u0301', 'e\u0301')).toEqual(['e', 'e\u0301']);
    expect(marked('\u039f\u03a3\u0391', '\u039f\u03a3')).toEqual(['\u039f\u03a3\u0391']);
    expect(marked('\u039f\u03a3', '\u03bf\u03c2')).toEqual(['\u039f\u03a3']);
    expect(marked('\u1ed9', 'o')).toEqual([]);
    expect(marked('o\u0323\u0302', 'o')).toEqual(['o\u0323\u0302']);
    const text = 'Start caf\u00e9, \u039f\u03a3\u0391 and e\u0301tude.';
    expect(
      highlightParts(text, 'cafe \u039f\u03a3 etude')
        .map((part) => part.text)
        .join(''),
    ).toBe(text);
  });

  it('uses the unicode61 aliases for Greek letters, micro sign and Angstrom sign', () => {
    const pairs = [
      ['\u00b5', '\u03bc'],
      ['\u03d0', '\u03b2'],
      ['\u03d1', '\u03b8'],
      ['\u03d5', '\u03c6'],
      ['\u03d6', '\u03c0'],
      ['\u03f0', '\u03ba'],
      ['\u03f1', '\u03c1'],
      ['\u03f5', '\u03b5'],
      ['\u1fbe', '\u03b9'],
      ['\u212b', 'a'],
    ];
    for (const [source, folded] of pairs) {
      expect(searchTerms(source)).toEqual([{ words: [folded], phrase: false }]);
      expect(marked(source, folded)).toEqual([source]);
      expect(marked(folded, source)).toEqual([folded]);
    }
    expect(marked('\u00b5s \u03bcs', '\u03bcs')).toEqual(['\u00b5s', '\u03bcs']);
    expect(marked('\u212bngstr\u00f6m', 'angstrom')).toEqual(['\u212bngstr\u00f6m']);
  });

  it('preserves the case of letters whose newer lowercase mappings unicode61 lacks', () => {
    // One representative of each independently observed SQLite identity range.
    const samples = [
      '\u{37f}',
      '\u{528}',
      '\u{1c89}',
      '\u{1c90}',
      '\u{1cbd}',
      '\u{2c2f}',
      '\u{a698}',
      '\u{a796}',
      '\u{a7ab}',
      '\u{a7b0}',
      '\u{a7b6}',
      '\u{a7c5}',
      '\u{a7c9}',
      '\u{a7cc}',
      '\u{a7f5}',
      '\u{104b0}',
      '\u{10570}',
      '\u{1057c}',
      '\u{1058c}',
      '\u{10594}',
      '\u{10c80}',
      '\u{10d50}',
      '\u{118a0}',
      '\u{16e40}',
      '\u{16ea0}',
      '\u{1e900}',
    ];
    for (const source of samples) {
      expect(searchTerms(source)).toEqual([{ words: [source], phrase: false }]);
      expect(marked(source, source)).toEqual([source]);
      const lower = source.toLowerCase();
      if (lower !== source) expect(marked(source, lower)).toEqual([]);
    }
  });

  it('keeps Unicode 17 token additions searchable on a Unicode 16 engine', () => {
    // Simulate the supported Node 22.22/ICU 77 property table even when CI
    // uses Unicode 17. The fallback must not depend on native \p classes.
    const added = [
      '\u{088f}',
      '\u{0c5c}',
      '\u{0cdc}',
      '\u{a7ce}',
      '\u{a7d2}',
      '\u{a7d4}',
      '\u{a7f1}',
      '\u{10940}',
      '\u{10ec5}',
      '\u{11db0}',
      '\u{11de0}',
      '\u{16ea0}',
      '\u{16eb8}',
      '\u{16ebb}',
      '\u{16ed3}',
      '\u{16ff2}',
      '\u{187f8}',
      '\u{18d09}',
      '\u{18d80}',
      '\u{1e6c0}',
      '\u{1e6e0}',
      '\u{1e6e4}',
      '\u{1e6e7}',
      '\u{1e6f0}',
      '\u{1e6fe}',
      '\u{2b73a}',
      '\u{2cea2}',
      '\u{323b0}',
      '\u{33479}',
    ];
    const missing = new Set(added);
    const nativeTest = RegExp.prototype.test;
    const unicode16 = vi.spyOn(RegExp.prototype, 'test').mockImplementation(function (this: RegExp, value: string) {
      if (this.source === '[\\p{L}\\p{N}\\p{Co}]' && missing.has(value)) return false;
      return nativeTest.call(this, value);
    });
    try {
      for (const letter of added) {
        expect(searchTerms(letter)).toEqual([{ words: [letter], phrase: false }]);
        expect(marked(`a ${letter} b`, letter)).toEqual([letter]);
      }
      expect(searchTerms('\u{16eb9}\u{16eba}🤔retry')).toEqual([{ words: ['retry'], phrase: false }]);
      expect(searchTerms('\u{16ea0}\u{16ebb}')).toEqual([{ words: ['\u{16ea0}\u{16ebb}'], phrase: false }]);
      expect(marked('\u{16ea0}', '\u{16ebb}')).toEqual([]);
    } finally {
      unicode16.mockRestore();
    }
  });

  it('keeps Cherokee case distinct as unicode61 does', () => {
    expect(searchTerms('Ꭰ')).toEqual([{ words: ['Ꭰ'], phrase: false }]);
    expect(searchTerms('ꭰ')).toEqual([{ words: ['ꭰ'], phrase: false }]);
    expect(marked('Ꭰ ꭰ', 'Ꭰ')).toEqual(['Ꭰ']);
    expect(marked('Ꭰ ꭰ', 'ꭰ')).toEqual(['ꭰ']);
    expect(marked('Ᏸ ᏸ', 'Ᏸ')).toEqual(['Ᏸ']);
    expect(marked('ᎠꭰᏰ', 'Ꭰꭰ')).toEqual(['ᎠꭰᏰ']);
  });

  it('treats emoji as separators without changing original display offsets', () => {
    const text = '🤔retry🚀deploy';
    expect(searchTerms('🤔🚀')).toEqual([]);
    expect(searchTerms('🤔retry')).toEqual(searchTerms('retry'));
    expect(marked(text, 'retr')).toEqual(['retry']);
    expect(marked(text, '🤔retry')).toEqual(['retry']);
    expect(marked(text, '"retry deploy"')).toEqual(['retry🚀deploy']);
    expect(marked(text, '"deploy retry"')).toEqual([]);
    expect(
      highlightParts(text, 'retry')
        .map((part) => part.text)
        .join(''),
    ).toBe(text);
  });

  it('joins overlapping exact phrases without duplicating or omitting source text', () => {
    const text = 'Before backup, lock held tight; after';
    const query = '"backup lock" "lock held" "held tight"';
    expect(highlightParts(text, query)).toEqual([
      { text: 'Before ', match: false },
      { text: 'backup, lock held tight', match: true },
      { text: '; after', match: false },
    ]);
    expect(marked('a b a b a', '"a b a"')).toEqual(['a b a b a']);
    expect(marked('backup lock', 'backup lock')).toEqual(['backup', 'lock']);
    expect(
      highlightParts(text, query)
        .map((part) => part.text)
        .join(''),
    ).toBe(text);
  });

  it('marks whole words, longer words and exact phrases only', () => {
    expect(marked('Backups lock the backup lock', 'backup')).toEqual(['Backups', 'backup']);
    expect(marked('Backups lock the backup lock', '"backup lock"')).toEqual(['backup lock']);
    expect(marked('a plan about A', 'a')).toEqual(['a', 'A']);
    expect(marked('see job_0dac5f now', 'job_0dac')).toEqual(['job', '0dac5f']);
    expect(
      highlightParts('one two', 'two')
        .map((part) => part.text)
        .join(''),
    ).toBe('one two');
  });
});

describe('search request', () => {
  afterEach(() => vi.unstubAllGlobals());
  const json = (value: unknown, status = 200) =>
    new Response(JSON.stringify(value), { status, headers: { 'content-type': 'application/json' } });

  async function searched(value: unknown, kind?: SearchItem['kind'], status = 200) {
    vi.stubGlobal('location', { origin: 'https://service.example' });
    const client = new Api('synthetic-private-token', 'project_one');
    const fetch = vi
      .fn()
      .mockResolvedValueOnce(json({ instance_id: 'instance_one' }))
      .mockResolvedValueOnce(
        json({ id: 'project_one', name: 'One', github_repository_id: 1, repository: 'owner/repository' }),
      )
      .mockResolvedValueOnce(json(value, status));
    vi.stubGlobal('fetch', fetch);
    await client.connect();
    const result = await client.search({
      query: 'backup',
      ...(kind ? { kind } : {}),
      ...(status === 409 ? { cursor: 'expired_cursor' } : {}),
    });
    return { result, url: String(fetch.mock.calls[2][0]) };
  }

  it('retains the exact stale-rank error from the authenticated search request', async () => {
    await expect(
      searched(
        {
          error: {
            code: 'search_cursor_changed',
            message: 'Search results changed. Restart the search from the first page.',
          },
          request_id: 'request-search',
        },
        'job',
        409,
      ),
    ).rejects.toMatchObject({ code: 'search_cursor_changed', status: 409 });
  });

  it('sends the words and kind, and accepts matching results', async () => {
    const { result, url } = await searched(
      results({ kind: 'job', items: [job], has_more: true, cursor: 'next' }),
      'job',
    );
    expect(url).toContain('/projects/project_one/search?q=backup&kind=job');
    expect(result.items).toHaveLength(1);
  });

  it('links finding zero without treating it as absent', async () => {
    const { result } = await searched(results({ items: [{ ...finding, finding: 0 }] }));
    expect(result.items[0].finding).toBe(0);
    Object.assign(fixture.query, { data: results({ items: [{ ...finding, finding: 0 }] }), error: null });
    expect(page('/projects/project_one/search?q=backup')).toContain('#finding-source-6f726967696e616c2d6669727374');
  });
  it('retains an unknown original finding time without inventing a timestamp', async () => {
    expect((await searched(results({ items: [{ ...finding, at: '' }] }))).result.items[0].at).toBe('');
  });
  it.each([
    results({ project_id: 'project_two' }),
    results({ query: 'different' }),
    results({ counts: { job: -1, note: 0, finding: 1 } }),
    results({ items: [{ ...finding, finding: undefined }] }),
    results({ items: [{ ...finding, source_finding_id: undefined }] }),
    results({ items: [{ ...finding, source_finding_id: '' }] }),
    results({ items: [{ ...finding, pull_number: undefined }] }),
    results({ counts: { job: 0, note: 0, finding: 1 } }),
    results({ has_more: true }),
  ])('refuses results that do not fit the request', async (value) => {
    await expect(searched(value)).rejects.toMatchObject({ code: 'invalid_response' });
  });
});
