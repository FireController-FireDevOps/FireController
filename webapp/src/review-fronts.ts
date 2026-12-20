export interface ReviewChannelPosition {
  text: string;
  description?: string;
  checkedAt?: string;
  // The earlier PR this lane waits behind; the lane names it.
  waitingOn?: number;
}

export function formatReviewReason(reason: string): string {
  const words = reason.replaceAll('_', ' ').replace(/\b(?:ci|cli|pr)\b/giu, (acronym) => acronym.toUpperCase());
  return words.charAt(0).toUpperCase() + words.slice(1);
}
export const reviewFixesPending: ReviewChannelPosition = {
  text: 'Fixes pending',
  description: 'See the accepted findings in Review history.',
};
