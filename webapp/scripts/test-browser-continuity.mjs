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
          "import { createElement as h } from 'react';",
          "import { createRoot } from 'react-dom/client';",
          "import { BrowserUpdate } from '/src/browser-update.tsx';",
          "import { NotesView } from '/src/coordination.tsx';",
          "import { WorkspaceContext } from '/src/workspace.tsx';",
          "import { BrowserRouter } from 'react-router';",
          "import { QueryClient, QueryClientProvider } from '@tanstack/react-query';",
          'const controller = new AbortController();',
          'const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });',
          "const context = { key: ['fixture'], home: '/project-fixture', fail: error => { throw error; },",
          '  session: { controller, api: { notes: async () => ({ items: [], has_more: false }) } } };',

          "if (sessionStorage.getItem('fixture-dismissed')) document.querySelector('#draft-editor').remove();",
          "document.querySelector('#dismiss').onclick = () => {",
          "  sessionStorage.setItem('fixture-dismissed', 'yes');",
          "  document.querySelector('#draft-editor').remove();",
          '};',

          "createRoot(document.querySelector('#root')).render(h(BrowserRouter, null,",
          '  h(QueryClientProvider, { client: query }, h(WorkspaceContext.Provider, { value: context },',
          '    h(NotesView), h(BrowserUpdate)))));',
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
  assert.match(await page.evaluate(() => sessionStorage.getItem('firecontroller.browser-update.v1')), /Bb12bc34/u);
  console.log(
    'Browser continuity: blurred draft protected; real Notes filter preserves its applied URL through one reload',
  );
} finally {
  await browser?.close();
  await server.close();
}
