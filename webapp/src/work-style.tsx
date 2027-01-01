import { FormButtons } from './form-actions';
import { useState } from 'react';
import type { ReactNode } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { ApiError, validSettingValue } from './api';
import type { SettingDescriptor, WorkStyleSave } from './api';
import { AuthorizingWorker } from './authorizing-worker';
import { ActionNotice, useRefreshOnConflict, useBrowserAction } from './browser-actions';
import { readOnlyRefusal, settingLabels, settingText, useSettingsCatalog } from './review-operator-settings';
import type { WorkStyleReceipt, WorkStyleView } from './types';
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
import type { Amount, Rounds, Style, Values, WorkDraft } from './work-style-model';
import { ReadState, signalFor, useWorkspace } from './workspace';
import './work-style.css';

const rows = [
  workKeys.mode,
  workKeys.restack,
  workKeys.integration,
  workKeys.watched,
  workKeys.hosted,
  workKeys.cli,
  workKeys.required,
  workKeys.files,
  workKeys.rounds,
];

export function WorkStylePanel() {
  const { session, key } = useWorkspace();
  const catalog = useSettingsCatalog();
  const [draft, setDraft] = useState<WorkDraft>();
  const [branch, setBranch] = useState('');
  const read = (name: string) => ({
    queryKey: [...key, 'operator-settings', 'work-style', name],
    queryFn: ({ signal }: { signal: AbortSignal }) => session.api.workStyle(name, signalFor(session, signal)),
    staleTime: 30_000,
  });
  const own = useQuery(read(''));
  // The develop preset's values and lines name the branch that was typed.
  const named = useQuery({ ...read(branch), enabled: branch !== '' });
  const view = (branch && named.data) || own.data;
  return (
    <section className="panel panel-padded" aria-label="How you work">
      <h3>How do you want to work?</h3>
      <p className="work-intro">
        Pick the closest one. It fills in your settings, and you can change any of them now or later.
      </p>
      <ReadState
        error={own.error ?? catalog.error}
        loading={own.isPending || catalog.isPending}
        empty={false}
        retained={Boolean(view && catalog.data)}
      >
        {view && catalog.data && (
          <WorkStyleForm
            view={view}
            catalog={catalog.data}
            draft={draft}
            change={setDraft}
            branch={branch}
            changeBranch={setBranch}
            branchError={branch ? named.error : null}
            settled={!branch || Boolean(named.data)}
          />
        )}
      </ReadState>
    </section>
  );
}

