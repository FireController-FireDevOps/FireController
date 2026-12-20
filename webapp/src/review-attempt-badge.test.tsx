import { describe, expect, it, vi } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { listenForReviewDetailsEscape, ReviewAttemptBadge } from './review-attempt-badge';
import { reviewAttemptStatus } from './review-attempt-status';
import type { ReviewAttemptSummary } from './types';

const attempt: ReviewAttemptSummary = {
  source_attempt_id: 'attempt',
  channel: 'hosted',
  head_sha: 'a'.repeat(40),
  state: 'active',
  started_at: '2026-11-01T00:00:00Z',
  finished_at: '',
  duration_seconds: null,
  source_run_id: '',
  trigger_id: '42',
  provider_review_id: '',
};

describe('accessible attempt activity details', () => {
  it('exposes channel-specific timing through a focusable badge and described tooltip', () => {
    const html = renderToStaticMarkup(<ReviewAttemptBadge channel="hosted" status={reviewAttemptStatus(attempt)!} />);
    expect(html).toContain('role="button" tabindex="0"');
    expect(html).toContain('aria-label="hosted execution: Reviewing"');
    expect(html).toContain('aria-expanded="false"');
    expect(html).toContain('hidden="" role="tooltip"');
    const id = html.match(/aria-describedby="([^"]+)"/u)![1];
    expect(html).toContain(`aria-controls="${id}"`);
    expect(html).toContain(`id="${id}"`);
    expect(html).toContain('dateTime="2026-11-01T00:00:00Z"');
    expect(html).toContain('Preparation began:');
    expect(html).toContain('Review requested. Waiting for CodeRabbit to report progress.');
    expect(html.match(/<time\b/gu)).toHaveLength(1);
  });
  it('uses one status-only live region for activity and non-activity updates', () => {
    const active = reviewAttemptStatus(attempt)!;
    const read = (status: typeof active, submittedAt?: string) =>
      renderToStaticMarkup(<ReviewAttemptBadge channel="hosted" status={status} submittedAt={submittedAt} />);
    const statusText = (html: string) => {
      expect(html.match(/role="status"/gu)).toHaveLength(1);
      return html.match(/role="status">([^<]+)<\/span>/u)?.[1];
    };
    expect(statusText(read(active))).toBe('hosted execution: Reviewing');
    const first = read({ text: 'Waiting for CodeRabbit · recheck in 5m', announcement: 'Waiting for CodeRabbit' });
    const second = read({ text: 'Waiting for CodeRabbit · recheck in 4m', announcement: 'Waiting for CodeRabbit' });
    expect(second).not.toBe(first);
    expect(statusText(first)).toBe('hosted execution: Waiting for CodeRabbit');
    expect(statusText(second)).toBe(statusText(first));
    const requested = read({ text: 'Requested' }, '2026-11-01T00:00:01Z');
    expect(requested).toContain('<time');
    expect(statusText(requested)).toBe('hosted execution: Requested');
  });

  it('retains the attention cause and action alongside matching Hosted activity evidence', () => {
    const id = 'review_attempt_' + 'c'.repeat(32);
    const channel = 'hosted';
    const input = { ...attempt, source_attempt_id: id, state: 'uncertain' as const, reason: 'source_changed' };
    const status = reviewAttemptStatus(
      input,
      {
        channel,
        configured: true,
        revision: 1,
        epoch: 1,
        closed: false,
        minimum: 1,
        maximum: 4,
        taper: 1,
        used: 1,
        dry: 0,
        tapered: false,
        pending: 1,
        activity_evidence: {
          kind: 'hosted_check_observed',
          attempt_id: id,
          head_sha: input.head_sha,
          trigger_id: input.trigger_id,
          check_run_id: 12,
          observed_at: '2026-11-01T00:00:09Z',
          check_started_at: '2026-11-01T00:00:08Z',
        },
      },
      undefined,
      false,
      input.head_sha,
      Date.parse('2026-11-01T00:00:10Z'),
    )!;
    expect(status.kind).toBe('attention');
    expect(status.activity?.evidence?.kind).toBe('hosted_check_observed');
    const html = renderToStaticMarkup(<ReviewAttemptBadge channel={channel} status={status} />);
    expect(html).toContain('review-attempt-attention');
    expect(html).toContain('The review comparison changed.');
    expect(html).toContain('Reconcile it before retrying.');
    expect(html).toContain('CodeRabbit check started');
  });
  it('keeps unknown timing explicit and does not invent a time element', () => {
    const html = renderToStaticMarkup(
      <ReviewAttemptBadge
        channel="cli"
        status={reviewAttemptStatus({ ...attempt, channel: 'cli', started_at: '' })!}
      />,
    );
    expect(html).toContain('Waiting for confirmation that the review started.');
    expect(html).not.toContain('<time');
  });
  it.each([
    ['cli', 'failed'],
    ['hosted', 'failed'],
    ['cli', 'held'],
    ['hosted', 'held'],
  ] as const)('explains where to inspect incoming findings for a past %s %s attempt', (channel, state) => {
    const status = reviewAttemptStatus({
      ...attempt,
      channel,
      state,
      finished_at: '2026-11-01T00:01:00Z',
      reason: 'routed_findings_pending',
    })!;
    const html = renderToStaticMarkup(<ReviewAttemptBadge channel={channel} status={status} />);
    expect(html).toContain('Incoming findings pending');
    expect(html).toContain('Open Routed findings in Review history to see what remains.');
    expect(html).toContain('Current recovery status is unavailable.');
    expect(html).toContain('routed_findings_pending');
    expect(html).toContain('role="tooltip"');
  });
  it('shows the last stop reason with a tap detail', () => {
    const status = reviewAttemptStatus({
      ...attempt,
      state: 'failed',
      finished_at: '2026-11-01T00:01:00Z',
      reason: 'process_not_started',
    })!;
    const html = renderToStaticMarkup(<ReviewAttemptBadge channel="hosted" status={status} />);
    expect(html).toContain(
      'Last stop<span class="review-detail-gap">, </span><span class="review-detail-soft">Process not started</span>',
    );
    // Phone users tap for the detail a mouse hover shows.
    expect(html).toContain('review-attempt-history');
    expect(html).toMatch(/role="button" tabindex="0"/u);
    expect(html).toContain('role="tooltip"');
    expect(html).toContain('The review process could not start');
    expect(html).not.toContain('Open Routed findings');
  });
});

it('dismisses on an unhandled outside Escape without claiming the key and removes its listener', () => {
  const document = new EventTarget();
  const dismiss = vi.fn();
  let inside = true;
  const stop = listenForReviewDetailsEscape(document, () => inside, dismiss);
  const keydown = (key: string) => Object.assign(new Event('keydown', { cancelable: true }), { key });
  document.dispatchEvent(keydown('Escape'));
  inside = false;
  document.dispatchEvent(keydown('Enter'));
  const handled = keydown('Escape');
  handled.preventDefault();
  document.dispatchEvent(handled);
  expect(dismiss).not.toHaveBeenCalled();
  const outside = keydown('Escape');
  const otherListener = vi.fn();
  document.addEventListener('keydown', otherListener);
  expect(document.dispatchEvent(outside)).toBe(true);
  expect(outside.defaultPrevented).toBe(false);
  expect(otherListener).toHaveBeenCalledWith(outside);
  expect(dismiss).toHaveBeenCalledTimes(1);
  stop();
  document.dispatchEvent(keydown('Escape'));
  expect(dismiss).toHaveBeenCalledTimes(1);
});
