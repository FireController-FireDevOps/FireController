import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it, vi } from 'vitest';
import { QueryClient, QueryObserver } from '@tanstack/react-query';
import { ApiError } from './api';
import {
  HostedAttemptObservation,
  hostedAttemptDisplayValue,
  SelectedHostedAttempt,
  hostedAttemptReadOptions,
  type HostedAttemptDiagnostic,
} from './review-hosted-attempt';

const attempt = {
  source: 'native-executor',
  channel: 'hosted',
  source_attempt_id: 'review_attempt_' + 'a'.repeat(32),
  head_sha: 'b'.repeat(40),
};
const identity = { attempt_id: attempt.source_attempt_id, head_sha: attempt.head_sha, pull_number: 2 };

describe('selected Hosted attempt', () => {
  it('does not mount or request diagnostics before selection and excludes other producers', () => {
    const render = (row = attempt) =>
      renderToStaticMarkup(<SelectedHostedAttempt number={2} snapshot="retained" attempt={row} />);
    expect(render()).toContain('Read Hosted diagnostics');
    expect(render()).not.toContain('Reading stored');
    expect(render({ ...attempt, source: 'external' })).toBe('');
    expect(render({ ...attempt, channel: 'cli' })).toBe('');
  });

  it.each([
    ['not_observed', 'No stored Hosted diagnostic is available for this attempt.'],
    ['check_evidence_unavailable', 'No exact observation can be shown for this attempt.'],
    ['result_unavailable', 'A finished result was reported, but findings were not imported.'],
    ['abandoned_locally', 'Abandoned locally. The provider’s current status is unknown.'],
    ['closed_by_administrator', 'Closed by an administrator. This is not a completed review.'],
  ] as const)('labels stored %s without inventing current activity or a result link', (state, copy) => {
    const html = renderToStaticMarkup(<HostedAttemptObservation value={{ ...identity, state }} />);
    expect(html).toContain('aria-label="Original Hosted attempt"');
    expect(html).toContain(`<p>${copy}</p>`);
    expect(html).toContain(`Stored attempt head <code>${identity.head_sha.slice(0, 12)}</code>`);
    expect(html).not.toContain(identity.head_sha);
    expect(html).not.toMatch(/<time|href=|Provider activity was observed|Review completed|Currently running/u);
  });

  it('labels a persisted observation without claiming current activity or completion', () => {
    const observed_at = '2026-12-16T10:00:00Z';
    const html = renderToStaticMarkup(
      <HostedAttemptObservation value={{ ...identity, state: 'check_observed', observed_at }} />,
    );
    expect(html).toContain('Provider activity was observed');
    expect(html).toContain(`<time dateTime="${observed_at}" title="${new Date(observed_at).toLocaleString()}">`);
    expect(html).toContain('This does not confirm a review result');
  });

  it('maps the staged and composed timestamp names to the same retained display fact', () => {
    const observed_at = '2026-12-16T10:00:00Z';
    const expected = { ...identity, state: 'check_observed', observed_at } as const;
    expect(hostedAttemptDisplayValue({ ...identity, state: 'check_observed', check_observed_at: observed_at })).toEqual(
      expected,
    );
    expect(hostedAttemptDisplayValue(expected)).toEqual(expected);
    const unavailable = hostedAttemptDisplayValue({ ...identity, state: 'check_observed' });
    expect(unavailable).toEqual({ ...identity, state: 'check_evidence_unavailable' });
    const html = renderToStaticMarkup(<HostedAttemptObservation value={unavailable} />);
    expect(html).toContain('No exact observation can be shown for this attempt.');
    expect(html).not.toContain('<time');
    for (const state of ['not_observed', 'result_unavailable', 'abandoned_locally', 'closed_by_administrator'] as const) {
      expect(hostedAttemptDisplayValue({ ...identity, state })).toEqual({ ...identity, state });
    }
  });

  it('explicit reopens fetch fresh evidence and do not reinstate cached proof after denial', async () => {
    const client = new QueryClient();
    const stale = { ...identity, state: 'check_observed', observed_at: '2026-12-16T10:00:00Z' } as const;
    const fresh = { ...identity, state: 'check_evidence_unavailable' } as const;
    const denied = new ApiError('unauthorized', 'Access ended.', 401);
    let settleSecond: (value: HostedAttemptDiagnostic) => void = () => {};
    const pending = new Promise<HostedAttemptDiagnostic>((resolve) => {
      settleSecond = resolve;
    });
    const fetch = vi
      .fn<(signal: AbortSignal) => Promise<HostedAttemptDiagnostic>>()
      .mockResolvedValueOnce(stale)
      .mockReturnValueOnce(pending)
      .mockRejectedValueOnce(denied);
    const key = ['saved workspace', 'selected-hosted-attempt', identity.attempt_id, identity.head_sha];
    const open = (generation: number) => {
      const observer = new QueryObserver(client, hostedAttemptReadOptions(key, 'drawer:' + generation, fetch, true));
      let close: () => void = () => {};
      const settled = new Promise<void>((resolve) => {
        close = observer.subscribe((result) => {
          if (!result.isPending) resolve();
        });
      });
      return { observer, close, settled };
    };

    expect(fetch).not.toHaveBeenCalled(); // closed drawer has no observer
    const first = open(1);
    await first.settled;
    expect(first.observer.getCurrentResult().data).toEqual(stale);
    first.close();

    const second = open(2);
    expect(second.observer.getCurrentResult()).toMatchObject({ isPending: true, data: undefined });
    settleSecond(fresh);
    await second.settled;
    expect(second.observer.getCurrentResult().data).toEqual(fresh);
    second.close();

    const revoked = open(3);
    expect(revoked.observer.getCurrentResult()).toMatchObject({ isPending: true, data: undefined });
    await revoked.settled;
    expect(revoked.observer.getCurrentResult()).toMatchObject({ error: denied, data: undefined });
    expect(fetch).toHaveBeenCalledTimes(3);
    revoked.close();
    client.clear();
  });
});
