import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { chromium } from 'playwright';
import { createServer } from 'vite';

// Standalone mounted regression harness for the canonical Search and Worker
// pages. The actual components and QueryClient run in Chromium; only their
// scoped service reads/writes are controlled fixtures.
const entry = '/assets/fixture-Aa12bc34.js';
const nextEntry = '/assets/fixture-Bb12bc34.js';
const style = '/assets/fixture-Zz12bc34.css';
const virtual = '\0canonical-browser-continuity';
const server = await createServer({
  configFile: false,
  server: { host: '127.0.0.1', port: 0, open: false },
  plugins: [
    {
      name: 'canonical-browser-continuity-fixture',
      resolveId(id) {
        return id === entry ? virtual : null;
      },
      load(id) {
        if (id !== virtual) return null;
        return [
          "import { createElement as h } from 'react';",
          "import { createRoot } from 'react-dom/client';",
          "import { BrowserUpdate } from '/src/browser-update.tsx';",
          "import { useInboxFeed } from '/src/worker-inbox.tsx';",
          "import { WorkerDetails } from '/src/coordination.tsx';",
          "import { SearchPage } from '/src/search-page.tsx';",
          "import { WorkspaceContext } from '/src/workspace.tsx';",
          "import { BrowserActionMemory } from '/src/browser-actions.tsx';",
          "import { BrowserRouter, MemoryRouter, Route, Routes } from 'react-router';",
          "import { QueryClient, QueryClientProvider, useQuery } from '@tanstack/react-query';",
          'const controller = new AbortController();',
          'const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });',
          "const mode = new URLSearchParams(location.search);",
          "const mount = (router, routerProps, context, page) => createRoot(document.querySelector('#root')).render(h(router, routerProps, h(QueryClientProvider, { client: query }, h(WorkspaceContext.Provider, { value: context }, page))));",
          "if (mode.has('management')) {",
          "  const target = { id: 'worker_one', project_id: 'project_one', name: 'Exact Worker', retired: false };",
          "  const workerKey = ['fixture-management'];",
          "  query.setQueryData([...workerKey, 'worker-role-brief', target.id], { worker_id: target.id, revision: 0, body: 'Old brief' });",
          "  query.setQueryData([...workerKey, 'project-roles'], []);",
          "  window.roleReads = 0;",
          "  const inbox = [...workerKey, 'inbox', target.id, {}, ''];",
          "  query.setQueryData(inbox, 0);",
          "  window.reads = 0;",
          "  function View() {",
          "    const { data } = useQuery({ queryKey: inbox, staleTime: Infinity, queryFn: async () => ++window.reads });",
          "    return h('output', { className: 'read-count' }, data);",
          "  }",
          "  function Details() {",
          "    useInboxFeed(target.id);",
          "    return h('div', null, h(View), h(View), h(WorkerDetails, { workerId: target.id }));",
          "  }",
          "  let pendingRead, pauseRead = false, writes = 0;",
          "  const forbiddenWrite = async () => { writes++; throw new Error('Unexpected fixture write'); };",
          "  const management = {",
          "    key: workerKey, home: '/projects/project_one', ready: true, fail: error => { throw error; },",
          "    session: { controller, projectController: new AbortController(), project: { id: 'project_one' },",
          "      worker: { id: 'manager', project_id: 'project_one', name: 'Manager', retired: false }, actions: new BrowserActionMemory(),",
          "      api: { browserCapabilities: { allow_writes: true, can_edit_presentation: true },",
          "        worker: async () => pauseRead ? new Promise(resolve => { pendingRead = resolve; }) : target,",
          "        watchMessages: async (_, opts, feed) => { window.reconnect = feed.snapshot; feed.snapshot(); },",
          "        workerWakeLocation: async () => ({ worker_id: target.id, revision: 0 }),",
          "        workerPause: async () => ({ worker_id: target.id, revision: 1, paused: false, reason: '' }),",
          "        workerPrimary: async () => ({ worker_id: target.id, revision: 1, job_id: '' }),",
          "        workerRoleBrief: async () => ({ worker_id: target.id, revision: 1, body: 'Stored brief' }),",
          "        projectRoles: async () => { window.roleReads++; return []; },",
          "        workerRetirement: async () => ({ worker_id: target.id, retired: false, can_retire: true, blockers: { jobs: { count: 0 }, notes: { count: 0 } }, messages_to_forward: { count: 0 } }),",
          "        notes: async () => ({ items: [], has_more: false }),",
          "        renameWorker: forbiddenWrite, replaceWorkerRoleBrief: forbiddenWrite, setProjectRole: forbiddenWrite, retireWorker: forbiddenWrite, restoreWorker: forbiddenWrite,",
          "      },",
          "    },",
          "  };",
          "  window.workerManagementFixture = {",
          "    beginRefresh: () => { pauseRead = true; void query.invalidateQueries({ queryKey: [...workerKey, 'worker', target.id], exact: true }); },",
          "    finishRefresh: () => { if (!pendingRead) throw new Error('Expected actual worker refresh'); pauseRead = false; pendingRead(target); pendingRead = undefined; },",
          "    writeCount: () => writes,",
          "  };",
          "  mount(MemoryRouter, { initialEntries: ['/projects/project_one/workers/worker_one'] }, management, h(Routes, null, h(Route, { path: '/projects/:projectId/workers/:workerId', element: h(Details) })));",
          "} else {",
          "  window.searchReads = 0;",
          "  const search = { key: ['fixture-search'], home: '/projects/project_one', fail: error => { throw error; },",
          "    session: { controller, projectController: controller, project: { id: 'project_one' }, api: { search: async ({query, kind}) => { window.searchReads++; return { project_id: 'project_one', query, kind, counts: { job: 0, note: 0, finding: 0 }, items: [], has_more: false }; } } } };",
          "  mount(BrowserRouter, null, search, h('div', null, h(SearchPage), h(BrowserUpdate)));",
          "}",
        ].join('\n');
      },
      configureServer(vite) {
        vite.middlewares.use((req, res, next) => {
          if (req.url === '/browser-build.json') {
            res.setHeader('content-type', 'application/json');
            res.end(JSON.stringify({ version: 1, assets: [nextEntry, style] }));
          } else if (req.url === style) {
            res.setHeader('content-type', 'text/css');
            res.end('');
          } else if (req.url?.split('?')[0] === '/test-browser-continuity') {
            res.setHeader('content-type', 'text/html');
            res.end(
              '<!doctype html><link rel="stylesheet" href="' + style +
                '"><div id="root"></div><script type="module" src="' + entry + '"></script>',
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
  const base = 'http://127.0.0.1:' + port + '/test-browser-continuity';
  browser = await chromium.launch({
    ...(process.env.FC_BROWSER_EXECUTABLE ? { executablePath: process.env.FC_BROWSER_EXECUTABLE } : {}),
  });

  // Navigation must release the root form while project discovery is still pending.
  const login = await browser.newPage();
  login.setDefaultTimeout(8000);
  await login.route('**/api/**', (route) => route.fulfill({ status: 404, body: '{}' }));
  await login.route('**/api/v1/projects?limit=100', () => {});
  await login.goto('http://127.0.0.1:' + port + '/?signin');
  const credential = login.locator('#project-credential');
  await credential.fill('fixture');
  const discovery = login.waitForRequest((request) => request.url().endsWith('/api/v1/projects?limit=100'));
  await credential.press('Enter');
  await discovery;
  assert.equal(await credential.isDisabled(), true);
  await login.evaluate(() => {
    history.pushState({ key: 'other', idx: 1 }, '', '/?signin&other');
    window.dispatchEvent(new PopStateEvent('popstate', { state: history.state }));
  });
  await login.locator('#project-credential:enabled').waitFor({ timeout: 2000 });
  await login.close();

  const page = await browser.newPage();
  page.setDefaultTimeout(8000);
  // An already attempted deployment still reports availability, without
  // reloading away from the keyboard interaction during this witness.
  await page.addInitScript(
    (target) => sessionStorage.setItem('firecontroller.browser-update.v1', JSON.stringify({ targets: [target], at: Date.now() })),
    [nextEntry, style].sort().join('\n'),
  );
  await page.goto(base + '?search&q=backup&kind=job');
  const search = page.getByRole('searchbox', { name: 'Search jobs, notes and findings' });
  const submit = page.getByRole('button', { name: 'Search', exact: true });
  const update = page.getByRole('button', { name: 'Update available' });
  await search.waitFor();
  await page.getByText('Nothing matches these words.').waitFor();
  await update.waitFor();
  await page.waitForFunction(() => document.querySelector('.browser-update button')?.disabled === false);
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
  assert.equal(await searchForm.getAttribute('data-browser-draft'), 'true');
  assert.equal(await searchForm.getAttribute('data-browser-dirty'), 'true');
  await submit.focus();
  await page.waitForFunction(() => document.querySelector('.browser-update button')?.disabled === true);
  await search.fill('backup');
  await submit.focus();
  await page.waitForFunction(() => document.querySelector('.browser-update button')?.disabled === false);
  await page.close();

  // The canonical worker route mounts its editors directly, without the
  // public-stack opener or delivery panel. Observe the actual retirement
  // action's availability as an additional currentness check.
  const management = await browser.newPage();
  management.setDefaultTimeout(8000);
  await management.goto(base + '?management');
  await management.locator("summary").filter({ hasText: "Retire Exact Worker" }).click();
  // Two active views share one read both on reopening and across a burst of snapshots.
  await management.waitForFunction(() => [...document.querySelectorAll('.read-count')].map(el => el.value).join() === '1,1');
  await management.evaluate(() => { window.reconnect(); window.reconnect(); });
  await management.waitForFunction(() => [...document.querySelectorAll('.read-count')].map(el => el.value).join() === '2,2');
  const retire = management.getByRole('button', { name: 'Retire Exact Worker' });
  await retire.waitFor();
  await management.getByText('Stored brief', { exact: true }).waitFor();
  assert.equal(await management.evaluate(() => window.roleReads), 1);
  await management.getByRole('button', { name: 'Rename' }).click();
  const name = management.getByRole('textbox', { name: 'Display name' });
  const saveName = management.getByRole('button', { name: 'Save name' });
  await name.fill('Unsent rename');
  await management.getByRole('button', { name: 'Edit', exact: true }).click();
  const brief = management.getByRole('textbox', { name: 'Who this worker is and how it works' });
  const saveBrief = management.getByRole('button', { name: 'Save instructions' });
  await brief.fill('Unsent brief');
  await management.locator(".project-role-others summary").click();
  const role = management.getByRole('textbox', { name: 'New role' });
  const saveRole = management.getByRole('button', { name: 'Add role' });
  await role.fill('review-lead');
  for (const button of [saveName, saveBrief, saveRole]) assert.equal(await button.isEnabled(), true);
  await management.evaluate(() => window.workerManagementFixture.beginRefresh());
  const stale = management.getByText('Worker details are being refreshed.', { exact: false });
  await stale.waitFor();
  assert.equal(await retire.count(), 0);
  assert.equal(await name.inputValue(), 'Unsent rename');
  assert.equal(await brief.inputValue(), 'Unsent brief');
  assert.equal(await role.inputValue(), 'review-lead');
  for (const button of [saveName, saveBrief, saveRole]) assert.equal(await button.isDisabled(), true);
  await management.evaluate(() => window.workerManagementFixture.finishRefresh());
  await retire.waitFor();
  await stale.waitFor({ state: 'hidden' });
  assert.equal(await name.inputValue(), 'Unsent rename');
  assert.equal(await brief.inputValue(), 'Unsent brief');
  assert.equal(await role.inputValue(), 'review-lead');
  for (const button of [saveName, saveBrief, saveRole]) assert.equal(await button.isEnabled(), true);
  assert.equal(await management.evaluate(() => window.workerManagementFixture.writeCount()), 0);
  assert.equal(await management.evaluate(() => window.reads), 2);
  await management.close();
  console.log('Canonical browser continuity: keyboard search and stale/current worker drafts passed');
} finally {
  await browser?.close();
  await server.close();
}

// Run the isolated markdown memoization regression in the same pinned browser test lane.
execFileSync(process.execPath, ['--test', 'src/editorial-markdown.browser.mjs'], { stdio: 'inherit' });
