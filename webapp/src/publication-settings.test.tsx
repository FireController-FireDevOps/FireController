import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter } from 'react-router';
import type { ReactNode } from 'react';
import { describe, expect, it } from 'vitest';
import { expectEnabledRetry } from './retry-button.test-support';
import { BrowserActionMemory } from './browser-actions';
import { newPublicManifest, publicTextDue, validPublication, type Publication } from './publication-model';
import { JobVisitors, PublicationSettings, PublicTextNotice } from './publication-settings';
import { WorkspaceContext, type Session } from './workspace';

const day = 86_400_000;
const project = { id: 'project_one', name: 'Lantern', handle: 'lantern' };
const manifest = {
  ...newPublicManifest(null, project).manifest({
    name: 'Lantern',
    tagline: 'Read later.',
    about: 'Being built.',
    links: [{ key: 'guide', label: 'Guide', url: 'https://example.com/guide' }],
    visitors: [],
  }),
  reviews: [{ number: 4, title: 'Old PR', url: 'https://github.com/a/b/pull/4' }],
};
const published = (age: number): Publication => ({
  revision: 3,
  enabled: true,
  manifest,
  refresh_error: '',
  confirmed_at: new Date(Date.now() - age * day).toISOString(),
});
const none: Publication = { revision: 0, enabled: false, manifest: null, refresh_error: '', confirmed_at: '' };

function draw(page: ReactNode, value: Publication, manager = true, actions = new BrowserActionMemory()): string {
  const client = new QueryClient();
  const key = ['project_one'];
  client.setQueryData([...key, 'publication'], value);
  const session = {
    project,
    worker: null,
    controller: new AbortController(),
    actions,
    api: { browserCapabilities: { allow_writes: true, can_edit_presentation: manager } },
  } as unknown as Session;
  return renderToStaticMarkup(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <WorkspaceContext.Provider value={{ session, key, home: '/projects/lantern', fail: () => {} }}>
          {page}
        </WorkspaceContext.Provider>
      </QueryClientProvider>
    </MemoryRouter>,
  );
}

describe('public page settings', () => {
  it('starts a private project from its own name and offers nothing to take down', () => {
    const html = draw(<PublicationSettings />, none);
    expect(html).toContain('Only people who sign in can see this project.');
    expect(html).toContain('value="Lantern"');
    expect(html).not.toContain('Take down');
  });
  it('offers the published text, and says what publishing from here leaves out', () => {
    const html = draw(<PublicationSettings />, published(3));
    expect(html).toContain('value="https://example.com/guide"');
    expect(html).toContain('Take down');
    expect(html).toContain('removes the old review list');
    expect(html).not.toContain('still right');
  });
  it('keeps the exact action available after a refresh changed the revision or switches', async () => {
    const uncertain = async (slot: string, input: unknown) => {
      const actions = new BrowserActionMemory(() => 'original');
      await expect(
        actions.run(
          slot,
          input,
          async () => {
            throw new Error('No reply');
          },
          new AbortController().signal,
        ),
      ).rejects.toThrow('No reply');
      return actions;
    };
    const publish = await uncertain('publication', {
      worker: 'original',
      input: { expected_revision: 3, enabled: true, manifest },
      sha: 'sha',
    });
    const html = draw(
      <PublicationSettings />,
      {
        ...published(1),
        revision: 4,
        manifest: { ...manifest, presentation: { ...manifest.presentation, name: 'Changed' } },
      },
      true,
      publish,
    );
    expect(html).toContain('value="Lantern"');
    expectEnabledRetry(html);
    expect(html).not.toContain('value="Changed"');
    const remove = await uncertain('publication-remove', { worker: 'original', revision: 3 });
    expectEnabledRetry(draw(<PublicationSettings />, none, true, remove));
    for (const show of [true, false]) {
      const save = await uncertain('job-visitors-job_one', { show });
      const job = <JobVisitors jobId="job_one" shown={show} />;
      expect(draw(job, none, true, save)).toContain(show ? 'Show to visitors' : 'Hide from visitors');
      expectEnabledRetry(draw(job, none, true, save));
      const visitor = draw(job, none, false, save);
      expect(visitor).not.toContain('Retry');
      expect(visitor).not.toContain('Try again');
    }
  });
  it('reminds only people who manage the project, and only after a month', () => {
    expect(publicTextDue(published(30))).toBe(false);
    expect(publicTextDue(published(32))).toBe(true);
    expect(publicTextDue({ ...published(32), enabled: false })).toBe(false);
    expect(draw(<PublicationSettings />, published(32))).toContain('still right');
    expect(draw(<PublicTextNotice />, published(32))).toContain('/projects/lantern/settings?section=public-page');
    expect(draw(<PublicTextNotice />, published(30))).toBe('');
    expect(draw(<PublicTextNotice />, published(32), false)).toBe('');
  });
  it('gives each added link its own key', () => {
    const start = newPublicManifest(manifest, project);
    const first = start.link(start.text.links);
    expect(start.link([...start.text.links, first]).key).not.toBe(first.key);
  });
  it('refuses an answer that is not a public page', () => {
    expect(validPublication(none)).toBe(true);
    expect(validPublication(published(1))).toBe(true);
    expect(validPublication({ ...published(1), confirmed_at: '' })).toBe(false);
    expect(validPublication({ ...published(1), manifest: { ...manifest, private: 1 } })).toBe(false);
  });
});
