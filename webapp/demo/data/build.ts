// Small builders for the demo's made-up data. Times are always relative to the
// frozen demo clock, and identifiers are derived from readable names, so the
// data never changes between runs.
import type {
  Job,
  JobBlocker,
  JobDrop,
  JobStatus,
  NoteKind,
  NoteStatus,
  Presentation,
  Project,
  ProjectMapEntry,
  ProjectPulls,
  ReviewAttemptItem,
  ReviewFinding,
  ReviewPullSummary,
  ReviewRunSummary,
  Worker,
} from '../../src/types';
import type { NextReviewChannel } from '../../src/next-reviews';
import type { ReviewRoundProgress } from '../../src/review-progress';
import type { ReviewRecordHold } from '../../src/review-record-holds';

export const demoNow = '2026-12-15T02:30:00Z';
const nowMillis = Date.parse(demoNow);
export const minutes = (value: number) => new Date(nowMillis + value * 60_000).toISOString().replace('.000Z', 'Z');
export const ago = (value: number) => minutes(-value);
export const hours = 60;
export const days = 24 * 60;

function hex(name: string, length: number): string {
  let out = '';
  for (let block = 0; out.length < length; block++) {
    let hash = 0x811c9dc5 ^ block;
    for (const char of `${block}:${name}`) hash = Math.imul(hash ^ char.codePointAt(0)!, 0x01000193) >>> 0;
    hash = Math.imul(hash ^ (hash >>> 15), 0x2c1b3c6d) >>> 0;
    out += ((hash ^ (hash >>> 13)) >>> 0).toString(16).padStart(8, '0');
  }
  return out.slice(0, length);
}
export const id = (kind: string, name: string) => `${kind}_${hex(`${kind}/${name}`, 32)}`;
export const sha = (name: string) => hex(`commit/${name}`, 40);
export const actor = 'credential_demo';

export type DemoJob = {
  key: string;
  title: string;
  worker?: string;
  status: JobStatus;
  brief: string;
  summary: string;
  next?: string;
  blockers?: JobBlocker[];
  blocker?: string;
  checklist?: [text: string, done: boolean][];
  evidence?: string[];
  updates?: [minutesAgo: number, body: string][];
  finish?: {
    doneWhen: [minutesAgo: number, text: string, worker: string][];
    needsCheck?: boolean;
    result?: { at: number; delivered: string; howChecked: string };
    check?: { at: number; by: string; matches: boolean; note: string };
  };
  // How it closed. Older closed jobs leave it out.
  closed?:
    | { as: 'done'; pick: 'big' | 'small' | 'none' }
    | { as: 'dropped'; reason: JobDrop['reason']; note?: string; replacedBy?: string };
  approved?: string;
  published?: string;
  workstream?: string;
  created: number;
  updated: number;
  createdBy?: Job['created_by'];
  instructionsBy?: Job['instructions_by'];
};
export type DemoNote = {
  key: string;
  worker?: string;
  job?: string;
  phase?: string;
  kind: NoteKind;
  status: NoteStatus;
  reason?: string;
  body: string;
  at: number;
};
export type DemoMessage = {
  key: string;
  from: string;
  to: string;
  body: string;
  at: number;
  kind?: 'report' | 'question';
  state?: 'open' | 'answered' | 'closed';
  closeReason?: string;
  controller?: true;
  attention?: Record<string, unknown>;
  forwardedFrom?: string;
  seen?: boolean;
  acknowledged?: boolean;
  thread: string;
};
export type DemoWorker = {
  key: string;
  name: string;
  retired?: true;
  primary?: string;
  paused?: string;
  role?: string;
  brief?: string;
  // Minutes since last contact; null was never seen, 0 is attached now.
  seen: number | null;
};
export type DemoRun = ReviewRunSummary & { findings: ReviewFinding[] };
export type DemoPull = {
  pull: ReviewPullSummary;
  hosted: ReviewRoundProgress;
  cli: ReviewRoundProgress;
  incoming?: number;
  /** Reviews closed, but full CI waits for this PR’s place in its stack. */
  fullCIWaits?: true;
  /** A saved review record of this PR can’t be read. */
  unreadable?: true;
  /** What such a record holds back, and the choices. */
  recordHolds?: ReviewRecordHold[];
  runs: DemoRun[];
  attempts: ReviewAttemptItem[];
};
export type DemoProject = {
  project: Project;
  tagline: string;
  headings?: Presentation['headings'];
  description: string;
  workers: DemoWorker[];
  jobs: DemoJob[];
  notes: DemoNote[];
  messages: DemoMessage[];
  map: ProjectMapEntry[];
  pullCounts?: ProjectPulls;
  pulls: DemoPull[];
  // Each lane's front of the queue; the first open PR leads unless it says otherwise.
  next?: Partial<Record<'hosted' | 'cli', Partial<NextReviewChannel> & { queued?: false }>>;
  hostedHold?: { pull_number: number; attempt: ReviewAttemptItem };
  hostedCooldownUntil?: string;
  automatic?: { hosted: boolean; cli: boolean; reason?: 'authorizer_unavailable' | 'provider_hold' };
  pausedPulls?: Record<number, string>;
  // How well GitHub is being watched; running unless it says otherwise.
  observer?: 'unavailable' | 'unconfigured';
  // Read answers that are written out in full, by path below the project.
  reads: Record<string, unknown>;
  // Paths whose reads fail, to show the page's own error states.
  failing?: RegExp;
};

