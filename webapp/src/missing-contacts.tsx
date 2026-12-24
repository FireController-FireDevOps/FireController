import { useQuery } from '@tanstack/react-query';
import { Link } from 'react-router';
import { healthVisible, useHealthBannerIssues } from './health-banner';
import type { HealthIssueList } from './api';
import type { ProjectRole } from './types';
import { signalFor, useWorkspace } from './workspace';

// Which contacts nobody holds. A retired holder counts as nobody. A paused or
// unreachable one still holds the role: its messages wait in its inbox, and a
// failed wake has its own alert. The other roles fall back to the PR's owner
// or the coordinator, so an empty one loses nothing.
export function missingContacts(roles: ProjectRole[] | undefined, health: HealthIssueList | undefined) {
  return {
    coordinator: roles !== undefined && !roles.some((role) => role.role === 'coordinator' && role.state === 'held'),
    // Only people who can see health issues can set who receives them.
    operators: health !== undefined && healthVisible(health) && !health.operators_configured,
  };
}

export function MissingContactsView({ missing, home }: { missing: ReturnType<typeof missingContacts>; home: string }) {
  return (
    <>
      {missing.coordinator && (
        <p className="notice" role="status">
          <strong>This project has no coordinator.</strong> Messages to the coordinator can’t be sent, and alerts that
          nobody else owns reach no one in this project.{' '}
          <Link to={`${home}/workers`}>Open a worker to give it the coordinator role</Link>
        </p>
      )}
      {missing.operators && (
        <p className="notice" role="status">
          <strong>Nobody receives health alerts.</strong> No agent is told when FireController itself has a problem,
          such as a failed backup or a full disk.{' '}
          <Link to={`${home}/settings?section=health`}>Set the health operators</Link>
        </p>
      )}
    </>
  );
}

/** On the project's home page: the contacts whose absence means messages or alerts reach nobody. */
export function MissingContactsNotice() {
  const { session, key, home } = useWorkspace();
  const roles = useQuery({
    queryKey: [...key, 'project-roles'],
    queryFn: ({ signal }) => session.api.projectRoles(signalFor(session, signal)),
    staleTime: 60_000,
    refetchInterval: 120_000,
  });
  const health = useHealthBannerIssues(session);
  return <MissingContactsView missing={missingContacts(roles.data, health.data)} home={home} />;
}
