import { FormButtons } from './form-actions';
import { useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import type { QueueSorting, QueueSortingReceipt } from './api';
import { ActionNotice, useRefreshOnConflict, useBrowserAction } from './browser-actions';
import { readOnlyRefusal } from './review-operator-settings';
import { ReadState, signalFor, useWorkspace } from './workspace';

type Input = { revision: number; mode: 'auto' | 'manual' };
export function QueueSortingSettings() {
  const { session, key } = useWorkspace();

  const query = useQuery({
    queryKey: [...key, 'queue-sorting'],
    queryFn: ({ signal }) => session.api.queueSorting(signalFor(session, signal)),
    staleTime: Infinity,
  });
  return (
    <section className="panel panel-padded">
      <h3>Queue sorting</h3>
      <ReadState read={query} error={query.error} loading={query.isPending} empty={false}>
        {query.data?.reason === 'reviews_unconfigured' ? (
          <p className="notice">Queue sorting is unavailable until review execution is configured.</p>
        ) : (
          query.data && (
            <QueueSortingEditor
              initial={query.data}
              reload={async () => {
                const result = await query.refetch();
                return result.error ? undefined : result.data;
              }}
            />
          )
        )}
      </ReadState>
    </section>
  );
}
function QueueSortingEditor({
  initial,
  reload,
}: {
  initial: QueueSorting;
  reload(): Promise<QueueSorting | undefined>;
}) {
  const { session, key } = useWorkspace();
  const client = useQueryClient();
  const writer = session.api.browserCapabilities.allow_writes;
  const slot = 'queue-sorting';
  const prior = session.actions.get<Input>(slot)?.input;
  const [mode, setMode] = useState<'auto' | 'manual'>(prior?.mode ?? initial.mode);
  const [revision, setRevision] = useState(prior?.revision ?? initial.revision);
  const [refreshing, setRefreshing] = useState(false);
  const action = useBrowserAction<Input, QueueSortingReceipt>(
    slot,
    (input, key, signal) => session.api.setQueueSorting(input.revision, input.mode, key, signal),
    async (receipt) => {
      setRevision(receipt.revision);
      await client.invalidateQueries({ queryKey: key });
    },
  );
  useRefreshOnConflict(action, () => {
    setRefreshing(true);
    void reload()
      .then((fresh) => {
        if (fresh) {
          setRevision(fresh.revision);
          setMode(fresh.mode);
        }
      })
      .finally(() => setRefreshing(false));
  });
  const notice = <ActionNotice action={action} error={action.error} done={action.done} />;
  return (
    <form
      className="browser-action-form"
      onSubmit={(event) => {
        event.preventDefault();
        void action.run({ revision, mode });
      }}
    >
      <label>
        Project queue order
        <select
          aria-label="Project queue order"
          value={mode}
          disabled={refreshing || action.locked || !initial.writable || !writer}
          onChange={(event) => {
            setMode(event.target.value as 'auto' | 'manual');
            action.clearNotice();
          }}
        >
          <option value="auto">Auto</option>
          <option value="manual">Manual</option>
        </select>
      </label>
      {!initial.writable && (
        <p className="notice">
          Sorting changes are temporarily unavailable until compatible backup and rollback readers are installed. The
          displayed mode remains effective.
        </p>
      )}
      <p>
        <strong>Auto:</strong> PRs that don’t depend on another PR go first, and a stack stays in order. Drafts aren’t
        moved down. If FireController can’t tell what a PR depends on, it keeps its place.
      </p>
      <p>
        <strong>Manual:</strong> PRs stay in the order you saved. Switching to Auto and back doesn’t change that order.
      </p>
      <p>Either way, a PR still has to be ready before it’s reviewed.</p>
      {writer ? (
        <FormButtons notice={notice}>
          <button className="primary" type="submit" disabled={refreshing || action.locked || !initial.writable}>
            {action.busy ? 'Saving…' : 'Save queue sorting'}
          </button>
        </FormButtons>
      ) : (
        <>
          <p className="field-note">{readOnlyRefusal}</p>
          {notice}
        </>
      )}
    </form>
  );
}
