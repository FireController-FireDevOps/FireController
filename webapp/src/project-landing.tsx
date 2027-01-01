import { useState, type CSSProperties, type ReactNode } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Chip } from './chip';
import { EditorialMarkdown } from './editorial-markdown';
import { PageSkeleton } from './loading';
import { ProjectNow } from './project-now';
import { relativeAge, RelativeTime } from './relative-time';
import type { ProjectMapEntry, ProjectMapOverview, ProjectMapPhase, ProjectPulls } from './types';
import { ReadState, signalFor, useVisitor, useWorkspace } from './workspace';
import './project-landing.css';

const stepWords = { done: 'Done', now: 'Now', next: 'Next', later: 'Later' };
type StepState = keyof typeof stepWords;
type Step = { name: string; state: StepState; note: string };

const shown = (entry: ProjectMapEntry): ProjectMapPhase[] => entry.phases.filter((phase) => !phase.archived);

/** The steps of a goal or a big piece of work. A state reads "now" or "now: being joined up". */
export const stepsOf = (entry: ProjectMapEntry): Step[] =>
  shown(entry).map(({ name, state }) => {
    const [word, ...note] = state.split(': ');
    return { name, state: word in stepWords ? (word as StepState) : 'later', note: note.join(': ') };
  });

const partStates = ['not started', 'partly built', 'proven', 'finished'];
const levelWords = ['Not started', 'Partly built', 'Partly built and proven', 'Finished'];
type Part = { name: string; level: number };

/** The parts of an area, the furthest along first. */
const partsOf = (entry: ProjectMapEntry): Part[] =>
  shown(entry)
    .map(({ name, state }) => ({ name, level: Math.max(0, partStates.indexOf(state)) }))
    .sort((a, b) => b.level - a.level);

const isShort = (state: string) => state.length <= 20 && state.trim().split(/\s+/u).length <= 3;

/** A short status is a pill beside the title. */
const ShortState = ({ entry: { state } }: { entry: ProjectMapEntry }) =>
  state && isShort(state) ? <Chip>{state}</Chip> : null;

/** An existing longer status reads as text on a line of its own. */
const LongState = ({ entry: { state } }: { entry: ProjectMapEntry }) =>
  state && !isShort(state) ? <p className="landing-state">{state}</p> : null;

/** Visitors get links in the text as plain words, as in the public About text. */
function Prose({ entry, level }: { entry: ProjectMapEntry; level: 4 | 5 }) {
  const visitor = useVisitor();
  if (!entry.description) return null;
  return (
    <EditorialMarkdown headingBase={level} passiveLinks={!!visitor}>
      {entry.description}
    </EditorialMarkdown>
  );
}

function Road({ steps }: { steps: Step[] }) {
  return (
    <ol className="landing-road" style={{ '--steps': steps.length } as CSSProperties}>
      {steps.map(({ name, state, note }, index) => (
        <li key={index} className={`is-${state}`}>
          <span className="landing-node" aria-hidden="true">
            {state === 'done' ? '✓' : ''}
          </span>
          <div>
            <b>{name}</b>
            <span>
              {note && <span className="visually-hidden">{stepWords[state]}: </span>}
              {note ? note[0].toUpperCase() + note.slice(1) : stepWords[state]}
            </span>
          </div>
        </li>
      ))}
    </ol>
  );
}

const dayMonth = new Intl.DateTimeFormat('en-GB', { day: 'numeric', month: 'short', timeZone: 'UTC' });
const monday = (value: string) => dayMonth.format(new Date(`${value}T00:00:00Z`));

function Weeks({ pulls: { weeks, counted_at: counted } }: { pulls: ProjectPulls }) {
  const [at, setAt] = useState<number>();
  const top = Math.max(...weeks.map((week) => week.merged));
  if (!(top > 0)) return null;
  const best = weeks.findIndex((week) => week.merged === top);
  const last = weeks.length - 1;
  const looked = at === undefined ? undefined : weeks[at];
  return (
    <figure className="landing-weeks">
      <figcaption>
        <b title={`Counted ${relativeAge(counted)}`}>Pull requests merged each week</b>
        <span aria-hidden="true">{looked && `Week of ${monday(looked.monday)}: ${looked.merged}`}</span>
      </figcaption>
      <ol onPointerLeave={() => setAt(undefined)}>
        {weeks.map((week, index) => (
          <li
            key={week.monday}
            className={index === last ? 'is-current' : undefined}
            onPointerEnter={() => setAt(index)}
          >
            <span className="visually-hidden">{`Week of ${monday(week.monday)}: ${week.merged}`}</span>
            {(index === best || index === last) && <em aria-hidden="true">{week.merged}</em>}
            <i style={{ height: `${(week.merged / top) * 100}%` }} />
          </li>
        ))}
      </ol>
      <p aria-hidden="true">
        <span>{monday(weeks[0].monday)}</span>
        <span>This week</span>
      </p>
    </figure>
  );
}

