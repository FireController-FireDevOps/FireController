import './review-queue.css';

export function ReviewQueuePosition({ position }: { position?: number }) {
  if (position === undefined) return null;
  const rank = position + 1;
  return <span className="review-window-position" title="Position in this retained queue view">Position {rank}</span>;
}

export function ReviewTopologyHint({ parent, moved }: { parent?: number; moved?: boolean }) {
  if (!parent && !moved) return null;
  return (
    <p className="review-window-topology">
      {parent ? `Observed parent: PR #${parent}` : 'Parent position unavailable'}
      {moved && ' · Observed base differs from parent head'}
    </p>
  );
}
