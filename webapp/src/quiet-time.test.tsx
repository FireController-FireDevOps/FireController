import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it } from 'vitest';
import type { SettingDetail } from './api';
import { healthQueryKey } from './health-banner';
import { QuietBanner, QuietSwitch, quietEnd } from './quiet-time';
import type { Session } from './workspace';

const now = Date.now();
const setting = (value?: string) => ({ instance: { value, revision: value ? 1 : 0 } }) as unknown as SettingDetail;
const inHours = (hours: number) => new Date(now + hours * 3_600_000).toISOString();

function page(value: string | undefined, { visible = true, allow_writes = true } = {}) {
  const session = {
    nonce: 1,
    instanceId: 'instance',
    project: { id: 'project' },
    api: { browserCapabilities: { allow_writes, can_edit_presentation: true } },
  } as unknown as Session;
  const client = new QueryClient();
  client.setQueryData([...healthQueryKey(session), 'quiet'], setting(value));
  client.setQueryData([...healthQueryKey(session), 'banner'], { visible, operators_configured: true, issues: [] });
  return renderToStaticMarkup(
    <QueryClientProvider client={client}>
      <QuietBanner session={session} />
      <QuietSwitch session={session} />
    </QueryClientProvider>,
  );
}

describe('quiet time', () => {
  it('runs only until its end', () => {
    const end = inHours(8);
    expect(quietEnd(setting(end), now)).toBe(end);
    expect(quietEnd(setting(end), now + 8 * 3_600_000)).toBeUndefined();
    expect(quietEnd(setting(), now)).toBeUndefined();
  });

  it('offers one press that says what it holds, to those who may press it', () => {
    const html = page(undefined);
    expect(html).toContain('>Go quiet for 8 hours</button>');
    expect(html).toContain('Holds all wake-ups and phone alerts. Agents already working carry on.');
    expect(html).not.toContain('quiet-banner');
    expect(page(undefined, { visible: false })).toBe('');
    expect(page(undefined, { allow_writes: false })).toBe('');
  });

  it('tells every reader that it is on and how long is left', () => {
    const html = page(inHours(7.5));
    expect(html).toContain('Agent wake-ups and phone alerts are held. Ends <time');
    expect(html).toMatch(/>in 7h (29|30)m<\/time>/u);
    expect(html).toContain('>End now</button>');
    const reader = page(inHours(7.5), { visible: false });
    expect(reader).toContain('phone alerts are held');
    expect(reader).not.toContain('<button');
  });
});
