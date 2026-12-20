/** Reserve the public page shell without inventing its identity or sections. */
export function PublicProjectSkeleton({ embedded = false }: { embedded?: boolean }) {
  const Layout = embedded ? 'div' : 'main';
  return (
    <div className="public-project public-project-skeleton">
      {!embedded && (
        <header className="mast" aria-hidden="true">
          <div className="mast-inner">
            <span className="skeleton-line skeleton-public-brand" />
            <span className="skeleton-line skeleton-public-mast" />
          </div>
        </header>
      )}
      <Layout className="public-layout">
        <span className="visually-hidden" role="status">
          Loading published project
        </span>
        <div aria-hidden="true">
          <div className="public-hero">
            <div>
              <span className="skeleton-line skeleton-public-eyebrow" />
              <span className="skeleton-line skeleton-public-title" />
              <span className="skeleton-line skeleton-medium" />
              <span className="skeleton-line skeleton-short" />
              <span className="skeleton-line skeleton-public-link" />
            </div>
            <div className="public-hero-status">
              <span className="skeleton-line skeleton-public-pill" />
              <span className="skeleton-line skeleton-public-date" />
              <span className="skeleton-line skeleton-public-action" />
            </div>
          </div>
          <div className="public-navigation">
            <span className="skeleton-line" />
            <span className="skeleton-line" />
            <span className="skeleton-line" />
          </div>
          <div className="public-skeleton-content">
            <span className="skeleton-line skeleton-title" />
            <span className="skeleton-line" />
            <span className="skeleton-line" />
            <span className="skeleton-line skeleton-medium" />
          </div>
        </div>
      </Layout>
    </div>
  );
}

export function PublicHistorySkeleton() {
  return (
    <div className="public-history-skeleton" role="status">
      <span className="visually-hidden">Loading published history</span>
      <div aria-hidden="true">
        <span className="skeleton-line skeleton-medium" />
      </div>
    </div>
  );
}
