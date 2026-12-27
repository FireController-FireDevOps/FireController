import { ClaudeReading, CodexReading, CodexWaitText } from './codex-usage';
import type { ReactNode } from 'react';
import { useQuery } from '@tanstack/react-query';
import { DetailJoin } from './detail-separator';
import type { Computer, ComputerEvent } from './generated/api-types';
import { refreshEvery, retryOverloaded } from './read-retry';
import { RelativeTime } from './relative-time';
import { useWorkspace } from './workspace';

/** Worst first, which is also the order they are listed in. */
export const computerStates: Record<Computer['state'], [label: string, order: number]> = {
  quiet: ['Gone quiet', 0],
  worse: ['Very tight', 1],
  tight: ['Tight', 2],
  ok: ['Fine', 3],
  off: ['Off', 4],
};
export const computerInTrouble = ({ state }: Computer) => computerStates[state][1] < 3;
export const computerInDanger = ({ state }: Computer) => computerStates[state][1] < 2;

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

const dialTone = (percent: number, warn: number, bad: number) =>
  percent >= bad ? 'dial-bad' : percent >= warn ? 'dial-warn' : 'dial-fine';
const used = (free: number, total: number) => (total > 0 ? 100 - (free / total) * 100 : 0);

function Dials({ reading }: { reading: Computer['reading'] }) {
  const memory = used(reading.memory_free_mb, reading.memory_total_mb);
  const disk = used(reading.disk_free_mb, reading.disk_total_mb);
  const stalled = reading.stall_percent;
  const dials = [
    { name: 'Memory used', percent: memory, tone: dialTone(memory, 85, 95), free: reading.memory_free_mb },
    ...(stalled === undefined
      ? []
      : [{ name: 'Stalled, waiting for memory', percent: stalled, tone: dialTone(stalled, 10, 30) }]),
    { name: 'Disk used', percent: disk, tone: dialTone(disk, 85, 95), free: reading.disk_free_mb },
  ];
  return (
    <div className="computer-dials">
      {dials.map(({ name, percent, tone, free }) => (
        <div key={name} className={tone}>
          <svg viewBox="0 0 100 62" aria-hidden="true">
            <path d="M10 54a40 40 0 0 1 80 0" pathLength={100} />
            <path
              className="dial-fill"
              d="M10 54a40 40 0 0 1 80 0"
              pathLength={100}
              strokeDasharray={`${Math.max(1, percent)} 200`}
            />
          </svg>
          <strong>{Math.round(percent)}%</strong>
          <span>{name}</span>
          {free !== undefined && <span>{size(free)} free</span>}
        </div>
      ))}
    </div>
  );
}

function Usage({ reading }: { reading: Computer['reading'] }) {
  return (
    <>
      {reading.groups.map((group) => (
        <p key={group.name} className="computer-line">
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
        <p className="computer-line">
          <DetailJoin
            parts={[
              'Using the most',
              ...reading.users.map((user) => (
                <span key={`${user.program} ${user.chat_id ?? ''}`} title={user.chat_id && `Chat ${user.chat_id}`}>
                  {user.program} <strong>{size(user.memory_mb)}</strong>
                  {user.chat_kind && ` in a ${user.chat_kind === 'codex' ? 'Codex' : 'Claude'} chat`}
                </span>
              )),
            ]}
          />
        </p>
      )}
    </>
  );
}

const firstSentence = (text: string) => /^.*?[.!?](?=\s|$)/u.exec(text)?.[0] ?? text;

/** One computer: what is wrong first, then its reading, then what FireController saw and did. */
export function ComputerCard({
  computer,
  link,
  children,
}: {
  computer: Computer;
  link?: ReactNode;
  children?: ReactNode;
}) {
  const { reading, events, state } = computer;
  const [label] = computerStates[state];
  const [latest] = events;
  // Its last reading is old, so it may no longer be true.
  const old = state === 'quiet' || state === 'off';
  return (
    <section className={`panel computer-card place-${state}`} aria-label={computer.name}>
      <header>
        <h3>{computer.name}</h3>
        <span className="health-pill">{label}</span>
        <span className="health-when">
          {state === 'ok' ? 'Last reading' : `${label} since`}{' '}
          <RelativeTime value={state === 'ok' ? computer.seen_at : computer.since} />
        </span>
      </header>
      {computerInTrouble(computer) && (latest || link) && (
        <div className="computer-alert">
          {latest && (
            <>
              <p>
                <strong>{firstSentence(latest.saw)}</strong>
              </p>
              <p>{firstSentence(latest.did.replace('The user is alerted too. ', ''))}</p>
            </>
          )}
          {link}
        </div>
      )}
      {children}
      <CodexReading computer={computer} />
      <ClaudeReading computer={computer} />
      <div className={old ? 'computer-old' : undefined}>
        <Dials reading={reading} />
      </div>
      {!old && <Usage reading={reading} />}
      <p className="computer-line">
        {old ? 'These are from its last reading.' : computer.steps_on ? 'Acts when tight' : 'Report only'}
      </p>
      {events.length > 0 && (
        <details>
          <summary>What happened</summary>
          <Events events={events} />
        </details>
      )}
    </section>
  );
}

/** The computers this project's agents run on. Any reader of the project sees them. */
export function useComputers() {
  const { session } = useWorkspace();
  return useQuery({
    enabled: !session.visitor,
    queryKey: ['fc', session.nonce, session.instanceId, session.project.id, 'computers'],
    queryFn: ({ signal }) => session.api.computers(signal),
    staleTime: 30000,
    refetchInterval: refreshEvery(60000),
    retry: retryOverloaded,
  });
}

export function CodexWait({ worker }: { worker: string }) {
  const query = useComputers();
  const computer = query.data?.items.find((item) => item.waiting_workers?.includes(worker));
  return !query.error && computer?.codex?.held ? (
    <CodexWaitText until={computer.hold_until} expected={computer.codex.expected} />
  ) : null;
}
