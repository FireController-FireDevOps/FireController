import { useState, type KeyboardEvent, type MouseEvent, type ReactNode } from 'react';
import { DetailJoin } from './detail-separator';
import { RelativeTime } from './relative-time';
import type {
  ReviewAcceptedSeverity,
  ReviewChannel,
  ReviewLevelledOff,
  ReviewLevelledOffChannels,
  ReviewRunCounts,
  ReviewRunSummary,
} from './types';

// Accepted-finding score per review round: major 5, minor 2, trivial 1.
// Weights from the user, 23 Dec 2026.
export const SCORE_WEIGHTS = { major: 5, minor: 2, trivial: 1 } as const;
const SMOOTHING_ROUNDS = 3;

type Severity = keyof typeof SCORE_WEIGHTS;
const severities: [Severity, name: string][] = [
  ['major', 'Major'],
  ['minor', 'Minor'],
  ['trivial', 'Trivial'],
];

export interface RoundScore {
  round: number;
  run: ReviewRunSummary;
  /** Accepted findings by severity. All zero when the score is undefined. */
  counts: Record<Severity, number>;
  /** Undefined when the run's accepted severities are not fully known. */
  score?: number;
  unrated: number;
  finalized: boolean;
  smoothed?: number;
}

// The service sends a current split with every current accepted count, changed
// or not (enrichTimelineSeverity). A count without one can't be split.
export function acceptedSeverityForDisplay(run: ReviewRunSummary): ReviewAcceptedSeverity | undefined {
  const current = run.current_accepted_severity;
  if (current?.complete) return current;
  if (run.current_accepted !== undefined) return undefined;
  return run.accepted_severity?.complete ? run.accepted_severity : undefined;
}

function compareRoundTimes(left: string, right: string): number {
  const a = Date.parse(left);
  const b = Date.parse(right);
  if (!Number.isFinite(a) || !Number.isFinite(b)) return 0;
  if (a !== b) return a - b;

  // Date.parse truncates UTC and offset timestamps to milliseconds. Break a
  // same-millisecond tie with the remaining RFC 3339 nanosecond digits.
  const fraction = (time: string) => /\.(\d{1,9})(?:Z|[+-]\d{2}:\d{2})$/.exec(time)?.[1] ?? '';
  const nanos = (time: string) => Number(fraction(time).padEnd(9, '0').slice(3));
  return nanos(left) - nanos(right);
}

export function roundScores(runs: readonly ReviewRunSummary[], channel: ReviewChannel, total: number): RoundScore[] {
  const completed = runs
    .filter((run) => run.channel === channel && run.outcome === 'completed')
    // The archive is newest-first; reverse before the stable sort so equal
    // instants use the same retained ordering as the history rows.
    .reverse()
    .sort((a, b) => compareRoundTimes(a.finished_at || a.started_at, b.finished_at || b.started_at));
  // Loaded runs are the newest ones; number them from the channel's total.
  const first = Math.max(1, total - completed.length + 1);
  const points: RoundScore[] = completed.map((run, index) => {
    const counts = acceptedSeverityForDisplay(run);
    let score: number | undefined;
    if (run.finalized && (counts?.unknown ?? 0) === 0) {
      if (run.current_accepted === 0) score = 0;
      else if (counts)
        score =
          counts.major * SCORE_WEIGHTS.major +
          counts.minor * SCORE_WEIGHTS.minor +
          counts.trivial * SCORE_WEIGHTS.trivial;
    }
    return {
      round: first + index,
      run,
      counts:
        score && counts
          ? { major: counts.major, minor: counts.minor, trivial: counts.trivial }
          : { major: 0, minor: 0, trivial: 0 },
      score,
      unrated: counts?.unknown ?? 0,
      finalized: run.finalized,
    };
  });
  points.forEach((point, index) => {
    const window = points
      .slice(Math.max(0, index - SMOOTHING_ROUNDS + 1), index + 1)
      .flatMap((item) => (item.score === undefined ? [] : [item.score]));
    if (point.score !== undefined && window.length) point.smoothed = window.reduce((a, b) => a + b, 0) / window.length;
  });
  return points;
}

function niceStep(raw: number): number {
  const power = 10 ** Math.floor(Math.log10(raw));
  return [1, 2, 5, 10].map((factor) => factor * power).find((step) => step >= raw) ?? 10 * power;
}

function describe({ round, score, counts, smoothed = 0, finalized }: RoundScore): string {
  if (score === undefined) return `Round ${round}: ${finalized ? 'severities not fully known' : 'not finished yet'}`;
  const split = severities.map(([severity]) => `${counts[severity]} ${severity}`).join(', ');
  return `Round ${round}: score ${score}, ${split}, average ${smoothed.toFixed(1)}`;
}

