import { describe, expect, it } from 'vitest';
import { jobFilterSearch, readJobFilters } from './job-navigation';

describe('coordinator job filters', () => {
  it.each([
    ['', ''],
    ['status=open', ''],
    ['status=all', '?status=all'],
    ['status=blocked&worker_id=reviewer_2', '?status=blocked&worker_id=reviewer_2'],
    ['status=active&status=completed&worker_id=reviewer_2&cursor=private', '?worker_id=reviewer_2'],
    ['status=unknown&worker_id=bad%2Fid', ''],
    ['worker_id=x&worker_id=y', ''],
    ['worker_id=_x', '?worker_id=_x'],
  ])('carries only the supported filters from %s', (raw, expected) => {
    expect(jobFilterSearch(readJobFilters(new URLSearchParams(raw)))).toBe(expected);
  });
});
