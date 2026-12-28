import { watchProjectTabs } from './header-edge';
import { useSyncExternalStore, type ReactNode } from 'react';
import { Link } from 'react-router';
import { healthVisible, openHealthNotice, useHeaderPopover, useNoticePlacement } from './health-banner';
import type { HealthIssueList } from './api';
import { QuestionCount } from './job-questions';
import { useProjectHeading } from './presentation-context';
import { deliveryHash, queueHeadTap } from './review-queue-navigation';
import type { VisitorParts } from './visitor-api';
import './project-tabs.css';

type TabKey =
  'delivery' | 'reviews' | 'jobs' | 'inbox' | 'workers' | 'project' | 'changes' | 'search' | 'health' | 'settings';

/** On a computer: one row, with a line between groups and the last group at the right. */
const groups: TabKey[][] = [
  ['delivery', 'reviews', 'jobs'],
  ['inbox', 'workers'],
  ['project', 'changes'],
  ['search', 'health', 'settings'],
];
/** On a phone: these stay in the bar at the bottom, and the rest open from More. */
const barTabs: TabKey[] = ['delivery', 'reviews', 'workers', 'inbox'];
const moreTabs: TabKey[] = ['jobs', 'project', 'changes', 'search', 'health', 'settings'];

/** What a signed-out visitor can open. The project's address opens the first one. */
export function visitorTabs(visitor: VisitorParts): TabKey[] {
  return (['project', 'reviews', 'jobs', 'workers', 'changes'] as const).filter((key) => visitor[key]);
}

const icons: Partial<Record<TabKey | 'more', string>> = {
  delivery: 'M4 5h5v14H4zM15 5h5v9h-5z',
  reviews: 'M9 6h11M9 12h11M9 18h11M3.5 6l1 1 2-2M3.5 12l1 1 2-2M3.5 18l1 1 2-2',
  workers:
    'M9 11a3.2 3.2 0 1 0 0-6.4a3.2 3.2 0 0 0 0 6.4M3 19.5c0-3.4 2.6-5.5 6-5.5s6 2.1 6 5.5M16 5a3 3 0 0 1 0 5.8M17.5 14.3c2.2.7 3.5 2.6 3.5 5.2',
  jobs: 'M4 8h16v11H4zM9 8V5h6v3M4 13h16',
  project: 'M4 11l8-6 8 6v8H4zM10 19v-5h4v5',
  changes: 'M12 7v5l3.5 2M12 4a8 8 0 1 1 0 16a8 8 0 0 1 0-16',
  inbox: 'M4 13l3-8h10l3 8v6H4zM4 13h5l1 2h4l1-2h5',
  more: 'M5 12h.01M12 12h.01M19 12h.01',
};
function TabIcon({ name }: { name: TabKey | 'more' }) {
  return (
    <svg className={`tab-icon tab-icon-${name}`} viewBox="0 0 24 24" aria-hidden="true">
      <path d={icons[name]} />
    </svg>
  );
}

const phoneQuery = '(max-width: 650px)';
const hasMedia = () => typeof window !== 'undefined' && typeof window.matchMedia === 'function';
function subscribePhone(change: () => void) {
  if (!hasMedia()) return () => {};
  const media = window.matchMedia(phoneQuery);
  media.addEventListener('change', change);
  return () => media.removeEventListener('change', change);
}
function usePhone(): boolean {
  const phone = () => hasMedia() && window.matchMedia(phoneQuery).matches;
  return useSyncExternalStore(subscribePhone, phone, phone);
}

/** A phone's keyboard covers part of the page without making the page itself shorter. */
export function keyboardOpen(): boolean {
  const view = window.visualViewport;
  const field = document.activeElement;
  return Boolean(
    view &&
    field?.matches('input, textarea, [contenteditable="true"]') &&
    document.documentElement.clientHeight - view.height * view.scale > 150,
  );
}
function subscribeKeyboard(change: () => void) {
  if (typeof window === 'undefined') return () => {};
  const view = window.visualViewport;
  view?.addEventListener('resize', change);
  document.addEventListener('focusin', change);
  // The field still has the focus while this event runs.
  const left = () => setTimeout(change);
  document.addEventListener('focusout', left);
  return () => {
    view?.removeEventListener('resize', change);
    document.removeEventListener('focusin', change);
    document.removeEventListener('focusout', left);
  };
}

