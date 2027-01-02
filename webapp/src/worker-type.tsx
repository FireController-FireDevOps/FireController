import { useQueryClient } from '@tanstack/react-query';
import { useState } from 'react';
import { ActionNotice, useBrowserAction } from './browser-actions';
import { FormButtons } from './form-actions';
import type { Worker, WorkerType } from './types';
import { useWorkspace } from './workspace';

export function workerTypeName(value: string | undefined) {
  if (value === 'temporary') return 'Temporary';
  if (value === 'permanent') return 'Permanent';
  return 'Untyped';
}

export function WorkerTypeSelect({
  value,
  onChange,
  disabled,
  showLabel = true,
}: {
  value: WorkerType | '';
  onChange: (value: WorkerType | '') => void;
  disabled: boolean;
  showLabel?: boolean;
}) {
  return (
    <label>
      <span className={showLabel ? undefined : 'visually-hidden'}>Worker type</span>
      <select
        value={value}
        disabled={disabled}
        onChange={(event) => {
          const selected = event.target.value;
          onChange(selected === 'temporary' || selected === 'permanent' ? selected : '');
        }}
      >
        <option value="" disabled>
          Choose a type
        </option>
        <option value="temporary">Temporary</option>
        <option value="permanent">Permanent</option>
      </select>
    </label>
  );
}

export function WorkerTypeSetting({ worker, editable }: { worker: Worker; editable: boolean }) {
  const { session, key } = useWorkspace();
  const cache = useQueryClient();
  const current = worker.worker_type === 'temporary' || worker.worker_type === 'permanent' ? worker.worker_type : '';
  const [selection, setSelection] = useState<WorkerType | ''>();
  const action = useBrowserAction<
    { type: WorkerType; expected: WorkerType | ''; actor: string },
    { id: string; worker_type: WorkerType }
  >(
    JSON.stringify(['worker-type', worker.id]),
    (input, actionKey, signal) =>
      session.api.setWorkerType(worker.id, input.type, input.expected, input.actor, actionKey, signal),
    async () => {
      setSelection(undefined);
      await Promise.all([
        cache.invalidateQueries({ queryKey: [...key, 'workers'] }),
        cache.invalidateQueries({ queryKey: [...key, 'worker', worker.id] }),
      ]);
    },
  );
  const selected = action.retained?.input.type ?? selection ?? current;
  const canSave = !!selected && selected !== current;
  if (!editable) return <p>{workerTypeName(current)}</p>;
  return (
    <form
      className="worker-create"
      onSubmit={(event) => {
        event.preventDefault();
        if (selected && canSave)
          void action.run({ type: selected, expected: current, actor: session.worker?.id ?? '' });
      }}
    >
      <WorkerTypeSelect
        value={selected}
        disabled={action.locked}
        showLabel={false}
        onChange={(value) => {
          setSelection(value);
          action.clearNotice();
        }}
      />
      <FormButtons
        reason={!action.locked && !action.done && !canSave && 'Choose a different type.'}
        notice={<ActionNotice action={action} error={action.error} done={action.done} />}
      >
        <button className="primary" type="submit" disabled={action.locked || !canSave}>
          Save
        </button>
      </FormButtons>
    </form>
  );
}
