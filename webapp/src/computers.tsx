import { useQuery } from '@tanstack/react-query';
import { DetailJoin } from './detail-separator';
import type { Computer, ComputerEvent, Computers } from './generated/api-types';
import { refreshEvery, retryOverloaded } from './read-retry';
import { RelativeTime } from './relative-time';
import { ReadState, useWorkspace } from './workspace';
import './computers.css';

const states: Record<Computer['state'], [label: string, badge: string]> = {
  ok: ['Fine', 'status-completed'],
  tight: ['Tight', 'status-active'],
  worse: ['Very tight', 'status-blocked'],
  quiet: ['Gone quiet', 'status-blocked'],
  off: ['Off', 'neutral'],
};

function size(megabytes: number): string {
  return megabytes < 1024 ? `${megabytes} MB` : `${(megabytes / 1024).toFixed(megabytes < 102400 ? 1 : 0)} GB`;
}

function Events({ events }: { events: ComputerEvent[] }) {
  return events.map((event) => (
    <div className="computer-event" key={`${event.at} ${event.state}`}>
      <p className="item-meta">
        <span>
          <RelativeTime value={event.at} />
        </span>
      </p>
      <p className="full-text">{event.saw}</p>
      <p className="full-text">{event.did}</p>
    </div>
  ));
}

function ComputerRow({ computer }: { computer: Computer }) {
  const { reading, events } = computer;
  const [label, badge] = states[computer.state];
  const [latest, ...earlier] = events;
  return (
    <li>
      <div>
        <span className={`badge ${badge}`}>{label}</span>
        <span className="job-title">{computer.name}</span>
        <p className="item-meta">
          <span>
            Last reading <RelativeTime value={computer.seen_at} />
          </span>
          {computer.state !== 'ok' && (
            <span>
              {label} since <RelativeTime value={computer.since} />
            </span>
          )}
          <span>{computer.steps_on ? 'Acts when tight' : 'Report only'}</span>
        </p>
        <p className="full-text">
          <DetailJoin
            parts={[
              `${size(reading.memory_free_mb)} of ${size(reading.memory_total_mb)} memory free`,
              reading.stall_percent !== undefined && `Stalled ${Math.round(reading.stall_percent)}%`,
              `${size(reading.disk_free_mb)} of ${size(reading.disk_total_mb)} disk free`,
            ]}
          />
        </p>
        {reading.groups.map((group) => (
          <p key={group.name} className="full-text">
            <DetailJoin
              parts={[
                `${group.name} uses ${size(group.memory_mb)} of its ${size(group.limit_mb)} limit`,
                `Stalled ${Math.round(group.stall_percent)}%`,
                group.limit_hits > 0 && `Held back ${group.limit_hits} times since the last reading`,
              ]}
            />
          </p>
        ))}
        {reading.users.length > 0 && (
          <p className="full-text">
            Using the most:{' '}
            <DetailJoin
              parts={reading.users.map((user) => (
                <span key={`${user.program} ${user.chat_id ?? ''}`} title={user.chat_id && `Chat ${user.chat_id}`}>
                  {user.program} {size(user.memory_mb)}
                  {user.chat_kind && ` in a ${user.chat_kind === 'codex' ? 'Codex' : 'Claude'} chat`}
                </span>
              ))}
            />
          </p>
        )}
        {latest && <Events events={[latest]} />}
        {earlier.length > 0 && (
          <details>
            <summary>Earlier</summary>
            <Events events={earlier} />
          </details>
        )}
      </div>
    </li>
  );
}

export function ComputerList({ computers }: { computers: Computers }) {
  return (
    <ul className="job-list">
      {computers.items.map((computer) => (
        <ComputerRow key={computer.host} computer={computer} />
      ))}
    </ul>
  );
}

/** The computers this project's agents run on. Any reader of the project sees them. */
export function ComputersPanel() {
  const { session } = useWorkspace();
  const query = useQuery({
    queryKey: ['fc', session.nonce, session.instanceId, session.project.id, 'computers'],
    queryFn: ({ signal }) => session.api.computers(signal),
    staleTime: 30000,
    refetchInterval: refreshEvery(60000),
    retry: retryOverloaded,
  });
  return (
    <section className="panel computers" aria-label="Computers">
      <div className="section-heading">
        <h3>Computers</h3>
      </div>
      <ReadState error={query.data ? null : query.error} loading={query.isPending} empty={false}>
        {query.data?.items.length ? (
          <ComputerList computers={query.data} />
        ) : (
          <p className="empty">No computer has sent a reading. The wake helper sends them.</p>
        )}
      </ReadState>
      {query.data && query.isError && (
        <p className="notice" role="status">
          Could not refresh the computers. Showing the last known readings.
        </p>
      )}
    </section>
  );
}
