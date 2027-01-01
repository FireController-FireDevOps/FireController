import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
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
          "import { createElement as h, useEffect, useRef } from 'react';",
          "import { Jobs } from '/src/App.tsx';",
          "import { useReadingPosition } from '/src/reading-position.ts';",
          "import { createRoot } from 'react-dom/client';",
          "import { BrowserUpdate, browserUpdateSafe } from '/src/browser-update.tsx';",
          "import { PullRefresh } from '/src/pull-refresh.tsx';",
          "import { NotesView, WorkerCoordinationView } from '/src/coordination.tsx';",
          "import { SearchPage } from '/src/search-page.tsx';",
          "import { WorkspaceContext } from '/src/workspace.tsx';",
          "import { BrowserActionMemory, MessageComposer } from '/src/browser-actions.tsx';",
          "import { BrowserRouter, MemoryRouter, Route, Routes } from 'react-router';",
          "import { QueryClient, QueryClientProvider } from '@tanstack/react-query';",
          'const controller = new AbortController();',
          'const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });',
          "const context = { key: ['fixture'], home: '/project-fixture', fail: error => { throw error; },",
          "  session: { controller, projectController: controller, project: { id: 'project-fixture' }, api: { search: async ({query, kind}) => { window.searchReads = (window.searchReads || 0) + 1; return { project_id: 'project-fixture', query, kind, counts: { job: 0, note: 0, finding: 0 }, items: [], has_more: false }; }, notes: async ({cursor}) => ({ items: [{id: cursor ? 'second' : 'first', kind: 'source', status: 'pending', revision: 1, body_preview: cursor ? 'Note page two' : 'Note page one'}], has_more: !cursor, cursor: cursor ? undefined : 'next_note' }), jobs: async ({cursor}) => ({ items: [{id: cursor ? 'second' : 'first', title: cursor ? 'Job page two' : 'Job page one', status: 'active', revision: 1}], has_more: !cursor, cursor: cursor ? undefined : 'next_job' }) } } };",
          "const mode = new URLSearchParams(location.search);",
          String.raw`if (mode.has('pull-refresh')) {
  document.querySelector('#draft-editor').remove();
  document.querySelector('#dismiss').remove();
  document.body.insertAdjacentHTML('beforeend', '<button id="pull-surface">Page</button><input id="pull-input"><dialog id="pull-popup">Menu</dialog><div id="pull-scroll" style="height:40px;overflow:auto"><div id="pull-inner" style="height:200px">Scrollable content</div></div><div style="height:1200px"></div>');
  const root = createRoot(document.querySelector('#root'));
  let refreshes = 0;
  // Track only the four public document listeners, including their capture flag.
  // Forward every call to the real DOM; this does not simulate listener behavior.
  const types = new Set(['pointerdown', 'touchstart', 'touchend', 'touchcancel']);
  const listeners = new Map();
  const listenerSet = (type, options) => {
    const capture = typeof options === 'boolean' ? options : !!options?.capture;
    const key = type + ':' + capture;
    if (!listeners.has(key)) listeners.set(key, new Set());
    return listeners.get(key);
  };
  const add = document.addEventListener.bind(document);
  const remove = document.removeEventListener.bind(document);
  document.addEventListener = (type, listener, options) => {
    if (types.has(type)) listenerSet(type, options).add(listener);
    return add(type, listener, options);
  };
  document.removeEventListener = (type, listener, options) => {
    if (types.has(type)) listenerSet(type, options).delete(listener);
    return remove(type, listener, options);
  };
  function PullFixture({ mounted, refreshing, ready }) {
    useEffect(() => { ready(); }, [ready]);
    return mounted ? h(PullRefresh, { refreshing, refresh: () => { refreshes++; } }) : null;
  }
  const popup = document.querySelector('#pull-popup');
  window.pullFixture = {
    render: ({ standalone, mounted = true, refreshing = false }) => {
      Object.defineProperty(navigator, 'standalone', { configurable: true, value: standalone });
      return new Promise((resolve, reject) => {
        const timer = setTimeout(() => reject(new Error('PullRefresh fixture did not commit')), 5000);
        root.render(h(PullFixture, { mounted, refreshing, ready: () => { clearTimeout(timer); resolve(); } }));
      });
    },
    gesture: ({ selector = '#pull-surface', x = 104, y = 320, multitouch = false, cancel = false, closePopup = false } = {}) => {
      const target = document.querySelector(selector);
      const touch = (identifier, clientX, clientY) => new Touch({ identifier, target, clientX, clientY });
      const start = touch(1, 100, 200);
      const touches = multitouch ? [start, touch(2, 150, 200)] : [start];
      target.dispatchEvent(new PointerEvent('pointerdown', { bubbles: true, pointerType: 'touch' }));
      if (closePopup) popup.close();
      target.dispatchEvent(new TouchEvent('touchstart', { bubbles: true, touches, targetTouches: touches, changedTouches: touches }));
      if (cancel) target.dispatchEvent(new TouchEvent('touchcancel', { bubbles: true, changedTouches: touches }));
      target.dispatchEvent(new TouchEvent('touchend', { bubbles: true, changedTouches: [touch(1, x, y)] }));
    },
    count: () => refreshes,
    listeners: () => Array.from(listeners.values()).reduce((sum, set) => sum + set.size, 0),
  };
} else`,
          "if (mode.has('composer')) {",
          "  document.querySelector('#draft-editor').remove();",
          "  document.querySelector('#dismiss').remove();",
          "  const sends = [];",
          "  window.composerFixture = { safe: browserUpdateSafe, sends: () => sends };",
          "  const composer = { ...context, session: { ...context.session, worker: { id: 'worker_fixture', name: 'Builder' },",
          "    actions: new BrowserActionMemory(() => 'browser_action_fixture'), api: { browserCapabilities: { allow_writes: true },",
          "      sendMessage: async (worker, recipient, body, replyTo, actionKey) => { sends.push({ worker, recipient, body, replyTo, actionKey });",
          "        return { id: 'message_fixture', conversation_id: 'conversation_fixture', outcome: 'sent', recipient_worker_id: recipient }; },",
          "    } } };",
          "  createRoot(document.querySelector('#root')).render(h(MemoryRouter, null,",
          "    h(QueryClientProvider, { client: query }, h(WorkspaceContext.Provider, { value: composer }, h(MessageComposer)))));",
          "} else if (mode.has('management')) {",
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

  // Exercise the actual composer controls, state transitions and update safety
  // predicate. Only the message transport is a fixture; no service is contacted.
  const drafts = await browser.newPage();
  drafts.setDefaultTimeout(8000);
  await drafts.goto('http://127.0.0.1:' + port + '/test-browser-continuity?composer');
  const composer = drafts.getByRole('region', { name: 'New message composer' });
  const toggle = composer.getByRole('button', { name: 'New message' });
  await toggle.waitFor();
  assert.equal(await toggle.getAttribute('aria-expanded'), 'false');
  assert.equal(await composer.getAttribute('data-browser-dirty'), null);
  assert.equal(await drafts.evaluate(() => window.composerFixture.safe()), true);
  await toggle.click();
  const recipient = composer.getByRole('textbox', { name: 'Recipient worker ID' });
  const message = composer.getByRole('textbox', { name: 'Message', exact: true });
  await recipient.fill('recipient_fixture');
  await message.fill('Private unsent fixture draft');
  assert.equal(await composer.getAttribute('data-browser-dirty'), 'true');
  await toggle.click();
  await message.waitFor({ state: 'detached' });
  assert.equal(await toggle.getAttribute('aria-expanded'), 'false');
  assert.equal(await composer.locator('form').count(), 0);
  assert.equal(await composer.getAttribute('data-browser-dirty'), 'true');
  assert.equal(await drafts.evaluate(() => window.composerFixture.safe()), false);
  assert.equal((await composer.innerHTML()).includes('Private unsent fixture draft'), false);
  assert.deepEqual(await drafts.evaluate(() => window.composerFixture.sends()), []);
  await toggle.click();
  assert.equal(await recipient.inputValue(), 'recipient_fixture');
  assert.equal(await message.inputValue(), 'Private unsent fixture draft');
  await composer.getByRole('button', { name: 'Send message' }).click();
  const sent = composer.getByRole('status');
  await sent.waitFor();
  assert.match(await sent.textContent(), /Message sent\./u);
  assert.equal(await message.inputValue(), '');
  assert.equal(await recipient.inputValue(), 'recipient_fixture');
  assert.deepEqual(await drafts.evaluate(() => window.composerFixture.sends()), [
    { worker: 'worker_fixture', recipient: 'recipient_fixture', body: 'Private unsent fixture draft', replyTo: '', actionKey: 'browser_action_fixture' },
  ]);
  await toggle.click();
  await message.waitFor({ state: 'detached' });
  assert.equal(await composer.locator('form').count(), 0);
  assert.equal(await composer.getAttribute('data-browser-dirty'), null);
  assert.equal(await drafts.evaluate(() => window.composerFixture.safe()), true);
  await drafts.close();

  // Exercise complete public gestures on the real mounted PullRefresh, without a service.
  const pull = await browser.newPage({ hasTouch: true });
  pull.setDefaultTimeout(8000);
  try {
    await pull.goto('http://127.0.0.1:' + port + '/test-browser-continuity?pull-refresh');
    await pull.waitForFunction(() => window.pullFixture !== undefined);
    const renderPull = (options) => pull.evaluate((options) => window.pullFixture.render(options), options);
    const gesture = (options = {}) => pull.evaluate((options) => window.pullFixture.gesture(options), options);
    const refreshCount = () => pull.evaluate(() => window.pullFixture.count());
    const listenerCount = () => pull.evaluate(() => window.pullFixture.listeners());
    await renderPull({ standalone: false });
    await gesture();
    assert.equal(await refreshCount(), 0, 'ordinary browser must not handle the gesture');
    assert.equal(await listenerCount(), 0);
    await renderPull({ standalone: false, mounted: false });
    await renderPull({ standalone: true });
    assert.equal(await listenerCount(), 4, 'one listener for each gesture phase');
    await gesture();
    assert.equal(await refreshCount(), 1, 'eligible standalone pull refreshes once');
    await gesture({ x: 220 });
    await gesture({ y: 250 });
    await gesture({ multitouch: true });
    await gesture({ cancel: true });
    await pull.locator('#pull-input').focus();
    await gesture();
    await pull.locator('#pull-input').blur();
    await gesture({ selector: '#pull-input' });
    await pull.evaluate(() => {
      document.querySelector('#pull-popup').show();
      window.scrollTo(0, 0);
    });
    assert.equal(await pull.evaluate(() => window.scrollY), 0);
    await gesture({ closePopup: true });
    await pull.evaluate(() => {
      document.querySelector('#pull-scroll').scrollTop = 20;
    });
    assert.ok(await pull.locator('#pull-scroll').evaluate((element) => element.scrollTop > 0));
    await gesture({ selector: '#pull-inner' });
    await pull.evaluate(() => window.scrollTo(0, 100));
    assert.ok(await pull.evaluate(() => window.scrollY > 0));
    await gesture();
    await pull.evaluate(() => window.scrollTo(0, 0));
    assert.equal(await refreshCount(), 1, 'blocked gestures do not refresh');
    await renderPull({ standalone: true, refreshing: true });
    await gesture();
    assert.equal(await refreshCount(), 1, 'an active refresh suppresses a second pull');
    await renderPull({ standalone: true });
    await gesture();
    assert.equal(await refreshCount(), 2, 'refresh is available again after completion');
    await renderPull({ standalone: true, mounted: false });
    assert.equal(await listenerCount(), 0, 'all gesture listeners are removed on unmount');
    await gesture();
    assert.equal(await refreshCount(), 2);
    await renderPull({ standalone: true });
    assert.equal(await listenerCount(), 4, 'remount does not accumulate listeners');
    await gesture();
    assert.equal(await refreshCount(), 3);
    await renderPull({ standalone: true, mounted: false });
    assert.equal(await listenerCount(), 0);
    await gesture();
    assert.equal(await refreshCount(), 3, 'no refresh after final unmount');
  } finally {
    await pull.close();
  }

  console.log('Pull refresh: standalone gating, blocked gestures, refresh suppression and listener cleanup');
  console.log(
    'Browser continuity: blurred draft protected; real Notes filter preserves its applied URL through one reload',
  );
} finally {
  await browser?.close();
  await server.close();
}

// Run the isolated markdown memoization regression in the same pinned browser test lane.
execFileSync(process.execPath, ['--test', 'src/editorial-markdown.browser.mjs'], { stdio: 'inherit' });
