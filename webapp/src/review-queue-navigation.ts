import type { ReviewQueueWindowView } from './types';

export function reviewQueueWindowView(search: string): ReviewQueueWindowView {
  const selected = new URLSearchParams(search).getAll('view');
  if (selected.length !== 1) return 'active';
  const view = selected[0];
  return view === 'finished' || view === 'recent' || view === 'merged' ? view : 'active';
}
