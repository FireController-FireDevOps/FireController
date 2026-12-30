// Every demo project. The switcher shows the first four; the queue-front
// projects open from the demo index, because only one PR can lead a queue.
import type { NextReviewChannel } from '../../src/next-reviews';
import { ago, attempt, minutes, project, pull, type DemoProject } from './build';
import { gallery } from './gallery';
import { lantern } from './lantern';

const blank = (handle: string, name: string): DemoProject => ({
  project: project(handle, name),
  tagline: 'Made-up data',
  description: '',
  workers: [],
  jobs: [],
  notes: [],
  messages: [],
  map: [],
  pulls: [],
  reads: {},
});
const plain = (handle: string): DemoProject['pulls'] => [
  pull(handle, { number: 11, title: 'First in the queue', extra: { queue_position: 1 } }),
  pull(handle, {
    number: 12,
    title: 'Second in the queue',
    extra: { queue_position: 2 },
    attempts: [attempt(handle, 12, 'cli', 'cancelled', { minutesAgo: 50, finished: 49 })],
  }),
];

type Front = Partial<NextReviewChannel>;
const held = (reason: string): Front => ({ pull_number: 11, state: 'held', reason, checked_at: ago(2) });
const fronts: [title: string, hosted: Front, cli: Front][] = [
  [
    'Up next, ready to request',
    { pull_number: 11, state: 'ready', selection: 'automatic' },
    { pull_number: 11, state: 'ready', selection: 'manual' },
  ],
  [
    'Already tried, order being checked',
    { pull_number: 11, state: 'ready', selection: 'retained' },
    held('local_queue_position'),
  ],
  ['Paused', { state: 'held', reason: 'reviews_paused' }, { pull_number: 11, state: 'held', reason: 'reviews_paused' }],
  [
    'CLI quota used up',
    { state: 'held', reason: 'restore_recovery_held' },
    { state: 'held', reason: 'cli_quota_wait', account_wait: 'quota', account_retry_at: minutes(52) },
  ],
  ['CLI account busy elsewhere', { state: 'unknown' }, { state: 'held', account_wait: 'busy' }],
  [
    'CLI account busy here',
    held('source_obligations_pending'),
    { state: 'held', account_wait: 'busy', busy_pull_number: 12 },
  ],
  ['Earlier work unchecked, findings pending', held('source_obligations_unavailable'), held('routed_findings_pending')],
  ['Results by hand, results pending', held('external_hosted_pending'), held('review_evidence_pending')],
  ['Unread review, quota', held('hosted_capture_needs_attention'), held('cli_quota_wait')],
  ['Fixes pending, too many files', held('review_fixes_pending'), held('project_file_limit')],
  ['Behind its parent PR', held('predecessor_unfinished'), held('predecessor_unfinished')],
];
// Each of these also shows one of the backup summaries.
const backups: { local: object; offsite: object[] }[] = [
  { local: { state: 'running', last_success_at: ago(300) }, offsite: [] },
  { local: { state: 'unknown' }, offsite: [] },
  { local: { state: 'unconfigured' }, offsite: [] },
  { local: { state: 'healthy', last_success_at: ago(35) }, offsite: [{ label: 'Second copy', state: 'unconfigured' }] },
];
// Some also show why automatic reviews are off, or GitHub going unwatched.
const schedules: Partial<DemoProject>[] = [
  { automatic: { hosted: true, cli: false } },
  { automatic: { hosted: false, cli: false, reason: 'authorizer_unavailable' } },
  { automatic: { hosted: false, cli: false, reason: 'provider_hold' } },
  { observer: 'unavailable' },
  { observer: 'unconfigured' },
];
const queueFronts = fronts.map(([title, hosted, cli], index): DemoProject => {
  const handle = `queue-front-${index + 1}`;
  const backup = backups[index];
  return {
    ...blank(handle, title),
    pulls: plain(handle),
    next: { hosted, cli },
    ...schedules[index],
    reads: backup ? { 'backup-health': { version: 1, checked_at: ago(1), ...backup } } : {},
  };
});

const orderOnly = blank('stored-order', 'Stored order only');
orderOnly.pulls = [
  pull('stored-order', { number: 11, title: 'First in the queue', extra: { queue_position: 1 } }),
  pull('stored-order', {
    number: 12,
    title: 'Last round waiting, stage not reported',
    extra: { queue_position: 2 },
    hosted: { maximum: 1, pending: 1, pending_execution: undefined, pending_adjudication: undefined },
    cli: { maximum: 1, pending: 1, pending_execution: undefined, pending_adjudication: undefined },
  }),
];
orderOnly.next = {
  hosted: { pull_number: 11, state: 'ready', selection: 'automatic' },
  cli: { pull_number: 11, state: 'ready', selection: 'automatic' },
};

const failing: DemoProject = {
  ...blank('reads-fail', 'Reads that fail'),
  pulls: plain('reads-fail'),
  failing: /^(?!presentation|browser-session|$)/u,
};
const progressFails: DemoProject = {
  ...blank('progress-fails', 'Review progress fails to load'),
  pulls: [
    pull('progress-fails', {
      number: 11,
      title: 'Stopped by a rate limit',
      extra: { queue_position: 1 },
      attempts: (['hosted', 'cli'] as const).map((channel) =>
        attempt('progress-fails', 11, channel, 'held', {
          minutesAgo: 20,
          finished: 18,
          reason: channel === 'hosted' ? 'hosted_allowance_cooldown' : 'allowance_exhausted',
        }),
      ),
    }),
  ],
  failing: /^reviews\/rounds\/progress/u,
};
const empty = blank('empty', 'Nothing here yet');

export const projects: DemoProject[] = [lantern, gallery, empty, failing, progressFails, orderOnly, ...queueFronts];
export const switcherProjects = 4;
