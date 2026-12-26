import { QueryClient, QueryObserver, type QueryKey } from '@tanstack/react-query';
import { describe, expect, it } from 'vitest';
import { ApiError } from './api';
import { projectEventTypes } from './project-event-types';
import { refreshProjectMetadata } from './project-metadata';
import { validMetadataPage } from './presentation';
import type { ProjectMetadataEvent, ProjectMetadataPage } from './types';

const key = ['fc', 'session', 'instance', 'project', 'worker'];
const page = (items: Pick<ProjectMetadataEvent, 'event_type' | 'resource_id'>[]): ProjectMetadataPage => ({
  items: items.map((item, i) => ({ ...item, revision: 2, event_cursor: `cursor_${i}` })),
  event_cursor: 'end_cursor',
  has_more: false,
});
function fixture() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity, gcTime: Infinity } },
  });
  const counts = new Map<string, number>(),
    subscriptions: (() => void)[] = [];
  const add = (suffix: QueryKey, active = true, prefix: QueryKey = key, readError?: Error) => {
    const queryKey = [...prefix, ...suffix],
      id = JSON.stringify(queryKey);
    client.setQueryData(queryKey, 'old');
    counts.set(id, 0);
    if (active)
      subscriptions.push(
        new QueryObserver(client, {
          queryKey,
          queryFn: async () => {
            counts.set(id, counts.get(id)! + 1);
            if (readError) throw readError;
            return 'committed';
          },
        }).subscribe(() => {}),
      );
    return { reads: () => counts.get(id), state: () => client.getQueryState(queryKey) };
  };
  return {
    client,
    add,
    close: () => {
      subscriptions.forEach((stop) => stop());
      client.clear();
    },
  };
}