// "lantern--demo" can never be a GitHub account: names cannot hold two hyphens
// in a row. A demo link therefore never reaches a real person's repository.
export const repositoryOwner = 'lantern--demo';
export function project(handle: string, name: string): Project & { handle: string } {
  return {
    id: id('project', handle),
    handle,
    name,
    github_repository_id: 1,
    repository: `${repositoryOwner}/${handle}`,
  };
}
export const workerID = (at: string, key: string) => id('worker', `${at}/${key}`);
export const worker = (at: DemoProject, item: DemoWorker): Worker => ({
  id: workerID(at.project.handle!, item.key),
  project_id: at.project.id,
  name: item.name,
  ...(item.retired ? { retired: true } : {}),
});

export function lane(channel: 'hosted' | 'cli', extra: Partial<ReviewRoundProgress> = {}): ReviewRoundProgress {
  return {
    channel,
    configured: true,
    revision: 2,
    epoch: 1,
    closed: false,
    minimum: 1,
    maximum: 4,
    taper: 2,
    used: 0,
    dry: 0,
    tapered: false,
    pending: 0,
    pending_execution: 0,
    pending_adjudication: 0,
    ...extra,
  };
}

type PullInput = {
  number: number;
  title: string;
  extra?: Partial<ReviewPullSummary>;
  hosted?: Partial<ReviewRoundProgress>;
  cli?: Partial<ReviewRoundProgress>;
  incoming?: number;
  /** Reviews closed, but full CI waits for this PR’s place in its stack. */
  fullCIWaits?: true;
  /** A saved review record of this PR can’t be read. */
  unreadable?: true;
  recordHolds?: ReviewRecordHold[];
  runs?: DemoRun[];
  attempts?: ReviewAttemptItem[];
};
export const headOf = (at: string, number: number) => sha(`${at}/${number}/head`);
export const baseOf = (at: string) => sha(`${at}/main`);
export function pull(at: string, input: PullInput): DemoPull {
  const runs = input.runs ?? [];
  const attempts = input.attempts ?? [];
  // Like the server, a channel counts completed reviews only; run_count holds every record.
  const count = (channel: string) =>
    runs.filter((run) => run.channel === channel && run.outcome === 'completed').length;
  return {
    pull: {
      number: input.number,
      title: input.title,
      state: 'open',
      head_sha: headOf(at, input.number),
      base_ref: 'main',
      base_sha: baseOf(at),
      ci_state: 'success',
      mergeability: 'mergeable',
      merge_status: { state: 'ready', reason: 'github_clean' },
      observation: {
        state: 'current',
        checked_at: ago(1),
        ci_checked_at: ago(1),
        ci_gate_state: 'success',
        ci_required_checks: 4,
        ci_failed_checks: 0,
      },
      diff: { files: 12, additions: 240, deletions: 61 },
      complete: true,
      run_count: runs.length,
      run_counts: { hosted: count('hosted'), cli: count('cli'), subagent: count('subagent'), manual: count('manual') },
      attempt_count: attempts.length,
      recent_runs: runs.map(({ findings: _, ...run }) => run),
      latest_attempts: attempts.map(({ source: _, ...attempt }) => attempt),
      ...input.extra,
    },
    hosted: lane('hosted', input.hosted),
    cli: lane('cli', input.cli),
    ...(input.incoming === undefined ? {} : { incoming: input.incoming }),
    ...(input.fullCIWaits ? { fullCIWaits: input.fullCIWaits } : {}),
    ...(input.unreadable ? { unreadable: input.unreadable } : {}),
    ...(input.recordHolds ? { recordHolds: input.recordHolds } : {}),
    runs,
    attempts,
  };
}