/** The tab a project page belongs to. Pages without one, such as Notes, light none. */
export function tabAt(
  home: string,
  pathname: string,
  reviewsSelected: boolean,
  first: TabKey = 'delivery',
): TabKey | undefined {
  if (reviewsSelected) return 'reviews';
  if (pathname === home) return first;
  const page = pathname.startsWith(`${home}/`) ? pathname.slice(home.length + 1).split('/')[0] : '';
  return [...barTabs, ...moreTabs].find((key) => key !== 'delivery' && key === page);
}

export function ProjectTabs({
  home,
  pathname,
  reviewsSelected,
  health,
  visitor,
}: {
  home: string;
  pathname: string;
  reviewsSelected: boolean;
  health: HealthIssueList | undefined;
  visitor?: VisitorParts;
}) {
  const phone = usePhone();
  const typing = useSyncExternalStore(subscribeKeyboard, keyboardOpen, () => false);
  const more = useHeaderPopover();
  const labels: Record<TabKey, string> = {
    delivery: 'Delivery',
    reviews: useProjectHeading('reviews'),
    jobs: useProjectHeading('jobs'),
    inbox: useProjectHeading('inbox'),
    workers: useProjectHeading('workers'),
    project: useProjectHeading('map'),
    changes: 'What changed',
    search: 'Search',
    health: 'Health',
    settings: 'Settings',
  };
  // Job lists (including a worker's jobs), job detail and Inbox use the full questions.
  const needsInbox = /^\/projects\/[^/]+\/(?:jobs|inbox|workers\/[^/]+)(?:\/|$)/u.test(pathname);
  const first: TabKey = visitor ? 'project' : 'delivery';
  const visible = visitor && visitorTabs(visitor);
  const at = tabAt(home, pathname, reviewsSelected, first);
  // The header stays in view and shows the same issues, except as bars, which scroll away.
  const inHeader = useNoticePlacement() !== 'bars';
  const notice = inHeader ? '' : openHealthNotice(health);
  const mark = notice && (
    <span className="health-mark">
      <span aria-hidden="true">!</span>
      <span className="visually-hidden">{notice}</span>
    </span>
  );
  const shown = (keys: TabKey[]) =>
    keys.filter((key) => (visible ? visible.includes(key) : key !== 'health' || healthVisible(health)));
  const link = (key: TabKey, icon?: ReactNode, onClick?: () => void) => (
    <Link
      key={key}
      // On a phone the banner fills the first screen, so these two open below it, on every tap.
      to={key === 'delivery' ? home + (phone ? deliveryHash : '') : key === first ? home : `${home}/${key}`}
      // Desktop tabs keep their place. Opening a detail link uses the page heading.
      state={!phone ? { openAt: 'tabs' } : key === 'reviews' ? queueHeadTap : undefined}
      className={at === key ? 'active' : undefined}
      aria-current={at !== key ? undefined : pathname === `${home}/${key}` || key === first ? 'page' : 'location'}
      onClick={onClick}
    >
      {icon}
      <span className="tab-label">{labels[key]}</span>
      {key === 'inbox' && <QuestionCount countOnly={!needsInbox} delivery={at === 'delivery'} />}
      {key === 'health' && mark}
    </Link>
  );
  if (!phone)
    return (
      <nav ref={watchProjectTabs} className="navigation" aria-label="Project navigation">
        {groups
          .map(shown)
          .filter((keys) => keys.length > 0)
          .map((keys) => (
            <div key={keys[0]} className="tab-group">
              {keys.map((key) => link(key))}
            </div>
          ))}
      </nav>
    );
  // A visitor has five tabs at most, so they all fit in the bar.
  if (visible)
    return (
      <nav className={`navigation phone-tabs${typing ? ' typing' : ''}`} aria-label="Project navigation">
        {visible.map((key) => link(key, <TabIcon name={key} />))}
      </nav>
    );
  const inside = at && moreTabs.includes(at) ? at : undefined;
  const close = () => {
    if (!more.current) return;
    more.current.open = false;
    more.current.querySelector('summary')?.focus({ preventScroll: true });
  };
  return (
    <nav className={`navigation phone-tabs${typing ? ' typing' : ''}`} aria-label="Project navigation">
      {barTabs.map((key) => link(key, <TabIcon name={key} />))}
      <details ref={more} name="header-popover">
        <summary className={inside && 'active'} aria-current={inside && 'true'}>
          <TabIcon name="more" />
          {inside && <span className="visually-hidden">More: </span>}
          <span className="tab-label">{inside ? labels[inside] : 'More'}</span>
          {mark}
        </summary>
        <div className="more-tabs">{shown(moreTabs).map((key) => link(key, undefined, close))}</div>
      </details>
    </nav>
  );
}