/** The rounds since the last major, for one channel. An unknown round ends the count. */
export function sinceMajor(points: RoundScore[], partial: boolean): string | undefined {
  const latest = points.at(-1);
  if (latest?.score !== undefined && latest.counts.major) return `${latest.counts.major} major in the latest round`;
  const stop = points.map((point) => point.score === undefined || point.counts.major > 0).lastIndexOf(true);
  const clean = points.length - 1 - stop;
  if (!clean) return undefined;
  if (stop < 0 && !partial) return clean === 1 ? 'No major in the only round' : `No major in all ${clean} rounds`;
  return `No major in the last ${clean === 1 ? 'round' : `${clean} rounds`}`;
}

/** The unselected slider exposes the latest round as its current value. */
export function adjacentScoreIndex(picked: number, last: number, by: number): number {
  return (picked < 0 ? last : picked) + by;
}

function togglesRound(key: string): boolean {
  return key === 'Enter' || key === ' ';
}

export function scoreKeyIndex(key: string, picked: number, last: number): number | undefined {
  if (togglesRound(key)) return picked < 0 ? last : picked;
  if (key === 'Home') return 0;
  if (key === 'End') return last;
  if (key === 'ArrowLeft' || key === 'ArrowDown') return adjacentScoreIndex(picked, last, -1);
  if (key === 'ArrowRight' || key === 'ArrowUp') return adjacentScoreIndex(picked, last, 1);
  return undefined;
}

function Bars({
  title,
  points,
  picked,
  pick,
}: {
  title: string;
  points: RoundScore[];
  picked: number;
  pick(index: number): void;
}) {
  const max = Math.max(3, ...points.map((point) => point.score ?? 0));
  const step = niceStep(max / 3);
  const top = Math.ceil(max / step) * step;
  const ticks = Array.from({ length: Math.round(top / step) + 1 }, (_, index) => index * step);
  const last = points.length - 1;
  // Every round up to 14, then every fifth, so the numbers never touch.
  const labelled = (index: number) =>
    last < 14 || index === last || ((index === 0 || points[index].round % 5 === 0) && last - index >= 3);
  const average = points.flatMap(({ smoothed }, index) =>
    smoothed === undefined ? [] : [`${index + 0.5},${top - smoothed}`],
  );
  // The whole plot takes the tap, so a narrow bar is as easy to hit as a wide one.
  const tap = (event: MouseEvent<HTMLDivElement>) => {
    const box = event.currentTarget.getBoundingClientRect();
    const index = Math.floor(((event.clientX - box.left) / box.width) * points.length);
    pick(Math.min(last, Math.max(0, index)));
  };
  const move = (event: KeyboardEvent) => {
    const next = scoreKeyIndex(event.key, picked, last);
    if (next === undefined) return;
    event.preventDefault();
    if (points[next] && (next !== picked || togglesRound(event.key))) pick(next);
  };
  const current = points[picked] ?? points[last];
  return (
    <div className="review-score-chart">
      <div className="review-score-scale" aria-hidden="true">
        {ticks.map((tick) => (
          <span key={tick} style={{ bottom: `${(tick / top) * 100}%` }}>
            {tick}
          </span>
        ))}
      </div>
      <div
        className="review-score-plot"
        role="slider"
        tabIndex={0}
        aria-label={`${title} accepted-finding score by round: ${points
          .map((point) => `round ${point.round} ${point.score ?? 'unknown'}`)
          .join(', ')}`}
        aria-valuemin={points[0].round}
        aria-valuemax={points[last].round}
        aria-valuenow={current.round}
        aria-valuetext={describe(current)}
        onClick={tap}
        onKeyDown={move}
      >
        {ticks.map((tick) => (
          <i key={tick} className="review-score-grid" style={{ bottom: `${(tick / top) * 100}%` }} />
        ))}
        {points.map((point, index) => (
          <div
            key={point.round}
            className={`review-score-round${index === picked ? ' review-score-picked' : ''}`}
            title={describe(point)}
          >
            {point.score ? (
              <span className="review-score-bar" style={{ height: `${(point.score / top) * 100}%` }}>
                {severities.map(
                  ([severity]) =>
                    point.counts[severity] > 0 && (
                      <i
                        key={severity}
                        className={`score-${severity}`}
                        style={{ flexGrow: point.counts[severity] * SCORE_WEIGHTS[severity] }}
                      />
                    ),
                )}
              </span>
            ) : (
              <b>{point.score ?? '?'}</b>
            )}
          </div>
        ))}
        {average.length > 1 && (
          <svg viewBox={`0 0 ${points.length} ${top}`} preserveAspectRatio="none" aria-hidden="true">
            <polyline className="review-score-halo" points={average.join(' ')} />
            <polyline points={average.join(' ')} />
          </svg>
        )}
      </div>
      <div className="review-score-axis" aria-hidden="true">
        {points.map((point, index) => (
          <span key={point.round}>{labelled(index) && <em>{point.round}</em>}</span>
        ))}
      </div>
    </div>
  );
}

