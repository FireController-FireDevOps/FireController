import { useState, type ReactNode } from 'react';
import { Link, matchPath } from 'react-router';
import { githubRepositoryURL } from './github-links';

export function ProjectIdentityHero({
  name,
  repository,
  category,
  introduction,
  publicHref,
}: {
  name: string;
  repository: string;
  category?: string;
  introduction?: string;
  /** Where the public page opens, when the project is published. */
  publicHref?: string;
}) {
  const href = githubRepositoryURL(repository);
  return (
    <section className="hero project-identity project-introduction">
      <div className="hero-project">
        {category && <p className="project-introduction-category">{category}</p>}
        {/* The heading stays just the name; the link inside says where it goes. */}
        <h1 aria-label={publicHref ? name : undefined}>
          {publicHref ? (
            <Link className="project-identity-link" to={publicHref} aria-label={`${name}, public page`}>
              {name}
              <span className="project-identity-arrow">{'\u00a0'}↗</span>
            </Link>
          ) : (
            name
          )}
        </h1>
        <p className="repository">
          {href ? (
            <a href={href} target="_blank" rel="noreferrer noopener">
              {repository}
            </a>
          ) : (
            repository
          )}
        </p>
        {introduction && <p className="project-introduction-text">{introduction}</p>}
      </div>
    </section>
  );
}

/** Keeps the banner one tap away where the page's own content has to come first. */
export function FoldedHero({ name, label, children }: { name: string; label: string; children: ReactNode }) {
  const [open, setOpen] = useState(false);
  return (
    <>
      {!open && <h1 className="visually-hidden">{name}</h1>}
      <details className="folded-hero" onToggle={(event) => setOpen(event.currentTarget.open)}>
        <summary>{label}</summary>
        {open && children}
      </details>
    </>
  );
}

/** The person's own inbox, the workers and each worker's page start with what waits, so the banner is folded there. */
export const bannerFolded = (pathname: string) =>
  ['/:site/:projectId/inbox', '/:site/:projectId/workers', '/:site/:projectId/workers/:workerId'].some((path) =>
    matchPath(path, pathname),
  );
