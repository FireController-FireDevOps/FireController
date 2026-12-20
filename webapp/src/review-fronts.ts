export interface ReviewChannelPosition {
  text: string;
  description?: string;
  checkedAt?: string;
  // The earlier PR this lane waits behind; the lane names it.
  waitingOn?: number;
}

export function formatReviewReason(reason: string): string {
  const words = reason.replaceAll('_', ' ');
  return (
    words.charAt(0).toUpperCase() + words.slice(1).replace(/\b(?:ci|cli|pr)\b/giu, (acronym) => acronym.toUpperCase())
  );
}
export const reviewFixesPending: ReviewChannelPosition = {
  text: 'Fixes pending',
  description: 'See the accepted findings in Review history.',
};
