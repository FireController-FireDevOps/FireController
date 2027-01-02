import type { ReactNode, RefObject } from 'react';
import './review-queue.css';

// These shells receive presentation only. Reads, authority and navigation belong
// to the private workspace or the separately approved public projection.
export function ReviewRowDisplay({
  id,
  lifecycle,
  position,
  positionLabel,
  rail = true,
  number,
  title,
  url,
  wrapTitle = url
    ? (content) => (
        <a href={url} target="_blank" rel="noopener noreferrer">
          {content}
        </a>
      )
    : undefined,
  githubURL,
  className = '',
  facts,
  children,
  footer,
  priority = false,
}: {
  id?: string;
  lifecycle: 'unknown' | 'open' | 'closed' | 'merged';
  position?: string;
  positionLabel?: string;
  rail?: boolean;
  number: number;
  title: string;
  /** Published rows only: the title opens this address in a new tab. */
  url?: string;
  /** Private rows: the workspace supplies its own title link. */
  wrapTitle?: (content: ReactNode) => ReactNode;
  /** Shows the GitHub mark in the rail, as the row's only way to GitHub. */
  githubURL?: string;
  className?: string;
  facts?: ReactNode;
  children: ReactNode;
  footer?: ReactNode;
  /** A direct queue-priority flag: a tab pinned to the card's top-right corner, outside the status strip. */
  priority?: boolean;
}) {
  const name = (
    <>
      #{number} {title}
    </>
  );
  return (
    <ReviewRowFrame
      id={id}
      lifecycle={lifecycle}
      position={position}
      positionLabel={positionLabel}
      rail={rail}
      className={priority ? `review-row-priority ${className}` : className}
      facts={facts}
      footer={footer}
      github={githubURL ? { url: githubURL, label: `Open #${number} on GitHub` } : undefined}
      heading={
        <div className="review-pull-heading">
          <h3>{wrapTitle ? wrapTitle(name) : name}</h3>
          {priority && (
            <span className="review-priority-tab" title="This PR is directly marked as queue priority.">
              Priority
            </span>
          )}
        </div>
      }
    >
      {children}
    </ReviewRowFrame>
  );
}

function GitHubMark() {
  return (
    <svg className="review-github-mark" viewBox="0 0 16 16" aria-hidden="true">
      <path
        fill="currentColor"
        d="M8 0C3.58 0 0 3.58 0 8c0 3.54 2.29 6.53 5.47 7.59.4.07.55-.17.55-.38 0-.19-.01-.82-.01-1.49-2.01.37-2.53-.49-2.69-.94-.09-.23-.48-.94-.82-1.13-.28-.15-.68-.52-.01-.53.63-.01 1.08.58 1.23.82.72 1.21 1.87.87 2.33.66.07-.52.28-.87.51-1.07-1.78-.2-3.64-.89-3.64-3.95 0-.87.31-1.59.82-2.15-.08-.2-.36-1.02.08-2.12 0 0 .67-.21 2.2.82.64-.18 1.32-.27 2-.27.68 0 1.36.09 2 .27 1.53-1.04 2.2-.82 2.2-.82.44 1.1.16 1.92.08 2.12.51.56.82 1.27.82 2.15 0 3.07-1.87 3.75-3.65 3.95.29.25.54.73.54 1.48 0 1.07-.01 1.93-.01 2.2 0 .21.15.46.55.38A8.01 8.01 0 0 0 16 8c0-4.42-3.58-8-8-8z"
      />
    </svg>
  );
}

/** Shared geometry for populated rows and their decorative loading placeholders. */
export function ReviewRowFrame({
  id,
  lifecycle,
  position,
  positionLabel,
  rail = true,
  className = '',
  github,
  heading,
  facts,
  children,
  footer,
}: {
  id?: string;
  lifecycle: 'unknown' | 'open' | 'closed' | 'merged';
  position?: string;
  positionLabel?: string;
  rail?: boolean;
  className?: string;
  github?: { url: string; label: string };
  heading: ReactNode;
  facts?: ReactNode;
  children: ReactNode;
  footer?: ReactNode;
}) {
  return (
    <li
      id={id}
      data-reading-anchor={id}
      className={`review-queue-row review-row-${lifecycle}${rail ? '' : ' review-row-without-order'} ${className}`}
    >
      {rail && (
        <span className="review-queue-position" role={positionLabel ? 'img' : undefined} aria-label={positionLabel}>
          {position}
          {github && <GitHubMark />}
        </span>
      )}
      {rail && github && (
        <a
          className="review-github-link"
          href={github.url}
          target="_blank"
          rel="noopener noreferrer"
          aria-label={github.label}
          title={github.label}
        />
      )}
      <div className="review-queue-content">
        {heading}
        {facts}
        {children}
        {footer}
      </div>
    </li>
  );
}

export function ReviewLaneDisplay({
  title,
  label = typeof title === 'string' ? title : undefined,
  metadata,
  metadataTitle,
  status,
  children,
  readingAnchor,
  className = '',
  channel,
  laneRef,
}: {
  title: ReactNode;
  label?: string;
  metadata: ReactNode;
  metadataTitle?: string;
  status?: ReactNode;
  children: ReactNode;
  readingAnchor?: string;
  className?: string;
  channel?: 'hosted' | 'cli';
  laneRef?: RefObject<HTMLElement | null>;
}) {
  return (
    <section
      ref={laneRef}
      className={className ? `review-lane ${className}` : 'review-lane'}
      data-channel={channel}
      data-reading-anchor={readingAnchor}
      aria-label={label}
    >
      <div className="review-lane-heading">
        <h4>
          {title}
          {status}
        </h4>
        <span title={metadataTitle}>{metadata}</span>
      </div>
      {children}
    </section>
  );
}

type RoundPillContent = { className: string; title: string; 'aria-label': string; children: ReactNode };
export function reviewRoundCountText(found: number | '?', accepted: number | '?', routed: number | '?'): string {
  return `${found}/${accepted}/${routed}`;
}
export function ReviewRoundPillDisplay({
  found,
  accepted,
  routed,
  className = '',
  zeroAccepted = false,
  title,
  label,
  wrap,
  children,
  status,
}: {
  found: number | '?';
  accepted: number | '?';
  routed: number | '?';
  className?: string;
  zeroAccepted?: boolean;
  title: string;
  label: string;
  wrap?: (content: RoundPillContent) => ReactNode;
  children: ReactNode;
  status?: ReactNode;
}) {
  const content: RoundPillContent = {
    className: ['review-round-pill', className.trim(), zeroAccepted ? 'review-pill-zero' : '']
      .filter(Boolean)
      .join(' '),
    title,
    'aria-label': label,
    children: (
      <>
        <strong>{reviewRoundCountText(found, accepted, routed)}</strong>
        {status && <span className="review-pill-status">{status}</span>}
        {children}
      </>
    ),
  };
  return wrap ? <>{wrap(content)}</> : <span {...content} role="img" />;
}
