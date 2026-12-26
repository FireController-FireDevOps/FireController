import { RelativeTime } from './relative-time';
import { useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Link } from 'react-router';
import { ApiError, validSettingValue } from './api';
import type { BrowserCapabilities, SettingDescriptor, SettingDetail, SettingScope } from './api';
import { AuthorizingWorker } from './authorizing-worker';
import { ActionNotice, useBrowserAction } from './browser-actions';
import { NumberField } from './number-field';
import { reviewSchedulingKey, useReviewScheduling } from './review-scheduling';
import type { ReviewScheduling } from './types';
import { Pager, ReadState, signalFor, usePaging, useWorkspace } from './workspace';

const hostedDispatch = 'settings.review.hosted_dispatch';
const cliDispatch = 'settings.review.cli_dispatch';
export const settingLabels: Record<string, string> = {
  'settings.review.auto_restack': 'Auto-restack',
  'settings.review.integration_branch': 'Integration branch',
  'settings.review.integration_report_workflow': 'Integration report workflow',
  'settings.review.summary_posts': 'Review summary posts',
  'settings.review.base_repair': 'Stale PR base repair',
  'settings.review.poll_open_seconds': 'Open PR poll interval',
  'settings.review.poll_ci_seconds': 'CI poll interval',
  'settings.review.plan_rescan_seconds': 'Review planning interval',
  'settings.review.cli_prepare_seconds': 'CLI preparation budget',
  'settings.review.hosted_prepare_seconds': 'Hosted preparation budget',
  'settings.review.dispatch_seconds': 'Review dispatch budget',
  'settings.review.git_fetch_seconds': 'Git fetch budget',
  'settings.review.cli_slots': 'CLI review slots',
  'settings.retention.capture_days': 'Review capture retention',
  'settings.retention.decision_days': 'Selection decision retention',
  'settings.health.disk_warn_percent': 'Disk warning',
  'settings.health.disk_critical_percent': 'Disk critical',
  'settings.health.memory_warn_percent': 'Memory warning',
  'settings.health.stuck_work_seconds': 'Stuck review work',
  'settings.health.hosted_stuck_seconds': 'Stuck Hosted review',
  'settings.health.restore_proof_max_age_days': 'Restore proof age',
  'settings.inbox.reminder_first_seconds': 'First reminder',
  'settings.inbox.reminder_second_seconds': 'Later reminders',
  'settings.inbox.friction_review_days': 'Mistakes log review',
  'settings.inbox.project_review_days': 'Project page review',
  'settings.jobs.quiet_timeout_seconds': 'Quiet job threshold',
  'settings.workers.launch_deadline_seconds': 'Worker startup deadline',
  'settings.workers.computer_steps': 'When a computer is tight',
  'settings.coordinator.feed': 'Coordinator feed',
  'settings.pages.pictures': 'Page pictures for agents',
  'settings.review.paused': 'Pause reviews',
  'settings.review.mode': 'Review mode',
  'settings.review.queue_sort': 'Queue sorting',
  'settings.review.channels': 'Review channels',
  'settings.review.automatic_hosted': 'Automatic Hosted reviews',
  'settings.review.automatic_cli': 'Automatic CLI reviews',
  'settings.review.required_channels': 'Required channels',
  'settings.review.max_files': 'Review file ceiling',
  'settings.review.block_on_incoming_findings': 'Hold on incoming findings',
  'settings.review.round_defaults': 'Fixed round limits',
  'settings.review.round_size_tiers': 'Round size tiers',
  'settings.review.auto_enroll_authors': 'Queue PRs by author',
  'settings.ci.watched_branches': 'Watched branches',
  'settings.health.operations_home': 'Operations home project',
  'settings.health.operators': 'Health operators',
  [hostedDispatch]: 'Hosted dispatch',
  [cliDispatch]: 'CLI dispatch',
};

/** The groups of settings, in menu order, with the part of the key that picks each. */
export const settingGroups = [
  { slug: 'reviews', title: 'Reviews', prefix: 'settings.review.' },
  { slug: 'retention', title: 'Retention', prefix: 'settings.retention.' },
  { slug: 'health', title: 'Health', prefix: 'settings.health.' },
  { slug: 'reminders', title: 'Reminders', prefix: 'settings.inbox.' },
  { slug: 'ci', title: 'CI', prefix: 'settings.ci.' },
  { slug: 'jobs', title: 'Jobs, workers and coordinator', prefix: 'settings.' },
];