const samples: [title: string, detail: string, severity: ReviewFinding['severity']][] = [
  [
    'Saved position is lost when the article reloads',
    'The scroll offset is written before the new layout is measured, so a reload can restore the wrong place.',
    'high',
  ],
  ['Missing check for an empty feed', 'An empty feed reaches the renderer and shows a blank page.', 'medium'],
  [
    'Retry has no upper limit',
    'A server that keeps refusing is asked again forever. Stop after a few tries.',
    'medium',
  ],
  ['Label is read twice by screen readers', 'The icon and the text both carry the same name.', 'low'],
  ['Unused helper left behind', 'Nothing calls this function after the change.', 'info'],
  ['Stale cache entry can leak another reader’s list', 'The cache key leaves out the account.', 'high'],
  ['Date is formatted in the server’s time zone', 'Readers in other zones can see the wrong day.', 'unknown'],
];
export function finding(name: string, index: number, extra: Partial<ReviewFinding> = {}): ReviewFinding {
  const [title, detail, severity] = samples[index % samples.length];
  return {
    source_finding_id: `${name}-${index + 1}`,
    title,
    detail,
    severity,
    display_severity: severity,
    disposition: 'rejected',
    decision_reason: 'Cannot happen here: the caller already checks this.',
    actor,
    decided_at: ago(30),
    fix_sha: '',
    proof_note: '',
    resolved_at: '',
    ...extra,
  };
}