describe('live private project views', () => {
  it.each([
    ['worker.pause_changed', 'worker-pause', 'worker-primary-history'],
    ['worker.primary_job_changed', 'worker-primary', 'worker-pause-history'],
    ['note.updated', 'note', 'note-revision'],
    ['map.entry_updated', 'map', 'map-revision'],
    ['job.checklist_replaced', 'checklist', 'job-log'],
  ] as const)(
    'refreshes every open history cursor for just the affected record on %s',
    async (event_type, domain, other) => {
      const f = fixture();
      const history = domain + '-history';
      const first = f.add([history, 'one', '']);
      const next = f.add([history, 'one', 'cursor']);
      const closed = f.add([history, 'one', 'old'], false);
      const unrelated = [
        f.add([history, 'two', '']),
        f.add([other, 'one', '1']),
        f.add([history, 'one', ''], true, ['another-session']),
      ];
      try {
        await refreshProjectMetadata(
          f.client,
          key,
          page([{ event_type, resource_id: 'one' }]),
          new AbortController().signal,
        );
        expect(first.reads()).toBe(1);
        expect(next.reads()).toBe(1);
        expect(closed.reads()).toBe(0);
        expect(closed.state()?.isInvalidated).toBe(true);
        for (const query of unrelated) expect(query.reads()).toBe(0);
      } finally {
        f.close();
      }
    },
  );

  it('refreshes role briefs on full replay without opening inactive or unrelated views', async () => {
    const f = fixture();
    const first = f.add(['worker-role-brief', 'worker_one']);
    const second = f.add(['worker-role-brief', 'worker_two']);
    const inactive = f.add(['worker-role-brief', 'worker_three'], false);
    const otherProject = f.add(['worker-role-brief', 'worker_one'], true, [
      'fc',
      'session',
      'instance',
      'other',
      'worker',
    ]);
    const otherWorker = f.add(['worker-role-brief', 'worker_one'], true, [
      'fc',
      'session',
      'instance',
      'project',
      'other',
    ]);
    const signal = new AbortController().signal;
    try {
      await refreshProjectMetadata(
        f.client,
        key,
        page([{ event_type: 'workers.retired', resource_id: 'worker_two' }]),
        signal,
      );
      expect(first.reads()).toBe(0);
      expect(second.reads()).toBe(0);
      await refreshProjectMetadata(f.client, key, undefined, signal);
      expect(first.reads()).toBe(1);
      expect(second.reads()).toBe(1);
      expect(second.state()?.data).toBe('committed');
      expect(inactive.reads()).toBe(0);
      expect(inactive.state()?.isInvalidated).toBe(true);
      for (const unrelated of [otherProject, otherWorker]) {
        expect(unrelated.reads()).toBe(0);
        expect(unrelated.state()?.isInvalidated).toBe(false);
      }
    } finally {
      f.close();
    }
  });

  it.each(['retirement event', 'full replay'] as const)(
    'refreshes current role holders in this project and history only on full replay (%s)',
    async (trigger) => {
      const f = fixture();
      const roles = f.add(['project-roles']);
      const inactiveRoles = f.add(['project-roles', 'inactive'], false);
      const roleHistory = f.add(['project-role-history', 'builder', '']);
      const otherProject = f.add(['project-roles'], true, ['fc', 'session', 'instance', 'other', 'worker']);
      const signal = new AbortController().signal;
      try {
        await refreshProjectMetadata(
          f.client,
          key,
          page([{ event_type: 'workers.renamed', resource_id: 'worker_one' }]),
          signal,
        );
        expect(roles.reads()).toBe(0);
        await refreshProjectMetadata(
          f.client,
          key,
          trigger === 'retirement event'
            ? page([{ event_type: 'workers.retired', resource_id: 'worker_one' }])
            : undefined,
          signal,
        );
        expect(roles.reads()).toBe(1);
        expect(roles.state()?.data).toBe('committed');
        expect(inactiveRoles.reads()).toBe(0);
        expect(inactiveRoles.state()?.isInvalidated).toBe(true);
        expect(roleHistory.reads()).toBe(trigger === 'full replay' ? 1 : 0);
        expect(otherProject.reads()).toBe(0);
        expect(otherProject.state()?.isInvalidated).toBe(false);
      } finally {
        f.close();
      }
    },
  );

  it.each([
    ['delivery', false],
    ['delivery', true],
    ['job-summary', false],
    ['job-summary', true],
  ] as const)('isolates %s observer cancellation only after the view leaves (active=%s)', async (domain, active) => {
    const f = fixture();
    const owner = new AbortController();
    const queryKey = domain === 'delivery' ? [...key, domain, '', ''] : [...key, domain, 'job_one'];
    const eventType = domain === 'delivery' ? 'job.updated' : 'job.summary_replaced';
    let refetch: (signal: AbortSignal) => void = () => {};
    const started = new Promise<AbortSignal>((resolve) => {
      refetch = resolve;
    });
    let requests = 0;
    const detach = new QueryObserver(f.client, {
      queryKey,
      queryFn: ({ signal }) => {
        if (++requests === 2) refetch(signal);
        return new Promise<string>(() => {});
      },
    }).subscribe(() => {});
    try {
      const refresh = refreshProjectMetadata(
        f.client,
        key,
        page([{ event_type: eventType, resource_id: 'job_one' }]),
        owner.signal,
      );
      const completed = refresh.then(
        () => true,
        () => false,
      );
      const querySignal = await started;
      if (active) await f.client.cancelQueries({ queryKey, exact: true });
      else detach();
      expect(querySignal.aborted).toBe(true);
      expect(owner.signal.aborted).toBe(false);
      expect(await completed).toBe(!active);
      expect(f.client.getQueryState(queryKey)?.isInvalidated).toBe(true);
    } finally {
      detach();
      f.close();
    }
  });

  it('propagates an authorization refusal from a live job summary refresh', async () => {
    const f = fixture();
    const denied = new ApiError('forbidden', 'Access revoked', 403);
    const summary = f.add(['job-summary', 'job_one'], true, key, denied);
    try {
      await expect(
        refreshProjectMetadata(
          f.client,
          key,
          page([{ event_type: 'job.summary_replaced', resource_id: 'job_one' }]),
          new AbortController().signal,
        ),
      ).rejects.toBe(denied);
      expect(summary.reads()).toBe(1);
    } finally {
      f.close();
    }
  });

  it('refreshes only current round progress when a live activity signal arrives', async () => {
    const f = fixture(),
      progress = f.add(['reviews', 'current', 'round-progress', [31]]),
      queue = f.add(['reviews', 'current', 'queue', '']),
      history = f.add(['reviews', 'snapshot_old', 'runs']),
      other = f.add(['reviews', 'current', 'round-progress', [31]], true, [
        'fc',
        'session',
        'instance',
        'other',
        'worker',
      ]);
    try {
      const change = page([
        { event_type: 'review.activity_observed', resource_id: `review_attempt_${'a'.repeat(32)}` },
      ]);
      expect(validMetadataPage(change, 25)).toBe(true);
      await refreshProjectMetadata(f.client, key, change, new AbortController().signal);
      expect(progress.reads()).toBe(1);
      for (const query of [queue, history, other]) expect(query.reads()).toBe(0);
      for (const resource_id of [
        'record_one',
        `review_operation_${'a'.repeat(32)}`,
        `review_attempt_${'a'.repeat(32)}\n`,
      ])
        expect(validMetadataPage(page([{ event_type: 'review.activity_observed', resource_id }]), 25)).toBe(false);
    } finally {
      f.close();
    }
  });
  it('leaves content-keyed queue lane runs alone on observations and refreshes them on decisions', async () => {
    const f = fixture(),
      lane = f.add(['review-lane-runs', 'pull', 31, 'runs', 'cli', 'archive-first', 5, 6, '[3]']),
      queue = f.add(['reviews', 'current', 'queue', 'recent', '']);
    try {
      await refreshProjectMetadata(
        f.client,
        key,
        page([{ event_type: 'review.observed', resource_id: 'review_snapshot_one' }]),
        new AbortController().signal,
      );
      expect(queue.reads()).toBe(1);
      expect(lane.reads()).toBe(0);
      await refreshProjectMetadata(
        f.client,
        key,
        page([{ event_type: 'review.evidence.adjudicated', resource_id: 'finding_one' }]),
        new AbortController().signal,
      );
      expect(lane.reads()).toBe(1);
    } finally {
      f.close();
    }
  });
  it('refreshes selected job summaries and delivery without touching private briefs, archives or another project', async () => {
    const f = fixture(),
      summary = f.add(['job-summary', 'job_one']),
      delivery = f.add(['delivery', '', '']),
      brief = f.add(['job', 'job_one']),
      changes = f.add(['changes']),
      search = f.add(['search', 'backup', '', '']),
      otherChanges = f.add(['changes'], true, ['fc', 'session', 'instance', 'other', 'worker']),
      other = f.add(['job-summary', 'job_one'], true, ['fc', 'session', 'instance', 'other', 'worker']);
    try {
      await refreshProjectMetadata(
        f.client,
        key,
        page([{ event_type: 'job.summary_replaced', resource_id: 'job_one' }]),
        new AbortController().signal,
      );
      expect(summary.reads()).toBe(1);
      expect(delivery.reads()).toBe(1);
      expect(brief.reads()).toBe(0);
      expect(changes.reads()).toBe(1);
      expect(search.reads()).toBe(0);
      expect(otherChanges.reads()).toBe(0);
      expect(other.reads()).toBe(0);
    } finally {
      f.close();
    }
  });

  it('refreshes retirement, active/archive worker lists and lanes without changing retained history', async () => {
    const f = fixture(),
      active = f.add(['workers', '']),
      archive = f.add(['workers', 'archive', '']),
      worker = f.add(['worker', 'worker_one']),
      preview = f.add(['worker-retirement', 'worker_one']),
      delivery = f.add(['delivery', '', '']);
    const history = f.add(['worker-primary-history', 'worker_one']),
      other = f.add(['workers', ''], true, ['fc', 'session', 'instance', 'other_project', 'worker']);
    try {
      await refreshProjectMetadata(
        f.client,
        key,
        page([{ event_type: 'workers.retired', resource_id: 'worker_one' }]),
        new AbortController().signal,
      );
      for (const view of [active, archive, worker, preview, delivery]) expect(view.reads()).toBe(1);
      for (const view of [history, other]) {
        expect(view.reads()).toBe(0);
        expect(view.state()?.data).toBe('old');
      }
    } finally {
      f.close();
    }
  });

  it('refreshes policy after failed progress and preserves permission failure priority', async () => {
    const f = fixture();
    const service = new ApiError('service_unavailable', 'Progress unavailable', 503);
    const denied = new ApiError('forbidden', 'Policy not available to this role', 403);
    const progress = f.add(['reviews', 'current', 'round-progress', '32'], true, key, service);
    const assessment = f.add(['reviews', 'policy-assessment', 'evidence_one'], true, key, denied);
    const lifecycle = new AbortController();
    const update = page([
      { event_type: 'review.operation_updated', resource_id: `review_operation_${'a'.repeat(32)}` },
    ]);
    try {
      await expect(refreshProjectMetadata(f.client, key, update, lifecycle.signal)).rejects.toBe(denied);
      expect(progress.reads()).toBe(1);
      expect(assessment.reads()).toBe(1);
    } finally {
      f.close();
    }
  });

  it('validates operation resources and refreshes current progress, nextReviews and assessments without crossing project or history boundaries', async () => {
    const f = fixture();
    const operation = `review_operation_${'a'.repeat(32)}`;
    const progress = f.add(['reviews', 'current', 'round-progress', [31, 32]]);
    const nextReviews = f.add(['reviews', 'current', 'next']);
    const inactiveProgress = f.add(['reviews', 'current', 'round-progress', [18]], false);
    const inactiveFronts = f.add(['reviews', 'current', 'next', 'closed'], false);
    const queue = f.add(['reviews', 'current', 'queue', '']);
    const assessment = f.add(['reviews', 'policy-assessment', 'evidence_one']);
    const history = f.add(['reviews', 'snapshot_old', 'run', 'run_one']);
    const inbox = f.add(['inbox', '']);
    const otherProject = f.add(['reviews', 'current', 'round-progress', [31, 32]], true, [
      'fc',
      'session',
      'instance',
      'other',
      'worker',
    ]);
    try {
      for (const event_type of ['review.requested', 'review.operation_updated'] as const) {
        const change = page([{ event_type, resource_id: operation }]);
        expect(validMetadataPage(change, 25)).toBe(true);
        await refreshProjectMetadata(f.client, key, change, new AbortController().signal);
      }
      for (const query of [progress, nextReviews, assessment]) expect(query.reads()).toBe(2);
      for (const query of [inactiveProgress, inactiveFronts]) {
        expect(query.reads()).toBe(0);
        expect(query.state()?.isInvalidated).toBe(true);
      }
      for (const query of [queue, history, inbox, otherProject]) {
        expect(query.reads()).toBe(0);
        expect(query.state()?.isInvalidated).toBe(false);
      }
      for (const resource_id of [
        'record_one',
        'review_operation_abc',
        `review_operation_${'A'.repeat(32)}`,
        `review_attempt_${'a'.repeat(32)}`,
        `${operation}\n`,
        ` ${operation}`,
      ]) {
        for (const event_type of ['review.requested', 'review.operation_updated'] as const) {
          expect(validMetadataPage(page([{ event_type, resource_id }]), 25)).toBe(false);
        }
      }
    } finally {
      f.close();
    }
  });

  it('refreshes active job and message views once for an import without opening bodies or crossing identities', async () => {
    const f = fixture();
    const jobs = f.add(['jobs', '', false, '']);
    const checkpoint = f.add(['checkpoint-latest', 'job_one']);
    const inactive = f.add(['job', 'not_open'], false);
    const inbox = f.add(['inbox', '']);
    const thread = f.add(['thread', 'conversation_one', '']);
    const unopenedThread = f.add(['thread', 'not_open', ''], false);
    const unopenedInboxPage = f.add(['inbox', 'older_cursor'], false);
    const reviews = f.add(['reviews', 'current', 'queue', '']);
    const captured = f.add(['reviews', 'snapshot_old', 'run', 'run_one']);
    const otherIdentities = [
      ['fc', 'other_session', 'instance', 'project', 'worker'],
      ['fc', 'session', 'other_instance', 'project', 'worker'],
      ['fc', 'session', 'instance', 'other_project', 'worker'],
      ['fc', 'session', 'instance', 'project', 'other_worker'],
    ].flatMap((prefix) => [
      f.add(['inbox', ''], true, prefix),
      f.add(['thread', 'conversation_one', ''], true, prefix),
    ]);
    try {
      // A message-only import emits this batch hint, not historical message events.
      await refreshProjectMetadata(
        f.client,
        key,
        page([
          { event_type: 'coordination.imported', resource_id: 'project' },
          { event_type: 'coordination.imported', resource_id: 'project' },
        ]),
        new AbortController().signal,
      );
      for (const query of [jobs, checkpoint, inbox, thread]) {
        expect(query.reads()).toBe(1);
        expect(query.state()?.data).toBe('committed');
      }
      for (const query of [inactive, unopenedThread, unopenedInboxPage]) {
        expect(query.reads()).toBe(0);
        expect(query.state()?.isInvalidated).toBe(true);
        expect(query.state()?.data).toBe('old');
      }
      for (const query of [reviews, captured, ...otherIdentities]) {
        expect(query.reads()).toBe(0);
        expect(query.state()?.isInvalidated).toBe(false);
        expect(query.state()?.data).toBe('old');
      }
      expect(f.client.getMutationCache().getAll()).toHaveLength(0);
    } finally {
      f.close();
    }
  });
  it('refreshes unified current progress and invalidates only its explicit history on job changes', async () => {
    const f = fixture(),
      job = f.add(['job', 'job_one']),
      history = f.add(['job-log', 'job_one', ''], false),
      openHistory = f.add(['job-log', 'job_one', 'open']),
      other = f.add(['job', 'job_two']),
      inbox = f.add(['inbox', '']),
      old = f.add(['job-log', 'job_one', ''], false, ['fc', 'old', 'instance', 'project', 'worker']);
    try {
      await refreshProjectMetadata(
        f.client,
        key,
        page([{ event_type: 'job.updated', resource_id: 'job_one' }]),
        new AbortController().signal,
      );
      expect(job.reads()).toBe(1);
      expect(openHistory.reads()).toBe(1);
      expect(history.reads()).toBe(0);
      expect(history.state()?.isInvalidated).toBe(true);
      for (const query of [other, inbox, old]) {
        expect(query.reads()).toBe(0);
        expect(query.state()?.isInvalidated).toBe(false);
      }
    } finally {
      f.close();
    }
  });
  it('refreshes default attached notes through active jobs without opening histories or worker inboxes', async () => {
    const f = fixture(),
      job = f.add(['job', 'job_one']),
      history = f.add(['job-log', 'job_one', ''], false),
      inbox = f.add(['inbox', '']),
      other = f.add(['job', 'job_one'], true, ['fc', 'session', 'instance', 'foreign', 'worker']);
    try {
      await refreshProjectMetadata(
        f.client,
        key,
        page([{ event_type: 'note.updated', resource_id: 'note_one' }]),
        new AbortController().signal,
      );
      expect(job.reads()).toBe(1);
      for (const query of [history, inbox, other]) {
        expect(query.reads()).toBe(0);
        expect(query.state()?.isInvalidated).toBe(false);
      }
    } finally {
      f.close();
    }
  });
  it('coalesces job changes into affected active reads without fetching unrelated context or archives', async () => {
    const f = fixture();
    const jobs = f.add(['jobs', '', false, '']);
    const job = f.add(['job', 'job_one']);
    const summary = f.add(['job-summary', 'job_one']);
    const checklist = f.add(['checklist-current', 'job_one']);
    const checkpoint = f.add(['checkpoint-latest', 'job_one']);
    const updates = f.add(['job-updates', 'job_one', '']);
    const closedArchive = f.add(['checkpoints', 'job_one', ''], false);
    const otherJob = f.add(['job', 'other_job']);
    const notes = f.add(['notes', { worker_id: 'worker_one', include_assigned_jobs: true }, '']);
    const inactiveNotes = f.add(['notes', { worker_id: 'worker_two', include_assigned_jobs: true }, ''], false);
    const inbox = f.add(['inbox', '']);
    const otherProject = f.add(['jobs', '', false, ''], true, ['fc', 'session', 'instance', 'other', 'worker']);
    try {
      await refreshProjectMetadata(
        f.client,
        key,
        page([
          { event_type: 'job.updated', resource_id: 'job_one' },
          { event_type: 'job.updated', resource_id: 'job_one' },
          { event_type: 'job.checkpointed', resource_id: 'checkpoint_record' },
          { event_type: 'job.checklist_replaced', resource_id: 'job_one' },
          { event_type: 'job.update_appended', resource_id: 'update_record' },
        ]),
        new AbortController().signal,
      );
      for (const query of [jobs, job, summary, checklist, checkpoint, updates, notes]) expect(query.reads()).toBe(1);
      expect(closedArchive.reads()).toBe(0);
      expect(closedArchive.state()?.isInvalidated).toBe(true);
      expect(inactiveNotes.reads()).toBe(0);
      expect(inactiveNotes.state()?.isInvalidated).toBe(true);
      for (const query of [otherJob, inbox, otherProject]) expect(query.reads()).toBe(0);
    } finally {
      f.close();
    }
  });

  it.each(['job.update_appended', 'job.checklist_replaced'] as const)(
    'refreshes Delivery and any identified current job on %s without archive fanout',
    async (event_type) => {
      const f = fixture(),
        delivery = f.add(['delivery', '', '']),
        job = f.add(['job', 'job_one']),
        archive = f.add(['checkpoints', 'job_one', ''], false);
      try {
        await refreshProjectMetadata(
          f.client,
          key,
          page([{ event_type, resource_id: event_type === 'job.checklist_replaced' ? 'job_one' : 'record_one' }]),
          new AbortController().signal,
        );
        expect(delivery.reads()).toBe(1);
        expect(job.reads()).toBe(event_type === 'job.checklist_replaced' ? 1 : 0);
        expect(archive.reads()).toBe(0);
        expect(archive.state()?.isInvalidated).toBe(false);
      } finally {
        f.close();
      }
    },
  );

  it('updates worker, note and current review views while preserving captured history and private inbox scope', async () => {
    const f = fixture();
    const workers = f.add(['workers', '']);
    const workerInboxes = f.add(['worker-inboxes']);
    const pause = f.add(['worker-pause', 'worker_one']);
    const focus = f.add(['worker-primary', 'worker_one']);
    const notes = f.add(['notes', { status: 'pending' }, '']);
    const note = f.add(['note', 'note_one']);
    const current = f.add(['reviews', 'current', 'queue', '']);
    const assessment = f.add(['reviews', 'policy-assessment', 'evidence_one']);
    const captured = f.add(['reviews', 'snapshot_old', 'run', 'run_one']);
    const inbox = f.add(['inbox', '']);
    try {
      await refreshProjectMetadata(
        f.client,
        key,
        page([
          { event_type: 'workers.created', resource_id: 'worker_two' },
          { event_type: 'worker.pause_changed', resource_id: 'worker_one' },
          { event_type: 'worker.primary_job_changed', resource_id: 'worker_one' },
          { event_type: 'note.updated', resource_id: 'note_one' },
          { event_type: 'review.observed', resource_id: 'snapshot_new' },
          { event_type: 'reviews.policy_configured', resource_id: 'project' },
          { event_type: 'reviews.adoption_obligations_imported', resource_id: 'sealed-source' },
          { event_type: 'reviews.adoption_obligation_resolved', resource_id: 'adoption_obligation_one' },
          { event_type: 'reviews.adoption_obligation_retargeted', resource_id: 'adoption_obligation_one' },
          { event_type: 'review.evidence.finalized', resource_id: 'evidence_one' },
        ]),
        new AbortController().signal,
      );
      for (const query of [workers, workerInboxes, pause, focus, notes, note, current, assessment])
        expect(query.reads()).toBe(1);
      for (const query of [captured, inbox]) {
        expect(query.reads()).toBe(0);
        expect(query.state()?.isInvalidated).toBe(false);
      }
    } finally {
      f.close();
    }
  });

  it.each(['policy event', 'resnapshot'] as const)(
    'refreshes active policy settings and invalidates unopened policy history on %s',
    async (trigger) => {
      const f = fixture();
      const defaults = f.add(['operator-settings', 'settings.review.round_defaults']);
      const tiers = f.add(['operator-settings', 'settings.review.round_size_tiers']);
      const required = f.add(['operator-settings', 'settings.review.required_channels']);
      const max = f.add(['operator-settings', 'settings.review.max_files']);
      const incoming = f.add(['operator-settings', 'settings.review.block_on_incoming_findings']);
      const history = f.add(['operator-settings', 'settings.review.round_defaults', 'history', 'project', ''], false);
      const catalog = f.add(['operator-settings', 'catalog']);
      const unrelated = f.add(['operator-settings', 'settings.review.cli_dispatch']);
      try {
        await refreshProjectMetadata(
          f.client,
          key,
          trigger === 'policy event'
            ? page([{ event_type: 'reviews.policy_configured', resource_id: 'project' }])
            : undefined,
          new AbortController().signal,
        );
        for (const query of [defaults, tiers, required, max, incoming]) expect(query.reads()).toBe(1);
        expect(history.reads()).toBe(0);
        expect(history.state()?.isInvalidated).toBe(true);
        for (const query of [catalog, unrelated]) {
          expect(query.reads()).toBe(0);
          expect(query.state()?.isInvalidated).toBe(false);
        }
      } finally {
        f.close();
      }
    },
  );

  it('resnapshots all mutable domains without opening inactive private bodies or rereading immutable revisions', async () => {
    const f = fixture();
    const active = ['jobs', 'workers', 'notes', 'map'].map((domain) => f.add([domain, '']));
    const reviews = f.add(['reviews', 'current', 'queue', '']);
    const inactiveBody = f.add(['note', 'not_open'], false);
    const immutable = f.add(['map-revision', 'entry_one', 1]);
    const inbox = f.add(['inbox', '']);
    const thread = f.add(['thread', 'conversation_one', '']);
    const unopenedThread = f.add(['thread', 'not_open', ''], false);
    const unopenedInboxPage = f.add(['inbox', 'older_cursor'], false);
    const captured = f.add(['reviews', 'snapshot_old', 'run', 'run_one']);
    const otherIdentities = [
      ['fc', 'other_session', 'instance', 'project', 'worker'],
      ['fc', 'session', 'other_instance', 'project', 'worker'],
      ['fc', 'session', 'instance', 'other_project', 'worker'],
      ['fc', 'session', 'instance', 'project', 'other_worker'],
    ].flatMap((prefix) => [
      f.add(['inbox', ''], true, prefix),
      f.add(['thread', 'conversation_one', ''], true, prefix),
    ]);
    try {
      await refreshProjectMetadata(f.client, key, undefined, new AbortController().signal);
      for (const query of [...active, reviews, inbox, thread]) {
        expect(query.reads()).toBe(1);
        expect(query.state()?.data).toBe('committed');
      }
      for (const query of [inactiveBody, unopenedThread, unopenedInboxPage]) {
        expect(query.reads()).toBe(0);
        expect(query.state()?.isInvalidated).toBe(true);
        expect(query.state()?.data).toBe('old');
      }
      for (const query of [immutable, captured, ...otherIdentities]) {
        expect(query.reads()).toBe(0);
        expect(query.state()?.isInvalidated).toBe(false);
        expect(query.state()?.data).toBe('old');
      }
      expect(f.client.getMutationCache().getAll()).toHaveLength(0);
      const canceled = new AbortController();
      canceled.abort();
      await refreshProjectMetadata(f.client, key, undefined, canceled.signal);
      for (const query of [...active, reviews, inbox, thread]) expect(query.reads()).toBe(1);
    } finally {
      f.close();
    }
  });

  it('refreshes the shared scheduling read and current nextReviews on a PR pause or resume', async () => {
    const f = fixture();
    const scheduling = f.add(['review-scheduling']);
    const nextReviews = f.add(['reviews', 'current', 'next']);
    const queue = f.add(['reviews', 'current', 'queue']);
    try {
      const change = page([{ event_type: 'review.pull_scheduling_updated', resource_id: '3458' }]);
      expect(validMetadataPage(change, 25)).toBe(true);
      expect(
        validMetadataPage(page([{ event_type: 'review.pull_scheduling_updated', resource_id: '03458' }]), 25),
      ).toBe(false);
      await refreshProjectMetadata(f.client, key, change, new AbortController().signal);
      expect(scheduling.reads()).toBe(1);
      expect(nextReviews.reads()).toBe(1);
      expect(queue.reads()).toBe(0);
    } finally {
      f.close();
    }
  });

  it('refreshes only the worker whose wake address changed', async () => {
    const f = fixture();
    const changed = f.add(['worker-wake', 'worker_one']);
    const other = f.add(['worker-wake', 'worker_two']);
    try {
      await refreshProjectMetadata(
        f.client,
        key,
        page([{ event_type: 'worker.wake_location_changed', resource_id: 'worker_one' }]),
        new AbortController().signal,
      );
      expect(changed.reads()).toBe(1);
      expect(other.reads()).toBe(0);
    } finally {
      f.close();
    }
  });

  it('accepts only the bounded explicit change vocabulary without messages or payloads', () => {
    const complete = page(
      projectEventTypes.map((event_type) => ({
        event_type,
        resource_id:
          event_type === 'review.pull_scheduling_updated'
            ? '3458'
            : event_type === 'reviews.rounds_configured'
              ? '32/cli'
              : event_type === 'review.activity_observed'
                ? `review_attempt_${'a'.repeat(32)}`
                : event_type === 'review.requested' || event_type === 'review.operation_updated'
                  ? `review_operation_${'a'.repeat(32)}`
                  : 'record_one',
      })),
    );
    expect(validMetadataPage(complete, 100)).toBe(true);
    for (const kind of ['message.sent', 'credentials.revoked', 'review.cli_preflight', 'review.future_kind']) {
      expect(validMetadataPage({ ...complete, items: [{ ...complete.items[0], event_type: kind }] }, 25)).toBe(false);
    }
    expect(
      validMetadataPage({ ...complete, items: [{ ...complete.items[0], payload: { body: 'private' } }] }, 25),
    ).toBe(false);
  });
});
