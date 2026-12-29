import { lazy, Suspense, type FunctionComponent, type ReactNode } from 'react';
import { PageSkeleton } from './loading';

export function PageUnavailable() {
  return (
    <div className="notice" role="alert">
      This page could not be loaded. Check your connection and reload it.
    </div>
  );
}

// Suspend only this page. A missing chunk after a deployment must leave
// the workspace and any unsent work intact until the person can reload.
export function lazyPage<Props extends object>(
  load: () => Promise<FunctionComponent<Props>>,
  fallback: ReactNode = <PageSkeleton />,
) {
  const Page = lazy<FunctionComponent<Props>>(async () => ({ default: await load().catch(() => PageUnavailable) }));
  return function DeferredPage(props: Props) {
    return (
      <Suspense fallback={fallback}>
        <Page {...props} />
      </Suspense>
    );
  };
}