const splitOf = {
  critical: 'major',
  high: 'major',
  medium: 'minor',
  low: 'minor',
  info: 'trivial',
  unknown: 'unknown',
} as const;
type RunInput = {
  minutesAgo: number;
  took?: number;
  found?: number;
  accepted?: number;
  routed?: number;
  // Accepted findings whose fix has not landed.
  unfixed?: number;
  undecided?: boolean;
  source?: string;
  findings?: ReviewFinding[];
} & Partial<Omit<ReviewRunSummary, 'found' | 'accepted' | 'routed' | 'source'>>;
export function run(at: string, number: number, channel: ReviewRunSummary['channel'], input: RunInput): DemoRun {
  const { minutesAgo, took = 9, found = 0, accepted = 0, routed = 0, unfixed = 0, undecided, ...rest } = input;
  const name = `${at}/${number}/${channel}/${minutesAgo}`;
  const findings =
    input.findings ??
    Array.from({ length: found }, (_, index) => {
      const decided_at = ago(minutesAgo * 0.75);
      if (undecided)
        return finding(name, index, { disposition: 'unadjudicated', decision_reason: '', actor: '', decided_at: '' });
      if (index < accepted) {
        const fixed = index >= unfixed;
        return finding(name, index, {
          disposition: 'accepted',
          decided_at,
          decision_reason: 'Real, and a reader would notice it.',
          ...(fixed
            ? { fix_sha: sha(`${name}/fix`), proof_note: 'Covered by a new test.', resolved_at: ago(minutesAgo / 2) }
            : {}),
        });
      }
      if (index < accepted + routed)
        return finding(name, index, {
          disposition: 'routed',
          decided_at,
          decision_reason: 'Belongs with the search work.',
          route: {
            id: id('review_route', `${name}/${index}`),
            target_pull_number: number + 1,
            revision: 1,
            state: 'active',
            disposition: 'unadjudicated',
            reason: '',
            actor: '',
            decided_at: '',
            fix_sha: '',
            proof_note: '',
            fixed_at: '',
          },
        });
      return finding(name, index, { decided_at });
    });
  const { source, findings: _, ...summary } = rest;
  const split = { major: 0, minor: 0, trivial: 0, unknown: 0, complete: true };
  for (const { disposition, display_severity } of findings)
    if (disposition === 'accepted') split[splitOf[display_severity ?? 'unknown']]++;
  return {
    source: source ?? 'native-executor',
    id: id('review_run', name),
    pull_number: number,
    source_run_id: id('review_evidence', name),
    channel,
    head_sha: headOf(at, number),
    reviewer: channel === 'subagent' ? 'Subagent' : channel === 'manual' ? 'Robin' : 'CodeRabbit',
    scope: 'full',
    outcome: 'completed',
    attributable: true,
    complete: true,
    started_at: ago(minutesAgo + took),
    finished_at: ago(minutesAgo),
    found,
    accepted,
    routed,
    finalized: !undecided,
    fixed: accepted - unfixed,
    coverage_limits: [],
    // Only FireController's own Hosted and CLI rounds know the size they reviewed.
    ...(source || (channel !== 'hosted' && channel !== 'cli')
      ? {}
      : { files: 12 + (number % 30), lines: { additions: 240 + minutesAgo, deletions: 61 + number } }),
    ...(undecided
      ? {}
      : {
          current_accepted: accepted,
          current_accepted_severity: split,
          current_pending_fixes: unfixed,
          current_routed: routed,
        }),
    ...summary,
    findings,
  };
}

type AttemptInput = { name?: string; minutesAgo: number; finished?: number } & Partial<ReviewAttemptItem>;
export function attempt(
  at: string,
  number: number,
  channel: ReviewAttemptItem['channel'],
  state: ReviewAttemptItem['state'],
  { name = '', minutesAgo, finished, ...extra }: AttemptInput,
): ReviewAttemptItem {
  return {
    source: 'native-executor',
    source_attempt_id: id('review_attempt', `${at}/${number}/${channel}/${name}`),
    channel,
    head_sha: headOf(at, number),
    state,
    started_at: ago(minutesAgo),
    finished_at: finished === undefined ? '' : ago(finished),
    duration_seconds: finished === undefined ? null : (minutesAgo - finished) * 60,
    source_run_id: '',
    trigger_id: '',
    provider_review_id: '',
    ...extra,
  };
}
// The attempt a finished run came from.
export const attemptOf = (at: string, item: DemoRun): ReviewAttemptItem => ({
  ...attempt(at, item.pull_number, item.channel, 'completed', { name: item.id, minutesAgo: 0 }),
  started_at: item.started_at,
  finished_at: item.finished_at,
  duration_seconds: (Date.parse(item.finished_at) - Date.parse(item.started_at)) / 1000,
  source_run_id: item.source_run_id,
  ...(item.channel === 'hosted' ? { trigger_id: '4100000001', provider_review_id: '4100000002' } : {}),
});