export function settingGroup(key: string) {
  return settingGroups.find(({ prefix }) => key.startsWith(prefix))?.slug;
}

function useReviewSetting(name: string) {
  const { session, key } = useWorkspace();
  return useQuery({
    queryKey: [...key, 'operator-settings', name],
    queryFn: ({ signal }) => session.api.setting(name, signalFor(session, signal)),
    staleTime: 30_000,
    refetchInterval: 60_000,
  });
}

function collision(error: unknown) {
  return error instanceof ApiError && error.code === 'setting_key_collision';
}

export function DispatchHoldNotice() {
  const { home } = useWorkspace();
  const hosted = useReviewSetting(hostedDispatch);
  const cli = useReviewSetting(cliDispatch);
  const held = [
    { label: 'Hosted', query: hosted },
    { label: 'CLI', query: cli },
  ].filter(({ query }) => query.data?.value === 'hold' || collision(query.error));
  if (!held.length) return null;
  return (
    <p className="notice" role="status">
      {held
        .map(({ label, query }) =>
          collision(query.error)
            ? `${label} dispatch held by a legacy configuration conflict.`
            : `${label} dispatch on hold (${query.data?.scope}).`,
        )
        .join(' ')}{' '}
      <Link to={`${home}/settings?section=reviews`}>Review settings</Link>
    </p>
  );
}

export function useSettingsCatalog() {
  const { session, key } = useWorkspace();
  return useQuery({
    queryKey: [...key, 'operator-settings', 'catalog'],
    queryFn: ({ signal }) => session.api.settings(signalFor(session, signal)),
    staleTime: Infinity,
  });
}

/** The cards a long section splits into. Keys not named here follow in a last card. */
const settingCards: Record<string, { title: string; keys: string[] }[]> = {
  reviews: [
    {
      title: 'Starting reviews',
      keys: ['paused', 'automatic_hosted', 'automatic_cli', 'hosted_dispatch', 'cli_dispatch'],
    },
    {
      title: 'What a PR needs',
      keys: [
        'channels',
        'required_channels',
        'max_files',
        'round_defaults',
        'round_size_tiers',
        'block_on_incoming_findings',
        'auto_enroll_authors',
      ],
    },
    {
      title: 'Order, stacks and branches',
      keys: [
        'mode',
        'queue_sort',
        'auto_restack',
        'base_repair',
        'integration_branch',
        'integration_report_workflow',
        'summary_posts',
      ],
    },
    {
      title: 'Timing and limits',
      keys: [
        'poll_open_seconds',
        'poll_ci_seconds',
        'plan_rescan_seconds',
        'cli_prepare_seconds',
        'hosted_prepare_seconds',
        'dispatch_seconds',
        'git_fetch_seconds',
        'cli_slots',
      ],
    },
  ],
};

/** A section's settings as titled cards; a short section is one card under its own title. */
export function cardsOf(catalog: SettingDescriptor[], slug: string, title: string) {
  const group = settingGroups.find((item) => item.slug === slug);
  let rest = catalog.filter(({ key }) => settingGroup(key) === slug);
  const named = (settingCards[slug] ?? []).map((card) => ({
    title: card.title,
    rows: card.keys.flatMap((name) => rest.filter(({ key }) => key === `${group?.prefix}${name}`)),
  }));
  const placed = new Set(named.flatMap(({ rows }) => rows));
  rest = rest.filter((row) => !placed.has(row));
  return [...named, { title: named.length ? 'Other' : title, rows: rest }].filter(({ rows }) => rows.length > 0);
}

export function SettingGroup({ slug, title }: { slug: string; title: string }) {
  const { session } = useWorkspace();
  const catalog = useSettingsCatalog();
  const cards = cardsOf(catalog.data ?? [], slug, title);
  return (
    <div className="setting-cards">
      {!session.api.browserCapabilities.allow_writes && <p className="setting-read-only">{readOnlyRefusal}</p>}
      <ReadState error={catalog.error} loading={catalog.isPending} empty={cards.length === 0}>
        {cards.map((card) => (
          <section key={card.title} className="panel setting-card" aria-label={card.title}>
            <h3>{card.title}</h3>
            {card.rows.map((descriptor) => (
              <SettingRow key={descriptor.key} descriptor={descriptor} />
            ))}
          </section>
        ))}
      </ReadState>
    </div>
  );
}