function ScoreGraph({
  title,
  points,
  partial,
  levelledOff,
  findings,
}: {
  title: string;
  points: RoundScore[];
  partial: boolean;
  levelledOff?: ReviewLevelledOff;
  findings(run: ReviewRunSummary): ReactNode;
}) {
  // Kept by run, so loading earlier rounds can't move it to another round.
  const [open, setOpen] = useState<string>();
  const picked = points.findIndex(({ run }) => run.id === open);
  const shown = points[picked];
  const latest = points.at(-1);
  const since = sinceMajor(points, partial);
  const pick = (index: number) => setOpen(points[index].run.id);
  return (
    <figure className="review-score-graph">
      <figcaption>
        <h4>{title}</h4>
        <span>
          {latest
            ? `Latest round ${latest.round}: ${
                latest.score === undefined ? 'unknown' : `${latest.score} ${latest.score === 1 ? 'point' : 'points'}`
              }`
            : 'No scored rounds yet'}
        </span>
        {levelledOff ? <ReviewLevelledOffLine value={levelledOff} /> : since && <strong>{since}</strong>}
      </figcaption>
      {points.length ? (
        <Bars
          title={title}
          points={points}
          picked={picked}
          pick={(index) => (index === picked ? setOpen(undefined) : pick(index))}
        />
      ) : (
        <p className="empty-line">No completed rounds.</p>
      )}
      {shown && (
        <div className="review-score-detail">
          <div className="review-score-detail-head">
            <h5>Round {shown.round}</h5>
            <span>
              <DetailJoin
                parts={[
                  <RelativeTime key="when" value={shown.run.started_at || shown.run.finished_at} />,
                  `Found: ${shown.run.found}`,
                  `Accepted: ${shown.finalized ? (shown.run.current_accepted ?? shown.run.accepted) : '?'}`,
                  !!shown.run.current_routed && `Routed: ${shown.run.current_routed}`,
                ]}
              />
            </span>
            <div>
              <button type="button" disabled={picked === 0} aria-label="Earlier round" onClick={() => pick(picked - 1)}>
                ←
              </button>
              <button
                type="button"
                disabled={picked === points.length - 1}
                aria-label="Later round"
                onClick={() => pick(picked + 1)}
              >
                →
              </button>
              <button type="button" onClick={() => setOpen(undefined)}>
                Close
              </button>
            </div>
          </div>
          {findings(shown.run)}
        </div>
      )}
    </figure>
  );
}

/** Advice that a channel's recent rounds found little. The service decides it, so agents read the same thing. */
export function ReviewLevelledOffLine({ value }: { value: ReviewLevelledOff }) {
  return (
    <span className="review-levelled-off">
      <strong>Levelled off</strong> No major in the last {value.rounds} rounds, average score{' '}
      {Number(value.average_score.toFixed(1))}
    </span>
  );
}

/** Hosted and CLI find different kinds of problems, so they never share a graph or a scale. */
export function ReviewScoreGraphs({
  runs,
  channelTotals,
  partial,
  levelledOff,
  findings,
}: {
  runs: readonly ReviewRunSummary[];
  channelTotals: ReviewRunCounts;
  partial: boolean;
  levelledOff?: ReviewLevelledOffChannels;
  /** What one round found, shown when its bar is picked. */
  findings(run: ReviewRunSummary): ReactNode;
}) {
  const hosted = roundScores(runs, 'hosted', channelTotals.hosted);
  const cli = roundScores(runs, 'cli', channelTotals.cli);
  if (!hosted.length && !cli.length) return null;
  // Earlier rounds can be missing from one channel only.
  const missing = (points: RoundScore[]) => partial && points.length > 0 && points[0].round > 1;
  return (
    <div className="review-score-graphs">
      <p className="review-score-key">
        <span>Accepted findings per round:</span>
        {severities.map(([severity, name]) => (
          <span key={severity}>
            <i className={`score-${severity}`} />
            {name}, {SCORE_WEIGHTS[severity]} {severity === 'trivial' ? 'point' : 'points'}
          </span>
        ))}
        <span>
          <i className="score-average" />
          {SMOOTHING_ROUNDS}-round average
        </span>
        {partial && <span>Shows only the rounds loaded below.</span>}
      </p>
      <div className="review-score-graph-row">
        <ScoreGraph
          title="Hosted CodeRabbit"
          points={hosted}
          partial={missing(hosted)}
          levelledOff={levelledOff?.hosted}
          findings={findings}
        />
        <ScoreGraph
          title="CLI CodeRabbit"
          points={cli}
          partial={missing(cli)}
          levelledOff={levelledOff?.cli}
          findings={findings}
        />
      </div>
    </div>
  );
}
