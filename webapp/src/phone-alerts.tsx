import { useQuery } from '@tanstack/react-query';
import { Link } from 'react-router';
import { ApiError } from './api';
import { terminalBrowserSession } from './browser-session';
import type { PhoneAlert, PhoneAlertList } from './generated/api-types';
import { refreshEvery, retryOverloaded } from './read-retry';
import { RelativeTime } from './relative-time';
import { ReadState, useWorkspace } from './workspace';
import './phone-alerts.css';

const shown = 5;

function Alerts({ alerts, issues }: { alerts: PhoneAlert[]; issues: string }) {
  return (
    <ul className="job-list">
      {alerts.map((alert) => (
        <li key={alert.id}>
          <div>
            <span className="job-title">
              {alert.issue_id ? <Link to={`${issues}/${alert.issue_id}`}>{alert.title}</Link> : alert.title}
            </span>
            <p className="item-meta">
              <span>
                Sent <RelativeTime value={alert.sent_at} />
              </span>
            </p>
            <p className="full-text">{alert.body}</p>
          </div>
        </li>
      ))}
    </ul>
  );
}

export function PhoneAlertRows({ list, issues }: { list: PhoneAlertList; issues: string }) {
  if (!list.items.length) return <p className="empty">No phone alerts recorded yet. Each one is kept for 90 days.</p>;
  const earlier = list.items.slice(shown);
  return (
    <>
      <Alerts alerts={list.items.slice(0, shown)} issues={issues} />
      {earlier.length > 0 && (
        <details>
          <summary>Earlier</summary>
          <Alerts alerts={earlier} issues={issues} />
        </details>
      )}
    </>
  );
}

/** The alerts sent to the operators' phone, for those who can see health issues. */
export function PhoneAlertsPanel() {
  const { home, session } = useWorkspace();
  const query = useQuery({
    queryKey: ['fc', session.nonce, session.instanceId, session.project.id, 'phone-alerts'],
    queryFn: ({ signal }) => session.api.phoneAlerts(signal),
    staleTime: 30000,
    refetchInterval: refreshEvery(60000),
    retry: retryOverloaded,
  });
  const terminal = query.error instanceof ApiError && terminalBrowserSession(query.error);
  const showCached = query.data && query.isError && !terminal;
  return (
    <section className="panel phone-alerts" aria-label="Phone alerts">
      <div className="section-heading">
        <h3>Phone alerts</h3>
      </div>
      <ReadState error={showCached ? null : query.error} loading={query.isPending} empty={false}>
        {query.data && <PhoneAlertRows list={query.data} issues={`${home}/health`} />}
      </ReadState>
      {showCached && (
        <p className="notice" role="status">
          Could not refresh the phone alerts. Showing the last known list.
        </p>
      )}
    </section>
  );
}