const plural = (count: number, unit: string) => `${count} ${unit}${count === 1 ? '' : 's'}`;

/** A value as people read it: "4 hours" for 14400 seconds, "On" for "on", and "Not set" when empty. */
export function settingText({ type, unit }: SettingDescriptor, value: string) {
  if (!value) return 'Not set';
  if (type === 'enum') return value[0].toUpperCase() + value.slice(1);
  if (type === 'text')
    return /^[^\s,{}[\]]+(,[^\s,{}[\]]+)*$/u.test(value)
      ? value
          .split(',')
          .map((item) => ({ cli: 'CLI', hosted: 'Hosted' })[item] ?? item)
          .join(', ')
      : value;
  if (!unit || unit === 'count') return value;
  if (unit === 'percent') return `${value}%`;
  const count = Number(value);
  if (unit === 'seconds' && count >= 3600 && count % 3600 === 0) return plural(count / 3600, 'hour');
  if (unit === 'seconds' && count >= 60 && count % 60 === 0) return plural(count / 60, 'minute');
  return plural(count, unit.replace(/s$/u, ''));
}

/** A closed row's value. One written as JSON is only for the open row. */
export const closedText = (descriptor: SettingDescriptor, value: string) =>
  /^[[{]/u.test(value) ? 'Custom' : settingText(descriptor, value);

/** What a closed row says: the first sentence, without how to write the value. The open row says it all. */
export function shortDescription(text: string) {
  return text.includes(' as JSON') ? `${text.split(/,? as JSON/u)[0]}.` : (/^.*?\.(?=\s|$)/u.exec(text)?.[0] ?? text);
}

export function SettingRow({ descriptor }: { descriptor: SettingDescriptor }) {
  const { session } = useWorkspace();
  const query = useReviewSetting(descriptor.key);
  const [open, setOpen] = useState(false);
  const title = settingLabels[descriptor.key] ?? descriptor.key;
  const detail = query.data;
  const action = open ? 'Close' : editRefusal(descriptor, session.api.browserCapabilities) ? 'View' : 'Change';
  const conflict = collision(query.error);
  return (
    <section className="browser-action-form setting-row" aria-label={title}>
      <div className="setting-row-line">
        <div className="setting-row-name">
          <h4>
            {title}
            {detail?.scope === 'project' && <span className="setting-changed">Changed here</span>}
          </h4>
          <p>{open ? descriptor.description : shortDescription(descriptor.description)}</p>
        </div>
        {detail && !conflict && (
          <div className="setting-row-value">
            <span className={detail.scope === 'default' ? 'setting-default' : undefined}>
              {(open ? settingText : closedText)(detail.descriptor, detail.value)}
            </span>
            <button
              type="button"
              className="text-button"
              aria-label={`${action} ${title}`}
              aria-expanded={open}
              onClick={() => setOpen(!open)}
            >
              {action}
            </button>
          </div>
        )}
      </div>
      {conflict ? (
        <p className="notice" role="alert">
          A legacy operator variable uses this key. Resolve the collision before editing the setting.
        </p>
      ) : (
        <ReadState error={query.error} loading={query.isPending} empty={false} retained={Boolean(detail)}>
          {detail && (
            <SettingControls
              detail={detail}
              title={title}
              open={open}
              reload={async () => {
                await query.refetch();
              }}
            />
          )}
        </ReadState>
      )}
    </section>
  );
}

export const readOnlyRefusal = "You can't change this: your sign-in can only read this project.";

// editRefusal says why this sign-in cannot change the project value, using the
// write authority the descriptor names; undefined means it can.
export function editRefusal(descriptor: SettingDescriptor, capabilities: BrowserCapabilities): string | undefined {
  if (!descriptor.scopes.includes('project'))
    return `Instance-wide: ${
      descriptor.write_authority?.instance === 'operations_manager'
        ? 'a manager of the operations home project'
        : 'an instance administrator'
    } changes it with fc settings set ${descriptor.key}.`;
  if (!capabilities.allow_writes) return readOnlyRefusal;
  if (
    (descriptor.write_authority?.project ?? 'project_admin') !== 'project_write' &&
    !capabilities.can_edit_presentation
  )
    return "You can't change this: it needs a project manager, and your sign-in can write but not manage this project.";
  return undefined;
}

const automaticHosted = 'settings.review.automatic_hosted';
const automaticCLI = 'settings.review.automatic_cli';
const automaticKeys = [automaticHosted, automaticCLI];

/**
 * Whether this save starts work in a worker's name, so the server needs one.
 * Automatic Hosted and CLI reviews share one worker, so switching one off still
 * needs it while the other stays on. Every other setting is saved as the user.
 */
export function needsAuthorizingWorker(key: string, value: string, scheduling: ReviewScheduling | undefined): boolean {
  if (key === 'settings.review.auto_enroll_authors') return value !== '';
  if (!automaticKeys.includes(key)) return false;
  if (value === 'on' || !scheduling) return true;
  return Boolean(key === automaticHosted ? scheduling.automatic_cli : scheduling.automatic_hosted);
}

type SettingInput = { worker: string; value: string | null; revision: number };

function SettingControls({
  detail,
  title,
  open,
  reload,
}: {
  detail: SettingDetail;
  title: string;
  open: boolean;
  reload(): Promise<void>;
}) {
  const { session, key } = useWorkspace();
  const cache = useQueryClient();
  const [chosen, setChosen] = useState('');
  const scheduling = useReviewScheduling(open && automaticKeys.includes(detail.descriptor.key));
  const refusal = editRefusal(detail.descriptor, session.api.browserCapabilities);
  const canEdit = refusal === undefined;
  const unit = detail.descriptor.unit === 'count' ? undefined : detail.descriptor.unit;
  const [draft, setDraft] = useState<{ value: string; revision: number }>();
  const [history, setHistory] = useState(false);
  const action = useBrowserAction(
    JSON.stringify(['operator-setting', detail.descriptor.key]),
    (input: SettingInput, idempotency: string, signal: AbortSignal) =>
      session.api.replaceProjectSetting(
        input.worker,
        detail.descriptor,
        input.value,
        input.revision,
        idempotency,
        signal,
      ),
    async () => {
      setDraft(undefined);
      // Automatic Hosted and CLI reviews share one record, and with it its revision.
      const changed = automaticKeys.includes(detail.descriptor.key) ? automaticKeys : [detail.descriptor.key];
      await Promise.all([
        ...changed.map((name) => cache.invalidateQueries({ queryKey: [...key, 'operator-settings', name] })),
        ...(changed === automaticKeys ? [cache.invalidateQueries({ queryKey: reviewSchedulingKey(key) })] : []),
      ]);
    },
  );
  const proposed = draft ?? { value: detail.project.value ?? detail.value, revision: detail.project.revision };
  const instance = detail.descriptor.scopes.includes('instance') ? detail.instance.value : undefined;
  const needsWorker = (value: string) => needsAuthorizingWorker(detail.descriptor.key, value, scheduling.data);
  const fallback = instance ?? detail.descriptor.default;
  const worker = (value: string) => (needsWorker(value) ? chosen : '');
  const historyButton = !detail.descriptor.store && (
    <button type="button" aria-expanded={history} onClick={() => setHistory(!history)}>
      {history ? 'Hide history' : 'History'}
    </button>
  );
  return (
    <>
      {detail.notice && (
        <p className="notice" role="status">
          {detail.notice}
        </p>
      )}
      {/* Hidden rather than removed, so closing a setting keeps an unsaved value. */}
      <div className="operator-setting-body" hidden={!open}>
        {detail.vetoed && <p className="field-note">The instance setting overrides this project.</p>}
        {refusal && <p className="field-note">{refusal}</p>}
        {canEdit && (
          <div className="recipient-actions">
            {detail.descriptor.type === 'integer' ? (
              <NumberField
                label={unit ? `This project, in ${unit}` : 'This project'}
                aria-label={`${title} project value in ${detail.descriptor.unit ?? 'units'}`}
                min={detail.descriptor.minimum}
                max={detail.descriptor.maximum}
                value={proposed.value}
                disabled={action.locked}
                onChange={(value) => setDraft({ value, revision: detail.project.revision })}
                shown={open}
              />
            ) : (
              <label>
                This project
                {detail.descriptor.type === 'text' ? (
                  <input
                    aria-label={`${title} project value`}
                    type="text"
                    maxLength={2048}
                    value={proposed.value}
                    disabled={action.locked}
                    onChange={(event) => setDraft({ value: event.target.value, revision: detail.project.revision })}
                  />
                ) : (
                  <select
                    aria-label={`${title} project value`}
                    value={proposed.value}
                    disabled={action.locked}
                    onChange={(event) => setDraft({ value: event.target.value, revision: detail.project.revision })}
                  >
                    {detail.descriptor.values.map((value) => (
                      <option key={value}>{value}</option>
                    ))}
                  </select>
                )}
              </label>
            )}
            {(needsWorker(proposed.value) || (detail.project.value && needsWorker(fallback))) && (
              <AuthorizingWorker
                value={action.retained?.input.worker || chosen}
                change={setChosen}
                disabled={action.locked}
                load={open}
              />
            )}
            <button
              type="button"
              disabled={
                action.locked ||
                (needsWorker(proposed.value) && !chosen) ||
                detail.project.value === proposed.value ||
                !validSettingValue(detail.descriptor, proposed.value)
              }
              onClick={() => void action.run({ worker: worker(proposed.value), ...proposed })}
            >
              Save
            </button>
            <button
              type="button"
              disabled={action.locked || !detail.project.value || (needsWorker(fallback) && !chosen)}
              onClick={() =>
                void action.run({ worker: worker(fallback), revision: detail.project.revision, value: null })
              }
            >
              {instance
                ? `Use the instance value (${settingText(detail.descriptor, instance)})`
                : `Use the default (${settingText(detail.descriptor, detail.descriptor.default)})`}
            </button>
            {action.retained && !action.busy && (
              <button type="button" onClick={() => action.retained && void action.run(action.retained.input)}>
                Retry retained action
              </button>
            )}
            {action.error instanceof ApiError && action.error.status === 409 && !action.locked && (
              <button
                type="button"
                onClick={() =>
                  void reload().then(() => {
                    setDraft(undefined);
                    action.clearNotice();
                  })
                }
              >
                Reload current value
              </button>
            )}
            {historyButton}
          </div>
        )}
        {!canEdit && historyButton}
        {history && !detail.descriptor.store && (
          <SettingHistory name={detail.descriptor.key} title={title} scopes={detail.descriptor.scopes} />
        )}
      </div>
      <ActionNotice error={action.error} done={action.done}>
        Setting updated.
      </ActionNotice>
    </>
  );
}

function SettingHistory({ name, title, scopes }: { name: string; title: string; scopes: SettingScope[] }) {
  const { session, key } = useWorkspace();
  const [scope, setScope] = useState<SettingScope>(scopes.includes('project') ? 'project' : 'instance');
  const paging = usePaging(scope);
  const history = useQuery({
    queryKey: [...key, 'operator-settings', name, 'history', scope, paging.cursor],
    queryFn: ({ signal }) =>
      session.api.settingHistory(
        name,
        scope,
        { limit: 10, ...(paging.cursor ? { cursor: paging.cursor } : {}) },
        signalFor(session, signal),
      ),
  });
  return (
    <div className="operator-setting-history">
      <label>
        History scope
        <select
          aria-label={`${title} history scope`}
          value={scope}
          onChange={(event) => setScope(event.target.value as SettingScope)}
        >
          {scopes.map((value) => (
            <option key={value}>{value}</option>
          ))}
        </select>
      </label>
      <ReadState error={history.error} loading={history.isPending} empty={history.data?.items.length === 0}>
        <ul>
          {history.data?.items.map((entry) => (
            <li key={entry.revision}>
              {`Revision ${entry.revision}  ${entry.value ?? 'Reset'}  `}
              <RelativeTime value={entry.created_at} />
              {`  ${entry.actor_id}`}
            </li>
          ))}
        </ul>
        {(history.data?.has_more || paging.number > 1) && (
          <Pager paging={paging} page={history.data} label={`${title} history`} busy={history.isFetching} />
        )}
      </ReadState>
    </div>
  );
}
