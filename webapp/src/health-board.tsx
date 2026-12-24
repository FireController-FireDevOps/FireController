import { useState, type ReactNode } from 'react';
import { Link } from 'react-router';
import type { HealthIssue } from './api';
import { ComputerCard, computerInDanger, computerInTrouble, computerStates, useComputers } from './computers';
import type { Computer } from './generated/api-types';
import { ReadState } from './workspace';
import './health-board.css';

// What FireController's own problems are about, as headings under it.
const areas: [name: string, kinds: string[]][] = [
  ['FireController’s server', ['disk_low', 'memory_high', 'overload', 'unclean_restart']],
  ['Backups', ['backup_local', 'backup_offsite', 'restore_proof']],
  ['Reviews', ['coderabbit_chat_limit']],
  ['GitHub', ['branch_ci_failed', 'webhooks']],
  ['Waking workers', ['wake_failed', 'wake_stuck']],
  ['Reported faults', ['controller_fault']],
];

function areaOf(issue: HealthIssue): string {
  const kind = issue.kind === 'overload' && issue.subject === 'webhooks' ? 'webhooks' : issue.kind;
  return areas.find(([, kinds]) => kinds.includes(kind))?.[0] ?? 'Other';
}

// These belong to the computer they name, never to FireController.
const aboutComputer = (issue: HealthIssue) => issue.kind === 'computer_quiet';

const rank = (issue: HealthIssue) => (issue.state !== 'open' ? 2 : issue.severity === 'critical' ? 0 : 1);

function grouped(issues: HealthIssue[]): [area: string, issues: HealthIssue[]][] {
  const groups = new Map<string, HealthIssue[]>();
  for (const issue of [...issues].sort((a, b) => rank(a) - rank(b))) {
    const area = areaOf(issue);
    groups.set(area, [...(groups.get(area) ?? []), issue]);
  }
  return [...groups];
}

function summary(open: HealthIssue[]): { state: Computer['state']; text: string } {
  const critical = open.filter(({ severity }) => severity === 'critical').length;
  const warnings = open.length - critical;
  const text = [
    critical && `${critical} critical`,
    warnings && `${warnings} ${warnings === 1 ? 'warning' : 'warnings'}`,
  ];
  return {
    state: critical ? 'worse' : warnings ? 'tight' : 'ok',
    text: text.filter(Boolean).join(', ') || 'Fine',
  };
}

function Tile(props: {
  name: string;
  state: Computer['state'];
  text: string;
  pressed: boolean;
  computer?: boolean;
  pick(): void;
}) {
  return (
    <button
      type="button"
      className={`health-tile place-${props.state}`}
      aria-pressed={props.pressed}
      onClick={props.pick}
    >
      <svg viewBox="0 0 24 24" aria-hidden="true">
        <path
          d={
            props.computer
              ? 'M3 5h18v11H3zM8 20h8M12 16v4'
              : 'M12 3c1 4 5 5.5 5 10a5 5 0 0 1-10 0c0-2 1-3 2-4 .5 1.5 1 2 2 2 0-3-.5-5 1-8z'
          }
        />
      </svg>
      <strong>{props.name}</strong>
      <span>{props.text}</span>
    </button>
  );
}

export interface OwnIssues {
  /** Every open issue, whatever the status filter. */
  open: HealthIssue[];
  /** The issues the status filter picked. */
  listed: HealthIssue[];
  status: 'open' | 'all' | 'resolved';
  loading: boolean;
  error: unknown;
  picker: ReactNode;
  row(issue: HealthIssue): ReactNode;
  href(issue: HealthIssue): string;
}

const nothing = {
  open: 'Nothing is wrong with FireController or its server.',
  all: 'No issues.',
  resolved: 'No resolved issues.',
};

/**
 * A tile for FireController and for each computer. Only the picked one shows
 * below, so a problem always sits under what it belongs to. `own` is left out
 * for someone who may not see FireController's issues.
 */
export function HealthBoard({ own }: { own?: OwnIssues }) {
  const query = useComputers();
  const computers = [...(query.data?.items ?? [])].sort(
    (a, b) => computerStates[a.state][1] - computerStates[b.state][1],
  );
  const mine = summary((own?.open ?? []).filter((issue) => !aboutComputer(issue)));
  // It opens on the worst place and then stays put, whatever later reads say.
  // A status in the address is about FireController's list.
  const [picked, setPicked] = useState<string>();
  if (picked === undefined && !query.isPending) {
    const [worst] = computers;
    const computerFirst =
      worst &&
      (!own ||
        (own.status === 'open' &&
          mine.state !== 'worse' &&
          (computerInDanger(worst) || (mine.state === 'ok' && computerInTrouble(worst)))));
    setPicked(computerFirst ? worst.host : '');
  }
  const shown = computers.find(({ host }) => host === picked) ?? (own ? undefined : computers[0]);

  const listed = own?.listed ?? [];
  const about = (computer: Computer) => (issue: HealthIssue) => aboutComputer(issue) && issue.subject === computer.host;
  const strays = query.isPending
    ? []
    : listed.filter((issue) => aboutComputer(issue) && !computers.some((computer) => about(computer)(issue)));
  const alert = shown && computerInTrouble(shown) ? own?.open.find(about(shown)) : undefined;
  const others = shown ? listed.filter(about(shown)).filter(({ id }) => id !== alert?.id) : [];
  const groups = grouped(listed.filter((issue) => !aboutComputer(issue)));
  return (
    <div className="health-board">
      {(own || computers.length > 0) && (
        <div className="health-tiles" role="group" aria-label="Places">
          {own && <Tile name="FireController" {...mine} pressed={!shown} pick={() => setPicked('')} />}
          {computers.map(({ host, name, state }) => (
            <Tile
              key={host}
              computer
              name={name}
              state={state}
              text={computerStates[state][0]}
              pressed={shown?.host === host}
              pick={() => setPicked(host)}
            />
          ))}
        </div>
      )}
      <ReadState error={query.data ? null : query.error} loading={false} empty={false}>
        {query.data && computers.length === 0 && (
          <p className="health-note-line">No computer has sent a reading. The wake helper sends them.</p>
        )}
        {query.data && query.isError && (
          <p className="notice" role="status">
            Could not refresh the computers. Showing the last known readings.
          </p>
        )}
      </ReadState>
      {strays.length > 0 && own && <ul className="panel health-rows">{strays.map(own.row)}</ul>}
      {shown ? (
        <ComputerCard
          key={shown.host}
          computer={shown}
          link={alert && own && <Link to={own.href(alert)}>Open this issue ↗</Link>}
        >
          {others.length > 0 && own && <ul className="health-rows">{others.map(own.row)}</ul>}
        </ComputerCard>
      ) : (
        own && (
          <section aria-label="FireController">
            <div className="health-title">
              <h3>FireController</h3>
              {own.picker}
            </div>
            <div className="panel">
              <ReadState
                error={own.error}
                loading={own.loading}
                empty={groups.length === 0}
                emptyText={nothing[own.status]}
              >
                {groups.map(([area, issues]) => (
                  <section key={area} className="health-area">
                    <h4>{area}</h4>
                    <ul className="health-rows">{issues.map(own.row)}</ul>
                  </section>
                ))}
              </ReadState>
            </div>
          </section>
        )
      )}
    </div>
  );
}
