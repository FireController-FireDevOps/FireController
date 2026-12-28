import { useQuery } from '@tanstack/react-query';
import { DetailGap } from './detail-separator';
import { RelativeTime } from './relative-time';
import type { WorkerWakeLocation } from './types';
import { ReadState, signalFor, useWorkspace } from './workspace';

const chats = { codex: 'Codex chat', claude: 'Claude Code chat', routine: 'Claude.ai routine' };

export function WorkerWakeContent({ value }: { value: WorkerWakeLocation }) {
  if (!value.kind) return <p className="worker-wake">No chat to wake. Messages wait until this worker looks.</p>;
  return (
    <p className="worker-wake">
      Messages wake its {chats[value.kind]}
      {value.host && ` on ${value.host}`}
      {value.claimed_at && (
        <>
          <DetailGap />
          <span className="item-meta">
            <span>
              Set <RelativeTime value={value.claimed_at} />
            </span>
          </span>
        </>
      )}
    </p>
  );
}

/** Whether messages can wake this worker, and which chat they wake. */
export function WorkerWake({ workerId }: { workerId: string }) {
  const { session, key } = useWorkspace();
  const query = useQuery({
    queryKey: [...key, 'worker-wake', workerId],
    queryFn: ({ signal }) => session.api.workerWakeLocation(workerId, signalFor(session, signal)),
  });
  return (
    <ReadState read={query} error={query.error} loading={query.isPending} empty={false}>
      {query.data && <WorkerWakeContent value={query.data} />}
    </ReadState>
  );
}
