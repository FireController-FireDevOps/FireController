import { describe, expect, it } from 'vitest';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter } from 'react-router';
import settings from '../demo/data/settings.json';
import presets from '../demo/data/work-style.json';
import { BrowserActionMemory } from './browser-actions';
import type { WorkStyleView } from './types';
import { WorkStylePanel } from './work-style';
import {
  changedKeys,
  presetValues,
  roundEdits,
  roundRange,
  roundsText,
  sameValue,
  startingDraft,
  validRounds,
  workKeys,
} from './work-style-model';
import type { Amount, Style, Values } from './work-style-model';
import { WorkspaceContext, type Session } from './workspace';

function view(style: Style, amount: Amount, own: Values = {}, more: Partial<WorkStyleView> = {}): WorkStyleView {
  const base = {
    ...presets,
    current: { style, amount, values: {} },
    reviews: 'ready',
    main_branch: 'main',
    branch: 'develop',
    basis: 'b',
  } as WorkStyleView;
  return { ...base, current: { style, amount, values: { ...presetValues(base, style, amount), ...own } }, ...more };
}

describe('ways of working', () => {
  it('opens an existing project on its own settings with nothing to save', () => {
    const now = view('develop', 'thorough', {
      [workKeys.required]: 'hosted,cli',
      [workKeys.watched]: 'develop, main',
      [workKeys.files]: '80',
    });
    const start = startingDraft(now);
    expect(start).toEqual({ style: 'develop', amount: 'thorough', edits: { [workKeys.files]: '80' } });
    expect(changedKeys(now, { ...presetValues(now, 'develop', 'thorough'), ...start.edits })).toEqual([]);
  });
  it('keeps rounds someone set by hand, as both settings', () => {
    const rounds = roundEdits({ cli: { minimum: 0, maximum: 5 }, hosted: { minimum: 1, maximum: 2 } });
    const now = view('simple', 'light', rounds);
    expect(startingDraft(now).edits).toEqual(rounds);
    expect(roundsText(now, rounds)).toBe('CLI 0 to 5, Hosted 1 to 2');
  });
  it('starts a new project on the suggestion, or the simplest without one', () => {
    const fresh = view('jobs', 'standard', {}, { reviews: 'available', suggested: { style: 'stacked', reason: 'x' } });
    expect(startingDraft(fresh)).toEqual({ style: 'stacked', amount: 'standard', edits: {} });
    expect(startingDraft({ ...fresh, suggested: undefined }).style).toBe('simple');
    expect(startingDraft({ ...fresh, reviews: 'unavailable' }).style).toBe('jobs');
  });
  it('shows only what a different choice would change', () => {
    const now = view('develop', 'standard');
    expect(changedKeys(now, presetValues(now, 'jobs', 'standard'))).toEqual([workKeys.paused]);
    expect(changedKeys(now, presetValues(now, 'simple', 'standard')).sort()).toEqual(
      [workKeys.mode, workKeys.restack, workKeys.integration, workKeys.watched].sort(),
    );
  });
  it('says how many rounds each amount gives', () => {
    const now = view('simple', 'standard');
    const text = (amount: Amount) => roundsText(now, presetValues(now, 'simple', amount));
    expect(text('light')).toBe('CLI 1, Hosted 1');
    expect(text('standard')).toBe('CLI 1 to 3, Hosted 1 to 2, by PR size');
    expect(text('thorough')).toBe('CLI 2 to 8, Hosted 2 to 4, by PR size');
    expect(validRounds(roundRange(now, presetValues(now, 'simple', 'light'))!.rounds)).toBe(true);
    expect(validRounds({ cli: { minimum: 3, maximum: 2 }, hosted: { minimum: 1, maximum: 1 } })).toBe(false);
  });
  it('compares lists in any order but nothing else', () => {
    expect(sameValue(workKeys.watched, 'main,develop', 'develop, main')).toBe(true);
    expect(sameValue(workKeys.integration, 'a', 'b')).toBe(false);
    expect(sameValue(workKeys.rounds, '', '{}')).toBe(false);
  });
});

describe('the How you work page', () => {
  const page = (value: WorkStyleView, manager = true, worker: object | null = { id: 'worker_one' }) => {
    const client = new QueryClient();
    const key = ['project_one'];
    const session = {
      nonce: 'connection',
      worker,
      controller: new AbortController(),
      actions: new BrowserActionMemory(),
      api: { browserCapabilities: { allow_writes: true, can_edit_presentation: manager } },
    } as unknown as Session;
    client.setQueryData([...key, 'operator-settings', 'work-style', ''], value);
    client.setQueryData([...key, 'operator-settings', 'catalog'], settings);
    try {
      return renderToStaticMarkup(
        <QueryClientProvider client={client}>
          <MemoryRouter>
            <WorkspaceContext.Provider value={{ session, key, home: '/projects/one', fail: () => {} } as never}>
              <WorkStylePanel />
            </WorkspaceContext.Provider>
          </MemoryRouter>
        </QueryClientProvider>,
      );
    } finally {
      client.clear();
    }
  };
  const save = (html: string) => /<button type="button" class="primary"( disabled="")?>([^<]*)/u.exec(html)?.slice(1);

  it('has nothing to save on an existing project', () => {
    const html = page(view('develop', 'thorough', { [workKeys.files]: '80' }));
    expect(save(html)).toEqual([' disabled=""', 'Save changes']);
    expect(html).toContain('No changes yet.');
    expect(html).toContain('You work: Develop first, Thorough review, with 1 setting changed by you.');
    expect(html).not.toContain('<del');
    expect(html).toContain('Push finished, tested work to develop.');
  });
  it('crosses out nothing on a new project but values set by hand', () => {
    const fresh = view(
      'jobs',
      'standard',
      {},
      {
        reviews: 'available',
        suggested: { style: 'develop', reason: 'This repository has a develop branch.' },
      },
    );
    fresh.current.values = Object.fromEntries(
      Object.values(workKeys).map((key) => [key, settings.find((item) => item.key === key)!.default]),
    );
    fresh.current.values[workKeys.watched] = 'main,release';
    const html = page(fresh);
    expect(save(html)).toEqual([undefined, 'Use this']);
    expect(html.match(/<del/gu)).toHaveLength(1);
    expect(html).toContain('Suggested. This repository has a develop branch.');
    expect(html).not.toContain('Authorizing worker');
    const unselected = page(fresh, true, null);
    expect(unselected).toContain('Authorizing worker');
    expect(save(unselected)).toEqual([' disabled=""', 'Use this']);
  });
  it('explains what is missing instead of offering it', () => {
    const html = page(view('jobs', 'standard', {}, { reviews: 'unavailable' }));
    expect(html).toContain('has to connect them');
    expect(html.match(/<input(?=[^>]*name="work-style")[^>]*disabled=""/gu)).toHaveLength(3);
    expect(page(view('simple', 'light'), false)).toContain('it needs a project manager');
    expect(save(page(view('simple', 'light'), false))).toBeUndefined();
  });
});
