import type { ReviewPullSummary } from './types';

// Closed PRs finish like merged ones: they share the history block, ordered
// by when each left the queue.
const finished = (pull: ReviewPullSummary) => pull.state === 'merged' || pull.state === 'closed';
export function finishedAt(pull: ReviewPullSummary): string | undefined {
  return pull.state === 'merged' ? pull.merged_at : pull.state === 'closed' ? pull.closed_at : undefined;
}

// Date.parse normalizes UTC offsets but only retains milliseconds. Keep
// the remaining RFC3339 fractional digits separately to avoid precision loss.
const finishSubmilliseconds = (timestamp: string) =>
  Number((/\.(\d{1,9})(?:Z|[+-]\d{2}:\d{2})$/iu.exec(timestamp)?.[1] ?? '').padEnd(9, '0').slice(3));

// Only presentation changes: stored positions, page cursors and the open
// review order remain authoritative. A loaded merged block reads oldest to
// newest so its newest known merge is adjacent to the following queue head.
export function recentMergedDisplayOrder(items: ReviewPullSummary[]): ReviewPullSummary[] {
  const result = [...items];
  for (let start = 0; start < result.length;) {
    if (!finished(result[start])) {
      start++;
      continue;
    }
    let end = start;
    while (end < result.length && finished(result[end])) end++;
    const block = result
      .slice(start, end)
      .map((pull, index) => {
        const timestamp = finishedAt(pull) ?? '';
        return { pull, index, time: Date.parse(timestamp), submilliseconds: finishSubmilliseconds(timestamp) };
      });
    block.sort((a, b) => {
      const aKnown = Number.isFinite(a.time),
        bKnown = Number.isFinite(b.time);
      if (aKnown !== bKnown) return aKnown ? 1 : -1;
      return (aKnown ? a.time - b.time || a.submilliseconds - b.submilliseconds : 0) || a.index - b.index;
    });
    result.splice(start, end - start, ...block.map((item) => item.pull));
    start = end;
  }
  return result;
}

// Merged cards move between presentation slots, not between retained queue
// positions. Keep the known negative rail slots ordered toward the head.
export function recentMergedDisplayDistances(
  items: ReviewPullSummary[],
  distances: (number | undefined)[],
): (number | undefined)[] {
  const result = [...distances];
  for (let start = 0; start < items.length;) {
    if (!finished(items[start])) {
      start++;
      continue;
    }
    let end = start;
    while (end < items.length && finished(items[end])) end++;
    const slots = result.slice(start, end);
    if (slots.every((value): value is number => value !== undefined && value < 0)) {
      result.splice(start, slots.length, ...slots.sort((a, b) => a - b));
    }
    start = end;
  }
  return result;
}
