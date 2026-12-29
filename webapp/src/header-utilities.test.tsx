import { describe, expect, it } from 'vitest';
import { MemoryRouter } from 'react-router';
import { renderToStaticMarkup } from 'react-dom/server';
import { ProjectIdentityHero } from './project-hero';

describe('project header utilities', () => {
  it('leaves malformed repository labels as literal text without links', () => {
    for (const repository of [
      'owner/../other',
      'owner/..',
      '../repository',
      'owner/repository/extra',
      'owner/repo?token=1',
      'https://evil.example/repo',
      'owner/repo\n',
      'owner\\repo',
      'owner/%2e%2e',
    ]) {
      const html = renderToStaticMarkup(<ProjectIdentityHero name="Project" repository={repository} />);
      expect(html).not.toContain('href=');
    }
  });
  it('contracts the hero to literal project identity without internal identifiers or duplicate utilities', () => {
    const html = renderToStaticMarkup(<ProjectIdentityHero name="Project <literal>" repository="owner/repository" />);
    expect(html).toContain('<h1>Project &lt;literal&gt;</h1>');
    expect(html).toContain(
      'href="https://github.com/owner/repository" target="_blank" rel="noreferrer noopener">owner/repository</a>',
    );
    expect(html).not.toMatch(
      /class="identity"|Project utilities|role="status"|<button|Work, with context|Browse jobs and read worker conversations/u,
    );
  });
  it('uses explicit project introduction copy', () => {
    const html = renderToStaticMarkup(
      <MemoryRouter>
        <ProjectIdentityHero
          name="Project"
          repository="owner/repo"
          category="Category <literal>"
          introduction="Project description <literal>"
        />
      </MemoryRouter>,
    );
    expect(html).toContain('Category &lt;literal&gt;');
    expect(html).toContain('Project description &lt;literal&gt;');
    expect(html).not.toContain('Project overview');
    expect(html).toContain('<h1>Project</h1>');
    const empty = renderToStaticMarkup(<ProjectIdentityHero name="Project" repository="owner/repo" />);
    expect(empty).not.toContain('project-introduction-category');
    expect(empty).not.toContain('project-introduction-text');
  });
  it('links the name to the public page only when there is one', () => {
    const html = renderToStaticMarkup(
      <MemoryRouter>
        <ProjectIdentityHero
          name="Project"
          repository="owner/repo"
          publicHref="/projects/example/project?view=public"
        />
      </MemoryRouter>,
    );
    expect(html).toMatch(
      /<h1 aria-label="Project"><a [^>]*aria-label="Project, public page"[^>]*href="\/projects\/example\/project\?view=public"[^>]*>Project<span/u,
    );
  });
});
