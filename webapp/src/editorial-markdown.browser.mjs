// Run from webapp with node --test src/editorial-markdown.browser.mjs
import assert from 'node:assert/strict';
import { test } from 'node:test';
import { chromium } from '@playwright/test';
import { createServer } from 'vite';

test('a parent refresh parses only the changed progress summaries', async () => {
  const server = await createServer({
    configFile: false,
    server: { host: '127.0.0.1', port: 0, hmr: false },
    oxc: { jsx: { runtime: 'automatic' } },
    plugins: [
      {
        name: 'count-markdown',
        enforce: 'pre',
        resolveId(id) {
          if (id === 'react-markdown') return '\0count-markdown';
        },
        load(id) {
          if (id === '\0count-markdown')
            return 'export default function Markdown({ children }) { window.parsed.push(children); return children; }';
        },
        transformIndexHtml: {
          order: 'pre',
          handler: () => `<div id="fixture"></div><script type="module">
            import { createElement as h } from 'react';
            import { createRoot } from 'react-dom/client';
            import { flushSync } from 'react-dom';
            import { EditorialMarkdown } from '/src/editorial-markdown.tsx';
            const root = createRoot(document.getElementById('fixture'));
            window.refresh = (second) => {
              window.parsed = [];
              flushSync(() => root.render(['First', second].map((text, key) =>
                h(EditorialMarkdown, { key, compact: true }, text))));
              return window.parsed;
            };
          </script>`,
        },
      },
    ],
  });
  let browser;
  try {
    await server.listen();
    browser = await chromium.launch({
      ...(process.env.FC_BROWSER_EXECUTABLE ? { executablePath: process.env.FC_BROWSER_EXECUTABLE } : {}),
    });
    const page = await browser.newPage();
    await page.goto('http://127.0.0.1:' + server.httpServer.address().port);
    const refresh = (text) => page.evaluate((value) => window.refresh(value), text);
    assert.deepEqual(await refresh('Second'), ['First', 'Second']);
    assert.deepEqual(await refresh('Second'), []);
    assert.deepEqual(await refresh('Changed'), ['Changed']);
  } finally {
    await browser?.close();
    await server.close();
  }
});
