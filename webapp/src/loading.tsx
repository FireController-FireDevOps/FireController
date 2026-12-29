/** Neutral placeholders never reuse labels or content from an unverified session. */
export function PageSkeleton({ rows = 3, label = 'Loading content' }: { rows?: number; label?: string }) {
  return (
    <div className="page-skeleton" role="status">
      <span className="visually-hidden">{label}</span>
      <div aria-hidden="true">
        {Array.from({ length: rows }, (_, index) => (
          <div className="skeleton-row" key={index}>
            <span className="skeleton-line skeleton-short" />
            <span className="skeleton-line" />
            <span className="skeleton-line skeleton-medium" />
          </div>
        ))}
      </div>
    </div>
  );
}