/** "October", or "April 2025" when that was another year. */
export function mergedSince(first: string, now = new Date()): string {
  const at = new Date(first);
  const year = at.getUTCFullYear() === now.getUTCFullYear() ? undefined : ('numeric' as const);
  return new Intl.DateTimeFormat('en-GB', { month: 'long', year, timeZone: 'UTC' }).format(at);
}

function Stats({ overview: { pulls, active_jobs: jobs } }: { overview: ProjectMapOverview }) {
  const visitor = useVisitor();
  const stats: [number, string][] = [];
  if (pulls) {
    stats.push([pulls.merged_30_days, 'merged in the last 30 days']);
    stats.push([
      pulls.merged,
      pulls.first_merge_at ? `merged since ${mergedSince(pulls.first_merge_at)}` : 'merged in total',
    ]);
    stats.push([pulls.open, pulls.open === 1 ? 'open pull request' : 'open pull requests']);
  }
  if (!visitor || visitor.jobs) stats.push([jobs, jobs === 1 ? 'active job' : 'active jobs']);
  if (!stats.length) return null;
  return (
    <dl className="landing-stats">
      {stats.map(([value, label]) => (
        <div key={label}>
          <dt>{label}</dt>
          <dd>{value.toLocaleString('en-GB')}</dd>
        </div>
      ))}
    </dl>
  );
}

function Goal({ goal, overview }: { goal: ProjectMapEntry; overview: ProjectMapOverview }) {
  const steps = stepsOf(goal);
  return (
    <section className="landing-goal" aria-labelledby="landing-goal">
      <div className="landing-goal-words">
        <p className="landing-eyebrow">
          Where it’s heading <ShortState entry={goal} />
        </p>
        <h3 id="landing-goal">{goal.title}</h3>
        <LongState entry={goal} />
        <Prose entry={goal} level={4} />
      </div>
      <Stats overview={overview} />
      {steps.length > 0 && <Road steps={steps} />}
      {overview.pulls && <Weeks pulls={overview.pulls} />}
    </section>
  );
}

const counted = (count: number, one: string) => `${count} ${one}${count === 1 ? '' : 's'}`;

function Areas({ areas }: { areas: ProjectMapEntry[] }) {
  const items = areas.map((entry) => ({ entry, parts: partsOf(entry) }));
  const all = items.flatMap((item) => item.parts);
  const from = (level: number) => all.filter((part) => part.level >= level).length;
  const used = [3, 2, 1, 0].filter((level) => all.some((part) => part.level === level));
  return (
    <section aria-labelledby="landing-areas">
      <header className="landing-head">
        <h3 id="landing-areas">How far along it is</h3>
        {all.length > 0 && (
          <p>
            Split into {counted(all.length, 'part')} across {counted(areas.length, 'area')}. Each block is one part.
          </p>
        )}
      </header>
      {all.length > 0 && (
        <div className="landing-summary">
          <div>
            <strong>{from(1)}</strong>
            <span>of {counted(all.length, 'part')} under way</span>
          </div>
          <div>
            <strong>{from(2)}</strong>
            <span>proven by tests so far</span>
          </div>
          {from(3) > 0 && (
            <div>
              <strong>{from(3)}</strong>
              <span>finished</span>
            </div>
          )}
          <ul className="landing-legend" aria-hidden="true">
            {used.map((level) => (
              <li key={level}>
                <i className={`level-${level}`} />
                {levelWords[level]}
              </li>
            ))}
          </ul>
        </div>
      )}
      <div className="landing-areas">
        {items.map(({ entry, parts }) => (
          <article key={entry.id}>
            <h4>
              {entry.title} <ShortState entry={entry} />
            </h4>
            {parts.length > 0 && (
              <p className="landing-count">
                <strong>
                  {parts.filter((part) => part.level >= 2).length}
                  <small>/{parts.length}</small>
                </strong>{' '}
                proven
              </p>
            )}
            <LongState entry={entry} />
            {parts.length > 0 && (
              <ul className="landing-blocks">
                {parts.map(({ name, level }, index) => (
                  <li key={index} className={`level-${level}`} title={`${name}: ${levelWords[level]}`}>
                    <span className="visually-hidden">{`${name}: ${levelWords[level]}`}</span>
                  </li>
                ))}
              </ul>
            )}
            <Prose entry={entry} level={5} />
          </article>
        ))}
      </div>
    </section>
  );
}

