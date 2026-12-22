import type {
  ReviewAcceptedSeverity,
  ReviewChannel,
  ReviewLevelledOff,
  ReviewRunCounts,
  ReviewRunSummary,
} from './types';

// Accepted-finding score per review round: major 5, minor 2, trivial 1.
// Weights from the user, 23 Dec 2026.
export const SCORE_WEIGHTS = { major: 5, minor: 2, trivial: 1 } as const;
const SMOOTHING_ROUNDS = 3;

export interface RoundScore {
  round: number;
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

const WIDTH = 480;
const HEIGHT = 160;
const PAD = { left: 34, right: 12, top: 12, bottom: 26 };

function niceStep(raw: number): number {
  const power = 10 ** Math.floor(Math.log10(raw));
  return [1, 2, 5, 10].map((factor) => factor * power).find((step) => step >= raw) ?? 10 * power;
}

function ScoreGraph({ title, points }: { title: string; points: RoundScore[] }) {
  const scored = points.filter((point) => point.score !== undefined);
  const max = Math.max(3, ...scored.map((point) => point.score ?? 0));
  const step = niceStep(max / 3);
  const top = Math.ceil(max / step) * step;
  const plotW = WIDTH - PAD.left - PAD.right;
  const plotH = HEIGHT - PAD.top - PAD.bottom;
  const x = (index: number) => PAD.left + (points.length <= 1 ? plotW / 2 : (index / (points.length - 1)) * plotW);
  const y = (value: number) => PAD.top + plotH - (value / top) * plotH;
  const line = points
    .map((point, index) => (point.smoothed === undefined ? undefined : `${x(index)},${y(point.smoothed)}`))
    .filter(Boolean)
    .join(' ');
  const latest = points.at(-1);
  const ticks = Array.from({ length: Math.round(top / step) + 1 }, (_, index) => index * step);
  const labelEvery = Math.max(1, Math.ceil(points.length / 8));
  return (
    <figure className="review-score-graph">
      <figcaption>
        <span className="review-score-title">{title}</span>
        <span className="review-score-latest">
          {latest ? `Latest round ${latest.round}: ${latest.score ?? 'unknown'}` : 'No scored rounds yet'}
        </span>
      </figcaption>
      {points.length ? (
        <svg
          viewBox={`0 0 ${WIDTH} ${HEIGHT}`}
          role="img"
          aria-label={`${title} accepted-finding score by round: ${points
            .map((point) => `round ${point.round} ${point.score ?? 'unknown'}`)
            .join(', ')}`}
        >
          {ticks.map((tick) => (
            <g key={tick} className="review-score-grid">
              <line x1={PAD.left} x2={WIDTH - PAD.right} y1={y(tick)} y2={y(tick)} />
              <text x={PAD.left - 6} y={y(tick)} dy="0.32em" textAnchor="end">
                {tick}
              </text>
            </g>
          ))}
          {points.map((point, index) =>
            index % labelEvery === 0 || index === points.length - 1 ? (
              <text key={point.round} className="review-score-axis" x={x(index)} y={HEIGHT - 8} textAnchor="middle">
                {point.round}
              </text>
            ) : null,
          )}
          {line && <polyline className="review-score-line" points={line} />}
          {points.map((point, index) => (
            <g key={point.round} className="review-score-point">
              <title>
                {point.score === undefined
                  ? `Round ${point.round}: ${point.finalized ? 'severities not fully known' : 'not finished yet'}`
                  : `Round ${point.round}: score ${point.score}` +
                    (point.smoothed !== undefined ? ` · trend ${point.smoothed.toFixed(1)}` : '') +
                    (point.unrated ? ` · ${point.unrated} unrated not scored` : '')}
              </title>
              {point.score === undefined ? (
                <text className="review-score-unknown" x={x(index)} y={y(0) - 4} textAnchor="middle">
                  ?
                </text>
              ) : (
                <circle cx={x(index)} cy={y(point.score)} r={4} />
              )}
              <rect className="review-score-hit" x={x(index) - 10} y={PAD.top} width={20} height={plotH} />
            </g>
          ))}
        </svg>
      ) : (
        <p className="review-empty">No completed rounds.</p>
      )}
    </figure>
  );
}

/** Advice that recent rounds found little. The service decides it, so agents read the same thing. */
export function ReviewLevelledOffLine({ value }: { value: ReviewLevelledOff }) {
  return (
    <p className="review-levelled-off">
      <strong>Levelled off</strong> No major in the last {value.rounds} rounds, average score{' '}
      {Number(value.average_score.toFixed(1))}
    </p>
  );
}

export function ReviewScoreGraphs({
  runs,
  channelTotals,
  partial,
}: {
  runs: readonly ReviewRunSummary[];
  channelTotals: ReviewRunCounts;
  partial: boolean;
}) {
  const hosted = roundScores(runs, 'hosted', channelTotals.hosted);
  const cli = roundScores(runs, 'cli', channelTotals.cli);
  if (!hosted.length && !cli.length) return null;
  return (
    <div className="review-score-graphs">
      <p className="small-label">
        Accepted-finding score per round (major {SCORE_WEIGHTS.major}, minor {SCORE_WEIGHTS.minor}, trivial{' '}
        {SCORE_WEIGHTS.trivial}); the line is a {SMOOTHING_ROUNDS}-round average.
        {partial && ' Shows only the rounds loaded below.'}
      </p>
      <div className="review-score-graph-row">
        <ScoreGraph title="Hosted CodeRabbit" points={hosted} />
        <ScoreGraph title="CLI CodeRabbit" points={cli} />
      </div>
    </div>
  );
}
