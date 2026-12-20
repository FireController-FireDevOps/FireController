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
          "import { NotesView } from '/src/coordination.tsx';",
          "import { WorkspaceContext } from '/src/workspace.tsx';",
          "import { BrowserRouter } from 'react-router';",
          "import { QueryClient, QueryClientProvider } from '@tanstack/react-query';",
          'const controller = new AbortController();',
          'const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });',
          "const context = { key: ['fixture'], home: '/project-fixture', fail: error => { throw error; },",
          "  session: { controller, api: { notes: async ({cursor}) => ({ items: [{id: cursor ? 'second' : 'first', kind: 'source', status: 'pending', revision: 1, body_preview: cursor ? 'Note page two' : 'Note page one'}], has_more: !cursor, cursor: cursor ? undefined : 'next_note' }), jobs: async ({cursor}) => ({ items: [{id: cursor ? 'second' : 'first', title: cursor ? 'Job page two' : 'Job page one', status: 'active', revision: 1}], has_more: !cursor, cursor: cursor ? undefined : 'next_job' }) } } };",
          "const mode = new URLSearchParams(location.search);",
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
          "    mode.has('reading') ? h(ReadingFixture) : mode.has('jobs') ? h(Jobs) : h(NotesView), h(BrowserUpdate)))));",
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
  for (const terminal of ['omitted', 'ready', 'empty', 'error']) {
    await page.goto('http://127.0.0.1:' + port + '/test-browser-continuity?reading=' + terminal);
    await page.getByText('Surviving Inbox row').waitFor();
    await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
    assert.equal(await page.evaluate(() => window.scrollY), 0, 'wait for the mounted window to settle');
    await page.locator('#terminal-region').evaluate(node => node.setAttribute('data-reading-ready', 'true'));
    await page.waitForFunction(() => window.scrollY > 900);
  }
  assert.match(await page.evaluate(() => sessionStorage.getItem('firecontroller.browser-update.v1')), /Bb12bc34/u);
  console.log(
    'Browser continuity: blurred draft protected; real Notes filter preserves its applied URL through one reload',
  );
} finally {
  await browser?.close();
  await server.close();
}