function Pieces({ pieces }: { pieces: ProjectMapEntry[] }) {
  return (
    <section aria-labelledby="landing-pieces">
      <header className="landing-head">
        <h3 id="landing-pieces">Big pieces of work</h3>
      </header>
      <div className="landing-pieces">
        {pieces.map((piece) => {
          const steps = stepsOf(piece);
          return (
            <article key={piece.id}>
              <header>
                <h4>
                  {piece.title} <ShortState entry={piece} />
                </h4>
                {steps.length > 0 && (
                  <span>
                    {steps.filter((step) => step.state === 'done').length} of {steps.length} done
                  </span>
                )}
              </header>
              <LongState entry={piece} />
              <div className="landing-segments" aria-hidden="true">
                {steps.map((step, index) => (
                  <i key={index} className={`is-${step.state}`} />
                ))}
              </div>
              <Prose entry={piece} level={5} />
              <ul>
                {steps.map((step, index) => (
                  <li key={index} className={`is-${step.state}`}>
                    <span>
                      {step.name}
                      {step.note && <small>{step.note}</small>}
                    </span>
                    <b>{stepWords[step.state]}</b>
                  </li>
                ))}
              </ul>
              {piece.next && (
                <p className="landing-next">
                  <b>Next</b> {piece.next}
                </p>
              )}
            </article>
          );
        })}
      </div>
    </section>
  );
}

const placed = ({ goal, areas, pieces }: ProjectMapOverview): boolean => !!goal || !!areas.length || !!pieces.length;

const soon = 4_000;
const later = 60_000;

/**
 * The top of the Project page: the handwritten goal, areas and big pieces of
 * work with live numbers beside them. A project without any gets `plain`.
 */
export function ProjectLanding({ plain, rest }: { plain: ReactNode; rest?: ReactNode }) {
  const { session, key } = useWorkspace();
  const query = useQuery({
    queryKey: [...key, 'map-overview'],
    queryFn: ({ signal }) => session.api.projectMapOverview(signalFor(session, signal)),
    staleTime: Infinity,
    // The service answers at once and asks GitHub meanwhile, so the first counts come a moment later.
    refetchInterval: ({ state: { data, dataUpdateCount } }) =>
      data && placed(data) && !data.pulls ? (dataUpdateCount < 4 ? soon : later) : later * 10,
  });
  const overview = query.data;
  // Use the compact Project banner from the first paint. An empty or
  // unavailable map still falls back to the ordinary page and its full banner.
  if (query.isPending)
    return (
      <div className="landing">
        <PageSkeleton />
      </div>
    );
  if (overview && !placed(overview)) return plain;
  return (
    <>
      <ReadState read={query} error={query.error} loading={false} empty={false} retained={!!overview}>
        {overview && (
          <div className="landing">
            {overview.goal && <Goal goal={overview.goal} overview={overview} />}
            {overview.areas.length > 0 && <Areas areas={overview.areas} />}
            {overview.pieces.length > 0 && <Pieces pieces={overview.pieces} />}
            <ProjectNow />
            {rest}
            <footer className="landing-foot">
              {overview.updated_at && (
                <p>
                  Goals and big pieces of work updated <RelativeTime value={overview.updated_at} />. The rest is live.
                </p>
              )}
              {overview.goal && overview.goal.links.length > 0 && (
                <ul>
                  {overview.goal.links.map((link, index) => (
                    <li key={index}>
                      <a href={link.url} target="_blank" rel="noreferrer noopener">
                        {link.label} ↗
                      </a>
                    </li>
                  ))}
                </ul>
              )}
            </footer>
          </div>
        )}
      </ReadState>
      {!overview && query.error && plain}
    </>
  );
}
