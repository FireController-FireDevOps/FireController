import { describe, expect, it, vi } from 'vitest';
import { expectEnabledRetry } from './retry-button.test-support';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter, Route, Routes } from 'react-router';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { ApiError } from './api';
import { findingSourceAnchor } from './review-finding-display';
import {
  InlineReviewFindings,
  ReviewHistoryGroups,
  ReviewHistoryRow,
  ReviewRunsView,
  ReviewAcceptedCounts,
  ReviewRunView,
  reviewDuration,
  startedAheadText,
} from './review-workspace';
import { WorkspaceContext, type Session } from './workspace';
import type { ReviewRunDetail, ReviewRunSummary } from './types';

const key = ['fc', 'connection', 'instance', 'project', 'actor'];
const snapshot = 'snapshot-one';
const run = (id: string, channel: ReviewRunSummary['channel'] = 'cli'): ReviewRunSummary => ({
  id,
  channel,
  source: 'producer-a',
  pull_number: 27,
  source_run_id: `original-${id}`,
  head_sha: 'head',
  reviewer: 'Reviewer',
  scope: 'Selected comparison',
  outcome: 'completed',
  complete: true,
  attributable: true,
  finalized: true,
  found: 2,
  accepted: 1,
  routed: 1,
  fixed: 0,
  started_at: '2026-10-18T00:00:00Z',
  finished_at: '2026-10-18T00:01:00Z',
  coverage_limits: [],
});
const detail = (value: ReviewRunSummary): ReviewRunDetail => ({
  project_id: 'project',
  revision: 1,
  snapshot_id: snapshot,
  source: 'publisher',
  observed_at: '2026-10-18T00:02:00Z',
  recorded_at: '2026-10-18T00:02:01Z',
  pull_number: 27,
  run: value,
  findings: [
    {
      source_finding_id: 'finding',
      title: '**Literal title**',
      detail:
        'Private **finding**\n\n- Useful step\n\n[unsafe](javascript:alert(1)) ![remote](https://outside.invalid/pixel)',
      severity: 'low',
      disposition: 'accepted',
      decision_reason: 'Verified *reason*.',
      actor: 'Builder',
      decided_at: '2026-10-18T00:03:00Z',
      fix_sha: '',
      proof_note: '`proof`',
      resolved_at: '2026-10-18T00:04:00Z',
    },
  ],
});
function markup(
  node: React.ReactNode,
  seed?: {
    value: ReviewRunDetail;
    error?: ApiError;
    selectedKey?: readonly string[];
    runView?: boolean;
    hash?: string;
  },
) {
  const read = vi.fn();
  const session = {
    project: { id: 'project', repository: 'example/project' },
    controller: new AbortController(),
    api: { reviewRun: read },
  } as unknown as Session;
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  if (seed) {
    const queryKey = [
      ...(seed.selectedKey ?? key),
      'reviews',
      ...(seed.runView ? ['snapshot', seed.value.snapshot_id] : [seed.value.snapshot_id]),
      seed.runView ? 'run' : 'inline-run',
      ...(seed.runView
        ? [seed.value.run.id]
        : [
            seed.value.pull_number,
            seed.value.run.id,
            seed.value.run.source,
            seed.value.run.source_run_id,
            seed.value.run.channel,
            seed.value.run.head_sha,
          ]),
    ];
    client.setQueryData(queryKey, seed.value);
    if (seed.runView)
      client.setQueryData([...key, 'reviews', 'snapshot', snapshot, 'pull', 27], { pull: { head_sha: 'head' } });
    if (seed.error) client.getQueryCache().find({ queryKey })!.setState({ status: 'error', error: seed.error });
  }
  try {
    const html = renderToStaticMarkup(
      <MemoryRouter
        initialEntries={
          seed?.runView ? [`/runs/${seed.value.run.id}?snapshot=${snapshot}${seed.hash ?? ''}`] : undefined
        }
      >
        <QueryClientProvider client={client}>
          <WorkspaceContext.Provider value={{ session, key, home: '/projects/project', fail: () => {} }}>
            {seed?.runView ? (
              <Routes>
                <Route path="/runs/:runId" element={node} />
              </Routes>
            ) : (
              node
            )}
          </WorkspaceContext.Provider>
        </QueryClientProvider>
      </MemoryRouter>,
    );
    expect(read).not.toHaveBeenCalled();
    return html;
  } finally {
    client.clear();
  }
}