function WorkStyleForm({
  view,
  catalog,
  draft,
  change,
  branch,
  changeBranch,
  branchError,
  settled,
}: {
  view: WorkStyleView;
  catalog: SettingDescriptor[];
  draft: WorkDraft | undefined;
  change(draft: WorkDraft | undefined): void;
  branch: string;
  changeBranch(branch: string): void;
  branchError: unknown;
  settled: boolean;
}) {
  const { session, key } = useWorkspace();
  const cache = useQueryClient();
  const [open, setOpen] = useState('');
  const [worker, setWorker] = useState('');
  const start = startingDraft(view);
  const { style, amount, edits } = draft ?? start;
  const preset = presetValues(view, style, amount);
  const wanted: Values = { ...preset, ...edits };
  const changed = changedKeys(view, wanted);
  const setUp = view.reviews === 'ready' || style === 'jobs' ? false : true;
  const same = changed.length === 0 && !setUp;
  const manager = session.api.browserCapabilities.can_edit_presentation;
  const selected = session.worker && !session.worker.retired ? session.worker.id : '';
  const needsWorker = [workKeys.hosted, workKeys.cli].some((name) => changed.includes(name) && wanted[name] === 'on');
  const descriptors = new Map(catalog.map((item) => [item.key, item]));
  const action = useBrowserAction<{ worker: string; save: WorkStyleSave }, WorkStyleReceipt>(
    'work-style',
    (input, actionKey, signal) => session.api.saveWorkStyle(input.worker, input.save, actionKey, signal),
    async () => {
      // Every setting can have changed, and with it the queue and scheduling views.
      await cache.invalidateQueries({ queryKey: key });
      change(undefined);
      changeBranch('');
      setOpen('');
    },
  );
  useRefreshOnConflict(action, () => {
    void cache.invalidateQueries({ queryKey: [...key, 'operator-settings', 'work-style'] });
  });
  const update = (next: Partial<WorkDraft>) => {
    action.clearNotice();
    change({ style, amount, edits, ...next });
  };
  const edit = (values: Values) => {
    const next = { ...edits, ...values };
    if (Object.keys(values).every((name) => next[name] === preset[name]))
      for (const name of Object.keys(values)) delete next[name];
    update({ edits: next });
  };
  const undo = (name: string) => {
    const next = { ...edits };
    for (const item of parts(name)) delete next[item];
    update({ edits: next });
  };
  const isEdited = (name: string) => parts(name).some((item) => !sameValue(item, wanted[item], preset[item]));
  const shown = view.current.values[workKeys.paused] === 'on' ? [workKeys.paused, ...rows] : rows;
  const edited = style === 'jobs' ? [] : shown.filter(isEdited);
  const range = roundRange(view, wanted);
  const mainPicked = style === 'develop' && view.branch === view.main_branch;
  const valid =
    !mainPicked &&
    Object.entries(edits).every(([name, value]) => {
      if (name === workKeys.rounds || name === workKeys.tiers)
        return !range || range.bySize || validRounds(range.rounds);
      return value === '' || validSettingValue(descriptors.get(name)!, value);
    });
  const save = () =>
    void action.run({
      worker: selected || worker,
      save: {
        style,
        basis: view.basis,
        ...(style === 'jobs' ? {} : { amount }),
        ...(style === 'develop' ? { branch: view.branch } : {}),
        ...(style === 'jobs' || !edited.length
          ? {}
          : { changes: Object.fromEntries(edited.flatMap(parts).map((name) => [name, wanted[name]])) }),
      },
    });
  const code = action.error instanceof ApiError ? action.error.code : undefined;
  const chosen = view.styles.find(({ id }) => id === style)!;
  const locked = action.locked;
  const blocked = same
    ? 'No changes yet.'
    : !valid
      ? 'Enter valid values first.'
      : needsWorker && !selected && !worker && 'Choose an authorizing worker first.';
  return (
    <div data-browser-draft data-browser-dirty={draft !== undefined && !same}>
      <fieldset className="work-picks" aria-label="How do you want to work?" disabled={locked}>
        {view.styles.map(({ id, name, text }) => (
          <Pick
            key={id}
            group="work-style"
            title={name}
            text={text}
            picture={pictures[id]}
            checked={id === style}
            disabled={id !== 'jobs' && view.reviews === 'unavailable'}
            pick={() => {
              setOpen('');
              update({ style: id, edits: id === start.style ? start.edits : {} });
            }}
          >
            {view.suggested?.style === id && (
              <span className="work-why">
                {'Suggested. '}
                {view.suggested.reason}
              </span>
            )}
          </Pick>
        ))}
      </fieldset>
      {view.reviews === 'unavailable' && (
        <p className="notice">
          PR reviews aren't set up for this project yet. The person who runs this FireController has to connect them
          first.
        </p>
      )}
      {style === 'develop' && (
        <div className="work-block browser-action-form">
          <BranchInput
            key={view.branch}
            value={branchError ? branch : view.branch}
            disabled={locked}
            change={(name) => {
              action.clearNotice();
              changeBranch(name);
            }}
          />
          {Boolean(branchError) && <p role="alert">That branch can't be used. Check its name.</p>}
          {!branchError && mainPicked && (
            <p role="alert">Work moves from this branch into {view.main_branch}, so it has to be a different one.</p>
          )}
        </div>
      )}
      {style !== 'jobs' && (
        <div className="work-block">
          <h4>How much review?</h4>
          <p className="work-note">
            Reviews start by themselves and use your CodeRabbit allowance. There are two kinds: Hosted runs on GitHub,
            and CLI runs from FireController.
          </p>
          <fieldset className="work-amount" aria-label="How much review?" disabled={locked}>
            {view.amounts.map(({ id, name, text }) => (
              <Pick
                key={id}
                group="work-amount"
                title={name}
                text={text}
                checked={id === amount}
                pick={() => {
                  const next = { ...edits };
                  delete next[workKeys.rounds];
                  delete next[workKeys.tiers];
                  update({ amount: id, edits: next });
                }}
              />
            ))}
          </fieldset>
        </div>
      )}
      <div className="work-block">
        <h4>Settings this fills in</h4>
        {style === 'jobs' ? (
          <p>
            {view.reviews === 'ready'
              ? 'Pauses reviews. Your other settings stay as they are, so you can switch back.'
              : 'None. PR reviews stay off until you pick another way of working.'}
          </p>
        ) : (
          shown.map((name) => (
            <WorkRow
              key={name}
              name={name}
              descriptor={descriptors.get(name)!}
              view={view}
              preset={preset}
              wanted={wanted}
              changed={parts(name).some((item) => changed.includes(item))}
              edited={isEdited(name)}
              open={open === name}
              toggle={() => setOpen(open === name ? '' : name)}
              edit={edit}
              undo={() => undo(name)}
              rounds={range?.rounds}
              disabled={locked}
            />
          ))
        )}
      </div>
      <AgentLines key={chosen.rules} rules={chosen.rules} />
      {needsWorker && !selected && manager && (
        <div className="work-block browser-action-form">
          <AuthorizingWorker
            value={action.retained?.input.worker ?? worker}
            change={(id) => {
              action.clearNotice();
              setWorker(id);
            }}
            disabled={locked}
          />
          <p className="field-note">Automatic reviews start in this worker's name.</p>
        </div>
      )}
      {manager ? (
        <div className="work-save">
          <FormButtons
            reason={!locked && !action.done && blocked}
            notice={
              (locked || code !== 'work_style_changed') && (
                <ActionNotice action={action} error={action.error} done={action.done} />
              )
            }
          >
            <button
              type="button"
              className="primary"
              disabled={locked || !settled || Boolean(blocked)}
              onClick={() => (action.retained ? void action.run(action.retained.input) : save())}
            >
              {action.busy ? 'Saving…' : setUp ? 'Use this' : 'Save changes'}
            </button>
          </FormButtons>
          <span className="work-note" role="status">
            {same
              ? `You work: ${chosen.name}${amountText(view, style, amount)}${editedText(edited.length)}.`
              : changed.length > 0 && !setUp && style !== 'jobs'
                ? 'Crossed-out values are what you have now.'
                : ''}
          </span>
        </div>
      ) : (
        <p className="work-note work-block">
          {session.api.browserCapabilities.allow_writes
            ? "You can't change this: it needs a project manager, and your sign-in can write but not manage this project."
            : readOnlyRefusal}
        </p>
      )}
      {!locked && code === 'work_style_changed' && (
        <p className="notice" role="alert">
          This project's settings changed. Your change wasn’t saved.
        </p>
      )}
    </div>
  );
}

/** The review rounds row stands for two settings that replace each other. */
function parts(name: string) {
  return name === workKeys.rounds ? [workKeys.rounds, workKeys.tiers] : [name];
}
function amountText(view: WorkStyleView, style: Style, amount: Amount) {
  return style === 'jobs' ? '' : `, ${view.amounts.find(({ id }) => id === amount)?.name} review`;
}
function editedText(count: number) {
  return count ? `, with ${count} ${count === 1 ? 'setting' : 'settings'} changed by you` : '';
}

function Pick({
  group,
  title,
  text,
  picture,
  checked,
  disabled,
  pick,
  children,
}: {
  group: string;
  title: string;
  text: string;
  picture?: ReactNode;
  checked: boolean;
  disabled?: boolean;
  pick(): void;
  children?: ReactNode;
}) {
  return (
    <label className="work-pick">
      <input type="radio" name={group} checked={checked} disabled={disabled} onChange={pick} />
      {picture}
      <strong>{title}</strong>
      <span>{text}</span>
      {children}
    </label>
  );
}

function BranchInput({ value, change, disabled }: { value: string; change(branch: string): void; disabled: boolean }) {
  const [text, setText] = useState(value);
  const commit = () => {
    const name = text.trim();
    if (name && name !== value) change(name);
    else setText(value);
  };
  return (
    <label>
      Branch your agents push to
      <input
        className="work-branch"
        type="text"
        maxLength={255}
        spellCheck={false}
        value={text}
        disabled={disabled}
        onChange={(event) => setText(event.target.value)}
        onBlur={commit}
        onKeyDown={(event) => {
          if (event.key === 'Enter') commit();
        }}
      />
    </label>
  );
}

function WorkRow({
  name,
  descriptor,
  view,
  preset,
  wanted,
  changed,
  edited,
  open,
  toggle,
  edit,
  undo,
  rounds,
  disabled,
}: {
  name: string;
  descriptor: SettingDescriptor;
  view: WorkStyleView;
  preset: Values;
  wanted: Values;
  changed: boolean;
  edited: boolean;
  open: boolean;
  toggle(): void;
  edit(values: Values): void;
  undo(): void;
  rounds: Rounds | undefined;
  disabled: boolean;
}) {
  const isRounds = name === workKeys.rounds;
  const title = isRounds ? 'Review rounds' : settingLabels[name];
  const text = (values: Values) => (isRounds ? roundsText(view, values) : settingText(descriptor, values[name] ?? ''));
  const now = text(wanted);
  const before = text(view.current.values);
  // A project without reviews has nothing to cross out but what someone set by hand.
  const was =
    changed && before !== now && (view.reviews === 'ready' || view.current.values[name] !== descriptor.default);
  return (
    <section className="browser-action-form operator-setting work-row" aria-label={title}>
      <div className="operator-setting-line">
        <h4>{title}</h4>
        <span className={now === 'Not set' ? 'operator-setting-default' : undefined}>
          {was && <del className="work-was">{before}</del>}
          {now}
          {edited && <span className="work-edited">Changed by you</span>}
        </span>
        <button
          className="text-button"
          type="button"
          aria-label={`${open ? 'Close' : 'Change'} ${title}`}
          aria-expanded={open}
          onClick={toggle}
        >
          {open ? 'Close' : 'Change'}
        </button>
      </div>
      {open && (
        <div className="operator-setting-body">
          <div className="recipient-actions">
            {isRounds ? (
              <RoundInputs rounds={rounds} change={(next) => edit(roundEdits(next))} disabled={disabled} />
            ) : (
              <label>
                This project
                {descriptor.type === 'enum' ? (
                  <select
                    value={wanted[name]}
                    disabled={disabled}
                    onChange={(event) => edit({ [name]: event.target.value })}
                  >
                    {descriptor.values.map((value) => (
                      <option key={value} value={value}>
                        {settingText(descriptor, value)}
                      </option>
                    ))}
                  </select>
                ) : (
                  <input
                    type={descriptor.type === 'integer' ? 'number' : 'text'}
                    min={descriptor.minimum}
                    max={descriptor.maximum}
                    maxLength={2048}
                    value={wanted[name]}
                    disabled={disabled}
                    onChange={(event) => edit({ [name]: event.target.value })}
                  />
                )}
              </label>
            )}
            {edited && (
              <button type="button" disabled={disabled} onClick={undo}>
                Use the preset's value ({text(preset)})
              </button>
            )}
          </div>
        </div>
      )}
    </section>
  );
}

function RoundInputs({
  rounds,
  change,
  disabled,
}: {
  rounds: Rounds | undefined;
  change(rounds: Rounds): void;
  disabled: boolean;
}) {
  if (!rounds) return null;
  const field = (channel: 'cli' | 'hosted', end: 'minimum' | 'maximum', label: string) => (
    <label>
      {label}
      <input
        className="work-round"
        type="number"
        min={end === 'minimum' ? 0 : 1}
        max={1000}
        value={rounds[channel][end]}
        disabled={disabled}
        onChange={(event) =>
          change({ ...rounds, [channel]: { ...rounds[channel], [end]: Number(event.target.value) } })
        }
      />
    </label>
  );
  return (
    <>
      {field('cli', 'minimum', 'CLI minimum')}
      {field('cli', 'maximum', 'CLI maximum')}
      {field('hosted', 'minimum', 'Hosted minimum')}
      {field('hosted', 'maximum', 'Hosted maximum')}
      <p className="field-note">Your own numbers are the same for every PR size.</p>
    </>
  );
}

function AgentLines({ rules }: { rules: string }) {
  const [status, setStatus] = useState<'copied' | 'failed'>();
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(rules);
      setStatus('copied');
    } catch {
      setStatus('failed');
    }
  };
  return (
    <div className="work-block">
      <h4>What your agents are told</h4>
      <p className="work-note">
        Settings can't tell an agent which branch to use, so this goes in your repository's AGENTS.md.
      </p>
      <pre className="work-rules">{rules}</pre>
      <button type="button" onClick={() => void copy()}>
        {status === 'copied' ? 'Copied' : 'Copy'}
      </button>
      {status === 'failed' && <p role="alert">Select and copy the lines.</p>}
    </div>
  );
}

