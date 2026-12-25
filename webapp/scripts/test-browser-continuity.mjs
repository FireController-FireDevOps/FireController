import assert from 'node:assert/strict';
import { chromium } from 'playwright';
import { createServer } from 'vite';

const entry = '/assets/fixture-Aa12bc34.js';
const style = '/assets/fixture-Zz12bc34.css';
const virtual = '\0browser-continuity-fixture';
const server = await createServer({
  configFile: false,
  server: { host: '127.0.0.1', port: 0, open: false },
  plugins: [
    {
      name: 'browser-continuity-test-fixture',
      resolveId(id) {
        return id === entry ? virtual : null;
      },
      load(id) {
        if (id !== virtual) return null;
        return [
          "import { createElement as h, useRef } from 'react';",
          "import { Jobs } from '/src/App.tsx';",
          "import { useReadingPosition } from '/src/reading-position.ts';",
          "import { createRoot } from 'react-dom/client';",
          "import { BrowserUpdate } from '/src/browser-update.tsx';",
          "import { NotesView, WorkerCoordinationView } from '/src/coordination.tsx';",
          "import { SearchPage } from '/src/search-page.tsx';",
          "import { WorkspaceContext } from '/src/workspace.tsx';",
          "import { BrowserActionMemory } from '/src/browser-actions.tsx';",
          "import { BrowserRouter, MemoryRouter, Route, Routes } from 'react-router';",
          "import { QueryClient, QueryClientProvider } from '@tanstack/react-query';",
          'const controller = new AbortController();',
          'const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });',
          "const context = { key: ['fixture'], home: '/project-fixture', fail: error => { throw error; },",
          "  session: { controller, projectController: controller, project: { id: 'project-fixture' }, api: { search: async ({query, kind}) => { window.searchReads = (window.searchReads || 0) + 1; return { project_id: 'project-fixture', query, kind, counts: { job: 0, note: 0, finding: 0 }, items: [], has_more: false }; }, notes: async ({cursor}) => ({ items: [{id: cursor ? 'second' : 'first', kind: 'source', status: 'pending', revision: 1, body_preview: cursor ? 'Note page two' : 'Note page one'}], has_more: !cursor, cursor: cursor ? undefined : 'next_note' }), jobs: async ({cursor}) => ({ items: [{id: cursor ? 'second' : 'first', title: cursor ? 'Job page two' : 'Job page one', status: 'active', revision: 1}], has_more: !cursor, cursor: cursor ? undefined : 'next_job' }) } } };",
          "const mode = new URLSearchParams(location.search);",
          "if (mode.has('management')) {",
          "  const target = { id: 'worker_one', project_id: 'project_one', name: 'Exact Worker', retired: false };",
          "  const workerKey = ['fixture-management'];",
          "  let pendingRead, pauseRead = false, writes = 0;",
          "  const forbiddenWrite = async () => { writes++; throw new Error('Unexpected fixture write'); };",
          "  const management = {",
          "    key: workerKey, home: '/projects/project_one', ready: true, fail: error => { throw error; },",
          "    session: { controller, projectController: new AbortController(), project: { id: 'project_one' },",
          "      worker: { id: 'manager', project_id: 'project_one', name: 'Manager', retired: false }, actions: new BrowserActionMemory(),",
          "      api: { browserCapabilities: { allow_writes: true, can_edit_presentation: true },",
          "        worker: async () => pauseRead ? new Promise(resolve => { pendingRead = resolve; }) : target,",
          "        workerPause: async () => ({ worker_id: target.id, revision: 1, paused: false, reason: '' }),",
          "        workerPrimary: async () => ({ worker_id: target.id, revision: 1, job_id: '' }),",
          "        workerDeliveryConsole: async () => ({ project_id: 'project_one', worker_id: target.id, primary_job_id: '', paused: false, jobs: [], jobs_have_more: false, activity: [], activity_has_more: false }),",
          "        workerPresence: async () => ({ items: [], complete: true }),",
          "        workerRoleBrief: async () => ({ worker_id: target.id, revision: 1, body: 'Stored brief' }),",
          "        projectRoles: async () => ({ items: [] }),",
          "        renameWorker: forbiddenWrite, replaceWorkerRoleBrief: forbiddenWrite, setProjectRole: forbiddenWrite,",
          "      },",
          "    },",
          "  };",
          "  window.workerManagementFixture = {",
          "    beginRefresh: () => { pauseRead = true; void query.invalidateQueries({ queryKey: [...workerKey, 'worker', target.id], exact: true }); },",
          "    finishRefresh: () => { if (!pendingRead) throw new Error('Expected actual worker refresh'); pauseRead = false; pendingRead(target); pendingRead = undefined; },",
          "    writeCount: () => writes,",
          "  };",
          "  createRoot(document.querySelector('#root')).render(h(MemoryRouter, { initialEntries: ['/projects/project_one/workers/worker_one'] },",
          "    h(QueryClientProvider, { client: query }, h(WorkspaceContext.Provider, { value: management },",
          "      h(Routes, null, h(Route, { path: '/projects/:projectId/workers/:workerId', element: h(WorkerCoordinationView) }))))));",
          "} else {",
          "function ReadingFixture() {",
          "  const root = useRef(null);",
          "  useReadingPosition(root, 'legacy-review-anchor', true);",
          "  const namedRegion = mode.get('reading') === 'omitted' ? 'delivery' : 'reviews';",
          "  return h('main', {ref:root}, h('div', {id:'terminal-region','data-reading-region':namedRegion,'data-reading-ready':'false'}, mode.get('reading')), h('div', {style:{height:1100}}), h('section', {'data-reading-anchor':'inbox-neighbor',style:{height:600}}, 'Surviving Inbox row'));",
          "}",
          "if (mode.has('reading')) sessionStorage.setItem('firecontroller.reading-position.v1', JSON.stringify([{scope:'legacy-review-anchor',point:{anchor:'review-from-earlier-build',offset:30,y:750,after:['inbox-neighbor'],before:[]}}]));",

          "if (sessionStorage.getItem('fixture-dismissed')) document.querySelector('#draft-editor').remove();",
          "document.querySelector('#dismiss').onclick = () => {",
          "  sessionStorage.setItem('fixture-dismissed', 'yes');",
          "  document.querySelector('#draft-editor').remove();",
          '};',

          "createRoot(document.querySelector('#root')).render(h(BrowserRouter, null,",
          '  h(QueryClientProvider, { client: query }, h(WorkspaceContext.Provider, { value: context },',
          "    mode.has('reading') ? h(ReadingFixture) : mode.has('jobs') ? h(Jobs) : mode.has('search') ? h(SearchPage) : h(NotesView), h(BrowserUpdate)))));",
          "}",
        ].join('\n');
      },
      configureServer(vite) {
        vite.middlewares.use((req, res, next) => {
          if (req.url === '/browser-build.json') {
            res.setHeader('content-type', 'application/json');
            res.end(JSON.stringify({ version: 1, assets: ['/assets/fixture-Bb12bc34.js', style] }));
          } else if (req.url === style) {
            res.setHeader('content-type', 'text/css');
            res.end('');
          } else if (req.url?.split('?')[0] === '/test-browser-continuity') {
            res.setHeader('content-type', 'text/html');
            res.end(
              '<!doctype html><link rel="stylesheet" href="' +
                style +
                '"><form id="draft-editor"><label>Draft<textarea></textarea></label></form><button type="button" id="dismiss">Close editor</button><div id="root"></div><script type="module" src="' +
                entry +
                '"></script>',
            );
          } else next();
        });
      },
    },
  ],
});
let browser;
try {
  await server.listen();
  const { port } = server.httpServer.address();
  browser = await chromium.launch({
    ...(process.env.FC_BROWSER_EXECUTABLE ? { executablePath: process.env.FC_BROWSER_EXECUTABLE } : {}),
  });
  const page = await browser.newPage();
  page.setDefaultTimeout(8000);
  let loads = 0;
  await page.route(/\/test-browser-continuity(?:\?|$)/u, (route) => {
    loads++;
    return route.continue();
  });
  await page.goto('http://127.0.0.1:' + port + '/test-browser-continuity');
  const update = page.getByRole('button', { name: 'Update available' });
  await update.waitFor();
  await page.getByRole('textbox', { name: 'Draft' }).fill('Ordinary unsaved fixture draft');
  await page.getByRole('textbox', { name: 'Worker ID' }).fill('worker_fixture');
  await page.getByRole('button', { name: 'Apply note filters' }).click();
  await page.waitForURL(/worker_id=worker_fixture/u);
  assert.notEqual(
    await page.getByRole('form', { name: 'Note filters' }).getAttribute('data-browser-readonly-filter'),
    null,
  );
  await page.getByRole('button', { name: 'Close editor' }).focus();
  assert.equal(await update.isDisabled(), true);
  assert.equal(loads, 1, 'the open, unfocused editor may not lose work');
  await Promise.all([
    page.waitForEvent('framenavigated', { timeout: 10000 }),
    page.getByRole('button', { name: 'Close editor' }).click(),
  ]);
  await update.waitFor();
  assert.equal(await update.isEnabled(), true);
  assert.equal(await page.getByRole('textbox', { name: 'Worker ID' }).inputValue(), 'worker_fixture');
  assert.match(page.url(), /worker_id=worker_fixture/u);
  assert.equal(loads, 2, 'a second automatic reload into the same live target must be suppressed');
  const worker = page.getByRole('textbox', { name: 'Worker ID' });
  const apply = page.getByRole('button', { name: 'Apply note filters' });
  await worker.fill('worker_unapplied');
  await apply.focus();
  await page.waitForFunction(() => document.querySelector('.browser-update button')?.disabled === true);
  assert.match(page.url(), /worker_id=worker_fixture/u);
  assert.equal(await worker.inputValue(), 'worker_unapplied');
  await worker.fill('worker_fixture');
  await apply.focus();
  await page.waitForFunction(() => document.querySelector('.browser-update button')?.disabled === false);
  await page.getByRole('button', { name: 'Next notes' }).click();
  await page.getByText('Note page two').waitFor();
  await page.waitForFunction(() => document.querySelector('.browser-update button')?.disabled === true);
  await page.getByRole('button', { name: 'Previous notes' }).click();
  await page.getByText('Note page one').waitFor();
  await page.waitForFunction(() => document.querySelector('.browser-update button')?.disabled === false);
  await page.goto('http://127.0.0.1:' + port + '/test-browser-continuity?jobs');
  await update.waitFor();
  await page.getByRole('button', { name: 'Next jobs' }).click();
  await page.getByText('Job page two', {exact: true}).waitFor();
  await page.waitForFunction(() => document.querySelector('.browser-update button')?.disabled === true);
  await page.getByRole('button', { name: 'Previous jobs' }).click();
  await page.getByText('Job page one', {exact: true}).waitFor();
  await page.waitForFunction(() => document.querySelector('.browser-update button')?.disabled === false);
  await page.goto('http://127.0.0.1:' + port + '/test-browser-continuity?search&q=backup&kind=job');
  const search = page.getByRole('searchbox', { name: 'Search jobs, notes and findings' });
  await search.waitFor();
  await page.getByText('Nothing matches these words.').waitFor();
  const appliedURL = page.url();
  const beforeRefresh = await page.evaluate(() => window.searchReads);
  await search.focus();
  await page.keyboard.press('Enter');
  await page.waitForFunction((before) => window.searchReads > before, beforeRefresh);
  assert.equal(await search.evaluate((input) => document.activeElement === input), true, 'repeating a search by keyboard must keep focus');
  assert.equal(page.url(), appliedURL, 'repeating a search must not navigate');
  assert.equal(await search.inputValue(), 'backup');
  await page.keyboard.press('End');
  await page.keyboard.type(' later');
  assert.equal(await search.inputValue(), 'backup later', 'typing immediately after refresh must edit the draft');
  assert.equal(page.url(), appliedURL, 'unapplied edits must not navigate');
  const searchForm = page.getByRole('search');
  assert.notEqual(await searchForm.getAttribute('data-browser-readonly-filter'), null);
  assert.equal(await searchForm.getAttribute('data-browser-dirty'), 'true');
  await page.waitForFunction(() => document.querySelector('.browser-update button')?.disabled === true);
  await search.fill('backup');
  await page.getByRole('button', { name: 'Search', exact: true }).focus();
  await page.waitForFunction(() => document.querySelector('.browser-update button')?.disabled === false);
  for (const terminal of ['omitted', 'ready', 'empty', 'error']) {
    await page.goto('http://127.0.0.1:' + port + '/test-browser-continuity?reading=' + terminal);
    await page.getByText('Surviving Inbox row').waitFor();
    await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
    assert.equal(await page.evaluate(() => window.scrollY), 0, 'wait for the mounted window to settle');
    await page.locator('#terminal-region').evaluate(node => node.setAttribute('data-reading-ready', 'true'));
    await page.waitForFunction(() => window.scrollY > 900);
  }
  assert.match(await page.evaluate(() => sessionStorage.getItem('firecontroller.browser-update.v1')), /Bb12bc34/u);
  // Use a single real React root and actual TanStack Query invalidation. A
  // paused fixture read retains the old worker while disabling every write.
  const management = await browser.newPage();
  management.setDefaultTimeout(8000);
  await management.goto('http://127.0.0.1:' + port + '/test-browser-continuity?management');
  await management.getByRole('button', { name: 'Worker management and contact' }).click();
  await management.getByRole('button', { name: 'Rename worker' }).click();
  const name = management.getByRole('textbox', { name: 'Display name' });
  const saveName = management.getByRole('button', { name: 'Save name' });
  await name.fill('Unsent rename');
  await management.getByRole('button', { name: 'Edit role brief' }).click();
  const brief = management.getByRole('textbox', { name: 'Who this worker is and how it works' });
  const saveBrief = management.getByRole('button', { name: 'Save role brief' });
  await brief.fill('Unsent brief');
  const role = management.getByRole('textbox', { name: 'Give this worker a role' });
  const saveRole = management.getByRole('button', { name: 'Assign role' });
  await role.fill('review-lead');
  for (const button of [saveName, saveBrief, saveRole]) assert.equal(await button.isEnabled(), true);
  await management.evaluate(() => window.workerManagementFixture.beginRefresh());
  await management.getByText('Worker details are being refreshed.', { exact: false }).waitFor();
  assert.equal(await management.getByRole('heading', { name: 'Delivery console' }).count(), 0);
  assert.equal(await name.inputValue(), 'Unsent rename');
  assert.equal(await brief.inputValue(), 'Unsent brief');
  assert.equal(await role.inputValue(), 'review-lead');
  for (const button of [saveName, saveBrief, saveRole]) assert.equal(await button.isDisabled(), true);
  await management.evaluate(() => window.workerManagementFixture.finishRefresh());
  await management.getByRole('heading', { name: 'Delivery console' }).waitFor();
  await management.getByText('Worker details are being refreshed.', { exact: false }).waitFor({ state: 'hidden' });
  assert.equal(await name.inputValue(), 'Unsent rename');
  assert.equal(await brief.inputValue(), 'Unsent brief');
  assert.equal(await role.inputValue(), 'review-lead');
  for (const button of [saveName, saveBrief, saveRole]) assert.equal(await button.isEnabled(), true);
  assert.equal(await management.evaluate(() => window.workerManagementFixture.writeCount()), 0);
  await management.close();

  console.log(
    'Browser continuity: blurred draft protected; real Notes filter preserves its applied URL through one reload',
  );
} finally {
  await browser?.close();
  await server.close();
}
