import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it } from 'vitest';
import { ReviewQueuePosition, ReviewTopologyHint } from './review-display';

describe('retained queue display', () => {
  it('uses the server position rather than the page index', () => {
    expect(renderToStaticMarkup(<ReviewQueuePosition position={20} />)).toContain('Position 21');
    expect(renderToStaticMarkup(<ReviewQueuePosition />)).toBe('');
  });

  it('does not invent a parent or imply that a retained observation is current', () => {
    expect(renderToStaticMarkup(<ReviewTopologyHint />)).toBe('');
    const moved = renderToStaticMarkup(<ReviewTopologyHint parent={35} moved />);
    expect(moved).toContain('Observed parent: PR #35');
    expect(moved).toContain('Observed base differs from parent head');
    expect(renderToStaticMarkup(<ReviewTopologyHint moved />)).toContain('Parent position unavailable');
  });
});