function Picture({ children }: { children: ReactNode }) {
  return (
    <svg viewBox="0 0 104 72" aria-hidden="true">
      {children}
    </svg>
  );
}
const dots = (y: number, at: number[], accent = false) =>
  at.map((x) => <circle key={x} className={accent ? 'work-dot work-dot-accent' : 'work-dot'} cx={x} cy={y} r="4" />);
const boxes = (at: [number, number][]) =>
  at.map(([x, y]) => <rect key={x} className="work-accent" x={x} y={y} width="22" height="13" rx="3" />);
const pictures: Record<Style, ReactNode> = {
  jobs: (
    <Picture>
      <circle cx="20" cy="36" r="11" />
      <circle cx="84" cy="36" r="11" />
      <path className="work-accent" d="M38 30h28m-5-5 5 5-5 5M66 43H38m5-5-5 5 5 5" />
    </Picture>
  ),
  simple: (
    <Picture>
      <path d="M6 56h92" />
      {dots(56, [12, 50, 92])}
      <path className="work-accent" d="M14 54c4-26 30-26 34 0M54 54c4-26 30-26 34 0" />
    </Picture>
  ),
  stacked: (
    <Picture>
      <path d="M6 62h92" />
      {boxes([
        [12, 42],
        [40, 25],
        [68, 8],
      ])}
      <path d="M23 56v5M34 46h15v-7M62 29h15v-7" />
    </Picture>
  ),
  develop: (
    <Picture>
      <path d="M6 62h92M6 10h92" />
      {dots(10, [14, 28, 42, 56, 70, 84], true)}
      {boxes([
        [12, 30],
        [41, 30],
        [70, 30],
      ])}
      <path d="M23 16v10M52 16v10M81 16v10M23 47v10M52 47v10M81 47v10" />
    </Picture>
  ),
};