describe('per-PR inline retained review history', () => {
  it('renders decision and fix times as relative time elements with their exact recorded instants', () => {
    const value = run('dated');
    const html = markup(<InlineReviewFindings number={27} run={value} snapshot={snapshot} />, { value: detail(value) });
    expect(html).toContain('dateTime="2026-10-18T00:03:00Z"');
    expect(html).toContain('dateTime="2026-10-18T00:04:00Z"');
    expect(html).toContain('Resolved: <time');
  });

  it('shows typed compact summaries, start age and pinned secondary links without exposing cached findings before expansion', () => {
    const value = run('second');
    const html = markup(<ReviewHistoryRow number={27} run={value} snapshot={snapshot} head="head" />, {
      value: detail(value),
    });
    expect(html).toContain('>CodeRabbit CLI</span>');
    expect(html).toContain('Found: <strong>2</strong>');
    expect(html).toContain('Accepted: <strong>1</strong>');
    expect(html).toContain('Routed: <strong>1</strong>');
    expect(html).toContain('dateTime="2026-10-18T00:00:00Z"');
    expect(html).toContain('aria-expanded="false"');
    expect(html).toContain('snapshot=snapshot-one');
    expect(html).toContain('Run details ↗');
    expect(html).not.toContain('Private');
    expect(html).not.toContain('review-history-findings"><');
    expect(html).not.toMatch(/Ready to merge|Round 1/u);
  });
  it.each([
    [true, 0, 'Finished'],
    [true, 2, 'Fixes pending'],
    [false, 0, 'Needs adjudication'],
  ] as const)('places status before unchanged start age and duration (%s, %s)', (finalized, pending, status) => {
    const value = { ...run('status-row'), finalized, current_accepted: 1, current_pending_fixes: pending, files: 16 };
    const html = markup(<ReviewHistoryRow number={27} run={value} snapshot={snapshot} head="head" />);
    const age = html.slice(html.indexOf('class="review-history-age"'), html.indexOf('class="review-history-counts"'));
    expect(age).toContain(`>${status}</span><span class="review-detail-gap">, </span><time`);
    expect(age).toContain('dateTime="2026-10-18T00:00:00Z"');
    expect(age).toContain(
      '</time><span class="review-detail-gap">, </span><span class="review-history-duration">1m 0s',
    );
    expect(age).toContain('>16 files</span>');
    expect(
      markup(<ReviewHistoryRow number={27} run={{ ...value, files: undefined }} snapshot={snapshot} head="head" />),
    ).not.toContain('review-history-files');
    const controls = html.match(/aria-controls="([^"]+)"/u)?.[1];
    expect(controls).toBeTruthy();
    expect(html).toContain(`aria-describedby="${controls}-summary ${controls}-counts"`);
    expect(html).toContain(`class="review-history-counts" id="${controls}-counts"`);
    expect(html).toContain(`id="${controls}-summary"`);
    expect(html).toContain('<div class="review-history-flags"></div>');
  });
  it.each([
    [0, 0, '0 currently accepted; 0 fixes pending'],
    [3, 2, '3 currently accepted; 2 fixes pending'],
    [undefined, 2, 'Current fix inventory unavailable'],
    [3, undefined, 'Current fix inventory unavailable'],
    [undefined, undefined, 'Current fix inventory unavailable'],
  ] as const)('labels current inventory only when both counts are present (%s, %s)', (accepted, pending, title) => {
    const value = { ...run('inventory'), current_accepted: accepted, current_pending_fixes: pending };
    const history = markup(<ReviewHistoryRow number={27} run={value} snapshot={snapshot} head="head" />);
    const detailPage = markup(<ReviewRunView />, { value: detail(value), runView: true });
    for (const html of [history, detailPage]) {
      expect(html).toContain(`title="${title}"`);
      expect(html).not.toContain('undefined currently accepted');
    }
  });
  it('ends the heading line with the stated file count, and shows none when unknown', () => {
    const many = markup(
      <ReviewHistoryRow number={27} run={{ ...run('files'), files: 42 }} snapshot={snapshot} head="head" />,
    );
    const age = many.slice(many.indexOf('class="review-history-age"'), many.indexOf('class="review-history-counts"'));
    expect(age).toMatch(
      /review-history-duration">1m 0s<\/span><span class="review-detail-gap">, <\/span><span class="review-history-files"[^>]*>42 files<\/span><\/span>/u,
    );
    const one = markup(
      <ReviewHistoryRow number={27} run={{ ...run('file'), files: 1 }} snapshot={snapshot} head="head" />,
    );
    expect(one).toContain('>1 file</span>');
    expect(markup(<ReviewHistoryRow number={27} run={run('none')} snapshot={snapshot} head="head" />)).not.toContain(
      'review-history-files',
    );
  });
  it.each([
    [0, 7, '+0 −7'],
    [999, 1000, '+999 −1k'],
    [1299, 12_999, '+1.2k −12k'],
    [999_999, 1_250_000, '+999k −1.2M'],
  ])('puts a short line change after the file count: +%i −%i', (additions, deletions, shown) => {
    const value = { ...run('lines'), files: 33, lines: { additions, deletions } };
    const html = markup(<ReviewHistoryRow number={27} run={value} snapshot={snapshot} head="head" />);
    expect(html).toMatch(
      />33 files<\/span><span class="review-detail-gap">, <\/span><span class="review-history-lines"/u,
    );
    expect(html).toContain(`>${shown}</span>`);
    expect(html).toContain(additions.toLocaleString('en-US'));
    const { lines: _, ...unknown } = value;
    expect(markup(<ReviewHistoryRow number={27} run={unknown} snapshot={snapshot} head="head" />)).not.toContain(
      'review-history-lines',
    );
  });
  it('interleaves channels in supplied chronology and numbers each channel across a partial newest prefix', () => {
    const items = [
      run('last'),
      run('hosted', 'hosted'),
      { ...run('previous'), source: 'producer-b', source_run_id: 'original-first' },
      run('manual', 'manual'),
    ];
    const html = markup(
      <ReviewHistoryGroups
        number={27}
        runs={items}
        snapshot={snapshot}
        head="head"
        partial
        loading={false}
        failed={false}
        channelTotals={{ hosted: 5, cli: 8, manual: 1, subagent: 0 }}
      />,
    );
    const positions = ['manual', 'previous', 'hosted', 'last'].map((id) => html.indexOf(`data-run-id="${id}"`));
    expect(positions.every((value, index) => index === 0 || value > positions[index - 1])).toBe(true);
    for (const label of ['CodeRabbit CLI #8', 'CodeRabbit CLI #7', 'CodeRabbit Hosted #5', 'Manual #1'])
      expect(html).toContain(label);
    expect(html).not.toContain('original-first');
    expect(html.match(/<ul class="review-history-run-list">/gu)).toHaveLength(1);
  });
  it('keeps capitalized Subagent Reviews in queue lanes and compact Subagent round labels in the mixed timeline', () => {
    const totals = { hosted: 0, cli: 0, manual: 0, subagent: 1 };
    const history = markup(
      <ReviewHistoryGroups
        number={27}
        runs={[run('subagent', 'subagent')]}
        snapshot={snapshot}
        head="head"
        partial={false}
        loading={false}
        failed={false}
        channelTotals={totals}
      />,
    );
    const lanes = markup(
      <ReviewRunsView number={27} snapshot={snapshot} head="head" attempts={[]} expected={1} channelTotals={totals} />,
    );
    expect(history).toContain('Subagent #1');
    expect(lanes).toContain('<h4>Subagent Reviews</h4>');
    expect(lanes).not.toContain('Subagent reviews');
  });
  it('shows captured accepted severities without fabricating missing breakdowns', () => {
    const value = {
      ...run('counts'),
      accepted: 4,
      accepted_severity: { major: 2, minor: 1, trivial: 0, unknown: 1, complete: true },
    };
    const html = markup(<ReviewAcceptedCounts run={value} />);
    for (const text of ['Major / Minor / Trivial', 'severity unknown']) expect(html).toContain(text);
    expect(html).toContain('4 accepted · Major / Minor / Trivial');
    expect(html).toContain('Accepted: <strong>2/1/0</strong>');
    expect(html).not.toContain('review-severity-high');
    const incomplete = markup(
      <ReviewAcceptedCounts run={{ ...value, accepted_severity: { ...value.accepted_severity, complete: false } }} />,
    );
    expect(incomplete).toContain('Accepted: <strong>4</strong>');
    expect(incomplete).not.toContain('Major');
  });
  it('shows the current accepted count after a captured finding is later rejected', () => {
    const value = {
      ...run('rejected-later'),
      found: 1,
      accepted: 1,
      current_accepted: 0,
      current_pending_fixes: 0,
      accepted_severity: { major: 1, minor: 0, trivial: 0, unknown: 0, complete: true },
    };
    const counts = markup(<ReviewAcceptedCounts run={value} />);
    expect(counts).toContain('Accepted: <strong>0</strong>');
    expect(counts).toContain('1 accepted when this run was captured; 0 still accepted after later decisions');
    expect(counts).not.toContain('1/0/0');
    const unchanged = markup(<ReviewAcceptedCounts run={{ ...value, current_accepted: 1 }} />);
    expect(unchanged).toContain('Accepted: <strong>1</strong>');
    expect(unchanged).not.toContain('1/0/0');
    // A later route moves a finding out of Accepted: split and Routed follow current decisions.
    const routedLater = {
      ...value,
      found: 3,
      accepted: 3,
      routed: 0,
      current_accepted: 2,
      current_routed: 1,
      accepted_severity: { major: 1, minor: 2, trivial: 0, unknown: 0, complete: true },
      current_accepted_severity: { major: 0, minor: 2, trivial: 0, unknown: 0, complete: true },
    };
    const row = markup(<ReviewHistoryRow number={27} run={routedLater} snapshot={snapshot} head="head" />);
    expect(row).toContain('Accepted: <strong>0/2/0</strong>');
    expect(row).toContain('(was 3)');
    expect(row).toContain('Routed: <strong>1</strong>');
    expect(markup(<ReviewRunView />, { value: detail(routedLater), runView: true })).toMatch(
      />Accepted: <strong>2<\/strong> \(was 3\)<\/span>.*Routed: <strong>1<\/strong>/u,
    );
  });
  it('uses complete current accepted severities without a count-change annotation', () => {
    const value = {
      ...run('reclassified'),
      current_accepted: 1,
      accepted_severity: { major: 1, minor: 0, trivial: 0, unknown: 0, complete: true },
      current_accepted_severity: { major: 0, minor: 1, trivial: 0, unknown: 0, complete: true },
    };
    const html = markup(<ReviewAcceptedCounts run={value} />);
    expect(html).toContain('Accepted: <strong>0/1/0</strong>');
    expect(html).not.toContain('(was 1)');
    const fallback = markup(
      <ReviewAcceptedCounts
        run={{ ...value, current_accepted_severity: { ...value.current_accepted_severity, complete: false } }}
      />,
    );
    expect(fallback).toContain('Accepted: <strong>1</strong>');
    expect(fallback).not.toContain('1/0/0');
  });
  it('withholds interim accepted totals and severity partitions until finalization while preserving found counts', () => {
    const value = {
      ...run('interim'),
      finalized: false,
      found: 7,
      accepted: 4,
      routed: 3,
      accepted_severity: { major: 2, minor: 1, trivial: 0, unknown: 1, complete: true },
    };
    const before = JSON.stringify(value);
    const counts = markup(<ReviewAcceptedCounts run={value} />);
    const row = markup(<ReviewHistoryRow number={27} run={value} snapshot={snapshot} head="head" />);
    const page = markup(<ReviewRunView />, { value: detail(value), runView: true });
    for (const html of [counts, row]) expect(html).toContain('Accepted: <strong>?</strong>');
    expect(row).toContain('Found: <strong>7</strong>');
    expect(row).toContain('Routed: <strong>?</strong>');
    expect(page).toMatch(/Accepted: <strong>\?<\/strong>.*Routed: <strong>\?<\/strong>/u);
    expect(page).toContain('Found: <strong>7</strong>');
    for (const html of [counts, row, page]) {
      expect(html).not.toContain('Counts not finalized');
      expect(html).not.toContain('4 accepted findings');
      expect(html).not.toContain('Major / Minor / Trivial');
      expect(html).not.toContain('severity unknown');
    }
    expect(page).not.toContain('Review warnings');
    expect(page).toContain('>Findings</h3>');
    expect(page).not.toContain('recorded /');
    expect(JSON.stringify(value)).toBe(before);
    const finalized = { ...value, finalized: true };
    const finalRow = markup(<ReviewHistoryRow number={27} run={finalized} snapshot={snapshot} head="head" />);
    const finalPage = markup(<ReviewRunView />, { value: detail(finalized), runView: true });
    expect(finalRow).toContain('Accepted: <strong>2/1/0</strong>');
    expect(finalRow).toContain('Routed: <strong>3</strong>');
    expect(finalPage).toMatch(/Accepted: <strong>4<\/strong>.*Routed: <strong>3<\/strong>/u);
    for (const changes of [{ complete: false }, { attributable: false }]) {
      const qualified = markup(<ReviewRunView />, { value: detail({ ...value, ...changes }), runView: true });
      expect(qualified).toContain('This run has incomplete or unattributed source evidence.');
      expect(qualified).not.toContain('unfinalized source evidence');
    }
  });
  it('shows finalized accepted severities and keeps undecided partial totals unknown', () => {
    const value: ReviewRunSummary = {
      ...run('partial'),
      source: 'native-executor',
      outcome: 'failed',
      complete: false,
      attributable: false,
      finalized: false,
      found: 8,
      accepted: 5,
      routed: 0,
      retained_undecided: 1,
      accepted_severity: { major: 2, minor: 1, trivial: 1, unknown: 1, complete: true },
    };
    const render = (summary: ReviewRunSummary) =>
      markup(<ReviewHistoryRow number={27} run={summary} snapshot={snapshot} head="head" />);
    const pending = render(value);
    expect(pending).toContain('Accepted: <strong>?</strong>');
    expect(pending).toContain('Routed: <strong>?</strong>');
    expect(pending).toContain('Partial review<span class="review-detail-gap">, </span>1 undecided');
    const settled = { ...value, finalized: true, retained_undecided: 0 };
    const html = render(settled);
    expect(html).toContain('Accepted: <strong>2/1/1</strong>');
    expect(html).toContain('severity unknown');
    expect(html).toContain('Partial review');
    expect(html).toContain('Routed: <strong>0</strong>');
    expect(render({ ...settled, accepted_severity: undefined })).toContain('Accepted: <strong>5</strong>');
  });
  it("opens a review's page with which review it was, how it ended and what it found", () => {
    const base = detail(run('page'));
    const value = {
      ...base,
      round: 6,
      run: { ...base.run, found: 3, files: 48, lines: { additions: 3320, deletions: 29 } },
      findings: (['high', 'low', 'medium'] as const).map((severity, index) => ({
        ...base.findings[0],
        source_finding_id: `finding-${index}`,
        severity,
      })),
    };
    const html = markup(<ReviewRunView />, { value, runView: true });
    expect(html).toContain('<h2>CodeRabbit CLI #6</h2>');
    expect(html).toContain('48 files');
    expect(html).toContain('+3.3k −29');
    expect(html).toMatch(/Found: <strong>3<\/strong>.*Major: <strong>1<\/strong>.*Minor: <strong>2<\/strong>/u);
    expect(html).not.toContain('Trivial:');
    // The explanation of review states belongs to the queue page only.
    expect(html).not.toContain('Review states');
    expect(html).not.toContain('Review warnings');
    // What nobody needs at a glance waits, closed, below the findings.
    expect(html.indexOf('Run details')).toBeGreaterThan(html.indexOf('review-finding-compact'));
    expect(html).toContain('<details class="review-guide fold review-run-record"><summary>');
  });
  it('puts what to doubt about a review above everything else', () => {
    const base = detail(run('doubtful', 'hosted'));
    const page = (changes: Partial<ReviewRunSummary>) =>
      markup(<ReviewRunView />, { value: { ...base, run: { ...base.run, ...changes } }, runView: true });
    const failed = page({
      outcome: 'failed',
      complete: false,
      attributable: false,
      coverage_limits: ['Half was read.'],
    });
    for (const text of ['Failed', 'Incomplete record', 'Attribution unconfirmed', 'Half was read.']) {
      expect(failed).toContain(text);
      expect(failed.indexOf(text)).toBeLessThan(failed.indexOf('<h2>CodeRabbit Hosted</h2>'));
    }
    expect(page({ missing_findings: true })).toContain('Some CodeRabbit findings could not be read.');
    const none = markup(<ReviewRunView />, {
      value: { ...base, run: { ...base.run, found: 0, accepted: 0, routed: 0 }, findings: [] },
      runView: true,
    });
    expect(none).toContain('No findings recorded for this run.');
    expect(none).not.toContain('Found:');
  });
  it('keeps a completed Hosted result on its original commit when the PR moves', () => {
    const page = (value: ReviewRunSummary) => markup(<ReviewRunView />, { value: detail(value), runView: true });
    const hosted = run('posted', 'hosted');
    const earlier = page({ ...hosted, head_sha: '1234567890' });
    expect(earlier).toContain('Hosted reviewed 12345678. This PR is at head.');
    expect(earlier).toContain('another review may be needed');
    expect(earlier).toContain('<code>1234567890</code>');
    expect(page(hosted)).toContain('If retargeting changed');
    expect(page(hosted)).not.toContain('Hosted reviewed');
    expect(page({ ...hosted, channel: 'cli', head_sha: 'old' })).not.toContain('Hosted reviewed');
    expect(page({ ...hosted, head_sha: '' })).toContain('Head association is unknown.');
  });

  it('shows review duration only when original timing is known and ordered', () => {
    expect(reviewDuration(run('timed'))).toBe('1m 0s');
    expect(reviewDuration({ ...run('unknown'), started_at: '' })).toBeUndefined();
    expect(reviewDuration({ ...run('reversed'), started_at: '2026-10-19T00:00:00Z' })).toBeUndefined();
  });
  it('keeps evidence qualification without treating later Git changes as lost progress', () => {
    const value = {
      ...run('pending'),
      outcome: 'failed' as const,
      complete: false,
      attributable: false,
      finalized: false,
      finished_at: '',
    };
    const html = markup(<ReviewHistoryRow number={27} run={value} snapshot={snapshot} head="other-head" />);
    for (const text of ['Incomplete record', 'Attribution unconfirmed', `dateTime="${value.started_at}"`])
      expect(html).toContain(text);
    // Older rounds always sit on an older commit, so the row does not say so.
    expect(html).not.toContain('observed head');
    const missing = markup(
      <ReviewHistoryRow number={27} run={{ ...value, started_at: '', head_sha: '' }} snapshot={snapshot} head="head" />,
    );
    expect(missing).toContain('Start time unknown');
    expect(missing).toContain('Head association unknown');
  });
  it('keeps each collapsed history disclosure linked to its own hidden findings container', () => {
    const retained = run('same-retained-run');
    const html = markup(
      <ul>
        <ReviewHistoryRow number={27} run={retained} snapshot={snapshot} head="head" />
        <ReviewHistoryRow number={27} run={retained} snapshot={snapshot} head="head" />
      </ul>,
    );
    const controls = [...html.matchAll(/aria-controls="([^"]+)"/gu)].map(([, id]) => id);
    expect(controls).toHaveLength(2);
    expect(new Set(controls).size).toBe(2);
    for (const id of controls) expect(html).toContain(`<div id="${id}" hidden=""></div>`);
    expect(html.match(/aria-expanded="false"/gu)).toHaveLength(2);
  });
  it('keeps partial and failed histories distinct from confirmed empty history', () => {
    const props = {
      number: 27,
      runs: [],
      snapshot,
      head: 'head',
      loading: false,
      failed: false,
      channelTotals: { hosted: 0, cli: 0, manual: 0, subagent: 0 },
    };
    expect(
      markup(<ReviewHistoryGroups {...props} partial channelTotals={{ hosted: 27, cli: 1, manual: 8, subagent: 2 }} />),
    ).toContain('Round history could not be loaded.');
    expect(markup(<ReviewHistoryGroups {...props} partial={false} />)).not.toContain(
      'No rounds recorded. Coverage is unknown.',
    );
    expect(markup(<ReviewHistoryGroups {...props} partial failed />)).toContain('Round history could not be loaded.');
    expect(markup(<ReviewHistoryGroups {...props} partial loading />)).toContain('Loading retained rounds');
  });
  it('renders actual inline finding, decision and proof Markdown through the safe renderer', () => {
    const value = { ...run('expanded'), found: 1, accepted: 1, routed: 0 };
    const html = markup(<InlineReviewFindings number={27} run={value} snapshot={snapshot} />, { value: detail(value) });
    expect(html).not.toContain('recorded /');
    expect(html).not.toContain('reported findings');
    expect(html).toContain('**Literal title**');
    expect(html).toContain('<strong>finding</strong>');
    expect(html).toContain('<li>Useful step</li>');
    expect(html).toContain('<em>reason</em>');
    expect(html).toContain('<code>proof</code>');
    expect(html).not.toContain('<img');
    expect(html).not.toContain('href="javascript:');
  });
  it('lists findings by severity, then decision, and keeps each link on its own finding', () => {
    const value = { ...run('ordered'), found: 10, accepted: 7, routed: 1 };
    const base = detail(value);
    const findings = (
      [
        ['unknown', 'accepted'],
        ['info', 'accepted'],
        ['low', 'accepted'],
        ['medium', 'accepted'],
        ['high', 'rejected'],
        ['high', 'deferred'],
        ['high', 'accepted'],
        ['high', 'routed'],
        ['high', 'unadjudicated'],
        ['unknown', 'accepted', 'high'],
      ] as const
    ).map(([severity, disposition, display_severity], index) => ({
      ...base.findings[0],
      source_finding_id: `finding-id-${index}`,
      title: `Title ${index}.`,
      detail: '',
      severity,
      disposition,
      ...(display_severity && { display_severity }),
    }));
    const seed = { value: { ...base, findings } };
    const order = [8, 7, 6, 9, 5, 4, 2, 3, 1, 0];
    const titles = (html: string) => [...html.matchAll(/<h4[^>]*>Title (\d+)\./gu)].map((match) => Number(match[1]));
    expect(titles(markup(<InlineReviewFindings number={27} run={value} snapshot={snapshot} />, seed))).toEqual(order);
    const page = markup(<ReviewRunView />, { ...seed, runView: true });
    expect(titles(page)).toEqual(order);
    for (const position of order)
      expect(page).toMatch(
        new RegExp(
          `id="${findingSourceAnchor(findings[position].source_finding_id)}"><div[^>]*><h4[^>]*>Title ${position}\\.`,
          'u',
        ),
      );
  });
  it('reports a missing stable finding without opening another retained finding', () => {
    const value = detail(run('stable-link'));
    const present = value.findings[0].source_finding_id;
    const id = findingSourceAnchor(present);
    const found = markup(<ReviewRunView />, { value, runView: true, hash: `#${id}` });
    expect(found).toContain(`id="${id}"`);
    expect(found).not.toContain('This finding is no longer available');
    const gone = markup(<ReviewRunView />, { value, runView: true, hash: `#${findingSourceAnchor('gone')}` });
    expect(gone).toContain('This finding is no longer available in this review run.');
    expect(gone).toContain(`id="${id}"`);
  });

  it('distinguishes zero findings from an incomplete snapshot with missing finding text', () => {
    const zero = { ...run('zero'), found: 0, accepted: 0, routed: 0 };
    expect(
      markup(<InlineReviewFindings number={27} run={zero} snapshot={snapshot} />, {
        value: { ...detail(zero), findings: [] },
      }),
    ).toContain('No findings reported for this run.');
    const incomplete = { ...run('incomplete'), complete: false, finalized: false };
    const html = markup(<InlineReviewFindings number={27} run={incomplete} snapshot={snapshot} />, {
      value: { ...detail(incomplete), findings: [] },
    });
    expect(html).toContain('No findings recorded in this source snapshot. The source record is incomplete.');
  });
  it('suppresses retained private details on terminal errors and separates project and snapshot query scope', () => {
    const value = run('isolated');
    const node = <InlineReviewFindings number={27} run={value} snapshot={snapshot} />;
    const denied = markup(node, { value: detail(value), error: new ApiError('forbidden', 'Denied', 403) });
    expect(denied).toContain('Access ended.');
    expect(denied).not.toContain('Private');
    expect(denied).not.toContain('Try again');
    expect(
      markup(node, {
        value: detail(value),
        selectedKey: ['fc', 'other-connection', 'instance', 'other-project', 'actor'],
      }),
    ).not.toContain('Private');
    expect(
      markup(<InlineReviewFindings number={27} run={value} snapshot="another-snapshot" />, { value: detail(value) }),
    ).not.toContain('Private');
    const failed = markup(node, { value: detail(value), error: new ApiError('connection_failed', 'Offline') });
    expectEnabledRetry(failed);
    expect(failed).not.toContain('Private');
  });
  it.each(['failed', 'cancelled', 'rate_limited'] as const)(
    'retains partial %s findings without inventing final coverage',
    (outcome) => {
      const value: ReviewRunSummary = {
        ...run('retained'),
        source: 'native-executor',
        outcome,
        complete: false,
        attributable: false,
        finalized: false,
        found: 3,
        accepted: 0,
        routed: 0,
        retained_undecided: 3,
      };
      const html = markup(<ReviewHistoryRow number={27} run={value} snapshot={snapshot} head="head" />);
      expect(html).toContain('Found: <strong>3</strong>');
      expect(html).toContain(
        'Partial review<span class="review-detail-gap">, </span>3 undecided<span class="review-detail-gap">, </span>Needs adjudication',
      );
      const unknown = markup(
        <ReviewHistoryRow
          number={27}
          run={{ ...value, retained_undecided: undefined }}
          snapshot={snapshot}
          head="head"
        />,
      );
      expect(unknown).toContain('Adjudication status unknown');
    },
  );
});

it('says on the review itself which PRs it started before', () => {
  expect(startedAheadText([4])).toBe(
    'This review started before #4, ahead of it in the queue. That PR could not be checked within two minutes, so the free review slot went to this one.',
  );
  expect(startedAheadText([4, 7, 9])).toContain('before #4, #7, and #9, ahead of it in the queue. Those PRs could');
});
