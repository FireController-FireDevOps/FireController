import { queryOptions, useQuery, type QueryClient } from '@tanstack/react-query';
import { ApiError } from './api';
import { terminalBrowserSession } from './browser-session';
import { DetailJoin } from './detail-separator';
import { JobLink } from './record-names';
import { RelativeTime, useMinuteRefresh } from './relative-time';
import { retainedTimestampMillis } from './retained-timestamp';
import type { JobChange, JobChanges } from './types';
import { ReadState, signalFor, useVisitor, useWorkspace, type Session } from './workspace';
import './changes-page.css';

const dayName = new Intl.DateTimeFormat('en-GB', { weekday: 'long', day: 'numeric', month: 'long' });
const possibleStartDate = new Intl.DateTimeFormat('en-GB', { day: 'numeric', month: 'short', year: 'numeric' });

/** Splits newest-first changes into the reader's own calendar days. */
export function changeDays(items: JobChange[], now = new Date()): { label: string; items: JobChange[] }[] {
  const yesterday = new Date(now.getFullYear(), now.getMonth(), now.getDate() - 1);
  const days: { label: string; items: JobChange[] }[] = [];
  for (const item of items) {
    const at = new Date(retainedTimestampMillis(item.at));
    const same = (day: Date) => at.toDateString() === day.toDateString();
    const label = same(now) ? 'Today' : same(yesterday) ? 'Yesterday' : dayName.format(at);
    const last = days[days.length - 1];
    if (last?.label === label) last.items.push(item);
    else days.push({ label, items: [item] });
  }
  return days;
}

export function ChangeAge({ item }: { item: JobChange }) {
  return item.at_is_latest_possible_start ? (
    <span>by {possibleStartDate.format(new Date(retainedTimestampMillis(item.at)))}</span>
  ) : (
    <RelativeTime value={item.at} />
  );
}

function ChangeRow({ item }: { item: JobChange }) {
  const visitor = useVisitor();
  return (
    <li>
      <div>
        <h4>{item.title}</h4>
        <p className="change-body">{item.body}</p>
        <p className="change-detail">
          <DetailJoin parts={[<ChangeAge item={item} />, !visitor && <JobLink id={item.job_id}>Job</JobLink>]} />
        </p>
      </div>
    </li>
  );
}

/** One-liners, folded so the day shows what people would notice first. */
function SmallerChanges({ items }: { items: JobChange[] }) {
  if (!items.length) return null;
  return (
    <details className="smaller-changes">
      <summary>Smaller changes ({items.length})</summary>
      <ul>
        {items.map((item) => (
          <li key={`${item.job_id}:${item.title}`}>
            <DetailJoin
              parts={[
                <JobLink id={item.job_id}>{item.title}</JobLink>,
                item.at_is_latest_possible_start && <ChangeAge item={item} />,
              ]}
            />
          </li>
        ))}
      </ul>
    </details>
  );
}

/** The live feed brings new changes. The slow repeat only drops ones that leave the service's window of days. */
export function changesQueryOptions(session: Session, key: readonly string[], headlines = false) {
  return queryOptions({
    queryKey: [...key, 'changes', ...(headlines ? ['headlines'] : [])],
    queryFn: ({ signal }) =>
      session.api.changes(AbortSignal.any([signalFor(session, signal), session.projectController.signal]), headlines),
    staleTime: 60_000,
    refetchInterval: ({ state: { error } }) =>
      error instanceof ApiError && terminalBrowserSession(error) ? false : 300_000,
  });
}

/** A full digest can supply headlines immediately. The reverse would show an incomplete digest. */
export function useChanges(headlinesFor?: QueryClient) {
  const { session, key } = useWorkspace();
  const headlines = !!headlinesFor && !session.visitor;
  const read = useQuery({
    ...changesQueryOptions(session, key, headlines),
    placeholderData: headlines
      ? () => headlinesFor.getQueryData<JobChanges>(changesQueryOptions(session, key).queryKey)
      : undefined,
  });
  return { read, changes: read.data?.project_id === session.project.id ? read.data : undefined };
}

export function ChangesPage() {
  useMinuteRefresh(true);
  const { read, changes } = useChanges();
  return (
    <>
      <div className="page-heading tab-heading">
        <h2>What changed</h2>
      </div>
      <ReadState read={read} error={read.error} loading={read.isPending} empty={false}>
        {changes && !changes.items.length && (
          <section className="panel">
            <p className="empty">Nothing in the last {changes.days} days.</p>
          </section>
        )}
        {changes &&
          changeDays(changes.items).map((day) => (
            <section key={day.label} className="panel change-day" aria-label={day.label}>
              <div className="section-heading">
                <h3>{day.label}</h3>
              </div>
              {day.items.some((item) => item.size !== 'small') && (
                <ul className="job-list">
                  {day.items
                    .filter((item) => item.size !== 'small')
                    .map((item) => (
                      <ChangeRow key={`${item.job_id}:${item.title}`} item={item} />
                    ))}
                </ul>
              )}
              <SmallerChanges items={day.items.filter((item) => item.size === 'small')} />
            </section>
          ))}
        {changes?.truncated && <p className="notice">Older changes are left out.</p>}
      </ReadState>
    </>
  );
}
