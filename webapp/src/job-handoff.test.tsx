import { MemoryRouter } from 'react-router';
import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it } from 'vitest';
import { CurrentJobWaits } from './job-waits';
import { JobResumeProgress } from './job-resume-progress';

describe('coordinator job handoff', () => {
  it('renders authoritative next action and inert evidence', () => {
    const html = renderToStaticMarkup(<JobResumeProgress revision={4} progress={{ summary: 'Comparator passed', next: 'Discuss ownership', blocker: 'Old note', evidence: ['<script>x</script>'] }} />);
    expect(html).toContain('Revision 4');
    expect(html).toContain('Discuss ownership');
    expect(html).toContain('&lt;script&gt;x&lt;/script&gt;');
    expect(html).not.toContain('<script>');
  });
  it('does not show waits from a different current revision', () => {
    const html = renderToStaticMarkup(<MemoryRouter><CurrentJobWaits open onToggle={() => {}} waits={[{ id: 'wait', kind: 'text', text: 'private stale text' }]} loading={false} error={false} home="/projects/project-one" revisionChanged /></MemoryRouter>);
    expect(html).toContain('matching job revision');
    expect(html).not.toContain('private stale text');
  });
  it('links a matching job wait without rendering arbitrary URLs', () => {
    const html = renderToStaticMarkup(<MemoryRouter><CurrentJobWaits open onToggle={() => {}} waits={[{ id: 'wait', kind: 'job', job_id: 'job-parent' }]} loading={false} error={false} home="/projects/project-one" revisionChanged={false} /></MemoryRouter>);
    expect(html).toContain('href="/projects/project-one/jobs/job-parent"');
  });
});
