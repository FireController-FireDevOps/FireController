import { readFileSync } from 'node:fs';
import { compactCss } from './css-source.test-support';
import { describe, expect, it } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { ReviewLevelledOffLine, ReviewScoreGraphs, roundScores, sinceMajor } from './review-score-graphs';
import type { ReviewAcceptedSeverity, ReviewRunSummary } from './types';

const severity = (major: number, minor: number, trivial: number, complete = true): ReviewAcceptedSeverity => ({
  major,
  minor,
  trivial,
  unknown: 0,
  complete,
});
const run = (
  id: string,
  finished: string,
  counts?: ReviewAcceptedSeverity,
  channel: ReviewRunSummary['channel'] = 'cli',
): ReviewRunSummary => ({
  id,
  channel,
  source: 'producer',
  pull_number: 7,
  source_run_id: id,
  head_sha: 'head',
  reviewer: 'Reviewer',
  scope: 'Selected comparison',
  outcome: 'completed',
  complete: true,
  attributable: true,
  finalized: true,
  found: 0,
  accepted: 0,
  routed: 0,
  fixed: 0,
  started_at: finished,
  finished_at: finished,
  coverage_limits: [],
  accepted_severity: counts,
});

describe('review score graphs', () => {
  it('weights accepted findings, numbers loaded rounds from the total and smooths over three rounds', () => {
    const runs = [
      run('c', '2026-12-03T00:00:00Z', severity(0, 1, 1)),
      run('a', '2026-12-01T00:00:00Z', severity(2, 1, 0)),
      run('b', '2026-12-02T00:00:00Z', severity(0, 0, 0, false)),
      run('d', '2026-12-04T00:00:00Z', severity(1, 0, 0)),
      run('h', '2026-12-04T00:00:00Z', severity(1, 0, 0), 'hosted'),
    ];
    const points = roundScores(runs, 'cli', 6);
    expect(points.map((point) => [point.round, point.score])).toEqual([
      [3, 12],
      [4, undefined],
      [5, 3],
      [6, 5],
    ]);
    expect(points[2].smoothed).toBeCloseTo(7.5);
    expect(points[3].smoothed).toBeCloseTo(4);
  });

  it('plots rounds whose accepted findings are unchanged since capture', () => {
    const split = severity(1, 2, 0);
    const unchanged = {
      ...run('current', '2026-12-05T00:00:00Z', split),
      found: 3,
      accepted: 3,
      current_accepted: 3,
      current_accepted_severity: split,
    };
    expect(roundScores([unchanged], 'cli', 21)).toMatchObject([{ round: 21, score: 9 }]);
    const html = renderToStaticMarkup(
      <ReviewScoreGraphs
        runs={[unchanged]}
        channelTotals={{ hosted: 0, cli: 21, subagent: 0, manual: 0 }}
        partial
        findings={() => null}
      />,
    );
    expect(html).toContain('Latest round 21: 9');
  });

  it('orders displayed rounds by full precision across mixed lanes and offsets', () => {
    const runs = [
      run('latest', '2026-12-03T12:00:00.500100001Z', severity(1, 0, 0)),
      run('hosted', '2026-12-03T12:00:00.500050001Z', severity(5, 0, 0), 'hosted'),
      run('offset', '2026-12-04T01:00:00.5001+13:00', severity(0, 1, 0)),
      { ...run('started', '2026-12-03T12:00:00.500Z', severity(0, 0, 1)), finished_at: '' },
    ];
    expect(roundScores(runs, 'cli', 6).map(({ round, score }) => [round, score])).toEqual([
      [4, 1],
      [5, 2],
      [6, 5],
    ]);
    expect(roundScores(runs, 'hosted', 1).map(({ round, score }) => [round, score])).toEqual([[1, 25]]);
  });

  it('preserves newest-first timeline tie ordering when numbered oldest-first', () => {
    const runs = [
      run('newer', '2026-12-03T00:00:00.500Z', severity(1, 0, 0)),
      run('older', '2026-12-03T13:00:00.500000000+13:00', severity(0, 0, 1)),
    ];
    expect(roundScores(runs, 'cli', 8).map(({ round, score }) => [round, score])).toEqual([
      [7, 1],
      [8, 5],
    ]);
    expect(runs.map(({ id }) => id)).toEqual(['newer', 'older']);
  });

  it('retains unfinalized rounds without scoring provisional accepted counts', () => {
    const normal = run('normal', '2026-12-01T00:00:00Z', severity(2, 0, 0));
    const provisional = {
      ...run('provisional', '2026-12-02T00:00:00Z', severity(1, 0, 0)),
      finalized: false,
      current_accepted: 1,
      current_accepted_severity: severity(1, 0, 0),
    };
    const zero = {
      ...provisional,
      id: 'provisional-zero',
      current_accepted: 0,
      current_accepted_severity: severity(0, 0, 0),
    };
    expect(
      roundScores([provisional, normal], 'cli', 2).map(({ round, score, smoothed }) => [round, score, smoothed]),
    ).toEqual([
      [1, 10, 10],
      [2, undefined, undefined],
    ]);
    expect(roundScores([zero], 'cli', 1)[0].score).toBeUndefined();
  });

  it('excludes unknown accepted severities from scores and trend but preserves finalized zero', () => {
    const unknown = run('unknown', '2026-12-02T00:00:00Z', { ...severity(0, 0, 0), unknown: 1 });
    const known = run('known', '2026-12-01T00:00:00Z', severity(2, 0, 0));
    const zero = run('zero', '2026-12-03T00:00:00Z', severity(0, 0, 0));
    const points = roundScores([zero, unknown, known], 'cli', 3);
    expect(points.map(({ round, score, smoothed }) => [round, score, smoothed])).toEqual([
      [1, 10, 10],
      [2, undefined, undefined],
      [3, 0, 5],
    ]);
    expect(points[1].unrated).toBe(1);
  });

  it('prefers the current accepted split once later decisions changed it', () => {
    const changed = {
      ...run('a', '2026-12-01T00:00:00Z', severity(2, 0, 0)),
      current_accepted_severity: severity(0, 0, 1),
    };
    expect(roundScores([changed], 'cli', 1)[0].score).toBe(1);
  });

  it('does not score a superseded capture split when the current split is incomplete', () => {
    const changed = {
      ...run('a', '2026-12-01T00:00:00Z', severity(2, 0, 0)),
      accepted: 2,
      current_accepted: 1,
      current_accepted_severity: severity(0, 0, 0, false),
    };
    expect(roundScores([changed], 'cli', 1)[0].score).toBeUndefined();
    expect(roundScores([{ ...changed, current_accepted: 2 }], 'cli', 1)[0].score).toBeUndefined();
    expect(roundScores([{ ...changed, current_accepted: 0 }], 'cli', 1)[0].score).toBe(0);
    expect(
      roundScores(
        [{ ...changed, channel: 'hosted', current_accepted: 2, current_accepted_severity: undefined }],
        'hosted',
        1,
      )[0].score,
    ).toBeUndefined();
  });

  it('reports the latest completed round even when its score is unknown', () => {
    const html = renderToStaticMarkup(
      <ReviewScoreGraphs
        runs={[run('a', '2026-12-01T00:00:00Z', severity(2, 0, 0)), run('b', '2026-12-02T00:00:00Z')]}
        channelTotals={{ hosted: 0, cli: 2, subagent: 0, manual: 0 }}
        partial={false}
        findings={() => null}
      />,
    );
    expect(html).toContain('Latest round 2: unknown');
    expect(html).not.toContain('Latest round 1: 10');
    expect(html).toContain('round 1 10, round 2 unknown');
  });

  it('says a round is not finished yet instead of blaming its severities', () => {
    const title = (value: ReviewRunSummary) =>
      renderToStaticMarkup(
        <ReviewScoreGraphs
          runs={[value]}
          channelTotals={{ hosted: 0, cli: 1, subagent: 0, manual: 0 }}
          partial={false}
          findings={() => null}
        />,
      ).match(/title="(Round 1[^"]*)/u)?.[1];
    const unknown = run('a', '2026-12-01T00:00:00Z');
    expect(title({ ...unknown, finalized: false })).toBe('Round 1: not finished yet');
    expect(title(unknown)).toBe('Round 1: severities not fully known');
  });

  it('renders one graph per CodeRabbit lane', () => {
    const html = renderToStaticMarkup(
      <ReviewScoreGraphs
        runs={[run('a', '2026-12-01T00:00:00Z', severity(1, 0, 0))]}
        channelTotals={{ hosted: 0, cli: 1, subagent: 0, manual: 0 }}
        partial={false}
        findings={() => null}
      />,
    );
    expect(html).toContain('Hosted CodeRabbit');
    expect(html).toContain('CLI CodeRabbit');
    expect(html).toContain('Latest round 1: 5');
  });

  it('stacks a bar by severity, keeps a scale for each channel and shows a zero and an unknown round', () => {
    const html = renderToStaticMarkup(
      <ReviewScoreGraphs
        runs={[
          run('zero', '2026-12-04T00:00:00Z', severity(0, 0, 0)),
          run('unknown', '2026-12-03T00:00:00Z'),
          run('small', '2026-12-02T00:00:00Z', severity(0, 1, 1)),
          run('big', '2026-12-01T00:00:00Z', severity(4, 0, 0), 'hosted'),
        ]}
        channelTotals={{ hosted: 1, cli: 3, subagent: 0, manual: 0 }}
        partial={false}
        findings={() => null}
      />,
    );
    const [hosted, cli] = html.split('<figure').slice(1);
    expect(hosted).toContain('style="height:100%"');
    expect(cli).toContain('style="height:100%"');
    expect(cli).toContain('title="Round 1: score 3, 0 major, 1 minor, 1 trivial, average 3.0"');
    expect(cli).toMatch(/score-minor" style="flex-grow:2".*score-trivial" style="flex-grow:1"/u);
    expect(cli).not.toContain('class="score-major"');
    expect([...cli.matchAll(/<b>(.)<\/b>/gu)].map(([, text]) => text)).toEqual(['?', '0']);
  });

  it('keeps stacked severity boundaries and totals proportional, including a one-point segment', () => {
    const html = renderToStaticMarkup(
      <ReviewScoreGraphs
        runs={[
          run('mixed', '2026-12-01T00:00:00Z', severity(4, 5, 1)),
          run('single', '2026-12-02T00:00:00Z', severity(0, 0, 1)),
          run('high', '2026-12-03T00:00:00Z', severity(8, 0, 0)),
        ]}
        channelTotals={{ hosted: 0, cli: 3, subagent: 0, manual: 0 }}
        partial={false}
        findings={() => null}
      />,
    );
    expect(html).toContain('review-score-grid" style="bottom:50%"');
    expect(html).toContain('review-score-bar" style="height:77.5%"');
    expect(html).toMatch(
      /score-major" style="flex-grow:20".*score-minor" style="flex-grow:10".*score-trivial" style="flex-grow:1"/u,
    );
    expect(html).toContain('review-score-bar" style="height:2.5%"');
    expect(html).toContain('review-score-bar" style="height:100%"');

    // The flex weights must distribute all of the plotted height, rather than
    // sharing space with gaps or minimum sizes. The painted separator is not
    // part of layout and leaves the colour visible on a tiny upper segment.
    const css = compactCss(readFileSync(new URL('./review-history.css', import.meta.url), 'utf8'));
    const bar = css.split('.review-score-bar{')[1]!.split('}')[0];
    const segment = css.split('.review-score-bar i{')[1]!.split('}')[0];
    const separator = css.split('.review-score-bar i+i{')[1]?.split('}')[0];
    expect(bar).toContain('gap:0;');
    expect(bar).toContain('min-height:0;');
    expect(segment).toContain('flex:0 0 0;');
    expect(segment).toContain('min-height:0');
    expect(separator).toBe('box-shadow:inset 0 -1px 0 color-mix(in srgb,var(--score-bed) 55%,transparent)');
  });

  it('counts the rounds since the last major, stopping at one it can not judge', () => {
    const say = (counts: (ReviewAcceptedSeverity | undefined)[], partial = false) =>
      sinceMajor(
        roundScores(
          counts.map((split, index) => run(`${index}`, `2026-12-0${index + 1}T00:00:00Z`, split)),
          'cli',
          counts.length,
        ),
        partial,
      );
    const [major, minor] = [severity(2, 0, 0), severity(0, 1, 0)];
    expect(say([minor, major])).toBe('2 major in the latest round');
    expect(say([major, minor])).toBe('No major in the last round');
    expect(say([undefined, minor, minor])).toBe('No major in the last 2 rounds');
    expect(say([minor, minor])).toBe('No major in all 2 rounds');
    expect(say([minor, minor], true)).toBe('No major in the last 2 rounds');
    expect(say([minor])).toBe('No major in the only round');
    expect(say([minor, undefined])).toBeUndefined();
    expect(say([])).toBeUndefined();
  });

  it('says a PR has levelled off, with the reason beside it', () => {
    const text = (average: number) =>
      renderToStaticMarkup(<ReviewLevelledOffLine value={{ rounds: 3, average_score: average }} />).replace(
        /<[^>]*>/gu,
        '',
      );
    expect(text(2 / 3)).toBe('Levelled off No major in the last 3 rounds, average score 0.7');
    expect(text(0)).toContain('average score 0');
  });
  it('says it on the channel that levelled off, not the other one', () => {
    const [hosted, cli] = renderToStaticMarkup(
      <ReviewScoreGraphs
        runs={[
          run('h', '2026-12-04T00:00:00Z', severity(0, 0, 1), 'hosted'),
          run('c', '2026-12-04T00:00:00Z', severity(0, 0, 1)),
        ]}
        channelTotals={{ hosted: 1, cli: 1, subagent: 0, manual: 0 }}
        partial={false}
        levelledOff={{ cli: { rounds: 3, average_score: 0 } }}
        findings={() => null}
      />,
    )
      .split('<figure')
      .slice(1);
    expect(hosted).not.toContain('Levelled off');
    expect(cli).toContain('Levelled off');
  });
});
